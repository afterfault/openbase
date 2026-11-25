package agent

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// rrwebRecord is rrweb 1.1.3's record bundle (MIT), see rrweb/README.md.
//
//go:embed rrweb/rrweb-record.min.js
var rrwebRecord string

// recorderWorld is the isolated world the recorder runs in. Page scripts
// cannot see rrweb, its globals or its binding there.
const recorderWorld = "openbase-recorder"
const recorderBinding = "__openbaseRecord"

func recorderSource() string {
	return "(()=>{if(window!==window.top||window.__openbaseRecording)return;window.__openbaseRecording=1;" + rrwebRecord +
		";let q=[],n=0;const send=()=>{if(!q.length)return;const b=q;q=[];n=0;try{" + recorderBinding + "(JSON.stringify(b))}catch(e){}};" +
		"window.__openbaseFlush=send;rrwebRecord({emit(e){q.push(e);if(e.type===2||++n>=100)send()},sampling:{mousemove:50,scroll:150,input:'last'}});" +
		"setInterval(send,1000);addEventListener('pagehide',send,true)})()"
}

// cdpMux is one private browser connection with flattened target sessions.
type cdpMux struct {
	conn    *websocket.Conn
	mu      sync.Mutex
	next    int
	pending map[int]chan cdpReply
	events  func(session, method string, params json.RawMessage)
}

type cdpReply struct {
	Result json.RawMessage
	Error  *struct{ Message string }
}

func (m *cdpMux) call(ctx context.Context, session, method string, params any, out any) error {
	m.mu.Lock()
	m.next++
	id := m.next
	ch := make(chan cdpReply, 1)
	m.pending[id] = ch
	m.mu.Unlock()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err == nil {
		err = m.conn.Write(ctx, websocket.MessageText, b)
	}
	if err != nil {
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return err
	}
	select {
	case r := <-ch:
		if r.Error != nil {
			return fmt.Errorf("%s: %s", method, r.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ctx.Done():
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return ctx.Err()
	}
}

func (m *cdpMux) read(ctx context.Context) error {
	for {
		_, data, err := m.conn.Read(ctx)
		if err != nil {
			return err
		}
		var msg struct {
			ID        int
			Method    string
			SessionID string
			Params    json.RawMessage
			Result    json.RawMessage
			Error     *struct{ Message string }
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID != 0 {
			m.mu.Lock()
			ch := m.pending[msg.ID]
			delete(m.pending, msg.ID)
			m.mu.Unlock()
			if ch != nil {
				ch <- cdpReply{msg.Result, msg.Error}
			}
			continue
		}
		m.events(msg.SessionID, msg.Method, msg.Params)
	}
}

// stream is a bounded queue of JSON lines pushed to one control-plane route.
// When full it drops and counts rather than slowing the browser.
type stream struct {
	kind    string
	mu      sync.Mutex
	lines   [][]byte
	size    int
	limit   int
	dropped atomic.Int64
	refused atomic.Bool
}

func (s *stream) add(line []byte) {
	if s.refused.Load() {
		s.dropped.Add(1)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.size+len(line) > s.limit {
		s.dropped.Add(1)
		return
	}
	s.lines = append(s.lines, line)
	s.size += len(line) + 1
}

func (s *stream) take() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lines) == 0 {
		return nil
	}
	b := bytes.Join(s.lines, []byte{'\n'})
	s.lines, s.size = nil, 0
	return b
}

// recorder captures rrweb events, console messages and network activity for
// every page through its own CDP connection, which is not a session client.
type recorder struct {
	st      *state
	cfg     contract.Observe
	mux     *cdpMux
	streams map[string]*stream
	pages   sync.Map // CDP session ID -> target ID
	worlds  sync.Map // CDP session ID -> recorder world execution context ID
	urls    sync.Map // CDP session ID -> main frame URL
	mains   sync.Map // "session/context ID" of pages' own (default) worlds
	shots   sync.Map // CDP session ID -> time of the last kept frame (ms)
	reqs    sync.Map // session+request ID -> *netEntry
	send    sync.Mutex
}

type netEntry struct {
	PageID       string  `json:"pageId"`
	RequestID    string  `json:"requestId"`
	URL          string  `json:"url"`
	Method       string  `json:"method"`
	ResourceType string  `json:"resourceType,omitempty"`
	Status       int     `json:"status,omitempty"`
	MimeType     string  `json:"mimeType,omitempty"`
	Started      float64 `json:"startedAt"`
	Duration     float64 `json:"durationMs,omitempty"`
	Bytes        float64 `json:"encodedBytes,omitempty"`
	Failed       string  `json:"errorText,omitempty"`
	FromCache    bool    `json:"fromCache,omitempty"`
	wallStart    float64
	monoStart    float64
}

func newRecorder(st *state, cfg contract.Observe) *recorder {
	r := &recorder{st: st, cfg: cfg, streams: map[string]*stream{}}
	if cfg.Recording {
		r.streams["recording"] = &stream{kind: "recording", limit: 32 << 20}
		r.streams["frames"] = &stream{kind: "frames", limit: 48 << 20}
	}
	r.streams["console"] = &stream{kind: "console", limit: 4 << 20}
	r.streams["network"] = &stream{kind: "network", limit: 4 << 20}
	return r
}

func (r *recorder) run(ctx context.Context, endpoint string) {
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		r.st.log.Warn("recorder could not connect to Chromium")
		return
	}
	conn.SetReadLimit(64 << 20)
	defer conn.CloseNow() //nolint:errcheck // shutdown
	r.mux = &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: r.event}
	go func() { _ = r.mux.read(ctx) }()
	go r.upload(ctx)
	if err := r.mux.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		r.st.log.Warn("recorder target discovery failed")
	}
	<-ctx.Done()
}

