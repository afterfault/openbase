// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package demo runs openbase demo: it brings up a browser session on an
// OpenBase server, has it act on a local page the way an agent would, closes
// it, and reports how long each step took. Every number is measured in this
// run.
package demo

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
)

//go:embed fixture.html
var fixturePage string

// FixtureOrigin is where the demo page appears to live. The browser never
// looks the name up: the CLI answers every request for it over CDP, so the
// demo needs no internet and no account (.test is reserved, RFC 6761).
const FixtureOrigin = "http://openbase-demo.test"

// Demo values the agent types into the form.
const (
	demoName  = "Ada Lovelace"
	demoEmail = "ada@example.com"
)

// Step is one line of the log.
type Step struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	OK         bool    `json:"ok"`
	DurationMS float64 `json:"durationMs"`
	Error      string  `json:"error,omitempty"`
}

// Duration is the step's measured wall-clock time.
func (s Step) Duration() time.Duration { return ms(s.DurationMS) }

// Host describes the machine the CLI ran on.
type Host struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPUs int    `json:"cpus"`
}

// Report is the whole run, and the --json output.
type Report struct {
	Server    string    `json:"server"`
	CLI       string    `json:"cliVersion"`
	Browser   string    `json:"browser,omitempty"`
	SessionID string    `json:"sessionId,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	Host      Host      `json:"host"`
	OK        bool      `json:"ok"`
	Steps     []Step    `json:"steps"`
	// BrowserReadyMS runs from the start to the end of the CDP step: the
	// time until an agent could send its first command.
	BrowserReadyMS float64 `json:"browserReadyMs"`
	TotalMS        float64 `json:"totalMs"`
}

// ErrFailed is returned when a step failed; the renderer has shown why.
var ErrFailed = errors.New("demo failed")

// Options configure a run.
type Options struct {
	Base, Key string
	Version   string
	HTTP      *http.Client
	Out       Renderer
}

type runner struct {
	o      Options
	r      *Report
	start  time.Time
	failed bool
}

// step times fn and reports it. done builds the finished title from fn's
// detail. A failed step stops the run.
func (x *runner) step(ctx context.Context, id, doing string, limit time.Duration, fn func(context.Context) (string, error)) bool {
	if x.failed {
		return false
	}
	x.o.Out.Begin(doing)
	sctx, cancel := context.WithTimeout(ctx, limit)
	t := time.Now()
	title, err := fn(sctx)
	d := time.Since(t)
	cancel()
	s := Step{ID: id, Title: title, OK: err == nil, DurationMS: float64(d) / float64(time.Millisecond)}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("timed out after %s", limit)
		}
		s.Title, s.Error, x.failed = doing, oneLine(err.Error()), true
	}
	x.r.Steps = append(x.r.Steps, s)
	x.o.Out.End(s)
	return err == nil
}

type session struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ConnectURL string `json:"connectUrl"`
}

// Run runs the demo and renders it. It returns ErrFailed when a step failed.
func Run(ctx context.Context, o Options) (*Report, error) {
	if o.HTTP == nil {
		o.HTTP = &http.Client{}
	}
	x := &runner{o: o, start: time.Now(), r: &Report{
		Server: o.Base, CLI: o.Version, Steps: []Step{},
		Host: Host{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()},
	}}
	x.r.StartedAt = x.start.UTC()
	runCtx := ctx
	var s session
	var c *conn
	var page string
	loads := make(chan string, 8)
	defer func() {
		if c != nil {
			c.close()
		}
		if s.ID != "" {
			// A failed run still gives its sandbox back.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			_, _ = x.release(cctx, s.ID)
		}
	}()

	x.step(ctx, "server", "Reaching OpenBase at "+o.Base, 10*time.Second, func(ctx context.Context) (string, error) {
		var body struct{ Message string }
		code, err := x.api(ctx, http.MethodGet, "/readyz", nil, &body)
		if err != nil {
			return "", fmt.Errorf("%w (start a server with openbase up)", err)
		}
		if code != http.StatusOK {
			return "", fmt.Errorf("not ready (HTTP %d: %s)", code, body.Message)
		}
		return "Reached OpenBase at " + o.Base + " (Postgres and Docker ready)", nil
	})
	x.step(ctx, "session", "Creating a browser session", 90*time.Second, func(ctx context.Context) (string, error) {
		var body struct {
			session
			Message string
		}
		code, err := x.api(ctx, http.MethodPost, "/v1/sessions", map[string]any{"timeout": 300}, &body)
		if err != nil {
			return "", err
		}
		if code != http.StatusCreated {
			return "", fmt.Errorf("HTTP %d: %s", code, body.Message)
		}
		s = body.session
		x.r.SessionID = s.ID
		if s.Status != "RUNNING" || s.ConnectURL == "" {
			return "", fmt.Errorf("session %s is %s, want RUNNING with a connect URL", s.ID, s.Status)
		}
		return "Started browser session " + s.ID + " in its own sandbox", nil
	})
	x.step(ctx, "cdp", "Connecting to the browser over CDP", 30*time.Second, func(ctx context.Context) (string, error) {
		var err error
		if c, err = dial(ctx, s.ConnectURL); err != nil {
			return "", err
		}
		var v struct {
			Product string `json:"product"`
		}
		if err = c.call(ctx, "", "Browser.getVersion", nil, &v); err != nil {
			return "", err
		}
		x.r.Browser = v.Product
		go serveFixture(runCtx, c, loads)
		return "Connected to " + v.Product + " over CDP", nil
	})
	if !x.failed {
		x.r.BrowserReadyMS = float64(time.Since(x.start)) / float64(time.Millisecond)
	}
	x.step(ctx, "navigate", "Opening the demo page", 30*time.Second, func(ctx context.Context) (string, error) {
		var t struct {
			TargetID string `json:"targetId"`
		}
		if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &t); err != nil {
			return "", err
		}
		var a struct {
			SessionID string `json:"sessionId"`
		}
		if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &a); err != nil {
			return "", err
		}
		page = a.SessionID
		if err := c.call(ctx, page, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"urlPattern": FixtureOrigin + "/*"}}}, nil); err != nil {
			return "", err
		}
		// A new tab is not the focused one; emulate focus so clicks focus
		// fields and typing lands, as in a visible window.
		for _, m := range []struct {
			method string
			params any
		}{{"Page.enable", nil}, {"Page.bringToFront", nil}, {"Emulation.setFocusEmulationEnabled", map[string]bool{"enabled": true}}} {
			if err := c.call(ctx, page, m.method, m.params, nil); err != nil {
				return "", err
			}
		}
		if err := navigate(ctx, c, page, loads, FixtureOrigin+"/", func() error {
			var nav struct {
				ErrorText string `json:"errorText"`
			}
			if err := c.call(ctx, page, "Page.navigate", map[string]any{"url": FixtureOrigin + "/"}, &nav); err != nil {
				return err
			}
			if nav.ErrorText != "" {
				return errors.New(nav.ErrorText)
			}
			return nil
		}); err != nil {
			return "", err
		}
		return "Opened " + FixtureOrigin + "/, a form page this CLI serves over CDP", nil
	})
	x.step(ctx, "act", "Filling in the form and clicking Send", 30*time.Second, func(ctx context.Context) (string, error) {
		for _, f := range [][2]string{{"#name", demoName}, {"#email", demoEmail}} {
			if err := focus(ctx, c, page, f[0]); err != nil {
				return "", err
			}
			if err := c.call(ctx, page, "Input.insertText", map[string]string{"text": f[1]}, nil); err != nil {
				return "", err
			}
			got, err := evaluate(ctx, c, page, fmt.Sprintf("document.querySelector(%q).value", f[0]))
			if err != nil {
				return "", err
			}
			if got != f[1] {
				return "", fmt.Errorf("typed %q into %s but it holds %q", f[1], f[0], got)
			}
		}
		if err := nextFrame(ctx, c, page); err != nil {
			return "", err
		}
		if err := navigate(ctx, c, page, loads, FixtureOrigin+"/request", func() error { return click(ctx, c, page, "#send") }); err != nil {
			return "", err
		}
		return "Typed into 2 fields and clicked Send; the form was posted", nil
	})
	x.step(ctx, "read", "Reading the result", 15*time.Second, func(ctx context.Context) (string, error) {
		got, err := evaluate(ctx, c, page, `document.querySelector("#result")?.textContent ?? ""`)
		if err != nil {
			return "", err
		}
		want := resultText(demoName, demoEmail)
		if got != want {
			return "", fmt.Errorf("the page says %q, want %q", got, want)
		}
		return fmt.Sprintf("Read the result: %q", got), nil
	})
	x.step(ctx, "close", "Closing the session", 30*time.Second, func(ctx context.Context) (string, error) {
		c.close()
		c = nil
		status, err := x.release(ctx, s.ID)
		if err != nil {
			return "", err
		}
		id := s.ID
		s.ID = ""
		if status != "COMPLETED" {
			return "", fmt.Errorf("session %s is %s, want COMPLETED", id, status)
		}
		return "Closed the session (status COMPLETED)", nil
	})
	x.r.OK = !x.failed
	x.r.TotalMS = float64(time.Since(x.start)) / float64(time.Millisecond)
	if err := o.Out.Done(x.r); err != nil {
		return x.r, err
	}
	if x.failed {
		return x.r, ErrFailed
	}
	return x.r, nil
}

func (x *runner) release(ctx context.Context, id string) (string, error) {
	var body struct {
		Status  string
		Message string
	}
	code, err := x.api(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id), map[string]string{"status": "REQUEST_RELEASE"}, &body)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", code, body.Message)
	}
	return body.Status, nil
}

// api calls the server and decodes its JSON answer, whatever the status.
func (x *runner) api(ctx context.Context, method, path string, body, dst any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, x.o.Base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-BB-API-Key", x.o.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := x.o.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, fmt.Errorf("could not reach %s: %w", x.o.Base, err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if json.Unmarshal(data, dst) != nil && res.StatusCode < 300 {
		return res.StatusCode, fmt.Errorf("unexpected answer from %s %s", method, path)
	}
	return res.StatusCode, nil
}

// serveFixture answers the page's requests for FixtureOrigin and passes on
// load events, until the connection closes.
func serveFixture(ctx context.Context, c *conn, loads chan<- string) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		<-c.done
		cancel()
	}()
	for {
		var e event
		select {
		case e = <-c.events:
		case <-ctx.Done():
			return
		}
		switch e.Method {
		case "Page.loadEventFired":
			select {
			case loads <- e.SessionID:
			default:
			}
		case "Fetch.requestPaused":
			var p struct {
				RequestID string `json:"requestId"`
				Request   struct {
					URL             string `json:"url"`
					Method          string `json:"method"`
					PostData        string `json:"postData"`
					PostDataEntries []struct {
						Bytes string `json:"bytes"`
					} `json:"postDataEntries"`
				} `json:"request"`
			}
			if json.Unmarshal(e.Params, &p) != nil {
				continue
			}
			body := post(p.Request.PostData, p.Request.PostDataEntries)
			code, page := fixture(p.Request.Method, p.Request.URL, body)
			go func() {
				_ = c.call(ctx, e.SessionID, "Fetch.fulfillRequest", map[string]any{
					"requestId": p.RequestID, "responseCode": code,
					"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html; charset=utf-8"}},
					"body":            base64.StdEncoding.EncodeToString([]byte(page)),
				}, nil)
			}()
		}
	}
}

func post(data string, entries []struct {
	Bytes string `json:"bytes"`
}) string {
	if len(entries) == 0 {
		return data
	}
	var b strings.Builder
	for _, e := range entries {
		raw, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return data
		}
		b.Write(raw)
	}
	return b.String()
}

// fixture is the demo site: the form, and the page its POST returns.
func fixture(method, raw, body string) (int, string) {
	u, err := url.Parse(raw)
	if err != nil {
		return http.StatusBadRequest, "bad request"
	}
	switch {
	case u.Path == "/" && method == http.MethodGet:
		return http.StatusOK, fixturePage
	case u.Path == "/request" && method == http.MethodPost:
		v, _ := url.ParseQuery(body)
		return http.StatusOK, `<!doctype html><meta charset="utf-8"><title>Request sent</title><p id="result">` +
			html.EscapeString(resultText(v.Get("name"), v.Get("email"))) + "</p>"
	}
	return http.StatusNotFound, "not found"
}

func resultText(name, email string) string {
	return fmt.Sprintf("Request sent for %s <%s>.", name, email)
}

// navigate runs start and waits until the page has loaded want.
func navigate(ctx context.Context, c *conn, page string, loads <-chan string, want string, start func() error) error {
	for len(loads) > 0 {
		<-loads
	}
	if err := start(); err != nil {
		return err
	}
	for {
		select {
		case s := <-loads:
			if s != page {
				continue
			}
			got, err := evaluate(ctx, c, page, "location.href")
			if err != nil {
				return err
			}
			if got != want {
				return fmt.Errorf("the page loaded %s, want %s", got, want)
			}
			return nil
		case <-c.done:
			return errors.New("the browser connection closed")
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s to load: %w", want, ctx.Err())
		}
	}
}

// focus clicks the field selector names until it has the keyboard focus.
// Chromium ignores input until a new page has painted, so like Playwright's
// actionability checks it waits for a frame and tries again.
func focus(ctx context.Context, c *conn, page, selector string) error {
	check := fmt.Sprintf("document.activeElement === document.querySelector(%q) ? \"yes\" : \"no\"", selector)
	for {
		if err := nextFrame(ctx, c, page); err != nil {
			return err
		}
		if err := click(ctx, c, page, selector); err != nil {
			return err
		}
		got, err := evaluate(ctx, c, page, check)
		if err != nil {
			return err
		}
		if got == "yes" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("clicking %s never focused it: %w", selector, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// nextFrame waits until the page has rendered two more frames.
func nextFrame(ctx context.Context, c *conn, page string) error {
	return c.call(ctx, page, "Runtime.evaluate", map[string]any{
		"expression":   "new Promise(done => requestAnimationFrame(() => requestAnimationFrame(() => done(true))))",
		"awaitPromise": true, "returnByValue": true,
	}, nil)
}

// click presses the mouse at the middle of the element selector names, the
// way an agent driving the browser does.
func click(ctx context.Context, c *conn, page, selector string) error {
	var r struct {
		Result struct {
			Value []float64 `json:"value"`
		} `json:"result"`
	}
	expr := fmt.Sprintf(`(() => { const e = document.querySelector(%q); if (!e) return []; const b = e.getBoundingClientRect(); return [b.x + b.width / 2, b.y + b.height / 2] })()`, selector)
	if err := c.call(ctx, page, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &r); err != nil {
		return err
	}
	if len(r.Result.Value) != 2 {
		return fmt.Errorf("no %s on the page", selector)
	}
	for _, t := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		if err := c.call(ctx, page, "Input.dispatchMouseEvent", map[string]any{"type": t, "x": r.Result.Value[0], "y": r.Result.Value[1], "button": "left", "clickCount": 1}, nil); err != nil {
			return err
		}
	}
	return nil
}

func evaluate(ctx context.Context, c *conn, page, expr string) (string, error) {
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := c.call(ctx, page, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &r); err != nil {
		return "", err
	}
	if r.Exception != nil {
		return "", errors.New(r.Exception.Text)
	}
	s, _ := r.Result.Value.(string)
	return s, nil
}
