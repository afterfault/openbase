// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package verify runs openbase verify: a scripted check against a URL in a
// real OpenBase browser session, written up as a proof folder (screenshots,
// timings, console errors, failed requests and a pr-proof manifest) that a
// reviewer reads before the code.
package verify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/safeexec"
)

// ErrFailed is returned when a claim failed; the proof folder was written.
var ErrFailed = errors.New("a claim failed")

// Options configure a run.
type Options struct {
	// Base and Key reach the OpenBase server.
	Base string
	// Key is the OpenBase API key; it prints as [redacted].
	Key   secret.Secret
	Check *Check
	// CheckPath is the check file as given, for the manifest's command.
	CheckPath string
	// Target is the URL the check runs against (--url, else the check's url).
	Target string
	// Out is the proof folder to create; it must not exist.
	Out string
	// SHA is the commit the run is for.
	SHA string
	// AllowOrigins are origins other than the target's that goto may open.
	AllowOrigins []string
	// Env holds the environment values fill steps may type, by name.
	Env map[string]secret.Secret
	// AllowScripts lets script steps run local programs.
	AllowScripts bool
	// ExportRecording saves the session's recorded events as recording.json.
	ExportRecording bool
	// ConfirmUnscanned accepts files the secret scan can't read.
	ConfirmUnscanned bool
	HTTP             *http.Client
	// Log gets one progress line per step; nil is quiet.
	Log io.Writer
}

