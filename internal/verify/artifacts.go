// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// Limits on what one cell records.
const (
	maxNetEntries = 10000
	maxFrames     = 3000
	maxTraceBytes = 40 << 20
	maxStateBytes = 5 << 20
	// The screencast is capped at this size; a mobile viewport at device
	// scale 2 would otherwise send frames twice its CSS size.
	maxFrameSide = 1280
)

// traceCategories are the trace's categories: the timeline DevTools'
// Performance panel draws, without its screenshots (the video has them).
var traceCategories = []string{"devtools.timeline", "disabled-by-default-devtools.timeline", "disabled-by-default-devtools.timeline.frame",
	"v8.execute", "blink.user_timing", "loading", "latencyInfo"}

// artifacts is the video and trace a cell records while it runs.
type artifacts struct {
	dir      string // frames, outside the proof
	frameCh  chan frameMsg
	frameWG  sync.WaitGroup
	frames   []frame
	trace    chan string // the trace's stream handle, once it is done
	tracing  bool
	traceRaw []byte
}

type frameMsg struct {
	data string
	ts   float64
	ack  int
}

type frame struct {
	file string
	ts   float64
}

// netEntry is one request of the cell's page, for network.har and
// expect.request.
type netEntry struct {
	id, method, url, kind string
	reqHeaders            map[string]any
	postSize              int
	wall, ts              float64
	status                int
	statusText, mime      string
	protocol              string
	respHeaders           map[string]any
	respTS, endTS         float64
	size                  int64
	answered, done        bool
	err                   string
}

// markRequests starts a new window for expect.request: it matches requests
// made from the last goto, click, fill or script step on.
func (x *runner) markRequests() {
	x.mu.Lock()
	x.netMark = len(x.net)
	x.mu.Unlock()
}

// netEvent keeps the page's network log; x.mu is held.
func (x *runner) netEvent(e event) {
	switch e.Method {
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string  `json:"requestId"`
			Type      string  `json:"type"`
			Timestamp float64 `json:"timestamp"`
			WallTime  float64 `json:"wallTime"`
			Request   struct {
				URL      string         `json:"url"`
				Method   string         `json:"method"`
				Headers  map[string]any `json:"headers"`
				PostData string         `json:"postData"`
			} `json:"request"`
			Redirect *cdpResponse `json:"redirectResponse"`
		}
		if json.Unmarshal(e.Params, &p) != nil || strings.HasPrefix(p.Request.URL, "data:") {
			return
		}
		if prev := x.netByID[p.RequestID]; prev != nil && p.Redirect != nil {
			prev.respond(*p.Redirect, p.Timestamp)
			prev.endTS, prev.done = p.Timestamp, true
		}
		if len(x.net) >= maxNetEntries {
			delete(x.netByID, p.RequestID)
			return
		}
		n := &netEntry{id: p.RequestID, method: p.Request.Method, url: p.Request.URL, kind: p.Type, reqHeaders: p.Request.Headers,
			postSize: len(p.Request.PostData), wall: p.WallTime, ts: p.Timestamp}
		x.net = append(x.net, n)
		x.netByID[p.RequestID] = n
	case "Network.responseReceived":
		var p struct {
			RequestID string      `json:"requestId"`
			Timestamp float64     `json:"timestamp"`
			Response  cdpResponse `json:"response"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			if n := x.netByID[p.RequestID]; n != nil {
				n.respond(p.Response, p.Timestamp)
			}
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		var p struct {
			RequestID         string  `json:"requestId"`
			Timestamp         float64 `json:"timestamp"`
			EncodedDataLength float64 `json:"encodedDataLength"`
			ErrorText         string  `json:"errorText"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			if n := x.netByID[p.RequestID]; n != nil && !n.done {
				n.endTS, n.done, n.err = p.Timestamp, true, p.ErrorText
				if p.EncodedDataLength > 0 {
					n.size = int64(p.EncodedDataLength)
				}
			}
		}
	}
}

