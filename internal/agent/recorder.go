// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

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
	"github.com/afterfault/openbase/internal/privacy"
	"github.com/afterfault/openbase/internal/wire"
)

// rrwebRecord is rrweb 1.1.3's record bundle (MIT), see rrweb/README.md.
//
//go:embed rrweb/rrweb-record.min.js
var rrwebRecord string

// rrwebLicense is rrweb's MIT license. The MIT terms require it to travel
// with every copy of the bundle, so it is built into the binary next to it.
//
//go:embed rrweb/LICENSE
var rrwebLicense string

// thirdPartyNotices is THIRD_PARTY_NOTICES for this binary. The image builds
// generate it with scripts/notices before compiling; the committed file is a
// placeholder that says so.
//
//go:embed third_party_notices.txt
var thirdPartyNotices string

// Licenses is what openbase-agent licenses prints: the binary's own license
// and the notices of the third-party code built into it.
func Licenses() string {
	head := "openbase-agent is part of OpenBase, Copyright 2026 Afterfault, licensed under\n" +
		"the GNU Affero General Public License version 3 only (AGPL-3.0-only).\n\n"
	if strings.HasPrefix(thirdPartyNotices, "THIRD-PARTY NOTICES") {
		return head + thirdPartyNotices // includes rrweb's license
	}
	return head + "It contains the rrweb 1.1.3 record bundle (https://github.com/rrweb-io/rrweb),\n" +
		"used under the following license:\n\n" + rrwebLicense + "\n" + thirdPartyNotices
}

// recorderWorld is the isolated world the recorder runs in. Page scripts
// cannot see rrweb, its globals or its binding there.
const recorderWorld = "openbase-recorder"
const recorderBinding = "__openbaseRecord"

func recorderSource() string {
	return "(()=>{if(window!==window.top||window.__openbaseRecording)return;window.__openbaseRecording=1;" + rrwebRecord +
		";let q=[],n=0;const send=()=>{if(!q.length||typeof " + recorderBinding + "!=='function')return;const b=q;q=[];n=0;try{" + recorderBinding + "(JSON.stringify(b))}catch(e){}};" +
		"window.__openbaseFlush=send;rrwebRecord({emit(e){q.push(e);if(e.type===2||++n>=100)send()},sampling:{mousemove:50,scroll:150,input:'last'}," +
		// Form values never reach the recording: every input, select and
		// text area is masked, and so is the text of editable regions.
		"maskAllInputs:true,maskTextSelector:'[contenteditable]:not([contenteditable=false]),[contenteditable]:not([contenteditable=false]) *'});" +
		"setInterval(send,1000);addEventListener('pagehide',send,true);" + fieldsReporter(fieldsBinding) + "})()"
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
		err = ctx.Err()
	}
	if err == nil {
		// ctx bounds the wait for the reply, not the write: coder/websocket
		// closes the whole connection when a write's context ends, which
		// would end every other caller's session with it. The connection's
		// own context (its read loop) still stops a stuck write.
		err = m.conn.Write(context.WithoutCancel(ctx), websocket.MessageText, b)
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

// post sends a command without waiting for its reply, for a target that
// answers only once it runs. Chromium handles a session's commands in the
// order they are sent.
func (m *cdpMux) post(ctx context.Context, session, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.next++
	id := m.next
	m.mu.Unlock()
	b, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params, "sessionId": session})
	if err != nil {
		return err
	}
	return m.conn.Write(context.WithoutCancel(ctx), websocket.MessageText, b)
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

// tryAdd queues line if it fits now and reports whether it did; it does not
// count a drop, so the caller may wait and retry.
func (s *stream) tryAdd(line []byte) bool {
	if s.refused.Load() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.size+len(line) > s.limit {
		return len(line) > s.limit && s.drop()
	}
	s.lines = append(s.lines, line)
	s.size += len(line) + 1
	return true
}

// drop counts a line that can never fit and reports true (handled).
func (s *stream) drop() bool {
	s.dropped.Add(1)
	return true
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
	fields  sync.Map // CDP session ID -> *pageFields
	reqs    sync.Map // session+request ID -> *netEntry
	send    sync.Mutex
	// kinds maps target IDs to their type, for crash reports.
	kinds   sync.Map
	crashed sync.Map // target ID -> time of its last crash report
	// began is the recorder's monotonic origin for the stats stream.
	began time.Time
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
	// Wire timing (browserSettings.wireTiming): the host, the protocol, the
	// per-phase breakdown and the longest time no bytes arrived.
	Host      string       `json:"host,omitempty"`
	Protocol  string       `json:"protocol,omitempty"`
	Timing    *wire.Phases `json:"timing,omitempty"`
	StallMS   float64      `json:"stallMs,omitempty"`
	wallStart float64
	monoStart float64
	timing    *cdpTiming
	lastData  float64
}

