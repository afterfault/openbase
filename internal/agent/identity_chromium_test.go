// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// identityFacts reads what a fingerprinting script compares between the
// page, its frames and its workers.
const identityFacts = `function identityRan() {
  try { return Function.prototype.toString.call(Symbol.for("TAG")) === "TAG"; } catch (e) { return false; }
}
function facts(kind) {
  var o = {kind: kind, wrapped: identityRan(), platform: navigator.platform, ua: navigator.userAgent, cores: navigator.hardwareConcurrency,
    uaPlatform: navigator.userAgentData ? navigator.userAgentData.platform : ""};
  try {
    var c = typeof OffscreenCanvas !== "undefined" ? new OffscreenCanvas(1, 1) : document.createElement("canvas");
    var gl = c.getContext("webgl");
    if (gl) {
      var info = gl.getExtension("WEBGL_debug_renderer_info");
      o.renderer = info ? gl.getParameter(info.UNMASKED_RENDERER_WEBGL) : "no debug renderer info";
      o.vendor = info ? gl.getParameter(info.UNMASKED_VENDOR_WEBGL) : "";
      o.maxTexture = gl.getParameter(gl.MAX_TEXTURE_SIZE);
      o.astc = (gl.getSupportedExtensions() || []).indexOf("WEBGL_compressed_texture_astc") >= 0 || gl.getExtension("WEBGL_compressed_texture_astc") !== null;
      o.native = Function.prototype.toString.call(Object.getPrototypeOf(gl).getParameter);
      try { Object.getPrototypeOf(gl).getParameter.call({}, 1); } catch (e) { o.stack = String(e.stack); }
    } else {
      o.glError = "no webgl";
    }
  } catch (e) {
    o.glError = String(e);
  }
  if (typeof speechSynthesis !== "undefined") {
    var v = speechSynthesis.getVoices();
    o.voices = v.length;
    o.voice0 = v.length ? v[0].name + "|" + v[0].lang + "|" + v[0]["default"] : "";
  }
  return o;
}`

// identityPage is a page with a same-origin (srcdoc) frame, a cross-site
// frame (other), a dedicated worker and a shared worker, which reports
// what each of them reads in window.result.
func identityPage(self, other string) string {
	return `<!doctype html><meta charset=utf-8><script src="` + self + `/facts.js"></script>
<iframe srcdoc='<script src="` + self + `/facts.js"></script><script>parent.postMessage(facts("srcdoc"), "*")</script>'></iframe>
<iframe src="` + other + `/frame"></iframe>
<script>
var got = {main: facts("main")};
function note(f) { got[f.kind] = f; if (Object.keys(got).length === 5) window.result = got; }
addEventListener("message", function (e) { note(e.data); });
new Worker("/worker.js").onmessage = function (e) { note(e.data); };
var sw = new SharedWorker("/shared.js");
sw.port.onmessage = function (e) { note(e.data); };
sw.port.start();
</script>`
}