type cdpResponse struct {
	Status     int            `json:"status"`
	StatusText string         `json:"statusText"`
	Headers    map[string]any `json:"headers"`
	MimeType   string         `json:"mimeType"`
	Protocol   string         `json:"protocol"`
}

func (n *netEntry) respond(r cdpResponse, ts float64) {
	n.status, n.statusText, n.respHeaders, n.mime, n.protocol, n.respTS, n.answered = r.Status, r.StatusText, r.Headers, r.MimeType, r.Protocol, ts, true
}

// onFrame hands a screencast frame to the writer; x.mu is held. A frame the
// writer has no room for is acked unseen, so the screencast keeps going.
func (x *runner) onFrame(params json.RawMessage) {
	var p struct {
		Data     string `json:"data"`
		Session  int    `json:"sessionId"`
		Metadata struct {
			Timestamp float64 `json:"timestamp"`
		} `json:"metadata"`
	}
	if x.art.frameCh == nil || json.Unmarshal(params, &p) != nil {
		return
	}
	select {
	case x.art.frameCh <- frameMsg{data: p.Data, ts: p.Metadata.Timestamp, ack: p.Session}:
	default:
		c, page := x.c, x.page
		go x.ackFrame(c, page, p.Session)
	}
}

func (x *runner) ackFrame(c *conn, page string, id int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.call(ctx, page, "Page.screencastFrameAck", map[string]int{"sessionId": id}, nil)
}

// ffmpeg is the program that encodes the video.
func (x *runner) ffmpeg() (safeexec.Program, error) {
	name := x.o.FFmpeg
	if name == "" {
		name = os.Getenv("OPENBASE_FFMPEG")
	}
	if name == "" {
		name = "ffmpeg"
	}
	return safeexec.OptIn(name, "OPENBASE_FFMPEG")
}

// startArtifacts starts the screencast behind video.mp4 and the trace. A
// part that can't start is left out of the proof with a note.
func (x *runner) startArtifacts(ctx context.Context) {
	p := x.check.Proof
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if on(p.Video) {
		if _, err := x.ffmpeg(); err != nil {
			x.note("No video: ffmpeg was not found where the check ran")
		} else if dir, err := os.MkdirTemp("", "openbase-verify-frames-"); err != nil {
			x.note("No video: " + err.Error())
		} else {
			x.art.dir = dir
			ch := make(chan frameMsg, 16)
			c, page := x.c, x.page
			x.art.frameWG.Go(func() { x.writeFrames(c, page, ch) })
			x.mu.Lock()
			x.art.frameCh = ch
			x.mu.Unlock()
			err := x.c.call(cctx, x.page, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 60,
				"maxWidth": maxFrameSide, "maxHeight": maxFrameSide, "everyNthFrame": 1}, nil)
			if err != nil {
				x.stopFrames()
				x.note("No video: the browser did not start a screencast")
			}
		}
	}
	if on(p.Trace) {
		x.art.trace = make(chan string, 1)
		err := x.c.call(cctx, x.page, "Tracing.start", map[string]any{"transferMode": "ReturnAsStream", "streamFormat": "json",
			"traceConfig": map[string]any{"includedCategories": traceCategories, "recordMode": "recordAsMuchAsPossible"}}, nil)
		if err != nil {
			x.note("No trace: the browser did not start tracing")
		} else {
			x.art.tracing = true
		}
	}
}

// writeFrames saves screencast frames to x.art.dir and acks each one.
func (x *runner) writeFrames(c *conn, page string, ch chan frameMsg) {
	for m := range ch {
		if len(x.art.frames) < maxFrames {
			if b, err := base64.StdEncoding.DecodeString(m.data); err == nil {
				name := fmt.Sprintf("f%06d.jpg", len(x.art.frames)+1)
				if safefile.Create(filepath.Join(x.art.dir, name), b, 0o600) == nil {
					ts := m.ts
					if ts == 0 {
						ts = float64(time.Now().UnixNano()) / 1e9
					}
					x.art.frames = append(x.art.frames, frame{file: name, ts: ts})
				}
			}
		}
		x.ackFrame(c, page, m.ack)
	}
}

