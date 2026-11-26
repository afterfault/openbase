// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/redact"
	"github.com/afterfault/openbase/internal/resmap"
)

// Stream kinds the resource map uploads through the recorder.
const (
	mapEventsKind  = "mapevents"
	mapCaptureKind = "mapcapture"
)

// pinned is a session's resource map: in strict or passthrough mode the
// interceptor answers mapped requests from it; in record mode it captures
// every response so the session can be saved as a map. All methods accept a
// nil receiver (no map).
type pinned struct {
	mode    string
	match   *resmap.Matcher
	events  *stream
	records *stream
	// key keys request body digests (resmap.BodyDigest); keep keeps
	// credential headers in recorded responses.
	key  []byte
	keep bool
	// floor applies the egress proxy's destination checks to a request the
	// map would answer (egress.mapFloor). Nil checks nothing.
	floor func(raw string) (kind, rule string, ok bool)
	// maxBody caps one recorded body; budget is what record mode may still
	// keep; reading limits how many bodies are read at once.
	maxBody                                   int64
	budget                                    atomic.Int64
	reading                                   chan struct{}
	served, passed, missed, recorded, skipped atomic.Int64
}

// captureTimeout bounds reading one recorded body. A response still
// streaming after it is failed, not held (see capture).
const captureTimeout = 60 * time.Second

func (p *pinned) serving() bool   { return p != nil && p.match != nil }
func (p *pinned) recording() bool { return p != nil && p.mode == resmap.ModeRecord }

// loadPinned downloads the map in a serving mode, or prepares record mode.
func loadPinned(ctx context.Context, st *state, cfg *contract.ResourceMap) (*pinned, error) {
	if cfg == nil {
		return nil, nil
	}
	limit := cfg.MaxBytes
	if limit <= 0 {
		limit = 256 << 20
	}
	p := &pinned{mode: cfg.Mode, events: &stream{kind: mapEventsKind, limit: 4 << 20}, maxBody: min(int64(resmap.MaxBodyBytes), limit), keep: cfg.KeepCredentials}
	if cfg.BodyKey != "" {
		key, err := hex.DecodeString(cfg.BodyKey)
		if err != nil || len(key) < 16 {
			return nil, errors.New("invalid resource map body key")
		}
		p.key = key
	}
	switch cfg.Mode {
	case resmap.ModeRecord:
		p.records = &stream{kind: mapCaptureKind, limit: 60 << 20}
		p.reading = make(chan struct{}, 4)
		p.budget.Store(limit)
		return p, nil
	case resmap.ModeStrict, resmap.ModePassthrough:
	default:
		return nil, fmt.Errorf("unknown resource map mode %q", cfg.Mode)
	}
	target, err := st.controlURL(cfg.ArchiveURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return nil, errors.New("resource map download failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("resource map download returned HTTP %d", resp.StatusCode)
	}
	m, err := resmap.ReadArchive(io.LimitReader(resp.Body, limit+64<<20), limit)
	if err != nil {
		return nil, err
	}
	p.match = resmap.NewMatcher(m, p.key)
	return p, nil
}

// mapEvent is one line of the mapevents stream: what the map did with a
// request. Credentials, secret query parameters and fragments are dropped
// from the URL.
type mapEvent struct {
	At      int64  `json:"at"`
	Outcome string `json:"outcome"` // served, miss, passthrough, blocked, socket
	Method  string `json:"method"`
	URL     string `json:"url"`
	Status  int    `json:"status,omitempty"`
	Type    string `json:"resourceType,omitempty"`
}

func (p *pinned) event(outcome string, v pausedRequest, status int) {
	u := v.Request.URL
	if k, err := resmap.Key(u); err == nil {
		u = k
	}
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		if at := strings.IndexByte(rest, '@'); at >= 0 && at < strings.IndexByte(rest+"/", '/') {
			u = scheme + "://" + rest[at+1:]
		}
	}
	p.line(outcome, v.Request.Method, u, status, v.ResourceType)
}

func (p *pinned) line(outcome, method, u string, status int, kind string) {
	line, _ := json.Marshal(mapEvent{At: time.Now().UnixMilli(), Outcome: outcome, Method: method, URL: truncate(redact.URL(u), 4096), Status: status, Type: kind})
	p.events.add(line)
}

// socket records a connection the offline egress proxy refused in strict
// mode: a preconnect, a WebSocket or anything else outside the interceptor.
func (p *pinned) socket(addr string) {
	if p == nil {
		return
	}
	p.missed.Add(1)
	p.line("socket", "CONNECT", addr, 0, "")
}

// requestBody is the request body Chromium handed over, nil without one.
// Bodies Chromium does not inline (very large uploads) match only entries
// that name no body digest.
func requestBody(v pausedRequest) []byte {
	if !v.Request.HasPostData || len(v.Request.PostDataEntries) == 0 {
		return nil
	}
	var out []byte
	for _, e := range v.Request.PostDataEntries {
		b, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return nil
		}
		out = append(out, b...)
	}
	if out == nil {
		out = []byte{}
	}
	return out
}