// cdpTiming is Network.ResourceTiming: requestTime in seconds, the rest in
// milliseconds after it, -1 when a phase did not happen.
type cdpTiming struct {
	RequestTime                                float64
	DNSStart, DNSEnd, ConnectStart, ConnectEnd float64
	SSLStart, SSLEnd, SendStart, SendEnd       float64
	ReceiveHeadersStart, ReceiveHeadersEnd     float64
}

// phases turns Chromium's resource timing into the HAR-style breakdown, in
// milliseconds. issued and finished are the request's monotonic start and end
// (seconds). Connect excludes TLS; blocked is queueing plus the stall before
// the first network phase.
func phases(t *cdpTiming, issued, finished float64) *wire.Phases {
	span := func(a, b float64) float64 {
		if a < 0 || b < a {
			return 0
		}
		return b - a
	}
	p := &wire.Phases{}
	first := t.SendStart
	for _, v := range []float64{t.ConnectStart, t.DNSStart} {
		if v >= 0 {
			first = v
		}
	}
	p.Blocked = max(0, (t.RequestTime-issued)*1000) + max(0, first)
	p.DNS = span(t.DNSStart, t.DNSEnd)
	p.TLS = span(t.SSLStart, t.SSLEnd)
	p.Connect = max(0, span(t.ConnectStart, t.ConnectEnd)-p.TLS)
	p.Send = span(t.SendStart, t.SendEnd)
	p.Wait = span(t.SendEnd, t.ReceiveHeadersEnd)
	if finished > 0 && t.ReceiveHeadersEnd >= 0 {
		p.Receive = max(0, (finished-t.RequestTime)*1000-t.ReceiveHeadersEnd)
	}
	return p
}

func newRecorder(st *state, cfg contract.Observe) *recorder {
	r := &recorder{st: st, cfg: cfg, streams: map[string]*stream{}, began: time.Now()}
	if st != nil {
		for _, s := range st.pinned.Load().streams() {
			r.streams[s.kind] = s
		}
	}
	if cfg.WireTiming {
		r.streams[cdpTimingKind] = &stream{kind: cdpTimingKind, limit: 4 << 20}
		if st != nil {
			st.timer.Store(&cdpTimer{out: r.streams[cdpTimingKind]})
		}
	}
	if cfg.WireTiming || cfg.Stats {
		r.streams[statsKind] = &stream{kind: statsKind, limit: 4 << 20}
	}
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
	// Auto-attach holds each new page until the recorder has enabled its
	// domains, so a page that loads at once (a resource map answers in
	// microseconds) still has its first requests logged. Pages already open
	// are attached too, without waiting.
	if err := r.mux.call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		r.st.log.Warn("recorder could not attach to pages")
	}
	if r.streams[statsKind] != nil {
		go r.sample(ctx)
	}
	<-ctx.Done()
}