// stopFrames stops handing frames to the writer and waits for it.
func (x *runner) stopFrames() {
	x.mu.Lock()
	ch := x.art.frameCh
	x.art.frameCh = nil
	x.mu.Unlock()
	if ch != nil {
		close(ch)
		x.art.frameWG.Wait()
	}
}

// onTraceDone passes on the trace's stream; x.mu is held.
func (x *runner) onTraceDone(params json.RawMessage) {
	var p struct {
		Stream string `json:"stream"`
	}
	if x.art.trace != nil && json.Unmarshal(params, &p) == nil {
		select {
		case x.art.trace <- p.Stream:
		default:
		}
	}
}

// stopArtifacts ends the screencast and the trace, reading the trace out of
// the browser while the connection is still open.
func (x *runner) stopArtifacts(ctx context.Context) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if x.art.dir != "" {
		_ = x.c.call(cctx, x.page, "Page.stopScreencast", nil, nil)
		x.stopFrames()
	}
	if !x.art.tracing {
		return
	}
	if err := x.c.call(cctx, x.page, "Tracing.end", nil, nil); err != nil {
		x.note("No trace: the browser did not end the trace")
		return
	}
	var stream string
	select {
	case stream = <-x.art.trace:
	case <-cctx.Done():
		x.note("No trace: the browser did not finish the trace in time")
		return
	}
	var buf []byte
	defer func() { _ = x.c.call(cctx, x.page, "IO.close", map[string]string{"handle": stream}, nil) }()
	for {
		var r struct {
			Data   string `json:"data"`
			EOF    bool   `json:"eof"`
			Base64 bool   `json:"base64Encoded"`
		}
		if err := x.c.call(cctx, x.page, "IO.read", map[string]any{"handle": stream, "size": 1 << 20}, &r); err != nil {
			x.note("No trace: it could not be read from the browser")
			return
		}
		chunk := []byte(r.Data)
		if r.Base64 {
			b, err := base64.StdEncoding.DecodeString(r.Data)
			if err != nil {
				x.note("No trace: it could not be read from the browser")
				return
			}
			chunk = b
		}
		buf = append(buf, chunk...)
		if len(buf) > maxTraceBytes {
			x.note(fmt.Sprintf("No trace: it was over %d MB", maxTraceBytes>>20))
			return
		}
		if r.EOF {
			break
		}
	}
	x.art.traceRaw = buf
}

// cleanup removes the cell's frames.
func (x *runner) cleanup() {
	x.stopFrames()
	if x.art.dir != "" {
		_ = os.RemoveAll(x.art.dir)
	}
}

// finishArtifacts writes the cell's video.mp4, network.har, trace.json and
// resource-map.json, and returns the files claims cite. ended is closed once
// the session has ended.
func (x *runner) finishArtifacts(ctx context.Context, session string, ended <-chan struct{}) []string {
	var evidence []string
	if len(x.art.frames) > 0 {
		if err := x.encodeVideo(ctx); err != nil {
			x.note("No video: " + x.s.text(err.Error()))
		} else {
			evidence = append(evidence, x.dir+"video.mp4")
		}
	} else if x.art.dir != "" {
		x.note("No video: the page sent no frames")
	}
	if on(x.check.Proof.HAR) {
		x.mu.Lock()
		har := x.har()
		x.mu.Unlock()
		x.writeChecked("network.har", har)
	}
	if x.art.traceRaw != nil {
		var v any
		if json.Unmarshal(x.art.traceRaw, &v) != nil {
			x.note("No trace: the browser's trace was not JSON")
		} else {
			x.writeChecked("trace.json", maskURLs(v))
		}
		x.art.traceRaw = nil
	}
	if x.check.ResourceMap != nil && x.forked == nil {
		// The report is complete once the session has ended.
		<-ended
		x.fetchMapReport(ctx, session)
	}
	return evidence
}

