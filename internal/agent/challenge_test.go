// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Pages with each vendor's challenge markup. The vendors' own frames do
// not load (the browser resolves no other host); the detector reads the
// DOM, which is what a real challenge leaves either way.
var challengePages = map[string]string{
	"/plain": `<title>Shop</title><h1>Black Friday</h1><iframe src="https://www.youtube.com/embed/x" width=300 height=200></iframe>`,
	"/cf": `<title>Just a moment...</title><div class="main-content"><div id="challenge-stage">Verifying you are human</div></div>
<script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script>`,
	"/turnstile": `<form><div class="cf-turnstile" data-sitekey="0x4AAAAAAAkey" data-callback="onTs" style="width:300px;height:65px"></div>
<input type="hidden" name="cf-turnstile-response"></form><script>window.got = ""; function onTs(t) { window.got = t; }</script>`,
	"/recaptcha": `<form><div class="g-recaptcha" data-sitekey="6Lsite" data-callback="onRc"><iframe src="https://www.google.com/recaptcha/api2/anchor?ar=1&k=6Lsite&co=x" width=304 height=78></iframe>
<textarea id="g-recaptcha-response" name="g-recaptcha-response" style="display:none"></textarea></div></form><script>window.got = ""; function onRc(t) { window.got = t; }</script>`,
	"/recaptcha-open": `<iframe src="https://www.google.com/recaptcha/api2/anchor?k=6Lsite" width=304 height=78></iframe>
<iframe src="https://www.google.com/recaptcha/api2/bframe?hl=en&k=6Lsite" style="width:400px;height:580px"></iframe>`,
	"/recaptcha-v3": `<div class="grecaptcha-badge"><iframe src="https://www.google.com/recaptcha/api2/anchor?k=6Lv3&size=invisible" width=256 height=60></iframe></div>`,
	"/hcaptcha": `<div class="h-captcha" data-sitekey="10000000-ffff" data-callback="onHc"><iframe src="https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html#frame=checkbox&id=0&sitekey=10000000-ffff" width=303 height=78></iframe>
<textarea name="h-captcha-response" style="display:none"></textarea></div><script>window.got = ""; function onHc(t) { window.got = t; }</script>`,
	"/datadome":   `<title>example.com</title><iframe src="https://geo.captcha-delivery.com/captcha/?initialCid=x&hash=y" width=100% height=500></iframe>`,
	"/perimeterx": `<title>Access to this page has been denied</title><div id="px-captcha-wrapper"><div id="px-captcha" style="width:310px;height:100px"></div></div>`,
}

func chromiumForTest(t *testing.T) string {
	if p := os.Getenv("OPENBASE_TEST_CHROMIUM"); p != "" {
		return p
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "headless_shell"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if m, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".cache/ms-playwright/chromium_headless_shell-*/chrome-*/headless_shell")); len(m) > 0 {
		sort.Strings(m)
		return m[len(m)-1]
	}
	t.Skip("no Chromium to run the challenge detector in (set OPENBASE_TEST_CHROMIUM)")
	return ""
}

func startTestChromium(t *testing.T, extra ...string) string {
	bin := chromiumForTest(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	args := []string{"--headless", "--no-sandbox", "--disable-gpu", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", port), "--user-data-dir=" + t.TempDir(),
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"}
	cmd := exec.Command(bin, append(append(args, extra...), "about:blank")...) //nolint:gosec // test binary
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Skipf("Chromium did not start: %v", err)
	}
	var werr error
	exited := make(chan struct{})
	go func() { werr = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-exited:
			// The host's Chromium cannot run here (a launcher stub, a
			// missing library): nothing about the detector is tested.
			t.Skipf("%s exited before answering (%v): %.500s", bin, werr, stderr.String())
		default:
		}
		resp, err := http.Get(base + "/json/version") //nolint:gosec,noctx // loopback test browser
		if err != nil {
			continue
		}
		var v browserVersion
		err = json.NewDecoder(resp.Body).Decode(&v)
		_ = resp.Body.Close()
		if err == nil && v.Endpoint != "" {
			return v.Endpoint
		}
	}
	t.Fatal("Chromium never answered")
	return ""
}

