// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Browser is a running fetch session's browser-level CDP endpoint.
type Browser struct {
	SessionID, Endpoint, Token string
	// Close ends the session.
	Close func()
}

// BrowserOptions configure the fetch session.
type BrowserOptions struct {
	ProjectID        string
	AllowInsecureSSL bool
	Proxies          []byte // the request's raw proxies value
	ContextID        string
}

// Browsers starts a short-lived session for one fetch.
type Browsers interface {
	Open(ctx context.Context, o BrowserOptions) (Browser, error)
}

type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type cdpClient struct {
	conn    *websocket.Conn
	next    atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan cdpMessage
	events  chan cdpMessage
	quiet   chan struct{}
	done    chan struct{}
}

func dialCDP(ctx context.Context, endpoint, token string) (*cdpClient, error) {
	conn, err := wsrelay.Dial(ctx, endpoint, token, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(256 << 20)
	c := &cdpClient{conn: conn, pending: map[int64]chan cdpMessage{}, events: make(chan cdpMessage, 256), quiet: make(chan struct{}), done: make(chan struct{})}
	go c.read(ctx)
	return c, nil
}

func (c *cdpClient) read(ctx context.Context) {
	defer close(c.done)
	for {
		_, b, err := c.conn.Read(ctx)
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		select {
		case c.events <- m:
		case <-c.quiet:
		case <-ctx.Done():
			return
		}
	}
}

// stopEvents lets replies through without anyone reading events.
func (c *cdpClient) stopEvents() { close(c.quiet) }

func (c *cdpClient) call(ctx context.Context, session, method string, params any, out any) error {
	id := c.next.Add(1)
	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	p, _ := json.Marshal(params)
	b, _ := json.Marshal(cdpMessage{ID: id, Method: method, SessionID: session, Params: p})
	if err := c.conn.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return errors.New("browser connection closed")
	case m := <-ch:
		if m.Error != nil {
			return errors.New(m.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	}
}

type cdpResponse struct {
	URL      string            `json:"url"`
	Status   int               `json:"status"`
	Headers  map[string]string `json:"headers"`
	MimeType string            `json:"mimeType"`
}

// Browser fetches with a real browser session: the page loads with scripts,
// the response of the top-level document gives the status and headers, and
// the rendered DOM is the content.
func (f *Fetcher) Browser(ctx context.Context, req Request, o BrowserOptions) (*Result, error) {
	if f.Browsers == nil {
		return nil, fail(400, "the browser engine needs the egress proxy, which this server disables; pass engine http")
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout+30*time.Second)
	defer cancel()
	b, err := f.Browsers.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	c, err := dialCDP(ctx, b.Endpoint, b.Token)
	if err != nil {
		return nil, fail(502, "the fetch session's browser is unavailable")
	}
	defer func() { _ = c.conn.CloseNow() }()
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		return nil, fail(502, "the fetch session could not open a page")
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attached); err != nil {
		return nil, fail(502, "the fetch session could not attach to its page")
	}
	s := attached.SessionID
	for _, m := range []string{"Network.enable", "Page.enable"} {
		if err := c.call(ctx, s, m, map[string]any{}, nil); err != nil {
			return nil, fail(502, "the fetch session could not enable %s", m)
		}
	}
	load, loadCancel := context.WithTimeout(ctx, req.Timeout)
	defer loadCancel()
	nav := make(chan error, 1)
	go func() {
		var r struct {
			ErrorText string `json:"errorText"`
		}
		err := c.call(load, s, "Page.navigate", map[string]any{"url": req.URL.String()}, &r)
		if err == nil && r.ErrorText != "" {
			err = errors.New(r.ErrorText)
		}
		nav <- err
	}()
	var doc *cdpResponse
	var docRequest string
	var redirect *cdpResponse
	hops := 0
	navigated := false
	// Stopping the load at a redirect can end the navigation with an error
	// before the redirect's event is read; grace waits briefly for it.
	var navErr error
	var grace <-chan time.Time
wait:
	for {
		select {
		case <-grace:
			return nil, navError(navErr.Error())
		case <-load.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, ctx.Err()
			}
			if doc == nil {
				return nil, fail(504, "the fetch timed out")
			}
			break wait // a page that never finishes loading still has a document
		case err := <-nav:
			navigated = true
			if redirect != nil {
				break wait // the redirect is the result, whatever stopping it did to the navigation
			}
			if err != nil {
				if req.AllowRedirects {
					return nil, navError(err.Error())
				}
				navErr, grace = err, time.After(2*time.Second)
			}
		case m := <-c.events:
			if m.SessionID != s {
				continue
			}
			switch m.Method {
			case "Network.requestWillBeSent":
				var e struct {
					RequestID        string       `json:"requestId"`
					Type             string       `json:"type"`
					FrameID          string       `json:"frameId"`
					RedirectResponse *cdpResponse `json:"redirectResponse"`
				}
				if json.Unmarshal(m.Params, &e) != nil || e.Type != "Document" || e.FrameID != created.TargetID {
					continue
				}
				docRequest = e.RequestID
				if e.RedirectResponse != nil {
					hops++
					if !req.AllowRedirects {
						redirect = e.RedirectResponse
						_ = c.call(ctx, s, "Page.stopLoading", map[string]any{}, nil)
						if navigated {
							break wait
						}
					}
				}
			case "Network.responseReceived":
				var e struct {
					RequestID string      `json:"requestId"`
					Type      string      `json:"type"`
					Response  cdpResponse `json:"response"`
				}
				if json.Unmarshal(m.Params, &e) == nil && e.RequestID == docRequest && e.Type == "Document" {
					doc = &e.Response
				}
			case "Page.loadEventFired":
				if doc != nil {
					break wait
				}
			}
		}
	}
	// From here on nothing waits on events, so a goroutine reads them: it
	// keeps the reader from blocking and notes a later main-frame document,
	// such as the page a bot check navigates to once the browser passes it.
	var mu sync.Mutex
	stopDrain := make(chan struct{})
	defer func() { close(stopDrain); c.stopEvents() }()
	go func() {
		for {
			select {
			case <-stopDrain:
				return
			case <-c.done:
				return
			case m := <-c.events:
				if m.SessionID != s {
					continue
				}
				mu.Lock()
				switch m.Method {
				case "Network.requestWillBeSent":
					var e struct {
						RequestID string `json:"requestId"`
						Type      string `json:"type"`
						FrameID   string `json:"frameId"`
					}
					if json.Unmarshal(m.Params, &e) == nil && e.Type == "Document" && e.FrameID == created.TargetID {
						docRequest = e.RequestID
					}
				case "Network.responseReceived":
					var e struct {
						RequestID string      `json:"requestId"`
						Type      string      `json:"type"`
						Response  cdpResponse `json:"response"`
					}
					if json.Unmarshal(m.Params, &e) == nil && e.RequestID == docRequest && e.Type == "Document" {
						doc = &e.Response
					}
				}
				mu.Unlock()
			}
		}
	}()
	if redirect != nil {
		return &Result{StatusCode: redirect.Status, Headers: lower(redirect.Headers), URL: redirect.URL, Engine: "browser",
			ContentType: redirect.Headers["content-type"], Encoding: "utf-8"}, nil
	}
	if hops > maxRedirects {
		return nil, fail(502, "more than %d redirects", maxRedirects)
	}
	latest := func() cdpResponse {
		mu.Lock()
		defer mu.Unlock()
		return *doc
	}
	if isHTML(contentType(latest())) {
		settle(load, c, s, latest)
	}
	mu.Lock()
	final := *doc
	mu.Unlock()
	r := &Result{StatusCode: final.Status, Headers: lower(final.Headers), URL: final.URL, Engine: "browser", Encoding: "utf-8"}
	r.ContentType = contentType(final)
	var eval struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	expr := "document.documentElement ? document.documentElement.outerHTML : ''"
	if !isHTML(r.ContentType) {
		expr = "document.body ? document.body.innerText : ''"
	}
	if err := c.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &eval); err != nil {
		return nil, fail(502, "the page content could not be read")
	}
	if err := f.convert(r, []byte(eval.Result.Value), req.Format); err != nil {
		return nil, err
	}
	if req.Screenshot {
		var shot struct {
			Data string `json:"data"`
		}
		if err := c.call(ctx, s, "Page.captureScreenshot", map[string]any{"format": "png"}, &shot); err == nil {
			r.Screenshot = shot.Data
		}
	}
	return r, nil
}