// writeChecked writes a redacted JSON file that can't be checked line by
// line before it is made (a network log, a trace). If it still looks like it
// holds a secret, it is left out with a note instead of refusing the proof.
func (x *runner) writeChecked(name string, v any) {
	out, err := json.Marshal(x.s.json(v))
	if err != nil {
		x.note("No " + name + ": " + err.Error())
		return
	}
	if r := secretReasons(name, out, x.s); len(r) > 0 {
		x.note(fmt.Sprintf("%s%s was left out: it looked like it held a secret", x.dir, name))
		return
	}
	if err := x.st.write(x.dir+name, out); err != nil {
		x.note(fmt.Sprintf("%s%s was left out: %s", x.dir, name, err.Error()))
	}
}

// maskURLs masks every URL-looking string of a decoded JSON value.
func maskURLs(v any) any {
	switch t := v.(type) {
	case string:
		if strings.Contains(t, "://") {
			return urlInText.ReplaceAllStringFunc(t, MaskURL)
		}
		return t
	case []any:
		for i := range t {
			t[i] = maskURLs(t[i])
		}
	case map[string]any:
		for k, x := range t {
			t[k] = maskURLs(x)
		}
	}
	return v
}

// encodeVideo turns the frames into video.mp4, each shown for as long as
// the page showed it.
func (x *runner) encodeVideo(ctx context.Context) error {
	prog, err := x.ffmpeg()
	if err != nil {
		return err
	}
	if err := safefile.WriteAtomic(filepath.Join(x.art.dir, "list.txt"), []byte(concatList(x.art.frames)), 0o600); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	cmd := prog.Command(cctx, "-nostdin", "-hide_banner", "-loglevel", "error", "-y", "-f", "concat", "-safe", "0", "-i", "list.txt",
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p", "-r", "15", "-c:v", "libx264", "-preset", "veryfast", "-crf", "28",
		"-threads", "2", "-movflags", "+faststart", "video.mp4")
	cmd.Dir = x.art.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg failed: %s", oneLine(truncate(strings.TrimSpace(string(out)), 300)))
	}
	f, err := os.Open(filepath.Join(x.art.dir, "video.mp4"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxProofFile+1))
	if err != nil {
		return err
	}
	if len(b) > maxProofFile {
		return fmt.Errorf("the video is over %d MB", maxProofFile>>20)
	}
	return x.st.write(x.dir+"video.mp4", b)
}

// concatList is an ffmpeg concat script: each frame for the time until the
// next one (at least a frame at 15 fps, at most 10 s), the last for a
// second.
func concatList(frames []frame) string {
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for i, f := range frames {
		d := 1.0
		if i+1 < len(frames) {
			d = min(max(frames[i+1].ts-f.ts, 1.0/15), 10)
		}
		fmt.Fprintf(&b, "file %s\nduration %.3f\n", f.file, d)
	}
	// The concat demuxer drops the last file's duration unless it is
	// listed again.
	fmt.Fprintf(&b, "file %s\n", frames[len(frames)-1].file)
	return b.String()
}

// Response headers network.har keeps; every other value is masked.
var safeResponseHeaders = map[string]bool{"age": true, "cache-control": true, "content-encoding": true, "content-length": true,
	"content-type": true, "date": true, "etag": true, "expires": true, "last-modified": true, "location": true, "server": true, "vary": true}

type harHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// har is the cell's network log as HAR 1.2: where each request went, its
// status, size and timing. Query values, cookies, bodies and all but a few
// header values are masked; x.mu is held.
func (x *runner) har() any {
	entries := make([]any, 0, len(x.net))
	for _, n := range x.net {
		u := MaskURL(n.url)
		var query []harHeader
		if pu, err := url.Parse(u); err == nil {
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				for k := range pu.Query() {
					if !yield(k) {
						return
					}
				}
			}) {
				query = append(query, harHeader{k, Mask})
			}
		}
		started := time.Unix(0, int64(n.wall*1e9)).UTC()
		wait, receive := -1.0, -1.0
		if n.answered {
			wait = spanMS(n.ts, n.respTS)
			if n.done {
				receive = spanMS(n.respTS, n.endTS)
			}
		}
		total := 0.0
		if n.done {
			total = spanMS(n.ts, n.endTS)
		}
		resp := map[string]any{"status": n.status, "statusText": n.statusText, "httpVersion": n.protocol, "cookies": []any{},
			"headers": harHeaders(n.respHeaders, safeResponseHeaders), "content": map[string]any{"size": n.size, "mimeType": n.mime},
			"redirectURL": "", "headersSize": -1, "bodySize": n.size}
		if loc := headerValue(n.respHeaders, "location"); loc != "" {
			resp["redirectURL"] = MaskURL(loc)
		}
		e := map[string]any{
			"startedDateTime": started.Format(time.RFC3339Nano), "time": total,
			"request": map[string]any{"method": n.method, "url": u, "httpVersion": n.protocol, "cookies": []any{},
				"headers": harHeaders(n.reqHeaders, safeHeaders), "queryString": orEmpty(query), "headersSize": -1, "bodySize": n.postSize},
			"response": resp, "cache": map[string]any{},
			"timings":       map[string]any{"send": 0, "wait": wait, "receive": receive},
			"_resourceType": strings.ToLower(n.kind),
		}
		if n.err != "" {
			e["_error"] = n.err
		}
		entries = append(entries, e)
	}
	return map[string]any{"log": map[string]any{"version": "1.2", "creator": map[string]any{"name": "openbase verify", "version": "2"},
		"pages": []any{}, "entries": entries}}
}

// spanMS is the time from a to b (CDP seconds) in milliseconds, to the
// microsecond.
func spanMS(a, b float64) float64 { return max(math.Round((b-a)*1e6)/1e3, 0) }

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func headerValue(h map[string]any, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			s, _ := v.(string)
			return s
		}
	}
	return ""
}

// harHeaders lists headers, sorted, with every value not in keep masked.
func harHeaders(h map[string]any, keep map[string]bool) []harHeader {
	out := make([]harHeader, 0, len(h))
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range h {
			if !yield(k) {
				return
			}
		}
	}) {
		v, _ := h[k].(string)
		name := strings.ToLower(k)
		switch {
		case !keep[name]:
			v = Mask
		case name == "referer" || name == "origin" || name == "location":
			v = MaskURL(v)
		}
		out = append(out, harHeader{k, v})
	}
	return out
}

// mapReport is a session's resource-map report.
type mapReport struct {
	Mode          string    `json:"mode"`
	ResourceMapID string    `json:"resourceMapId"`
	Served        int       `json:"served"`
	PassedThrough int       `json:"passedThrough"`
	Failed        int       `json:"failed"`
	Blocked       int       `json:"blocked"`
	Captured      int       `json:"captured"`
	Dropped       int       `json:"dropped"`
	Unmapped      []mapMiss `json:"unmapped"`
}

// mapMiss is one request or connection the map did not answer. Outcome
// "socket" is a connection refused outside the page's requests: the
// browser's own services, a preconnect or a WebSocket.
type mapMiss struct {
	Outcome string `json:"outcome"`
	Method  string `json:"method"`
	URL     string `json:"url"`
}

// The server lists at most this many misses.
const maxMapMisses = 5000

// sockets counts the refused connections, or -1 when the list was cut.
func (m *mapReport) sockets() int {
	if len(m.Unmapped) >= maxMapMisses {
		return -1
	}
	n := 0
	for _, u := range m.Unmapped {
		if u.Outcome == "socket" {
			n++
		}
	}
	return n
}

func (m *mapReport) seen() int { return m.Served + m.PassedThrough + m.Failed + m.Blocked + m.Captured }