// answer serves a mapped request or, in strict mode, fails an unmapped one.
// A mapped request the egress proxy would refuse (floor) is failed and
// reported instead of served. It reports whether it handled the request;
// false sends it to the network.
func (p *pinned) answer(ctx context.Context, mux *cdpMux, session string, v pausedRequest, report func(contract.NavigationViolation)) bool {
	raw := v.Request.URL
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return false // data:, blob:, chrome-extension: and the like never leave the browser
	}
	e, body, ok := p.match.Match(v.Request.Method, raw, requestBody(v))
	if ok && p.floor != nil {
		if kind, rule, allowed := p.floor(raw); !allowed {
			_ = mux.call(ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "BlockedByClient"}, nil)
			report(contract.NavigationViolation{At: time.Now().UTC(), Kind: kind, Source: contract.SourceProxy, Target: reportURL(raw), Rule: rule})
			p.missed.Add(1)
			p.event("blocked", v, 0)
			return true
		}
	}
	if ok {
		headers := make([]map[string]string, 0, len(e.Headers))
		for _, h := range e.Headers {
			headers = append(headers, map[string]string{"name": h.Name, "value": h.Value})
		}
		params := map[string]any{"requestId": v.RequestID, "responseCode": e.Status, "responseHeaders": headers}
		if len(body) > 0 {
			params["body"] = base64.StdEncoding.EncodeToString(body)
		}
		if err := mux.call(ctx, session, "Fetch.fulfillRequest", params, nil); err != nil {
			// The request is gone (its page closed) or could not be answered;
			// never let it reach the network instead.
			_ = mux.call(ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "Failed"}, nil)
		}
		p.served.Add(1)
		p.event("served", v, e.Status)
		return true
	}
	if p.mode == resmap.ModeStrict {
		// net::ERR_INTERNET_DISCONNECTED: the page sees a clear network error.
		_ = mux.call(ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "InternetDisconnected"}, nil)
		p.missed.Add(1)
		p.event("miss", v, 0)
		return true
	}
	p.passed.Add(1)
	p.event("passthrough", v, 0)
	return false
}

// capture records one response in record mode. It reports whether it
// answered the request itself (it read the body, so it fulfils or fails the
// request); false leaves the caller to continue it.
//
// Bodies are read as a stream, up to maxBody bytes and captureTimeout, and
// only for responses that end: event streams, media, WebSocket handshakes,
// attachments, 304s and 206s are never read, so they reach the page as they
// arrive and are left out of the map. A body read past the cap or the
// timeout cannot be handed back whole, so that request fails.
func (p *pinned) capture(ctx context.Context, mux *cdpMux, session string, v pausedRequest) bool {
	if !p.recording() || v.ResponseErrorReason != "" {
		return false
	}
	raw := v.Request.URL
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return false
	}
	status := v.ResponseStatusCode
	if status == http.StatusNotModified || status == http.StatusPartialContent {
		// Not the resource itself: serving either later would be wrong.
		p.skipped.Add(1)
		return false
	}
	c := resmap.Captured{Method: v.Request.Method, URL: raw, Status: status, Headers: p.recordedHeaders(v.ResponseHeaders)}
	if !strings.EqualFold(c.Method, http.MethodGet) {
		if body := requestBody(v); body != nil {
			if p.key != nil {
				c.BodyHMAC = resmap.BodyDigest(p.key, body)
			} else {
				sum := sha256.Sum256(body)
				c.BodySHA256 = hex.EncodeToString(sum[:])
			}
		}
	}
	handled := false
	var reserved int64
	switch {
	case status >= 300 && status < 400, status == http.StatusNoContent, strings.EqualFold(c.Method, http.MethodHead):
		// No body to keep.
	case streaming(v):
		c.Truncated = true
	case overCap(v.ResponseHeaders, p.maxBody):
		c.Truncated = true
	default:
		var body []byte
		var err error
		body, handled, err = p.readBody(ctx, mux, session, v)
		switch {
		case err != nil:
			c.Truncated = true
		case !p.reserve(int64(len(body))):
			c.Truncated = true // the session's budget is spent; the page still got it
		default:
			reserved = int64(len(body))
			c.Body = base64.StdEncoding.EncodeToString(body)
		}
	}
	if !p.emit(ctx, c) {
		p.budget.Add(reserved)
		c.Truncated = true
	}
	if c.Truncated {
		p.skipped.Add(1)
	} else {
		p.recorded.Add(1)
	}
	return handled
}

// recordedHeaders drops credential headers unless the session keeps them.
func (p *pinned) recordedHeaders(h []resmap.Header) []resmap.Header {
	if p.keep {
		return h
	}
	out := make([]resmap.Header, 0, len(h))
	for _, x := range h {
		if !resmap.CredentialHeader(x.Name) {
			out = append(out, x)
		}
	}
	return out
}

