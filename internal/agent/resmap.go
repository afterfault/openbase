package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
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
	// maxBody caps one recorded body; budget is what record mode may still keep.
	maxBody                                   int64
	budget                                    atomic.Int64
	served, passed, missed, recorded, skipped atomic.Int64
}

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
	p := &pinned{mode: cfg.Mode, events: &stream{kind: mapEventsKind, limit: 4 << 20}, maxBody: min(int64(resmap.MaxBodyBytes), limit)}
	switch cfg.Mode {
	case resmap.ModeRecord:
		p.records = &stream{kind: mapCaptureKind, limit: 60 << 20}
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
	p.match = resmap.NewMatcher(m)
	return p, nil
}

// mapEvent is one line of the mapevents stream: what the map did with a
// request. Credentials and fragments are dropped from the URL.
type mapEvent struct {
	At      int64  `json:"at"`
	Outcome string `json:"outcome"` // served, miss, passthrough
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
	line, _ := json.Marshal(mapEvent{At: time.Now().UnixMilli(), Outcome: outcome, Method: v.Request.Method, URL: truncate(u, 4096), Status: status, Type: v.ResourceType})
	p.events.add(line)
}

// requestDigest is the hex SHA-256 of the request body Chromium handed over,
// empty without one. Bodies Chromium does not inline (very large uploads)
// match only entries that name no body digest.
func requestDigest(v pausedRequest) string {
	if !v.Request.HasPostData || len(v.Request.PostDataEntries) == 0 {
		return ""
	}
	h := sha256.New()
	for _, e := range v.Request.PostDataEntries {
		b, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return ""
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// answer serves a mapped request or, in strict mode, fails an unmapped one.
// It reports whether it handled the request; false sends it to the network.
func (p *pinned) answer(ctx context.Context, mux *cdpMux, session string, v pausedRequest) bool {
	raw := v.Request.URL
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return false // data:, blob:, chrome-extension: and the like never leave the browser
	}
	e, body, ok := p.match.Match(v.Request.Method, raw, requestDigest(v))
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

// capture records one response in record mode. The caller continues the
// request afterwards, whatever happens here.
func (p *pinned) capture(ctx context.Context, mux *cdpMux, session string, v pausedRequest) {
	if !p.recording() || v.ResponseErrorReason != "" {
		return
	}
	raw := v.Request.URL
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return
	}
	c := resmap.Captured{Method: v.Request.Method, URL: raw, Status: v.ResponseStatusCode, Headers: v.ResponseHeaders}
	if !strings.EqualFold(c.Method, http.MethodGet) {
		c.BodySHA256 = requestDigest(v)
	}
	status := v.ResponseStatusCode
	redirect := status >= 300 && status < 400
	if !redirect {
		if n, err := strconv.ParseInt(resmap.Get(v.ResponseHeaders, "content-length"), 10, 64); err == nil && n > p.maxBody {
			c.Truncated = true
		} else {
			var out struct {
				Body          string
				Base64Encoded bool
			}
			if err := mux.call(ctx, session, "Fetch.getResponseBody", map[string]any{"requestId": v.RequestID}, &out); err != nil {
				c.Truncated = true
			} else {
				body := []byte(out.Body)
				if out.Base64Encoded {
					body, err = base64.StdEncoding.DecodeString(out.Body)
					if err != nil {
						c.Truncated = true
					}
				}
				switch {
				case c.Truncated:
				case int64(len(body)) > p.maxBody || p.budget.Add(-int64(len(body))) < 0:
					c.Truncated = true
				default:
					c.Body = base64.StdEncoding.EncodeToString(body)
				}
			}
		}
	}
	if c.Truncated {
		p.skipped.Add(1)
	} else {
		p.recorded.Add(1)
	}
	line, err := json.Marshal(c)
	if err != nil {
		return
	}
	// Record mode may slow the page rather than lose a response: wait for
	// the uploader to drain the queue.
	for range 100 {
		if p.records.tryAdd(line) || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	p.records.dropped.Add(1)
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