func (r *recorder) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.targetCreated":
		var v struct {
			TargetInfo struct{ TargetID, Type string }
		}
		if json.Unmarshal(params, &v) == nil && v.TargetInfo.Type == "page" {
			go r.attach(v.TargetInfo.TargetID)
		}
	case "Target.detachedFromTarget":
		var v struct{ SessionID string }
		if json.Unmarshal(params, &v) == nil {
			r.pages.Delete(v.SessionID)
			r.worlds.Delete(v.SessionID)
			r.urls.Delete(v.SessionID)
			r.shots.Delete(v.SessionID)
		}
	case "Runtime.executionContextCreated":
		var v struct {
			Context struct {
				ID      int
				Name    string
				AuxData struct {
					FrameID   string
					IsDefault bool
				}
			}
		}
		if json.Unmarshal(params, &v) != nil {
			break
		}
		if v.Context.Name == recorderWorld && v.Context.AuxData.FrameID == r.page(session) {
			r.worlds.Store(session, v.Context.ID)
		}
		if v.Context.AuxData.IsDefault {
			r.mains.Store(fmt.Sprint(session, "/", v.Context.ID), true)
		}
	case "Runtime.bindingCalled":
		var v struct{ Name, Payload string }
		if json.Unmarshal(params, &v) == nil && v.Name == recorderBinding {
			r.rrweb(session, v.Payload)
		}
	case "Page.screencastFrame":
		r.frame(session, params)
	case "Page.frameNavigated":
		var v struct {
			Frame struct{ ParentID, URL string }
		}
		if json.Unmarshal(params, &v) == nil && v.Frame.ParentID == "" {
			r.urls.Store(session, v.Frame.URL)
		}
	case "Runtime.consoleAPICalled":
		r.console(session, params)
	case "Network.requestWillBeSent", "Network.responseReceived", "Network.loadingFinished", "Network.loadingFailed":
		r.network(session, method, params)
	}
}