// StepResult is one line of steps.json.
type StepResult struct {
	Index      int      `json:"index"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Claim      int      `json:"claim"`
	Result     string   `json:"result"`
	DurationMS float64  `json:"durationMs"`
	Error      string   `json:"error,omitempty"`
	Files      []string `json:"files,omitempty"`
}

// Result is the run's outcome and the --json output.
type Result struct {
	OK             bool         `json:"ok"`
	Proof          string       `json:"proof,omitempty"`
	SessionID      string       `json:"sessionId,omitempty"`
	Claims         []Claim      `json:"claims"`
	Steps          []StepResult `json:"steps"`
	ConsoleErrors  int          `json:"consoleErrors"`
	FailedRequests int          `json:"failedRequests"`
	TotalMS        float64      `json:"totalMs"`
}

// Timings is timings.json: per-step and total wall-clock times, plus the
// pr-proof "metrics" shape so its section script can table them.
type Timings struct {
	Unit            string            `json:"unit"`
	SessionCreateMS float64           `json:"sessionCreateMs"`
	ConnectMS       float64           `json:"connectMs"`
	Steps           []StepTiming      `json:"steps"`
	TotalMS         float64           `json:"totalMs"`
	Metrics         map[string]metric `json:"metrics"`
}

// StepTiming is one step's time.
type StepTiming struct {
	Index  int     `json:"index"`
	Name   string  `json:"name"`
	MS     float64 `json:"ms"`
	Result string  `json:"result"`
}

type metric struct {
	Unit  string    `json:"unit"`
	After []float64 `json:"after"`
}

// ConsoleError is one entry of console-errors.json.
type ConsoleError struct {
	Source string `json:"source"`
	Text   string `json:"text"`
	URL    string `json:"url,omitempty"`
	Line   int    `json:"line,omitempty"`
}

// FailedRequest is one entry of network-failures.json.
type FailedRequest struct {
	Method         string            `json:"method"`
	URL            string            `json:"url"`
	ResourceType   string            `json:"resourceType,omitempty"`
	Status         int               `json:"status,omitempty"`
	Error          string            `json:"error,omitempty"`
	RequestHeaders map[string]string `json:"requestHeaders,omitempty"`
}

// maxEntries caps the console and network logs.
const maxEntries = 500

type request struct {
	method, url, kind string
	headers           map[string]any
}

type runner struct {
	o       Options
	target  *url.URL
	s       *scrubber
	st      *staging
	c       *conn
	page    string
	cdpURL  string
	mu      sync.Mutex
	console []ConsoleError
	failed  []FailedRequest
	reqs    map[string]request
	loads   chan struct{}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (x *runner) logf(format string, a ...any) {
	if x.o.Log != nil {
		_, _ = fmt.Fprintf(x.o.Log, format+"\n", a...)
	}
}

// Run runs the check and writes the proof folder. It returns ErrFailed when
// a claim failed (the proof is written), a *Refusal when the proof held
// something that looks secret (nothing is written), and other errors when
// the run could not start.
func Run(ctx context.Context, o Options) (*Result, error) {
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 2 * time.Minute}
	}
	c := o.Check
	target, err := Preflight(o)
	if err != nil {
		return nil, err
	}
	x := &runner{o: o, target: target, s: &scrubber{}, reqs: map[string]request{}, loads: make(chan struct{}, 8)}
	x.s.add(o.Key.Reveal())
	for _, v := range o.Env {
		x.s.add(v.Reveal())
	}
	if x.st, err = newStaging(o.Out); err != nil {
		return nil, err
	}

	start := time.Now()
	ran := start.UTC()
	t0 := time.Now()
	sess, err := x.create(ctx)
	if err != nil {
		return nil, err
	}
	x.s.add(sess.SigningKey)
	if u, err := url.Parse(sess.ConnectURL); err == nil {
		x.s.add(u.Query().Get("signingKey"))
	}
	x.cdpURL = sess.ConnectURL
	released := false
	defer func() {
		if x.c != nil {
			x.c.close()
		}
		if !released {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			_ = x.release(cctx, sess.ID)
		}
	}()
	createMS := ms(time.Since(t0))
	x.logf("session %s started (%.0f ms)", sess.ID, createMS)

	t0 = time.Now()
	product, err := x.connect(ctx, c.Viewport)
	if err != nil {
		return nil, fmt.Errorf("connecting to the session: %w", err)
	}
	connectMS := ms(time.Since(t0))

	res := &Result{SessionID: sess.ID, Steps: []StepResult{}}
	claims, groupOf := groups(c)
	stop := ""
	for i, s := range c.Steps {
		sr := StepResult{Index: i + 1, Name: x.s.text(s.Label()), Kind: s.Kind(), Claim: groupOf[i] + 1}
		if stop != "" {
			sr.Result = "skipped"
			res.Steps = append(res.Steps, sr)
			continue
		}
		limit := time.Duration(s.Timeout)
		if limit == 0 {
			limit = time.Duration(c.Timeout)
		}
		if limit == 0 {
			limit = defaultTimeout
			if s.Script != nil {
				limit = defaultScript
			}
		}
		sctx, cancel := context.WithTimeout(ctx, limit)
		st := time.Now()
		files, err := x.step(sctx, i, s)
		sr.DurationMS = ms(time.Since(st))
		cancel()
		sr.Files = files
		sr.Result = "pass"
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				err = fmt.Errorf("%w (timed out after %s)", err, limit)
			}
			sr.Result, sr.Error = "fail", oneLine(x.s.text(err.Error()))
			stop = sr.Error
			if ctx.Err() == nil {
				fctx, fcancel := context.WithTimeout(ctx, 10*time.Second)
				if x.screenshot(fctx, "failure.png") == nil {
					sr.Files = append(sr.Files, "failure.png")
				}
				fcancel()
			}
		}
		x.logf("[%s] %d. %s (%.0f ms)%s", strings.ToUpper(sr.Result), sr.Index, sr.Name, sr.DurationMS, suffix(sr.Error))
		res.Steps = append(res.Steps, sr)
		if ctx.Err() != nil {
			stop = "interrupted"
		}
	}
	// Late console messages and request failures still count.
	if ctx.Err() == nil {
		x.settle(ctx)
	}
	x.c.close()
	x.c = nil
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	_ = x.release(rctx, sess.ID)
	rcancel()
	released = true

	x.mu.Lock()
	consoleLog, failedLog := x.console, x.failed
	x.mu.Unlock()
	if consoleLog == nil {
		consoleLog = []ConsoleError{}
	}
	if failedLog == nil {
		failedLog = []FailedRequest{}
	}
	res.ConsoleErrors, res.FailedRequests = len(consoleLog), len(failedLog)

	// Claims: a group passes when every step in it passed.
	for i := range claims {
		claims[i].Result = "pass"
		claims[i].Evidence = []string{}
	}
	for _, sr := range res.Steps {
		cl := &claims[sr.Claim-1]
		cl.Evidence = append(cl.Evidence, sr.Files...)
		if sr.Result != "pass" && cl.Result == "pass" {
			cl.Result = "fail"
			cl.Error = fmt.Sprintf("step %d (%s) %s", sr.Index, sr.Name, map[string]string{"fail": "failed: " + sr.Error, "skipped": "did not run: an earlier step failed"}[sr.Result])
		}
	}
	for i := range claims {
		claims[i].Evidence = append(claims[i].Evidence, "steps.json")
	}
	if c.FailOn.ConsoleErrors {
		cl := Claim{Claim: "The page logged no console errors", Result: "pass", Evidence: []string{"console-errors.json"}}
		if len(consoleLog) > 0 {
			cl.Result, cl.Error = "fail", fmt.Sprintf("%d console errors", len(consoleLog))
		}
		claims = append(claims, cl)
	}
	if c.FailOn.FailedRequests {
		cl := Claim{Claim: "No request failed", Result: "pass", Evidence: []string{"network-failures.json"}}
		if len(failedLog) > 0 {
			cl.Result, cl.Error = "fail", fmt.Sprintf("%d failed requests", len(failedLog))
		}
		claims = append(claims, cl)
	}
	res.OK = true
	for _, cl := range claims {
		if cl.Result != "pass" {
			res.OK = false
		}
	}
	res.TotalMS = ms(time.Since(start))

	var rec *Recording
	if sess.ProjectID != "" {
		rec = &Recording{URL: strings.TrimSuffix(x.o.Base, "/") + "/dashboard/#/p/" + url.PathEscape(sess.ProjectID) + "/s/" + url.PathEscape(sess.ID)}
	}
	if o.ExportRecording {
		if err := x.exportRecording(ctx, sess.ID); err != nil {
			x.logf("recording not exported: %v", x.s.text(err.Error()))
		} else {
			if rec == nil {
				rec = &Recording{}
			}
			rec.File = "recording.json"
		}
	}

	timings := Timings{Unit: "ms", SessionCreateMS: createMS, ConnectMS: connectMS, TotalMS: res.TotalMS, Steps: []StepTiming{},
		Metrics: map[string]metric{"total": {Unit: "ms", After: []float64{res.TotalMS}}, "session create": {Unit: "ms", After: []float64{createMS}}}}
	for _, sr := range res.Steps {
		if sr.Result == "skipped" {
			continue
		}
		timings.Steps = append(timings.Steps, StepTiming{Index: sr.Index, Name: sr.Name, MS: sr.DurationMS, Result: sr.Result})
		timings.Metrics[fmt.Sprintf("step %02d %s", sr.Index, sr.Name)] = metric{Unit: "ms", After: []float64{sr.DurationMS}}
	}

	env := []string{product, fmt.Sprintf("OpenBase session at %s", x.s.text(MaskURL(x.o.Base)))}
	if v := c.Viewport; v != nil {
		env = append(env, fmt.Sprintf("viewport %dx%d", v.Width, v.Height))
	} else {
		env = append(env, "viewport 1280x800")
	}
	cmd := "openbase verify " + shellQuote(o.CheckPath) + " --url " + shellQuote(MaskURL(o.Target))
	for _, a := range o.AllowOrigins {
		cmd += " --allow-origin " + shellQuote(a)
	}
	for _, n := range c.EnvNames() {
		cmd += " --env " + n
	}
	if o.AllowScripts {
		cmd += " --allow-scripts"
	}
	notShown := append([]string{}, c.NotShown...)
	m := Manifest{SHA: o.SHA, Ran: ran.Format(time.RFC3339), Environment: strings.Join(env, ", "), Commands: []string{cmd},
		Claims: claims, Timings: "timings.json", NotShown: notShown, UnscannedChecked: o.ConfirmUnscanned,
		Check: c.Name, Target: MaskURL(o.Target), SessionID: sess.ID, Recording: rec}
	if m.NotShown == nil {
		m.NotShown = []string{}
	}
	for _, f := range []struct {
		name string
		v    any
	}{{"steps.json", res.Steps}, {"timings.json", timings}, {"console-errors.json", consoleLog}, {"network-failures.json", failedLog}} {
		if err := x.st.writeJSON(f.name, f.v, x.s); err != nil {
			return nil, err
		}
	}
	files, err := x.st.scan(x.s, o.ConfirmUnscanned)
	if err != nil {
		return nil, err
	}
	m.Files = append(files, "manifest.json")
	// The manifest is published in the PR comment: redact it like the rest,
	// then hold it to the same scan.
	if err := x.st.writeJSON("manifest.json", m, x.s); err != nil {
		return nil, err
	}
	if _, err := x.st.scan(x.s, o.ConfirmUnscanned); err != nil {
		return nil, err
	}
	// The files are written from the bytes just scanned.
	if err := x.st.commit(); err != nil {
		return nil, err
	}
	res.Proof = o.Out
	res.Claims = claims
	for i := range res.Claims {
		res.Claims[i].Claim = x.s.text(res.Claims[i].Claim)
		res.Claims[i].Error = x.s.text(res.Claims[i].Error)
	}
	if !res.OK {
		return res, ErrFailed
	}
	return res, nil
}

// Preflight checks what a run would refuse before it starts a session:
// script steps without AllowScripts, fill steps reading an environment
// variable not in Env, a target that isn't http(s), and a goto to an origin
// that isn't the target's or allowed. It returns the parsed target.
func Preflight(o Options) (*url.URL, error) {
	c := o.Check
	if c.HasScripts() && !o.AllowScripts {
		return nil, errors.New("the check has script steps, which run local programs; pass --allow-scripts to run them")
	}
	for _, name := range c.EnvNames() {
		if _, ok := o.Env[name]; !ok {
			return nil, fmt.Errorf("a fill step reads $%s; pass --env %s to allow it (and set it)", name, name)
		}
	}
	target, err := url.Parse(o.Target)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return nil, errors.New("the target URL must be an http or https URL")
	}
	if target.User != nil {
		return nil, errors.New("the target URL must not carry a user name or password")
	}
	for i, s := range c.Steps {
		if s.Goto != "" {
			if _, err := Resolve(target, s.Goto, o.AllowOrigins); err != nil {
				return nil, fmt.Errorf("step %d: %w", i+1, err)
			}
		}
	}
	return target, nil
}

func suffix(e string) string {
	if e == "" {
		return ""
	}
	return ": " + e
}

// oneLine joins s onto one line and cuts it at 500 bytes. Redact before
// calling it, so the cut can't keep the start of a secret.
func oneLine(s string) string {
	return truncate(strings.Join(strings.Fields(s), " "), 500)
}

// shellQuote quotes s for a POSIX shell when it needs it.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=@%+,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// groups splits the steps into claims: a step with claim: starts one. Steps
// before the first claim (or all of them, when none has one) belong to a
// claim named after the check.
func groups(c *Check) ([]Claim, []int) {
	var claims []Claim
	of := make([]int, len(c.Steps))
	for i, s := range c.Steps {
		if s.Claim != "" {
			claims = append(claims, Claim{Claim: s.Claim})
		} else if len(claims) == 0 {
			claims = append(claims, Claim{Claim: c.Name + ": every step passes"})
		}
		of[i] = len(claims) - 1
	}
	return claims, of
}

type sessionInfo struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ProjectID  string `json:"projectId"`
	ConnectURL string `json:"connectUrl"`
	SigningKey string `json:"signingKey"`
}

func (x *runner) create(ctx context.Context) (sessionInfo, error) {
	var body struct {
		sessionInfo
		Message string `json:"message"`
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := x.api(cctx, http.MethodPost, "/v1/sessions", map[string]any{"timeout": 1800, "browserSettings": map[string]any{"recordSession": true}}, &body)
	if err != nil {
		return sessionInfo{}, err
	}
	if code != http.StatusCreated {
		return sessionInfo{}, fmt.Errorf("creating a session: HTTP %d: %s", code, oneLine(x.s.text(body.Message)))
	}
	if body.Status != "RUNNING" || body.ConnectURL == "" {
		return body.sessionInfo, fmt.Errorf("session %s is %s, want RUNNING with a connect URL", body.ID, body.Status)
	}
	return body.sessionInfo, nil
}

func (x *runner) release(ctx context.Context, id string) error {
	var body struct{ Status string }
	_, err := x.api(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id), map[string]string{"status": "REQUEST_RELEASE"}, &body)
	return err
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
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(x.o.Base, "/")+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-BB-API-Key", x.o.Key.Reveal())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := x.o.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("could not reach OpenBase at %s (is the server URL right?)", MaskURL(x.o.Base))
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 256<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if dst != nil && json.Unmarshal(data, dst) != nil && res.StatusCode < 300 {
		return res.StatusCode, fmt.Errorf("unexpected answer from %s %s", method, path)
	}
	return res.StatusCode, nil
}

// connect opens a page in the session and turns on the events the proof
// collects.
func (x *runner) connect(ctx context.Context, vp *Viewport) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var err error
	if x.c, err = dial(cctx, x.cdpURL, x.onEvent); err != nil {
		return "", err
	}
	var v struct {
		Product string `json:"product"`
	}
	if err = x.c.call(cctx, "", "Browser.getVersion", nil, &v); err != nil {
		return "", err
	}
	var t struct {
		TargetID string `json:"targetId"`
	}
	if err = x.c.call(cctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &t); err != nil {
		return "", err
	}
	var a struct {
		SessionID string `json:"sessionId"`
	}
	if err = x.c.call(cctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &a); err != nil {
		return "", err
	}
	x.mu.Lock()
	x.page = a.SessionID
	x.mu.Unlock()
	w, h := 1280, 800
	if vp != nil {
		w, h = vp.Width, vp.Height
	}
	for _, m := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil}, {"Runtime.enable", nil}, {"Log.enable", nil}, {"Network.enable", nil},
		{"Page.bringToFront", nil},
		// A new tab is not the focused one; emulate focus so clicks focus
		// fields and typing lands.
		{"Emulation.setFocusEmulationEnabled", map[string]bool{"enabled": true}},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": false}},
	} {
		if err = x.c.call(cctx, a.SessionID, m.method, m.params, nil); err != nil {
			return "", err
		}
	}
	return v.Product, nil
}

// onEvent records console errors and failed requests from the page, and
// passes on load events. Everything from the page is untrusted text: it is
// redacted before it is kept.
func (x *runner) onEvent(e event) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if e.SessionID == "" || e.SessionID != x.page {
		return
	}
	addConsole := func(c ConsoleError) {
		if len(x.console) < maxEntries {
			c.Text, c.URL = x.s.cut(c.Text, 2000), x.s.text(MaskURL(c.URL))
			x.console = append(x.console, c)
		}
	}
	switch e.Method {
	case "Page.loadEventFired":
		select {
		case x.loads <- struct{}{}:
		default:
		}
	case "Runtime.consoleAPICalled":
		var p struct {
			Type string `json:"type"`
			Args []struct {
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"args"`
			StackTrace *stackTrace `json:"stackTrace"`
		}
		if json.Unmarshal(e.Params, &p) != nil || (p.Type != "error" && p.Type != "assert") {
			return
		}
		var parts []string
		for _, a := range p.Args {
			switch v := a.Value.(type) {
			case nil:
				parts = append(parts, a.Description)
			case string:
				parts = append(parts, v)
			default:
				b, _ := json.Marshal(v)
				parts = append(parts, string(b))
			}
		}
		c := ConsoleError{Source: "console." + p.Type, Text: strings.Join(parts, " ")}
		c.URL, c.Line = p.StackTrace.top()
		addConsole(c)
	case "Runtime.exceptionThrown":
		var p struct {
			Details struct {
				Text      string `json:"text"`
				URL       string `json:"url"`
				Line      int    `json:"lineNumber"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(e.Params, &p) != nil {
			return
		}
		text := p.Details.Text
		if p.Details.Exception != nil && p.Details.Exception.Description != "" {
			text = p.Details.Exception.Description
		}
		addConsole(ConsoleError{Source: "exception", Text: text, URL: p.Details.URL, Line: p.Details.Line + 1})
	case "Log.entryAdded":
		var p struct {
			Entry struct {
				Level  string `json:"level"`
				Source string `json:"source"`
				Text   string `json:"text"`
				URL    string `json:"url"`
				Line   int    `json:"lineNumber"`
			} `json:"entry"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.Entry.Level != "error" {
			return
		}
		line := 0
		if p.Entry.Line > 0 {
			line = p.Entry.Line + 1
		}
		addConsole(ConsoleError{Source: "log." + p.Entry.Source, Text: p.Entry.Text, URL: p.Entry.URL, Line: line})
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Request   struct {
				URL     string         `json:"url"`
				Method  string         `json:"method"`
				Headers map[string]any `json:"headers"`
			} `json:"request"`
		}
		if json.Unmarshal(e.Params, &p) != nil || len(x.reqs) > 10000 {
			return
		}
		x.reqs[p.RequestID] = request{method: p.Request.Method, url: p.Request.URL, kind: p.Type, headers: p.Request.Headers}
	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Response  struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.Response.Status < 400 {
			return
		}
		x.addFailed(p.RequestID, FailedRequest{Status: p.Response.Status})
	case "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
			ErrorText string `json:"errorText"`
			Canceled  bool   `json:"canceled"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.Canceled {
			return
		}
		x.addFailed(p.RequestID, FailedRequest{Error: p.ErrorText})
	}
}

// addFailed records a failed request; x.mu is held.
func (x *runner) addFailed(id string, f FailedRequest) {
	r, ok := x.reqs[id]
	if !ok || len(x.failed) >= maxEntries || strings.HasPrefix(r.url, "data:") {
		return
	}
	f.Method, f.URL, f.ResourceType = r.method, x.s.text(MaskURL(r.url)), r.kind
	f.Error = x.s.text(f.Error)
	f.RequestHeaders = x.s.headers(r.headers)
	x.failed = append(x.failed, f)
}

type stackTrace struct {
	CallFrames []struct {
		URL  string `json:"url"`
		Line int    `json:"lineNumber"`
	} `json:"callFrames"`
}

func (s *stackTrace) top() (string, int) {
	if s == nil || len(s.CallFrames) == 0 {
		return "", 0
	}
	return s.CallFrames[0].URL, s.CallFrames[0].Line + 1
}

// truncate cuts s to at most n bytes, plus "...", on a character boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// settle gives the page a moment to report what the last step caused.
func (x *runner) settle(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = x.nextFrame(sctx)
	select {
	case <-sctx.Done():
	case <-time.After(250 * time.Millisecond):
	}
}

// step runs one step and returns the proof files it wrote.
func (x *runner) step(ctx context.Context, i int, s Step) ([]string, error) {
	switch s.Kind() {
	case "goto":
		u, err := Resolve(x.target, s.Goto, x.o.AllowOrigins)
		if err != nil {
			return nil, err
		}
		return nil, x.navigate(ctx, u.String())
	case "click":
		return nil, x.click(ctx, s.Click)
	case "fill":
		v := ""
		if s.Fill.Value != nil {
			v = *s.Fill.Value
		} else {
			v = x.o.Env[s.Fill.Env].Reveal()
		}
		return nil, x.fill(ctx, s.Fill.Selector, v, s.Fill.Env != "")
	case "expect":
		return nil, x.expect(ctx, *s.Expect)
	case "screenshot":
		name := s.Screenshot + ".png"
		if err := x.screenshot(ctx, name); err != nil {
			return nil, err
		}
		return []string{name}, nil
	case "wait":
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(s.Wait)):
			return nil, nil
		}
	case "script":
		return x.script(ctx, i, s.Script)
	}
	return nil, errors.New("unknown step")
}

func (x *runner) eval(ctx context.Context, expr string, await bool) (any, error) {
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := x.c.call(ctx, x.page, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": await}, &r); err != nil {
		return nil, err
	}
	if r.Exception != nil {
		msg := r.Exception.Text
		if r.Exception.Exception != nil && r.Exception.Exception.Description != "" {
			msg = strings.SplitN(r.Exception.Exception.Description, "\n", 2)[0]
		}
		return nil, errors.New(msg)
	}
	return r.Result.Value, nil
}

func js(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// navigate opens u and waits for its load event; an HTTP error status for
// the page itself fails the step.
func (x *runner) navigate(ctx context.Context, u string) error {
	for len(x.loads) > 0 {
		<-x.loads
	}
	var nav struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := x.c.call(ctx, x.page, "Page.navigate", map[string]any{"url": u}, &nav); err != nil {
		return err
	}
	if nav.ErrorText != "" {
		return fmt.Errorf("could not open %s: %s", MaskURL(u), nav.ErrorText)
	}
	if nav.LoaderID != "" {
		select {
		case <-x.loads:
		case <-x.c.done:
			return errors.New("the browser connection closed")
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s to load: %w", MaskURL(u), ctx.Err())
		}
	}
	v, err := x.eval(ctx, `(performance.getEntriesByType("navigation")[0] || {}).responseStatus || 0`, false)
	if err != nil {
		return err
	}
	if code, _ := v.(float64); code >= 400 {
		return fmt.Errorf("%s answered HTTP %d", MaskURL(u), int(code))
	}
	return nil
}

// poll evaluates expr until it returns true.
func (x *runner) poll(ctx context.Context, expr, what string) error {
	for {
		v, err := x.eval(ctx, expr, false)
		if err != nil && !transient(err) {
			return err
		}
		if b, _ := v.(bool); b && err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// transient reports an evaluation error that a page in the middle of a
// navigation gives; polling tries again.
func transient(err error) bool {
	m := err.Error()
	return strings.Contains(m, "context was destroyed") || strings.Contains(m, "Cannot find context") ||
		strings.Contains(m, "Inspected target navigated")
}

const visibleJS = `(e => !!e && e.getClientRects().length > 0 && getComputedStyle(e).visibility !== "hidden")`

func (x *runner) waitVisible(ctx context.Context, selector string) error {
	return x.poll(ctx, fmt.Sprintf(`%s(document.querySelector(%s))`, visibleJS, js(selector)), "no visible "+selector)
}

func (x *runner) click(ctx context.Context, selector string) error {
	if err := x.waitVisible(ctx, selector); err != nil {
		return err
	}
	if err := x.nextFrame(ctx); err != nil {
		return err
	}
	v, err := x.eval(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); if (!e) return []; e.scrollIntoView({block: "center", inline: "center"}); const b = e.getBoundingClientRect(); return [b.x + b.width / 2, b.y + b.height / 2] })()`, js(selector)), false)
	if err != nil {
		return err
	}
	xy, _ := v.([]any)
	if len(xy) != 2 {
		return fmt.Errorf("no %s on the page", selector)
	}
	for _, t := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		if err := x.c.call(ctx, x.page, "Input.dispatchMouseEvent", map[string]any{"type": t, "x": xy[0], "y": xy[1], "button": "left", "clickCount": 1}, nil); err != nil {
			return err
		}
	}
	return nil
}