// fetchMapReport saves how the session used its resource map. The report
// fills in as the session's events upload after it ends, so it is read
// until it stops changing.
func (x *runner) fetchMapReport(ctx context.Context, session string) {
	deadline := time.Now().Add(10 * time.Second)
	var rep, last *mapReport
	var raw any
	for {
		var r mapReport
		var v any
		code, err := x.api(ctx, http.MethodGet, "/v1/x/sessions/"+url.PathEscape(session)+"/resource-map", nil, &v)
		if err == nil && code == http.StatusOK {
			b, _ := json.Marshal(v)
			if json.Unmarshal(b, &r) == nil {
				if last != nil && r.seen() > 0 && r.seen() == last.seen() {
					rep, raw = &r, v
					break
				}
				last, rep, raw = &r, &r, v
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	if rep == nil {
		x.note("No resource-map report: the server did not return one")
		return
	}
	x.mapRep = rep
	if err := x.st.writeJSON(x.dir+"resource-map.json", maskURLs(raw), x.s); err != nil {
		x.note("No resource-map report: " + err.Error())
	}
}

// mapClaim is the claim a strict resource map makes: every request the page
// made was answered from the map.
func (x *runner) mapClaim() *Claim {
	m, rep := x.check.ResourceMap, x.mapRep
	if m == nil || m.mode() != "strict" || x.forked != nil {
		return nil
	}
	cl := Claim{Claim: "Every request was answered from resource map " + m.ID, Result: "pass", Evidence: []string{x.dir + "resource-map.json"}}
	switch {
	case rep == nil:
		cl.Result, cl.Error, cl.Evidence = "fail", "the server returned no resource-map report", []string{}
	case rep.Dropped > 0:
		cl.Result, cl.Error = "fail", fmt.Sprintf("%d of the session's events were dropped, so the report is incomplete", rep.Dropped)
	case rep.Failed+rep.Blocked+rep.PassedThrough-max(rep.sockets(), 0) > 0:
		var urls []string
		for _, u := range rep.Unmapped {
			if len(urls) == 3 {
				break
			}
			if u.Outcome != "socket" {
				urls = append(urls, u.Method+" "+MaskURL(u.URL))
			}
		}
		cl.Result = "fail"
		cl.Error = fmt.Sprintf("%d requests were not in the map (%s)", rep.Failed+rep.Blocked+rep.PassedThrough-max(rep.sockets(), 0), strings.Join(urls, ", "))
	case rep.Served == 0:
		cl.Result, cl.Error = "fail", "no request was answered from the map"
	}
	// Connections outside the page's requests never reach the network in
	// strict mode; the browser's own services make some on every run.
	if rep == nil {
		return &cl
	}
	if n := rep.sockets(); n > 0 {
		x.note(fmt.Sprintf("%s: %d connections outside the page's requests (the browser's own services, preconnects, WebSockets) were refused; %sresource-map.json lists them", m.ID, n, x.dir))
	}
	return &cl
}

// storageState is a saved login in Playwright's storageState format:
// cookies, and localStorage by origin.
type storageState struct {
	Cookies []stateCookie `json:"cookies"`
	Origins []struct {
		Origin       string `json:"origin"`
		LocalStorage []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"localStorage"`
	} `json:"origins"`
}

type stateCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
	SameSite string  `json:"sameSite"`
}

// readStorageState reads a check's storageState file, next to the check.
func readStorageState(in CheckInput) (*storageState, error) {
	p := filepath.Join(filepath.Dir(in.Path), filepath.FromSlash(in.Check.StorageState))
	f, err := os.Open(p) // #nosec G304 -- a file the check names, next to it
	if err != nil {
		return nil, fmt.Errorf("storageState: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, fmt.Errorf("storageState: %w", err)
	}
	if len(b) > maxStateBytes {
		return nil, fmt.Errorf("storageState: %s is over %d MB", in.Check.StorageState, maxStateBytes>>20)
	}
	var st storageState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("storageState: %s is not a storage state file: %w", in.Check.StorageState, err)
	}
	for i, c := range st.Cookies {
		if c.Name == "" || c.Domain == "" {
			return nil, fmt.Errorf("storageState: cookies[%d] needs a name and a domain", i)
		}
	}
	for i, o := range st.Origins {
		u, err := url.Parse(o.Origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || Origin(u) != o.Origin {
			return nil, fmt.Errorf("storageState: origins[%d] is not an origin such as https://example.com", i)
		}
	}
	if len(st.Cookies) == 0 && len(st.Origins) == 0 {
		return nil, fmt.Errorf("storageState: %s has no cookies or origins", in.Check.StorageState)
	}
	return &st, nil
}

// secrets marks the state's values secret: they are the saved login.
func (st *storageState) secrets(s *scrubber) {
	for _, c := range st.Cookies {
		s.add(c.Value)
	}
	for _, o := range st.Origins {
		for _, kv := range o.LocalStorage {
			s.add(kv.Value)
		}
	}
}

// stateMarker is the sessionStorage key that says a tab's origin already
// has the saved localStorage, so a reload doesn't undo what the page wrote.
const stateMarker = "openbase:storage-state"

// applyState loads the saved login into the cell's page: cookies now, and
// localStorage as each origin's first document starts.
func (x *runner) applyState(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if len(x.state.Cookies) > 0 {
		cookies := make([]map[string]any, 0, len(x.state.Cookies))
		for _, c := range x.state.Cookies {
			m := map[string]any{"name": c.Name, "value": c.Value, "domain": c.Domain, "path": c.Path, "httpOnly": c.HTTPOnly, "secure": c.Secure}
			if c.Path == "" {
				m["path"] = "/"
			}
			if c.Expires > 0 {
				m["expires"] = c.Expires
			}
			if c.SameSite == "Strict" || c.SameSite == "Lax" || c.SameSite == "None" {
				m["sameSite"] = c.SameSite
			}
			cookies = append(cookies, m)
		}
		if err := x.c.call(cctx, x.page, "Network.setCookies", map[string]any{"cookies": cookies}, nil); err != nil {
			return errors.New("the browser refused the saved cookies")
		}
	}
	if len(x.state.Origins) > 0 {
		items := map[string][][2]string{}
		for _, o := range x.state.Origins {
			for _, kv := range o.LocalStorage {
				items[o.Origin] = append(items[o.Origin], [2]string{kv.Name, kv.Value})
			}
		}
		b, err := json.Marshal(items)
		if err != nil {
			return err
		}
		src := fmt.Sprintf(`(() => { const items = %s[location.origin]; if (!items) return;
  try { if (sessionStorage.getItem(%s)) return; for (const [k, v] of items) localStorage.setItem(k, v); sessionStorage.setItem(%s, "1") } catch (e) {} })()`,
			b, js(stateMarker), js(stateMarker))
		if err := x.c.call(cctx, x.page, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": src}, nil); err != nil {
			return errors.New("the browser refused the saved localStorage")
		}
	}
	return nil
}

// forkSessions starts n forks of o.ForkFrom, one per cell.
func forkSessions(ctx context.Context, o Options, s *scrubber, n int) ([]sessionInfo, error) {
	x := &runner{o: o, s: s}
	var body struct {
		Sessions []sessionInfo `json:"sessions"`
		Failed   int           `json:"failed"`
		Error    string        `json:"error"`
		Message  string        `json:"message"`
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	code, err := x.api(cctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(o.ForkFrom)+"/fork", map[string]int{"count": n}, &body)
	if err != nil {
		return nil, err
	}
	for _, f := range body.Sessions {
		s.add(f.SigningKey)
		if u, err := url.Parse(f.ConnectURL); err == nil {
			s.add(u.Query().Get("signingKey"))
		}
	}
	releaseAll := func() {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer rcancel()
		for _, f := range body.Sessions {
			_ = x.release(rctx, f.ID)
		}
	}
	if code != http.StatusCreated {
		releaseAll()
		return nil, fmt.Errorf("forking session %s: HTTP %d: %s", o.ForkFrom, code, oneLine(s.text(body.Message)))
	}
	if len(body.Sessions) < n {
		releaseAll()
		return nil, fmt.Errorf("forking session %s: %d of %d forks started: %s", o.ForkFrom, len(body.Sessions), n, oneLine(s.text(body.Error)))
	}
	for _, f := range body.Sessions {
		if f.Status != "RUNNING" || f.ConnectURL == "" {
			releaseAll()
			return nil, fmt.Errorf("fork %s is %s, want RUNNING with a connect URL", f.ID, f.Status)
		}
	}
	return body.Sessions[:n], nil
}