func (r *recorder) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.targetCreated":
		var v struct {
			TargetInfo struct{ TargetID, Type string }
		}
		if json.Unmarshal(params, &v) == nil {
			r.kinds.Store(v.TargetInfo.TargetID, v.TargetInfo.Type)
			if v.TargetInfo.Type == "page" {
				r.agentEvent("page_opened")
			}
		}
	case "Target.targetDestroyed":
		var v struct{ TargetID string }
		if json.Unmarshal(params, &v) == nil {
			if kind, ok := r.kinds.LoadAndDelete(v.TargetID); ok && kind == "page" {
				r.agentEvent("page_closed")
			}
		}
	case "Target.targetCrashed":
		var v struct {
			TargetID  string
			Status    string
			ErrorCode int
		}
		if json.Unmarshal(params, &v) == nil {
			go r.crash(v.TargetID, v.Status, v.ErrorCode)
		}
	case "Inspector.targetCrashed":
		// Older browsers only tell the attached session; Target.targetCrashed,
		// which carries the termination status, wins when both arrive.
		if target := r.page(session); target != "" {
			go func() {
				time.Sleep(300 * time.Millisecond)
				r.crash(target, "crashed", -1)
			}()
		}
	case "Target.attachedToTarget":
		var v struct {
			SessionID  string
			TargetInfo struct{ TargetID, Type string }
		}
		if json.Unmarshal(params, &v) == nil && session == "" {
			go r.attach(v.SessionID, v.TargetInfo.TargetID, v.TargetInfo.Type == "page")
		}
	case "Target.detachedFromTarget":
		var v struct{ SessionID string }
		if json.Unmarshal(params, &v) == nil {
			r.pages.Delete(v.SessionID)
			r.worlds.Delete(v.SessionID)
			r.urls.Delete(v.SessionID)
			r.fields.Delete(v.SessionID)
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
		if json.Unmarshal(params, &v) == nil {
			switch v.Name {
			case recorderBinding:
				r.rrweb(session, v.Payload)
			case fieldsBinding:
				r.fieldReport(session, v.Payload)
			}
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
	case "Network.dataReceived":
		if r.cfg.WireTiming {
			r.dataReceived(session, params)
		}
	}
}

// attach sets up a target the recorder auto-attached to, then lets it run.
// Only pages are recorded; other targets are released at once.
func (r *recorder) attach(s, target string, page bool) {
	defer func() {
		// The target waits for every auto-attached client, so this runs even
		// when setup failed or timed out.
		resume := func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return r.mux.call(ctx, s, "Runtime.runIfWaitingForDebugger", nil, nil)
		}
		err := resume()
		if err != nil {
			err = resume() // one retry: the first call can race the attach
		}
		resumed := err == nil
		if !page || !resumed {
			// Detaching releases the wait too, so a target whose resume
			// failed twice is not left paused for the session.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = r.mux.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": s}, nil)
		}
	}()
	if !page {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.pages.Store(s, target)
	if r.cfg.Recording {
		// Scripts registered for new documents only run while Page is enabled
		// on this CDP session, so without it a navigation ends the recording.
		_ = r.mux.call(ctx, s, "Page.enable", map[string]any{}, nil)
		_ = r.mux.call(ctx, s, "Runtime.addBinding", map[string]any{"name": recorderBinding, "executionContextName": recorderWorld}, nil)
		_ = r.mux.call(ctx, s, "Runtime.addBinding", map[string]any{"name": fieldsBinding, "executionContextName": recorderWorld}, nil)
		_ = r.mux.call(ctx, s, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": recorderSource(), "worldName": recorderWorld, "runImmediately": true}, nil)
		// A world the script created at once, in a document already loaded,
		// gets the bindings only when they are added after it exists; until
		// then the recorder keeps its events.
		_ = r.mux.call(ctx, s, "Runtime.addBinding", map[string]any{"name": recorderBinding, "executionContextName": recorderWorld}, nil)
		_ = r.mux.call(ctx, s, "Runtime.addBinding", map[string]any{"name": fieldsBinding, "executionContextName": recorderWorld}, nil)
		var info struct{ TargetInfo struct{ URL string } }
		if r.mux.call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": target}, &info) == nil {
			r.urls.LoadOrStore(s, info.TargetInfo.URL)
		}
		// Screencast frames become the page's video replay.
		_ = r.mux.call(ctx, s, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 60, "maxWidth": 1280, "maxHeight": 1280}, nil)
	}
	_ = r.mux.call(ctx, s, "Runtime.enable", map[string]any{}, nil)
	_ = r.mux.call(ctx, s, "Network.enable", map[string]any{"maxTotalBufferSize": 0, "maxResourceBufferSize": 0}, nil)
	if r.cfg.WireTiming || r.cfg.Stats {
		_ = r.mux.call(ctx, s, "Performance.enable", map[string]any{"timeDomain": "timeTicks"}, nil)
	}
	// Inspector.targetCrashed reaches only sessions that enabled Inspector.
	_ = r.mux.call(ctx, s, "Inspector.enable", map[string]any{}, nil)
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
			Protocol          string
			Timing            *cdpTiming
		}
		// RedirectResponse is the response that ended the previous hop
		// when a redirect reuses the request ID.
		RedirectResponse *struct {
			Status   int
			MimeType string
			Protocol string
			Timing   *cdpTiming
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
		e := &netEntry{PageID: r.page(session), RequestID: v.RequestID, URL: u, Method: v.Request.Method,
			ResourceType: v.Type, Started: v.WallTime * 1000, wallStart: v.WallTime, monoStart: v.Timestamp}
		if prev, ok := r.reqs.Load(key); ok {
			// A redirect reuses the request ID: keep the hop that ended,
			// with the response Chromium reports only here.
			n := prev.(*netEntry)
			if rr := v.RedirectResponse; rr != nil {
				n.Status, n.MimeType = rr.Status, rr.MimeType
				if r.cfg.WireTiming {
					n.timing, n.Protocol = rr.Timing, rr.Protocol
				}
			}
			r.finish(n, v.Timestamp, 0, "")
		}
		if r.cfg.WireTiming {
			e.Host = hostOf(u)
		}
		r.reqs.Store(key, e)
	case "Network.responseReceived":
		if e, ok := r.reqs.Load(key); ok {
			n := e.(*netEntry)
			n.Status, n.MimeType, n.FromCache = v.Response.Status, v.Response.MimeType, v.Response.FromDiskCache || v.Response.FromServiceWorker
			if r.cfg.WireTiming {
				n.timing, n.Protocol, n.lastData = v.Response.Timing, v.Response.Protocol, v.Timestamp
			}
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		e, ok := r.reqs.LoadAndDelete(key)
		if !ok {
			return
		}
		r.finish(e.(*netEntry), v.Timestamp, v.EncodedDataLength, v.ErrorText)
	}
}

