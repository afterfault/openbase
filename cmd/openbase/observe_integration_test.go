// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/resmap"
)

// siteTraffic counts what reached the pinned site: HTTP requests and TCP
// connections (a preconnect opens one without a request).
type siteTraffic struct{ requests, conns atomic.Int64 }

// chunked writes n zero bytes without a Content-Length.
func chunked(w http.ResponseWriter, n int) {
	w.Header().Set("Content-Type", "application/octet-stream")
	buf := make([]byte, 256<<10)
	for sent := 0; sent < n; sent += len(buf) {
		if _, err := w.Write(buf[:min(len(buf), n-sent)]); err != nil {
			return
		}
		w.(http.Flusher).Flush()
	}
}

// pinnedSite is a small site whose answers change on every request, so a page
// that shows the recorded answers after the site is gone was served from the
// resource map.
func pinnedSite(t *testing.T, host string) (string, func(), *siteTraffic) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page", http.StatusFound)
	})
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<title>Pinned %d</title><link rel="icon" href="data:,"><div id="out">waiting</div><script src="/app.js"></script>`, time.Now().UnixNano())
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(`fetch("/data", {method: "POST", body: JSON.stringify({q: 1})}).then(r => r.json()).then(j => {
  document.getElementById("out").textContent = "answer " + j.a + " in " + document.title
  document.body.dataset.done = "1"
})`))
	})
	mux.HandleFunc("POST /data", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"a":"%d"}`, time.Now().UnixNano())
	})
	// An event stream that stays open: record mode must hand events to the
	// page as they arrive.
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: hello\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
	})
	mux.HandleFunc("GET /chunked", func(w http.ResponseWriter, _ *http.Request) { chunked(w, 4<<20) })
	mux.HandleFunc("GET /huge", func(w http.ResponseWriter, _ *http.Request) { chunked(w, 50<<20) })
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "sid=topsecret-cookie; Path=/; HttpOnly")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	})
	traffic := &siteTraffic{}
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traffic.requests.Add(1)
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: counted, ReadHeaderTimeout: 5 * time.Second, ConnState: func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			traffic.conns.Add(1)
		}
	}}
	go func() { _ = srv.Serve(ln) }()
	stop := func() { _ = srv.Close() }
	t.Cleanup(stop)
	return "http://" + ln.Addr().String(), stop, traffic
}