// A stealth session's page, frames and workers report one Chrome on
// Windows: the same platform, user agent, cores and GPU, the GPU's own
// extensions, Windows voices, native-looking functions and no trace of
// the identity script, on the first page and after a cross-site navigation.
func TestStealthIdentityInChromium(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	ua, err := stealthUserAgent(ctx, chromiumForTest(t))
	if err != nil {
		t.Skipf("Chromium version unreadable: %v", err)
	}
	endpoint := startTestChromium(t, "--user-agent="+ua, "--enable-unsafe-swiftshader",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost")
	base := "http://" + strings.SplitN(strings.TrimPrefix(endpoint, "ws://"), "/", 2)[0]
	resp, err := http.Get(base + "/json/version") //nolint:gosec,noctx // loopback test browser
	if err != nil {
		t.Fatal(err)
	}
	var v browserVersion
	err = json.NewDecoder(resp.Body).Decode(&v)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	script := identityScript("de-DE")
	tag := regexp.MustCompile(`sourceURL=([0-9a-f]+)`).FindStringSubmatch(script)[1]
	if err := applyChromeBrand(ctx, endpoint, v, script); err != nil {
		t.Fatal(err)
	}

	// Two sites: 127.0.0.1 and localhost, so the cross-site frame and the
	// second page load in processes of their own.
	l1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := "http://127.0.0.1:" + fmt.Sprint(l1.Addr().(*net.TCPAddr).Port)
	b := "http://localhost:" + fmt.Sprint(l2.Addr().(*net.TCPAddr).Port)
	var served sync.Map
	handler := func(self, other string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			served.Store(self+r.URL.Path, true)
			switch r.URL.Path {
			case "/facts.js":
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = fmt.Fprint(w, strings.ReplaceAll(identityFacts, "TAG", tag))
			case "/worker.js":
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = fmt.Fprint(w, `importScripts("/facts.js"); postMessage(facts("worker"));`)
			case "/shared.js":
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = fmt.Fprint(w, `importScripts("/facts.js"); onconnect = function (e) { e.ports[0].postMessage(facts("shared")); };`)
			case "/frame":
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, `<!doctype html><script src="`+self+`/facts.js"></script><script>try { parent.postMessage(facts("cross"), "*") } catch (e) { parent.postMessage({kind: "crossError", error: String(e && e.stack || e)}, "*") }</script>`)
			case "/":
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, identityPage(self, other))
			default:
				http.NotFound(w, r)
			}
		})
	}
	s1 := &httptest.Server{Listener: l1, Config: &http.Server{Handler: handler(a, b), ReadHeaderTimeout: 5 * time.Second}}
	s2 := &httptest.Server{Listener: l2, Config: &http.Server{Handler: handler(b, a), ReadHeaderTimeout: 5 * time.Second}}
	s1.Start()
	s2.Start()
	defer s1.Close()
	defer s2.Close()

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
	type fact struct {
		Kind, Platform, UA, UAPlatform, Renderer, Vendor, Native, Stack, GLError, Voice0 string
		Cores, MaxTexture, Voices                                                        int
		Astc, Wrapped                                                                    bool
	}
	check := func(url string) {
		t.Helper()
		if err := m.call(ctx, s, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
			t.Fatal(err)
		}
		var got map[string]fact
		last := ""
		for range 200 {
			var r struct{ Result struct{ Value string } }
			if m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": "location.origin + ' ' + JSON.stringify(window.result || null)", "returnByValue": true}, &r) == nil {
				last = r.Result.Value
				if o, js, _ := strings.Cut(r.Result.Value, " "); o == url && js != "null" {
					if err := json.Unmarshal([]byte(js), &got); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		if len(got) != 5 {
			var partial struct{ Result struct{ Value string } }
			_ = m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": "JSON.stringify([Object.keys(got || {}), got.crossError, [...document.querySelectorAll('iframe')].map(f => f.src + ' ' + (f.contentDocument ? 'same' : 'cross'))])", "returnByValue": true}, &partial)
			var targets struct{ TargetInfos []map[string]any }
			_ = m.call(ctx, "", "Target.getTargets", nil, &targets)
			var paths []string
			served.Range(func(k, _ any) bool { paths = append(paths, k.(string)); return true })
			t.Fatalf("%s: only %d of 5 contexts reported: %+v (last %q, reported %q, targets %v, served %v)", url, len(got), got, last, partial.Result.Value, targets.TargetInfos, paths)
		}
		main := got["main"]
		if main.GLError != "" {
			t.Fatalf("%s: no WebGL in the page: %s", url, main.GLError)
		}
		for kind, f := range got {
			if !f.Wrapped {
				t.Errorf("%s %s: the identity script did not run", url, kind)
			}
			if f.Platform != windowsNavigatorPlatform || f.UA != ua || f.UAPlatform != "Windows" {
				t.Errorf("%s %s: platform %q, user agent %q, UA-CH platform %q; want %q, %q, Windows", url, kind, f.Platform, f.UA, f.UAPlatform, windowsNavigatorPlatform, ua)
			}
			if f.Cores != main.Cores || f.Cores > desktopCores || f.Cores < 1 {
				t.Errorf("%s %s: %d cores, the page %d", url, kind, f.Cores, main.Cores)
			}
			if f.GLError != "" {
				t.Errorf("%s %s: %s", url, kind, f.GLError)
				continue
			}
			if f.Renderer != windowsGPU.Renderer || f.Vendor != windowsGPU.Vendor || f.MaxTexture < 4096 || f.MaxTexture > 16384 || f.Astc {
				t.Errorf("%s %s: GPU %q %q, max texture %d, ASTC %v", url, kind, f.Vendor, f.Renderer, f.MaxTexture, f.Astc)
			}
			if !strings.Contains(f.Native, "[native code]") || strings.Contains(f.Native, "cfg") {
				t.Errorf("%s %s: getParameter reads %q", url, kind, f.Native)
			}
			if f.Stack == "" || strings.Contains(f.Stack, tag) {
				t.Errorf("%s %s: the error's stack %q shows the identity script", url, kind, f.Stack)
			}
			if kind != "worker" && kind != "shared" && (f.Voices == 0 || !strings.HasPrefix(f.Voice0, "Microsoft Hedda - German (Germany)|de-DE|true")) {
				t.Errorf("%s %s: %d voices, first %q", url, kind, f.Voices, f.Voice0)
			}
		}
	}
	check(a)
	// A cross-site navigation moves the page to a new renderer process.
	check(b)

	// A page opened later, as a client opens a new tab, keeps the identity
	// over cross-site navigations both ways.
	first := s
	for range 2 {
		if err := m.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
			t.Fatal(err)
		}
		if s, err = c.session(ctx, m, created.TargetID); err != nil {
			t.Fatal(err)
		}
		check(a)
		check(b)
		check(a)
	}
	s = first

	// With the Runtime domain on, as a CDP client has it, logging an error
	// does not format its stack, and reads its name as often as without one.
	if err := m.call(ctx, s, "Runtime.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	var r struct{ Result struct{ Value string } }
	probe := `(() => {
		let reads = 0;
		const prev = Error.prepareStackTrace;
		Error.prepareStackTrace = (e, frames) => { reads++; return "x"; };
		const e = new Error("probe");
		Object.defineProperty(e, "name", { get() { reads++; return "Error"; } });
		console.log(e);
		console.error("context", e);
		console.debug(e);
		console.dir(e);
		console.warn(new TypeError("t"), e);
		const quiet = reads;
		void e.stack;
		Error.prepareStackTrace = prev;
		return quiet + " " + reads;
	})()`
	if err := m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": probe, "returnByValue": true}, &r); err != nil {
		t.Fatal(err)
	}
	// Each of the five calls reads the name once, as in a Chromium with no
	// DevTools (TestStealthParityWithOrdinaryChromium); only e.stack, read
	// by the page itself, formats the stack.
	if r.Result.Value != "5 6" {
		t.Errorf("logging an error with Runtime enabled read it more than an ordinary Chromium does (reads before and after reading the stack): %q", r.Result.Value)
	}
}