// finish completes a request's entry at the monotonic time end (seconds).
func (r *recorder) finish(n *netEntry, end, bytes float64, failed string) {
	n.Duration = (end - n.monoStart) * 1000
	n.Bytes, n.Failed = bytes, failed
	if n.timing != nil {
		n.Timing = phases(n.timing, n.monoStart, end)
		if n.lastData > 0 {
			n.StallMS = max(n.StallMS, (end-n.lastData)*1000)
		}
	}
	line, _ := json.Marshal(n)
	r.streams["network"].add(line)
}

// dataReceived tracks the longest gap between a response's bytes.
func (r *recorder) dataReceived(session string, params json.RawMessage) {
	var v struct {
		RequestID string
		Timestamp float64
	}
	if json.Unmarshal(params, &v) != nil {
		return
	}
	if e, ok := r.reqs.Load(session + "/" + v.RequestID); ok {
		n := e.(*netEntry)
		if n.lastData > 0 {
			n.StallMS = max(n.StallMS, (v.Timestamp-n.lastData)*1000)
		}
		n.lastData = v.Timestamp
	}
}

func hostOf(raw string) string {
	_, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		rest = rest[at+1:]
	}
	return rest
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

// frame acknowledges every screencast frame and holds it for masking;
// pageFields.ready stores at most one per frameInterval for the replay.
func (r *recorder) frame(session string, params json.RawMessage) {
	var v struct {
		Data      string
		SessionID int
		Metadata  struct{ Timestamp, OffsetTop, PageScaleFactor, DeviceWidth float64 }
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
	url, _ := r.urls.Load(session)
	u, _ := url.(string)
	// The frame waits for the page's next field report, so the form fields
	// on it can be painted over before it is stored.
	p := r.pageFields(session)
	p.hold(heldFrame{ts: ts, offsetTop: v.Metadata.OffsetTop, pageScale: v.Metadata.PageScaleFactor, width: v.Metadata.DeviceWidth, url: u, data: v.Data, at: time.Now()})
	r.emitFrames(session, p)
}

func (r *recorder) pageFields(session string) *pageFields {
	p, _ := r.fields.LoadOrStore(session, &pageFields{})
	return p.(*pageFields)
}

// fieldReport takes a field report from a page and stores the frames it
// lets the recorder mask.
func (r *recorder) fieldReport(session, payload string) {
	f, err := privacy.ParseFields(payload)
	if err != nil {
		return
	}
	p := r.pageFields(session)
	p.report(f)
	scanReporter(r.mux, session, recorderWorld, &p.scan, f)
	r.emitFrames(session, p)
}

func (r *recorder) emitFrames(session string, p *pageFields) {
	s := r.streams["frames"]
	if s == nil {
		return
	}
	for _, h := range p.ready(time.Now()) {
		line, _ := json.Marshal(map[string]any{"targetId": r.page(session), "url": h.url, "ts": h.ts, "data": h.data})
		s.add(line)
	}
}