// streaming reports a response that may never end or that the page consumes
// as it arrives.
func streaming(v pausedRequest) bool {
	switch v.ResourceType {
	case "EventSource", "Media", "WebSocket":
		return true
	}
	ct, _, _ := mime.ParseMediaType(resmap.Get(v.ResponseHeaders, "content-type"))
	if ct == "text/event-stream" || strings.HasPrefix(ct, "multipart/x-mixed-replace") {
		return true
	}
	cd, _, _ := mime.ParseMediaType(resmap.Get(v.ResponseHeaders, "content-disposition"))
	return cd == "attachment"
}

// overCap reports a declared body over limit.
func overCap(h []resmap.Header, limit int64) bool {
	n, err := strconv.ParseInt(resmap.Get(h, "content-length"), 10, 64)
	return err == nil && n > limit
}

// reserve takes n bytes from the budget, or nothing when they do not fit.
func (p *pinned) reserve(n int64) bool {
	for {
		b := p.budget.Load()
		if b < n {
			return false
		}
		if p.budget.CompareAndSwap(b, b-n) {
			return true
		}
	}
}

var errBodyCap = errors.New("body over the cap")

// fulfilHeaders are the response headers handed back with a body read by
// the agent: the body is decoded and whole, so transfer headers go.
func fulfilHeaders(h []resmap.Header) []map[string]string {
	out := make([]map[string]string, 0, len(h))
	for _, x := range h {
		switch strings.ToLower(x.Name) {
		case "content-encoding", "content-length", "transfer-encoding":
			continue
		}
		out = append(out, map[string]string{"name": x.Name, "value": x.Value})
	}
	return out
}

// readBody takes the response body as a stream (Fetch.takeResponseBodyAsStream)
// and reads it in 1 MiB chunks, so no CDP message comes near the connection's
// read limit, up to maxBody and captureTimeout. Then it answers the request
// with the body, or fails it when the body could not be read whole. handled
// reports whether the request was answered here.
func (p *pinned) readBody(ctx context.Context, mux *cdpMux, session string, v pausedRequest) (body []byte, handled bool, err error) {
	select {
	case p.reading <- struct{}{}:
		defer func() { <-p.reading }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	var s struct{ Stream string }
	if err := mux.call(ctx, session, "Fetch.takeResponseBodyAsStream", map[string]any{"requestId": v.RequestID}, &s); err != nil {
		return nil, false, err
	}
	// The body is ours now: the request must be fulfilled or failed.
	body, err = p.readStream(ctx, mux, session, s.Stream)
	if err != nil {
		_ = mux.call(ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "Failed"}, nil)
		return nil, true, err
	}
	params := map[string]any{"requestId": v.RequestID, "responseCode": v.ResponseStatusCode, "responseHeaders": fulfilHeaders(v.ResponseHeaders),
		"body": base64.StdEncoding.EncodeToString(body)}
	if v.ResponseStatusText != "" {
		params["responsePhrase"] = v.ResponseStatusText
	}
	if err := mux.call(ctx, session, "Fetch.fulfillRequest", params, nil); err != nil {
		_ = mux.call(ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "Failed"}, nil)
		return nil, true, err
	}
	return body, true, nil
}

func (p *pinned) readStream(ctx context.Context, mux *cdpMux, session, handle string) ([]byte, error) {
	rctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	defer func() {
		_ = mux.call(context.WithoutCancel(ctx), session, "IO.close", map[string]any{"handle": handle}, nil)
	}()
	var buf bytes.Buffer
	for {
		var chunk struct {
			Data          string
			Base64Encoded bool
			EOF           bool
		}
		if err := mux.call(rctx, session, "IO.read", map[string]any{"handle": handle, "size": 1 << 20}, &chunk); err != nil {
			return nil, err
		}
		data := []byte(chunk.Data)
		if chunk.Base64Encoded {
			d, err := base64.StdEncoding.DecodeString(chunk.Data)
			if err != nil {
				return nil, err
			}
			data = d
		}
		if int64(buf.Len()+len(data)) > p.maxBody {
			return nil, errBodyCap
		}
		buf.Write(data)
		if chunk.EOF {
			return buf.Bytes(), nil
		}
	}
}

// emit queues a captured line. Record mode may slow the page rather than
// lose a response: it waits up to 10 s for the uploader to drain the queue.
func (p *pinned) emit(ctx context.Context, c resmap.Captured) bool {
	line, err := json.Marshal(c)
	if err != nil {
		return false
	}
	for range 100 {
		if p.records.tryAdd(line) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	p.records.dropped.Add(1)
	return false
}

// streams are the recorder streams the map uploads.
func (p *pinned) streams() []*stream {
	if p == nil {
		return nil
	}
	if p.records != nil {
		return []*stream{p.events, p.records}
	}
	return []*stream{p.events}
}