func contentType(d cdpResponse) string {
	if ct := lower(d.Headers)["content-type"]; ct != "" {
		return ct
	}
	return d.MimeType
}

// Waits after the load event, all bounded by the fetch's timeout.
const (
	// challengeWait is how long a bot-check page ("Just a moment...",
	// "Performing security verification") gets to finish in the browser,
	// as it would for a person, and move on to the page.
	challengeWait = 20 * time.Second
	// renderWait is how long a page that is still empty at its load event
	// gets for its scripts to render it.
	renderWait = 4 * time.Second
	settlePoll = 500 * time.Millisecond
)

// settle waits, after the load event, until the page is neither a bot check
// still running nor empty: a check gets challengeWait to finish on its own,
// an empty page renderWait to render. It never solves or bypasses a check;
// a page still checking when the wait ends is returned as it is.
func settle(ctx context.Context, c *cdpClient, s string, latest func() cdpResponse) {
	if ctx.Err() != nil {
		return
	}
	start := time.Now()
	for {
		var eval struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		var page struct {
			Title string `json:"t"`
			Text  string `json:"x"`
			Len   int    `json:"n"`
		}
		err := c.call(ctx, s, "Runtime.evaluate", map[string]any{"returnByValue": true,
			"expression": "JSON.stringify({t: document.title, x: document.body ? document.body.innerText.slice(0, 600) : '', n: document.body ? document.body.innerText.trim().length : 0})"}, &eval)
		// A page navigating away answers with an error; keep waiting.
		if err == nil && json.Unmarshal([]byte(eval.Result.Value), &page) == nil {
			checking := Challenge(lower(latest().Headers), page.Title, page.Text, page.Len)
			waited := time.Since(start)
			if !checking && (page.Len >= 100 || waited >= renderWait) || checking && waited >= challengeWait {
				return
			}
		} else if time.Since(start) >= challengeWait {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(settlePoll):
		}
	}
}