// evaluate runs an awaited expression in the page and returns its value.
func evaluate(t *testing.T, c *websocket.Conn, id int, session, js string) string {
	t.Helper()
	raw, msg := cdpTry(t, c, id, "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, session)
	if msg != "" {
		t.Fatal(msg)
	}
	var v struct {
		Result struct {
			Value any
		}
		ExceptionDetails *struct{ Text string }
	}
	_ = json.Unmarshal(raw, &v)
	if v.ExceptionDetails != nil {
		return "exception: " + string(raw)
	}
	return fmt.Sprint(v.Result.Value)
}

// openPage creates a tab and returns the flattened CDP session attached to it.
func openPage(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	raw, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
	if msg != "" {
		t.Fatal(msg)
	}
	var target struct{ TargetID string }
	_ = json.Unmarshal(raw, &target)
	raw, msg = cdpTry(t, c, 2, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "")
	if msg != "" {
		t.Fatal(msg)
	}
	var attach struct{ SessionID string }
	_ = json.Unmarshal(raw, &attach)
	return attach.SessionID
}

// loadPinned opens site/start and returns the page's DOM and text once the
// page's script has finished.
func loadPinned(t *testing.T, c *websocket.Conn, session, site string) (string, string) {
	t.Helper()
	raw, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": site + "/start"}, session)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if msg != "" || nav.ErrorText != "" {
		t.Fatalf("navigate: %s %s", msg, nav.ErrorText)
	}
	js := `new Promise((done, fail) => { const t0 = Date.now(); const tick = () => document.body && document.body.dataset.done ? done(JSON.stringify([document.documentElement.outerHTML, document.body.innerText, location.href])) : Date.now() - t0 > 15000 ? fail(new Error("page did not finish")) : setTimeout(tick, 50); tick() })`
	raw, msg = cdpTry(t, c, 4, "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, session)
	if msg != "" {
		t.Fatal(msg)
	}
	var v struct {
		Result           struct{ Value string }
		ExceptionDetails *struct{ Text string }
	}
	_ = json.Unmarshal(raw, &v)
	if v.ExceptionDetails != nil {
		t.Fatalf("page: %s", raw)
	}
	var page []string
	if err := json.Unmarshal([]byte(v.Result.Value), &page); err != nil || len(page) != 3 {
		t.Fatalf("page result %s", raw)
	}
	if page[2] != site+"/page" {
		t.Fatalf("location %s, want the redirect followed with the original URL", page[2])
	}
	return page[0], page[1]
}

func TestObserve(t *testing.T) {
	network := "openbase-observe-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=observe", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, stopSite, traffic := pinnedSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	ctx := t.Context()
	logs := func(t *testing.T, id string) {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "80", "openbase-session-"+id).CombinedOutput()
			t.Logf("agent log:\n%s", out)
		}
	}

	var recordID, mapID, recordedDOM, recordedText string
	t.Run("record", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"resourceMap":{"mode":"record"},"wireTiming":true,"statsTimeline":true}}`)
		recordID = b.ID
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		recordedDOM, recordedText = loadPinned(t, c, s, site)
		if !strings.Contains(recordedText, "answer ") {
			t.Fatalf("page text %q", recordedText)
		}
		// Server-sent events reach the page while the stream is open.
		if got := evaluate(t, c, 20, s, `new Promise((done, fail) => { const es = new EventSource("/events"); es.onmessage = (e) => { es.close(); done(e.data) }; setTimeout(() => fail(new Error("no event")), 10000) })`); got != "hello" {
			t.Fatalf("event stream in record mode: %s", got)
		}
		// Bodies without a length are read in chunks; one over the cap fails
		// that request only, and the session lives on.
		if got := evaluate(t, c, 21, s, `fetch("/chunked").then(r => r.arrayBuffer()).then(b => String(b.byteLength))`); got != fmt.Sprint(4<<20) {
			t.Fatalf("chunked body: %s", got)
		}
		if got := evaluate(t, c, 22, s, `fetch("/huge").then(r => r.arrayBuffer()).then(b => "read " + b.byteLength, e => "failed")`); got != "failed" {
			t.Fatalf("body over the cap: %s", got)
		}
		if got := evaluate(t, c, 23, s, `fetch("/login", {method: "POST", body: "user=a&password=hunter2"}).then(r => r.json()).then(j => String(j.ok))`); got != "true" {
			t.Fatalf("login: %s", got)
		}
		time.Sleep(3 * time.Second) // one upload tick of the agent's streams
		_ = c.CloseNow()
		f.release(t, f.key, b.ID)
		var m struct {
			ID      string
			Entries int
			Source  string
		}
		f.json(ctx, "POST", "/v1/x/resource-maps", f.key, `{"sessionId":"`+b.ID+`","name":"pinned site"}`).expect(t, 201, &m)
		if m.ID == "" || m.Entries < 4 || m.Source != "session" {
			t.Fatalf("map %+v", m)
		}
		mapID = m.ID
		// Credentials are dropped by default, and request bodies are keyed
		// digests, not plain SHA-256.
		archive := f.json(ctx, "GET", "/v1/x/resource-maps/"+m.ID+"/archive", f.key, "")
		if archive.status != 200 {
			t.Fatalf("archive: HTTP %d", archive.status)
		}
		stored, err := resmap.ReadArchive(bytes.NewReader(archive.data), 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		login := false
		for _, e := range stored.Entries {
			if strings.HasSuffix(e.URL, "/login") {
				login = e.BodyHMAC != "" && e.BodySHA256 == ""
			}
			if strings.HasSuffix(e.URL, "/events") || strings.HasSuffix(e.URL, "/huge") {
				t.Errorf("streamed or over-cap body stored: %s", e.URL)
			}
		}
		if !login || bytes.Contains(archive.data, []byte("topsecret-cookie")) {
			t.Fatalf("login entry keyed=%v, cookie stored=%v", login, bytes.Contains(archive.data, []byte("topsecret-cookie")))
		}
		f.json(ctx, "GET", "/v1/x/resource-maps/"+m.ID, f.otherKey, "").expect(t, 404, nil)
		f.json(ctx, "POST", "/v1/sessions", f.otherKey, `{"browserSettings":{"resourceMap":{"id":"`+m.ID+`","mode":"strict"}}}`).expect(t, 400, nil)
	})
	if mapID == "" {
		t.FailNow()
	}

	// The site stays up: a strict run must not reach it at all.
	t.Run("strict run never reaches the site", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"resourceMap":{"id":"`+mapID+`","mode":"strict"}}}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		requests, conns := traffic.requests.Load(), traffic.conns.Load()
		// A tab created with a URL loads its first document before any
		// client could attach to it.
		if _, msg := cdpTry(t, c, 30, "Target.createTarget", map[string]any{"url": site + "/page"}, ""); msg != "" {
			t.Fatal(msg)
		}
		s := openPage(t, c)
		dom, text := loadPinned(t, c, s, site)
		if dom != recordedDOM || text != recordedText {
			t.Fatalf("strict run differs:\n%s\n%s\nrecorded:\n%s\n%s", dom, text, recordedDOM, recordedText)
		}
		// Preconnects and WebSockets never pass the interceptor; the proxy
		// refuses them.
		evaluate(t, c, 31, s, `new Promise(done => { const l = document.createElement("link"); l.rel = "preconnect"; l.href = location.origin + "/x"; document.head.append(l); try { new WebSocket(location.origin.replace("http", "ws") + "/ws") } catch (e) {} setTimeout(done, 2000) })`)
		if r, n := traffic.requests.Load()-requests, traffic.conns.Load()-conns; r != 0 || n != 0 {
			t.Fatalf("strict run reached the site: %d requests, %d connections", r, n)
		}
		raw, msg := cdpTry(t, c, 9, "Page.navigate", map[string]any{"url": site + "/missing?token=secret"}, s)
		var nav struct{ ErrorText string }
		_ = json.Unmarshal(raw, &nav)
		if msg != "" || !strings.Contains(nav.ErrorText, "ERR_INTERNET_DISCONNECTED") {
			t.Fatalf("unmapped navigation: %q %s", nav.ErrorText, msg)
		}
		var report struct {
			Mode           string
			Served, Failed int
			Unmapped       []json.RawMessage
		}
		missing := func(e json.RawMessage) bool { return strings.Contains(string(e), "/missing") }
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/resource-map", f.key, "").expect(t, 200, &report)
			if slices.ContainsFunc(report.Unmapped, missing) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		// Secret query parameters are masked in the report.
		secret := slices.ContainsFunc(report.Unmapped, func(e json.RawMessage) bool { return strings.Contains(string(e), "secret") })
		if report.Served < 4 || report.Failed < 1 || !slices.ContainsFunc(report.Unmapped, missing) || secret {
			var net json.RawMessage
			f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/network", f.key, "").expect(t, 200, &net)
			t.Fatalf("map report %+v\nnetwork: %.1500s", report, net)
		}
	})

	t.Run("navigation policy binds map answers", func(t *testing.T) {
		host := strings.TrimPrefix(site, "http://")
		host, _, _ = net.SplitHostPort(host)
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"navigationPolicy":{"blockedDomains":["`+host+`"]},"resourceMap":{"id":"`+mapID+`","mode":"strict"}}}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		s := openPage(t, c)
		raw, msg := cdpTry(t, c, 40, "Page.navigate", map[string]any{"url": site + "/page"}, s)
		var nav struct{ ErrorText string }
		_ = json.Unmarshal(raw, &nav)
		if msg != "" || !strings.Contains(nav.ErrorText, "ERR_BLOCKED_BY_CLIENT") {
			t.Fatalf("a host the policy blocks was served from the map: %q %s", nav.ErrorText, msg)
		}
	})
	stopSite()

	t.Run("wire timing, HAR and stats", func(t *testing.T) {
		var rep struct {
			Network struct {
				Requests, Timed int
				ByHost          []struct{ Host string }
			}
			Gateway struct{ Commands, Measured int }
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/explain-slow", f.key, "").expect(t, 200, &rep)
		if rep.Network.Requests < 4 || rep.Network.Timed < 1 || len(rep.Network.ByHost) == 0 {
			var net, raw json.RawMessage
			f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/network", f.key, "").expect(t, 200, &net)
			f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/explain-slow", f.key, "").expect(t, 200, &raw)
			t.Fatalf("explain-slow %+v\n%.1500s\nnetwork: %.2500s", rep, raw, net)
		}
		var har struct {
			Log struct {
				Entries []struct {
					Request struct{ URL string }
					Timings struct{ Wait, Receive float64 }
				}
			}
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/har", f.key, "").expect(t, 200, &har)
		timed := 0
		for _, e := range har.Log.Entries {
			if e.Timings.Wait >= 0 && strings.HasPrefix(e.Request.URL, site) {
				timed++
			}
		}
		if timed < 3 {
			t.Fatalf("HAR has %d timed entries of %d", timed, len(har.Log.Entries))
		}
		var stats struct {
			Enabled bool
			Samples []json.RawMessage
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/stats", f.key, "").expect(t, 200, &stats)
		if !stats.Enabled || len(stats.Samples) == 0 {
			t.Fatalf("stats enabled=%v samples=%d", stats.Enabled, len(stats.Samples))
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+recordID+"/stats", f.otherKey, "").expect(t, 404, nil)
	})

	crashes := func(t *testing.T, id string, want func(map[string]any) bool) map[string]any {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		var list []map[string]any
		for time.Now().Before(deadline) {
			f.json(ctx, "GET", "/v1/x/crash-reports?sessionId="+id, f.key, "").expect(t, 200, &list)
			for _, r := range list {
				if want(r) {
					return r
				}
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("no matching crash report in %v", list)
		return nil
	}

	t.Run("renderer crash", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		s := openPage(t, c)
		// No process in the sandbox may dump core: on hosts whose
		// kernel.core_pattern pipes to systemd-coredump or apport, a crashed
		// renderer stays alive until the host has read its whole memory, and
		// the crash below would be reported minutes late, if at all.
		limits := command(t, "exec", "openbase-session-"+b.ID, "sh", "-c", "cat /proc/[0-9]*/limits 2>/dev/null | grep 'Max core file size'")
		lines := strings.Split(limits, "\n")
		for _, l := range lines {
			if f := strings.Fields(strings.TrimPrefix(l, "Max core file size")); len(f) < 2 || f[0] != "0" || f[1] != "0" {
				t.Fatalf("a process in the sandbox can dump core: %q", l)
			}
		}
		if len(lines) < 3 {
			t.Fatalf("read the core limits of only %d processes in the sandbox: %q", len(lines), limits)
		}
		if err := wsjson.Write(ctx, c, map[string]any{"id": 5, "method": "Page.crash", "params": map[string]any{}, "sessionId": s}); err != nil {
			t.Fatal(err)
		}
		r := crashes(t, b.ID, func(r map[string]any) bool { return r["kind"] == "renderer" })
		raw, _ := json.Marshal(r)
		methods, _ := r["lastMethods"].([]any)
		if !slices.Contains(methods, any("Target.attachToTarget")) || r["browserVersion"] == "" || strings.Contains(string(raw), gw) {
			t.Fatalf("report %s", raw)
		}
		f.json(ctx, "GET", "/v1/x/crash-reports/"+r["id"].(string), f.key, "").expect(t, 200, nil)
		f.json(ctx, "GET", "/v1/x/crash-reports/"+r["id"].(string), f.otherKey, "").expect(t, 404, nil)
	})

	t.Run("out of memory", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		s := openPage(t, c)
		// Committed memory past the session's 384 MiB limit.
		js := `(() => { const a = []; for (;;) { const b = new Uint8Array(16 << 20); b.fill(7); a.push(b) } })()`
		if err := wsjson.Write(ctx, c, map[string]any{"id": 5, "method": "Runtime.evaluate", "params": map[string]any{"expression": js}, "sessionId": s}); err != nil {
			t.Fatal(err)
		}
		r := crashes(t, b.ID, func(r map[string]any) bool { return r["oom"] == true })
		if r["memoryLimitBytes"] == nil {
			t.Errorf("report without the memory limit: %v", r)
		}
		var view struct {
			Status        string
			CrashReportID string
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID, f.key, "").expect(t, 200, &view)
		if view.Status == "RUNNING" {
			f.release(t, f.key, b.ID)
		}
	})
}