func (r *recorder) attach(target string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var a struct{ SessionID string }
	if err := r.mux.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &a); err != nil {
		return
	}
	r.pages.Store(a.SessionID, target)
	s := a.SessionID
	if r.cfg.Recording {
		// Scripts registered for new documents only run while Page is enabled
		// on this CDP session, so without it a navigation ends the recording.
		_ = r.mux.call(ctx, s, "Page.enable", map[string]any{}, nil)
		_ = r.mux.call(ctx, s, "Runtime.addBinding", map[string]any{"name": recorderBinding, "executionContextName": recorderWorld}, nil)
		_ = r.mux.call(ctx, s, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": recorderSource(), "worldName": recorderWorld, "runImmediately": true}, nil)
		var info struct{ TargetInfo struct{ URL string } }
		if r.mux.call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": target}, &info) == nil {
			r.urls.LoadOrStore(s, info.TargetInfo.URL)
		}
		// Screencast frames become the page's video replay.
		_ = r.mux.call(ctx, s, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 60, "maxWidth": 1280, "maxHeight": 1280}, nil)
	}
	_ = r.mux.call(ctx, s, "Runtime.enable", map[string]any{}, nil)
	_ = r.mux.call(ctx, s, "Network.enable", map[string]any{"maxTotalBufferSize": 0, "maxResourceBufferSize": 0}, nil)
}

func (r *recorder) page(session string) string {
	if v, ok := r.pages.Load(session); ok {
		return v.(string)
	}
	return ""
}

func (r *recorder) rrweb(session, payload string) {
	s := r.streams["recording"]
	if s == nil || !json.Valid([]byte(payload)) {
		return
	}
	line, _ := json.Marshal(map[string]any{"pageId": r.page(session), "events": json.RawMessage(payload)})
	s.add(line)
}

func (r *recorder) console(session string, params json.RawMessage) {
	var v struct {
		Type               string
		Timestamp          float64
		ExecutionContextID int
		Args               []struct {
			Type, Description string
			Value             json.RawMessage
		}
		StackTrace *struct {
			CallFrames []struct {
				URL                      string
				LineNumber, ColumnNumber int
			}
		}
	}
	if json.Unmarshal(params, &v) != nil {
		return
	}
	// Only the page's own scripts: automation libraries log from isolated worlds.
	if _, ok := r.mains.Load(fmt.Sprint(session, "/", v.ExecutionContextID)); !ok {
		return
	}
	parts := make([]string, 0, len(v.Args))
	for _, a := range v.Args {
		switch {
		case len(a.Value) > 0:
			var s string
			if json.Unmarshal(a.Value, &s) == nil {
				parts = append(parts, s)
			} else {
				parts = append(parts, string(a.Value))
			}
		case a.Description != "":
			parts = append(parts, a.Description)
		default:
			parts = append(parts, a.Type)
		}
	}
	text := strings.Join(parts, " ")
	if len(text) > 8192 {
		text = text[:8192]
	}
	entry := map[string]any{"pageId": r.page(session), "level": v.Type, "text": text, "timestamp": int64(v.Timestamp)}
	if v.StackTrace != nil && len(v.StackTrace.CallFrames) > 0 {
		f := v.StackTrace.CallFrames[0]
		entry["source"] = map[string]any{"url": f.URL, "line": f.LineNumber + 1, "column": f.ColumnNumber + 1}
	}
	line, _ := json.Marshal(entry)
	r.streams["console"].add(line)
}