// fill focuses the field, selects what it holds and types v over it, the
// way a person does, so frameworks see real input events. Errors never
// quote v: it may come from a secret. A value from the environment (secret)
// is typed only while the page is on an origin the run may open.
func (x *runner) fill(ctx context.Context, selector, v string, secret bool) error {
	if err := x.waitVisible(ctx, selector); err != nil {
		return err
	}
	ok, err := x.eval(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); if (!e) return false; e.scrollIntoView({block: "center"}); e.focus(); if (e.select) e.select(); return document.activeElement === e })()`, js(selector)), false)
	if err != nil {
		return err
	}
	if b, _ := ok.(bool); !b {
		return fmt.Errorf("%s could not take the keyboard focus", selector)
	}
	if secret {
		if err = x.onAllowedOrigin(ctx); err != nil {
			return err
		}
	}
	if v == "" {
		if err = x.c.call(ctx, x.page, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "Delete", "code": "Delete", "windowsVirtualKeyCode": 46}, nil); err != nil {
			return err
		}
		if err = x.c.call(ctx, x.page, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Delete", "code": "Delete", "windowsVirtualKeyCode": 46}, nil); err != nil {
			return err
		}
	} else if err = x.c.call(ctx, x.page, "Input.insertText", map[string]string{"text": v}, nil); err != nil {
		return err
	}
	same, err := x.eval(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); return !e || !("value" in e) || e.value === %s })()`, js(selector), js(v)), false)
	if err != nil {
		return err
	}
	if b, _ := same.(bool); !b {
		return fmt.Errorf("typed into %s, but it holds something else afterwards", selector)
	}
	return nil
}