// reviewProbes are attacks on the identity script: another frame's
// Function.prototype.toString, page code a wrapped native calls back,
// console methods outside the first list, WebGL capacities the renderer
// must honour, and built-ins whose contract the wrappers must keep.
const reviewProbes = `(async () => {
  const out = {};
  const T = (k, f) => { try { out[k] = f(); } catch (e) { out[k] = "THREW " + e.name + ": " + e.message; } };
  const gl = document.createElement("canvas").getContext("webgl");
  const gp = WebGLRenderingContext.prototype.getParameter;
  const platform = Object.getOwnPropertyDescriptor(Navigator.prototype, "platform").get;
  const f = document.createElement("iframe");
  document.body.append(f);
  const w = f.contentWindow;
  T("frameToStringOfPage", () => w.Function.prototype.toString.call(gp));
  T("frameToStringOfPageGetter", () => w.Function.prototype.toString.call(platform));
  T("pageToStringOfFrame", () => Function.prototype.toString.call(w.WebGLRenderingContext.prototype.getParameter));
  T("frameToStringOfToString", () => w.Function.prototype.toString.call(Function.prototype.toString));
  T("callbackLimit", () => { let lim; Error.stackTraceLimit = 10; gl.getParameter({ valueOf() { lim = Error.stackTraceLimit; return 0x0D33; } }); return lim; });
  T("texture", () => { const n = gl.getParameter(gl.MAX_TEXTURE_SIZE); gl.bindTexture(gl.TEXTURE_2D, gl.createTexture()); while (gl.getError()); gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, n, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, null); return n + " " + gl.getError(); });
  T("renderbuffer", () => { const n = gl.getParameter(gl.MAX_RENDERBUFFER_SIZE); gl.bindRenderbuffer(gl.RENDERBUFFER, gl.createRenderbuffer()); while (gl.getError()); gl.renderbufferStorage(gl.RENDERBUFFER, gl.RGBA4, n, 1); return n + " " + gl.getError(); });
  T("viewport", () => { const d = gl.getParameter(gl.MAX_VIEWPORT_DIMS); return d[0] <= gl.getParameter(gl.MAX_RENDERBUFFER_SIZE) && d[1] <= gl.getParameter(gl.MAX_RENDERBUFFER_SIZE); });
  function reads(log) {
    let n = 0; const prev = Error.prepareStackTrace;
    Error.prepareStackTrace = () => { n++; return "x"; };
    const e = new Error("probe");
    Object.defineProperty(e, "name", { get() { n++; return "Error"; } });
    try { log(e); } catch (x) { Error.prepareStackTrace = prev; return "THREW " + x.message; }
    Error.prepareStackTrace = prev;
    return n;
  }
  out.contextDebug = reads((e) => console.context("x").debug(e));
  out.timeLog = reads((e) => { console.time("t"); console.timeLog("t", e); });
  out.frameDebug = reads((e) => w.console.debug(e));
  T("logDOMExceptionProto", () => { const e = new Error("x"); Object.setPrototypeOf(e, DOMException.prototype); console.log(e); return "no throw"; });
  T("reflectCycle", () => Reflect.setPrototypeOf(gp, Object.create(gp)));
  T("objectCycle", () => Object.setPrototypeOf(gp, Object.create(gp)));
  return JSON.stringify(out);
})()`

