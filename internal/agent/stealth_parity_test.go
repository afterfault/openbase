// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// parityPage reports what a page can observe of a browser driven through
// DevTools: which of its own functions run when it logs values, whether
// console.table is much slower than console.log, and whether a service
// worker installs and answers. It posts the answers to /result.
const parityPage = `<!doctype html><title>parity</title><script>
const values = {
  error(l) { const e = new Error("m"); for (const k of ["name", "message", "stack"]) Object.defineProperty(e, k, {get() { l(k); return "V"; }}); return e; },
  hookedError() { return new Error("m"); },
  object(l) { return {get a() { l("a"); return 1; }, toString() { l("toString"); return "S"; }, get [Symbol.toStringTag]() { l("tag"); return "T"; }}; },
  date(l) { const d = new Date(); d.toString = () => { l("toString"); return ""; }; return d; },
  regexp(l) { const r = /a/; r.toString = () => { l("toString"); return ""; }; return r; },
  func(l) { const f = function () {}; f.toString = () => { l("toString"); return ""; }; return f; },
  proxy(l) { return new Proxy({}, {get(t, k) { l("get " + String(k)); }, ownKeys() { l("ownKeys"); return []; }}); },
};
const wraps = {alone: (v) => [v], inObject: (v) => [{v}], inArray: (v) => [[v]], formatted: (v) => ["%s", v], formattedObject: (v) => ["%o", v], second: (v) => ["a", v]};
async function run() {
  const out = {};
  for (const k in values) for (const w in wraps) for (const m of ["log", "dir", "table", "error", "trace", "group", "assert"]) {
    const seen = []; let on = false;
    const l = (n) => { if (on) seen.push(n); };
    const args = wraps[w](values[k](l));
    if (m === "assert") args.unshift(false);
    Error.prepareStackTrace = () => { l("prepareStackTrace"); return ""; };
    const hook = Error.prepareStackTrace;
    on = true;
    try { console[m](...args); } catch (e) { seen.push("throws"); }
    on = false;
    if (Error.prepareStackTrace !== hook) seen.push("hook lost");
    delete Error.prepareStackTrace;
    out[k + " " + w + " " + m] = seen.join(",");
  }
  const row = {}; for (let i = 0; i < 500; i++) row[i] = String(i);
  const big = Array(50).fill(row);
  const time = (f) => { const t = performance.now(); for (let i = 0; i < 10; i++) f(); return performance.now() - t; };
  time(() => console.log(big));
  // The ratio devtools detectors use: a table ten times slower than a log.
  out["table is slow"] = time(() => console.table(big)) > 10 * Math.max(time(() => console.log(big)), 1);
  out["service worker"] = await Promise.race([
    (async () => {
      await navigator.serviceWorker.register("/sw.js");
      const r = await navigator.serviceWorker.ready;
      return await new Promise((ok) => {
        navigator.serviceWorker.onmessage = (e) => ok(e.data.ua === navigator.userAgent && e.data.platform === navigator.platform ? "same identity" : JSON.stringify(e.data));
        r.active.postMessage("");
      });
    })(),
    new Promise((ok) => setTimeout(() => ok("never ready"), 8000)),
  ]);
  return out;
}
run().catch((e) => ({failed: String(e)})).then((o) => fetch("/result", {method: "POST", body: JSON.stringify(o)}));
</script>`

// parityServer serves parityPage and hands over the result posted to it.
func parityServer(t *testing.T) (string, chan map[string]any) {
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, parityPage)
		case "/sw.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `const first = {ua: navigator.userAgent, platform: navigator.platform}; self.onmessage = (e) => e.source.postMessage(first);`)
		case "/result":
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			select {
			case got <- m:
			default:
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func parityResult(t *testing.T, which string, got chan map[string]any) map[string]any {
	select {
	case m := <-got:
		return m
	case <-time.After(45 * time.Second):
		t.Fatalf("the page in %s reported nothing", which)
		return nil
	}
}

// A page in a stealth session with a DevTools client listening observes
// what the same page does in the same Chromium started by hand, with no
// DevTools at all: its functions run as often when it logs values, tables
// are as quick, and service workers install with the page's identity.
func TestStealthParityWithOrdinaryChromium(t *testing.T) {
	bin := chromiumForTest(t)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	ua, err := stealthUserAgent(ctx, bin)
	if err != nil {
		t.Skipf("Chromium version unreadable: %v", err)
	}
	endpoint := startTestChromium(t, "--user-agent="+ua)

	url, got := parityServer(t)
	dir, err := os.MkdirTemp("", "openbase-ordinary-")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--user-data-dir="+dir, url) //nolint:gosec // test binary
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = os.RemoveAll(dir) })
	ordinary := parityResult(t, "an ordinary Chromium", got)

	resp, err := http.Get("http://" + strings.SplitN(strings.TrimPrefix(endpoint, "ws://"), "/", 2)[0] + "/json/version") //nolint:gosec,noctx // loopback test browser
	if err != nil {
		t.Fatal(err)
	}
	var v browserVersion
	err = json.NewDecoder(resp.Body).Decode(&v)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyChromeBrand(ctx, endpoint, v, identityScript("en-US")); err != nil {
		t.Fatal(err)
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(64 << 20)
	defer conn.CloseNow() //nolint:errcheck // test
	mux := &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: func(string, string, json.RawMessage) {}}
	go func() { _ = mux.read(ctx) }()
	var target struct{ TargetID string }
	if err := mux.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		t.Fatal(err)
	}
	var session struct{ SessionID string }
	if err := mux.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &session); err != nil {
		t.Fatal(err)
	}
	// What Playwright and Puppeteer do on every page.
	if err := mux.call(ctx, session.SessionID, "Runtime.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	url, got = parityServer(t)
	if err := mux.call(ctx, session.SessionID, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		t.Fatal(err)
	}
	stealth := parityResult(t, "a stealth session", got)

	if len(ordinary) < 200 || ordinary["service worker"] != "same identity" {
		t.Fatalf("the ordinary Chromium reported %d answers, service worker %v", len(ordinary), ordinary["service worker"])
	}
	keys := make([]string, 0, len(ordinary))
	for k := range ordinary {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		// One known difference: when a %s conversion throws out of the
		// console call, the identity script formats the error's stack to take
		// its own frames out, so the page's prepareStackTrace runs early.
		if s, _ := stealth[k].(string); strings.HasSuffix(s, ",prepareStackTrace,throws") {
			stealth[k] = strings.Replace(s, "prepareStackTrace,", "", 1)
		}
		if stealth[k] != ordinary[k] {
			t.Errorf("%s: %v in a stealth session, %v in an ordinary Chromium", k, stealth[k], ordinary[k])
		}
	}
}