// onAllowedOrigin fails unless the page is on the target's origin or one
// that --allow-origin names. goto checks the URL it opens, but a redirect, a
// link or a script can take the page anywhere, so a fill step that types a
// value from the environment checks again just before typing.
func (x *runner) onAllowedOrigin(ctx context.Context) error {
	v, err := x.eval(ctx, "location.href", false)
	if err != nil {
		return err
	}
	href, _ := v.(string)
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("the page is not on an http or https origin, so the value from the environment was not typed")
	}
	o := Origin(u)
	if o == Origin(x.target) || slices.Contains(x.o.AllowOrigins, o) {
		return nil
	}
	return fmt.Errorf("the page is on %s, which is not the target's origin or an --allow-origin, so the value from the environment was not typed", o)
}

func (x *runner) expect(ctx context.Context, e Expect) error {
	expr := fmt.Sprintf(`(() => { const sel = %s, text = %s, vis = %s;
  if (sel) { const els = [...document.querySelectorAll(sel)].filter(vis); return text ? els.some(e => (e.innerText || e.textContent || "").includes(text)) : els.length > 0 }
  return ((document.body && document.body.innerText) || "").includes(text) })()`, js(e.Selector), js(e.Text), visibleJS)
	what := strings.TrimSpace(e.Selector + " " + quoteIf(e.Text))
	if e.Absent {
		return x.poll(ctx, "!"+expr, what+" is still on the page")
	}
	return x.poll(ctx, expr, what+" never appeared")
}