func TestChallengeDetector(t *testing.T) {
	endpoint := startTestChromium(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, ok := challengePages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=utf-8></head><body>" + page + "</body></html>"))
	}))
	defer site.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	c := newChallenges(nil, endpoint)
	m, err := c.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var created struct{ TargetID string }
	if err := m.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		t.Fatal(err)
	}
	s, err := c.session(ctx, m, created.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	open := func(path string) {
		t.Helper()
		if err := m.call(ctx, s, "Page.navigate", map[string]any{"url": site.URL + path}, nil); err != nil {
			t.Fatal(err)
		}
		for range 100 {
			var r struct{ Result struct{ Value string } }
			if m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": "location.pathname + ' ' + document.readyState", "returnByValue": true}, &r) == nil && r.Result.Value == path+" complete" {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s never loaded", path)
	}
	find := func(path string) []contract.Challenge {
		t.Helper()
		open(path)
		list, err := c.detect(ctx, false, false)
		if err != nil {
			t.Fatal(err)
		}
		var mine []contract.Challenge
		for _, x := range list {
			if x.TargetID == created.TargetID {
				mine = append(mine, x)
			}
		}
		return mine
	}
	for _, want := range []struct {
		path, vendor, kind, siteKey string
		box                         bool
	}{
		{"/cf", contract.ChallengeCloudflare, contract.ChallengeInterstitial, "", true},
		{"/turnstile", contract.ChallengeCloudflare, contract.ChallengeWidget, "0x4AAAAAAAkey", true},
		{"/recaptcha", contract.ChallengeRecaptcha, contract.ChallengeWidget, "6Lsite", true},
		{"/recaptcha-open", contract.ChallengeRecaptcha, contract.ChallengePuzzle, "6Lsite", true},
		{"/recaptcha-v3", contract.ChallengeRecaptcha, contract.ChallengeInvisible, "6Lv3", false},
		{"/hcaptcha", contract.ChallengeHCaptcha, contract.ChallengeWidget, "10000000-ffff", true},
		{"/datadome", contract.ChallengeDataDome, contract.ChallengePuzzle, "", true},
		{"/perimeterx", contract.ChallengePerimeterX, contract.ChallengeInterstitial, "", true},
	} {
		got := find(want.path)
		if len(got) != 1 {
			t.Errorf("%s: found %+v, want one %s %s", want.path, got, want.vendor, want.kind)
			continue
		}
		g := got[0]
		if g.Vendor != want.vendor || g.Kind != want.kind || g.SiteKey != want.siteKey || (g.Box != nil) != want.box || !strings.HasPrefix(g.ID, "chl_") {
			t.Errorf("%s: got %+v", want.path, g)
		}
	}
	if got := find("/plain"); len(got) != 0 {
		t.Errorf("a page with no challenge reported %+v", got)
	}
	// The same challenge keeps its ID between checks.
	a, b := find("/recaptcha"), find("/recaptcha")
	if len(a) != 1 || len(b) != 1 || a[0].ID != b[0].ID {
		t.Errorf("IDs changed between checks: %v %v", a, b)
	}

	// The page's scripts cannot see the detector's world.
	open("/recaptcha")
	var r struct{ Result struct{ Value bool } }
	if err := m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": "Object.keys(window).some(k => k.includes('openbase'))", "returnByValue": true}, &r); err != nil || r.Result.Value {
		t.Errorf("the detector left a trace in the page: %v %v", r.Result.Value, err)
	}
}

func TestChallengeUpdate(t *testing.T) {
	c := newChallenges(nil, "")
	x := contract.Challenge{ID: "chl_1", Screenshot: "abc"}
	y := contract.Challenge{ID: "chl_2"}
	d, r := c.update([]contract.Challenge{x, y})
	if len(d) != 2 || len(r) != 0 {
		t.Fatalf("first check: %v %v", d, r)
	}
	d, r = c.update([]contract.Challenge{y})
	if len(d) != 0 || len(r) != 1 || r[0].ID != "chl_1" || r[0].Screenshot != "" {
		t.Fatalf("second check: %v %v", d, r)
	}
}