// challengePhrases are what interstitial bot checks show while they run.
var challengePhrases = []string{"just a moment", "performing security verification", "verification successful", "checking your browser",
	"checking if the site connection is secure", "verifying you are human", "please wait while we verify", "please wait while your request is being verified"}

// Challenge reports whether a page is an interstitial bot check that is
// still running: Cloudflare marks its challenges with cf-mitigated, and the
// others show one of a few phrases on an otherwise short page.
func Challenge(headers map[string]string, title, text string, textLen int) bool {
	if headers["cf-mitigated"] == "challenge" {
		return true
	}
	if textLen > 3000 {
		return false
	}
	t := strings.ToLower(title + " " + text)
	for _, p := range challengePhrases {
		if strings.Contains(t, p) {
			return true
		}
	}
	return strings.Contains(t, "waiting for") && strings.Contains(t, "to respond")
}

func lower(h map[string]string) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = strings.ReplaceAll(v, "\n", ", ")
	}
	return out
}

func navError(text string) error {
	switch {
	case strings.Contains(text, "ERR_TOO_MANY_REDIRECTS"):
		return fail(502, "redirect loop or more than 20 redirects")
	case strings.Contains(text, "ERR_TIMED_OUT"), strings.Contains(text, "ERR_CONNECTION_TIMED_OUT"):
		return fail(504, "the fetch timed out")
	case strings.Contains(text, "ERR_TUNNEL_CONNECTION_FAILED"), strings.Contains(text, "ERR_PROXY"):
		return fail(502, "the egress proxy refused or could not reach the address")
	case strings.Contains(text, "ERR_ABORTED"):
		return fail(502, "the navigation was aborted")
	}
	if len(text) > 120 {
		text = text[:120]
	}
	return fail(502, "the page failed to load: %s", text)
}