// The identity script holds up against the attacks in reviewProbes.
func TestStealthIdentityHoldsUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	endpoint := startTestChromium(t, "--enable-unsafe-swiftshader")
	base := "http://" + strings.SplitN(strings.TrimPrefix(endpoint, "ws://"), "/", 2)[0]
	resp, err := http.Get(base + "/json/version") //nolint:gosec,noctx // loopback test browser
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
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<!doctype html><title>t</title><p>page</p>")
	}))
	defer page.Close()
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
	if err := m.call(ctx, s, "Page.navigate", map[string]any{"url": page.URL}, nil); err != nil {
		t.Fatal(err)
	}
	// A DevTools client listens, as the console probes need.
	if err := m.call(ctx, s, "Runtime.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	for range 100 {
		var r struct{ Result struct{ Value string } }
		if m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": "location.origin === " + strconv.Quote(page.URL) + " && document.body ? 'ready' : ''", "returnByValue": true}, &r) == nil && r.Result.Value == "ready" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var r struct{ Result struct{ Value string } }
	if err := m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": reviewProbes, "awaitPromise": true, "returnByValue": true}, &r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(r.Result.Value), &got); err != nil {
		t.Fatalf("%v: %q", err, r.Result.Value)
	}
	want := map[string]any{
		"frameToStringOfPage":       "function getParameter() { [native code] }",
		"frameToStringOfPageGetter": "function get platform() { [native code] }",
		"pageToStringOfFrame":       "function getParameter() { [native code] }",
		"frameToStringOfToString":   "function toString() { [native code] }",
		"callbackLimit":             float64(10),
		"viewport":                  true,
		"contextDebug":              float64(1), // the name, once, as with no DevTools
		"timeLog":                   float64(1),
		"frameDebug":                float64(1),
		"logDOMExceptionProto":      "no throw",
		"reflectCycle":              false,
		"objectCycle":               "THREW TypeError: Cyclic __proto__ value",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %v, want %v", k, got[k], w)
		}
	}
	for _, k := range []string{"texture", "renderbuffer"} {
		if s, _ := got[k].(string); !strings.HasSuffix(s, " 0") {
			t.Errorf("%s at the reported maximum (size, GL error): %v", k, got[k])
		}
	}
}