func (r *recorder) network(session, method string, params json.RawMessage) {
	var v struct {
		RequestID string
		Timestamp float64
		WallTime  float64
		Type      string
		Request   struct{ URL, Method string }
		Response  struct {
			Status            int
			MimeType          string
			FromDiskCache     bool
			FromServiceWorker bool
		}
		EncodedDataLength float64
		ErrorText         string
	}
	if json.Unmarshal(params, &v) != nil {
		return
	}
	key := session + "/" + v.RequestID
	switch method {
	case "Network.requestWillBeSent":
		u := v.Request.URL
		if strings.HasPrefix(u, "data:") {
			return
		}
		if len(u) > 2048 {
			u = u[:2048]
		}
		r.reqs.Store(key, &netEntry{PageID: r.page(session), RequestID: v.RequestID, URL: u, Method: v.Request.Method,
			ResourceType: v.Type, Started: v.WallTime * 1000, wallStart: v.WallTime, monoStart: v.Timestamp})
	case "Network.responseReceived":
		if e, ok := r.reqs.Load(key); ok {
			n := e.(*netEntry)
			n.Status, n.MimeType, n.FromCache = v.Response.Status, v.Response.MimeType, v.Response.FromDiskCache || v.Response.FromServiceWorker
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		e, ok := r.reqs.LoadAndDelete(key)
		if !ok {
			return
		}
		n := e.(*netEntry)
		n.Duration = (v.Timestamp - n.monoStart) * 1000
		n.Bytes, n.Failed = v.EncodedDataLength, v.ErrorText
		line, _ := json.Marshal(n)
		r.streams["network"].add(line)
	}
}

func (r *recorder) upload(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = r.flush(ctx)
		}
	}
}

// drainPages asks every page's recorder to hand over the events it batches,
// so a flush right before the session ends still has the latest snapshot.
// Binding events arrive on the connection before each evaluate's reply.
func (r *recorder) drainPages(ctx context.Context) {
	if r.mux == nil || !r.cfg.Recording {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r.worlds.Range(func(session, id any) bool {
		_ = r.mux.call(ctx, session.(string), "Runtime.evaluate", map[string]any{
			"expression": "window.__openbaseFlush&&window.__openbaseFlush()", "contextId": id, "returnByValue": true}, nil)
		return ctx.Err() == nil
	})
}

// flush sends what each stream holds. A stream the control plane refuses
// (for example over its size cap) stops collecting.
func (r *recorder) flush(ctx context.Context) error {
	r.send.Lock()
	defer r.send.Unlock()
	r.drainPages(ctx)
	var failed error
	for kind, s := range r.streams {
		body := s.take()
		if body == nil {
			continue
		}
		target, err := r.st.controlURL("/internal/v1/sessions/" + r.st.who().ID + "/observe/" + kind + "?dropped=" + fmt.Sprint(s.dropped.Load()))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(body))
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("Authorization", "Bearer "+r.st.who().Token)
		req.Header.Set("Content-Type", "application/x-ndjson")
		resp, err := wsrelay.PrivateHTTP.Do(req)
		cancel()
		if err != nil {
			failed = errors.New("observability upload failed")
			continue
		}
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusRequestEntityTooLarge:
			s.refused.Store(true)
		case resp.StatusCode != http.StatusOK:
			failed = fmt.Errorf("observability upload returned HTTP %d", resp.StatusCode)
		}
	}
	return failed
}

// frameInterval caps replay capture at 5 frames per second.
const frameInterval = 200.0

// frame acknowledges every screencast frame and keeps at most one per
// frameInterval for the replay.
func (r *recorder) frame(session string, params json.RawMessage) {
	var v struct {
		Data      string
		SessionID int
		Metadata  struct{ Timestamp float64 }
	}
	if json.Unmarshal(params, &v) != nil {
		return
	}
	// The reader goroutine delivers this event, so the ack must not wait for its reply.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.mux.call(ctx, session, "Page.screencastFrameAck", map[string]any{"sessionId": v.SessionID}, nil)
	}()
	s := r.streams["frames"]
	ts := v.Metadata.Timestamp * 1000
	if s == nil || ts <= 0 || v.Data == "" {
		return
	}
	if last, ok := r.shots.Load(session); ok && ts-last.(float64) < frameInterval {
		return
	}
	r.shots.Store(session, ts)
	url, _ := r.urls.Load(session)
	u, _ := url.(string)
	line, _ := json.Marshal(map[string]any{"targetId": r.page(session), "url": u, "ts": ts, "data": v.Data})
	s.add(line)
}
