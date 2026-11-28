// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func sample() (*Report, []Step) {
	steps := []Step{
		{ID: "server", Title: "Reached OpenBase", OK: true, DurationMS: 3.21},
		{ID: "session", Title: "Started browser session", OK: true, DurationMS: 812.4},
		{ID: "cdp", Title: "Connected over CDP", OK: true, DurationMS: 1530},
	}
	return &Report{Server: "http://127.0.0.1:8080", OK: true, Steps: steps, BrowserReadyMS: 2345.6, TotalMS: 3001}, steps
}

func render(r Renderer, rep *Report, steps []Step) {
	for _, s := range steps {
		r.Begin("Doing " + s.ID)
		r.End(s)
	}
	_ = r.Done(rep)
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		400 * time.Microsecond:  "0.4 ms",
		9940 * time.Microsecond: "9.9 ms",
		77 * time.Millisecond:   "77 ms",
		1300 * time.Millisecond: "1.30 s",
		62 * time.Second:        "62.00 s",
	} {
		if got := FormatDuration(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestPlainRenderer(t *testing.T) {
	var b bytes.Buffer
	rep, steps := sample()
	render(NewRenderer(&b, false, false, false), rep, steps)
	want := "[  OK  ] Reached OpenBase (3.2 ms)\n" +
		"[  OK  ] Started browser session (812 ms)\n" +
		"[  OK  ] Connected over CDP (1.53 s)\n" +
		"Browser ready in 2.35 s. All steps done in 3.00 s.\n"
	if b.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestTTYRenderer(t *testing.T) {
	var b bytes.Buffer
	rep, steps := sample()
	render(NewRenderer(&b, false, true, false), rep, steps)
	out := b.String()
	// Each running line is replaced in place by its finished line.
	if !strings.HasPrefix(out, "[  ..  ] Doing server\r\x1b[2K[  OK  ] Reached OpenBase (3.2 ms)\n[  ..  ] Doing session\r\x1b[2K") {
		t.Fatalf("unexpected live output %q", out)
	}
	if strings.Count(out, "\r\x1b[2K") != len(steps) || !strings.HasSuffix(out, "All steps done in 3.00 s.\n") {
		t.Fatalf("unexpected live output %q", out)
	}
	b.Reset()
	render(NewRenderer(&b, false, true, true), rep, steps[:1])
	if !strings.Contains(b.String(), "[ \x1b[32m OK \x1b[0m ]") {
		t.Fatalf("no colour in %q", b.String())
	}
}

func TestFailureLine(t *testing.T) {
	var b bytes.Buffer
	s := Step{ID: "session", Title: "Creating a browser session", DurationMS: 20, Error: "HTTP 429: too many sessions"}
	rep := &Report{Steps: []Step{s}, TotalMS: 25}
	render(NewRenderer(&b, false, false, false), rep, rep.Steps)
	want := "[ FAIL ] Creating a browser session: HTTP 429: too many sessions (after 20 ms)\nFailed after 25 ms.\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
	if oneLine("a\n  b\tc ") != "a b c" {
		t.Fatal("oneLine")
	}
}

func TestJSONRenderer(t *testing.T) {
	var b bytes.Buffer
	rep, steps := sample()
	rep.Host = Host{OS: "linux", Arch: "amd64", CPUs: 4}
	render(NewRenderer(&b, true, true, true), rep, steps)
	var got map[string]any
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatalf("%v in %s", err, b.String())
	}
	for _, k := range []string{"server", "cliVersion", "startedAt", "host", "ok", "steps", "browserReadyMs", "totalMs"} {
		if _, ok := got[k]; !ok {
			t.Errorf("no %q in %s", k, b.String())
		}
	}
	list := got["steps"].([]any)
	if len(list) != len(steps) {
		t.Fatalf("%d steps", len(list))
	}
	first := list[0].(map[string]any)
	if len(first) != 4 || first["id"] != "server" || first["ok"] != true || first["durationMs"] != 3.21 || first["title"] != "Reached OpenBase" {
		t.Fatalf("step shape %v", first)
	}
	host := got["host"].(map[string]any)
	if host["os"] != "linux" || host["cpus"] != float64(4) {
		t.Fatalf("host %v", host)
	}
}

func TestFixture(t *testing.T) {
	if code, page := fixture("GET", FixtureOrigin+"/", ""); code != 200 || !strings.Contains(page, `id="send"`) {
		t.Fatalf("form page %d", code)
	}
	code, page := fixture("POST", FixtureOrigin+"/request", "name=%3Cb%3EAda&email=a%40b.test")
	if code != 200 || !strings.Contains(page, "Request sent for &lt;b&gt;Ada &lt;a@b.test&gt;.") {
		t.Fatalf("result page %d %s", code, page)
	}
	for _, u := range []string{FixtureOrigin + "/other", "http://example.com/", "http://openbase-demo.test.evil.example/", "https://openbase-demo.test/", "http://openbase-demo.test:8080/", "::"} {
		if code, _ := fixture("GET", u, ""); code != 404 {
			t.Fatalf("%s: %d, want 404", u, code)
		}
	}
	// Form encoding round-trips as the browser sends it.
	code, page = fixture("POST", FixtureOrigin+"/request", "name=Jos%C3%A9+%26+Co&email=a%2Bb%40c.test")
	if code != 200 || !strings.Contains(page, "Request sent for José &amp; Co &lt;a+b@c.test&gt;.") {
		t.Fatalf("encoded form %s", page)
	}
	if got := post("x", []struct {
		Bytes string `json:"bytes"`
	}{{"YT0x"}, {"JmI9Mg=="}}); got != "a=1&b=2" {
		t.Fatalf("post entries %q", got)
	}
}

func TestErrorsHideTokens(t *testing.T) {
	const token = "sk_live_0123456789"
	for _, in := range []string{
		"failed to WebSocket dial: Get \"http://127.0.0.1:1/devtools/browser/x?signingKey=" + token + "\": dial tcp: refused",
		"ws://h/connect?a=1&signingKey=" + token + "&b=2",
		"wss://h/?token=" + token + "\n next line",
	} {
		got := oneLine(in)
		if strings.Contains(got, token) || !strings.Contains(got, "REDACTED") || strings.Contains(got, "\n") {
			t.Errorf("%q leaks or wraps: %q", in, got)
		}
	}
	if got := oneLine("plain error, no URL"); got != "plain error, no URL" {
		t.Errorf("changed %q", got)
	}
}

func TestDialErrorHidesToken(t *testing.T) {
	const token = "sk_live_0123456789"
	_, err := dial(t.Context(), "ws://127.0.0.1:1/devtools/browser/x?signingKey="+token)
	if err == nil {
		t.Fatal("dial to a closed port succeeded")
	}
	if got := oneLine(err.Error()); strings.Contains(got, token) {
		t.Fatalf("token in %q", got)
	}
}