func (x *runner) screenshot(ctx context.Context, name string) error {
	if err := x.nextFrame(ctx); err != nil {
		return err
	}
	var r struct {
		Data string `json:"data"`
	}
	if err := x.c.call(ctx, x.page, "Page.captureScreenshot", map[string]any{"format": "png"}, &r); err != nil {
		return err
	}
	b, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return err
	}
	return x.st.write(name, b)
}

// nextFrame waits until the page has rendered two more frames.
func (x *runner) nextFrame(ctx context.Context) error {
	_, err := x.eval(ctx, "new Promise(done => requestAnimationFrame(() => requestAnimationFrame(() => done(true))))", true)
	return err
}

// scriptEnv is what a script step sees of the environment: enough to run
// node, bun or python, and the session. The OpenBase API key and every other
// variable stay out, so a script can't send them anywhere.
var scriptEnv = []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TERM", "SYSTEMROOT", "PLAYWRIGHT_BROWSERS_PATH", "NODE_PATH"}

// maxScriptLog caps a script step's saved output.
const maxScriptLog = 1 << 20

// script runs a local program against the session. It gets the CDP URL, the
// target and a folder of its own (OPENBASE_PROOF_DIR) for files it wants to
// attach. When the program exits, everything left in its process group is
// killed, and the folder's files and the program's output are read into the
// proof once; the folder itself is never published, so a process that
// outlives the step can't change what the scan saw.
func (x *runner) script(ctx context.Context, i int, s *Script) ([]string, error) {
	dir := fmt.Sprintf("scripts/step-%02d", i+1)
	work, err := os.MkdirTemp("", "openbase-verify-script-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	logFile, err := os.CreateTemp("", "openbase-verify-log-")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = logFile.Close()
		_ = os.Remove(logFile.Name())
	}()
	if !x.o.AllowScripts {
		return nil, errors.New("script steps run only with --allow-scripts")
	}
	prog, err := safeexec.OptIn(s.Run[0], "--allow-scripts")
	if err != nil {
		return nil, err
	}
	cmd := prog.Command(ctx, s.Run[1:]...) // argv, no shell
	cmd.Dir = filepath.Dir(x.o.CheckPath)
	for _, k := range scriptEnv {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "OPENBASE_CDP_URL="+x.cdpURL, "OPENBASE_TARGET_URL="+x.target.String(), "OPENBASE_PROOF_DIR="+work)
	// A file, not a pipe: the step ends when the program exits, even if a
	// child it started still holds the output open.
	cmd.Stdout, cmd.Stderr = logFile, logFile
	ownGroup(cmd)
	err = cmd.Run()
	killGroup(cmd)
	log := dir + ".log"
	out, rerr := x.readLog(logFile)
	if rerr != nil {
		return nil, rerr
	}
	if werr := x.st.write(log, []byte(out)); werr != nil {
		return nil, werr
	}
	files := []string{log}
	adopted, aerr := x.st.adopt(work, dir)
	files = append(files, adopted...)
	if aerr != nil {
		return files, aerr
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return files, fmt.Errorf("the script exited with status %d (see %s)", ee.ExitCode(), log)
		}
		return files, fmt.Errorf("the script did not run: %w", err)
	}
	return files, nil
}

// readLog reads a script's output, redacted, up to maxScriptLog bytes. A cut
// never ends with the start of a known secret.
func (x *runner) readLog(f *os.File) (string, error) {
	b, err := io.ReadAll(io.NewSectionReader(f, 0, maxScriptLog+1))
	if err != nil {
		return "", err
	}
	if len(b) <= maxScriptLog {
		return x.s.text(string(b)), nil
	}
	text := truncate(string(b), maxScriptLog)
	text = x.s.trimPartial(strings.TrimSuffix(text, "..."))
	return x.s.text(text) + "\n[output cut at " + strconv.Itoa(maxScriptLog) + " bytes]\n", nil
}

// exportRecording saves the session's recorded events. They upload as the
// session ends, so it waits a little for them.
func (x *runner) exportRecording(ctx context.Context, id string) error {
	deadline := time.Now().Add(20 * time.Second)
	for {
		var events []any
		code, err := x.api(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/recording", nil, &events)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("HTTP %d", code)
		}
		if len(events) > 0 {
			return x.st.writeJSON("recording.json", events, x.s)
		}
		if time.Now().After(deadline) {
			return errors.New("the session has no recorded events")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
