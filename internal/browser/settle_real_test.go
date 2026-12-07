// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"crypto/sha1" // #nosec G505 -- the WebSocket handshake is defined with SHA-1 (RFC 6455)
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// settleAPI serves what the settle tests' pages call: slow documents, a
// long poll that never answers, a search answer and a WebSocket that sends
// a message every 50 ms.
func settleAPI(t *testing.T) string {
	t.Helper()
	done := make(chan struct{})
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, title string) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<title>%s</title><main aria-label=%q><h1>%s</h1></main>", title, title, title)
	}
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(400 * time.Millisecond)
		page(w, "Slow page")
	})
	mux.HandleFunc("/posted", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "post only", http.StatusMethodNotAllowed)
			return
		}
		time.Sleep(400 * time.Millisecond)
		page(w, "Posted page")
	})
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		select {
		case <-r.Context().Done():
		case <-done:
		case <-time.After(30 * time.Second):
		}
	})
	mux.HandleFunc("/wait", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = fmt.Fprintf(w, "3 results for %s", r.URL.Query().Get("q"))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) // #nosec G401 -- RFC 6455 handshake
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
		if rw.Flush() != nil {
			return
		}
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			msg := strconv.Itoa(i)
			if _, err := conn.Write(append([]byte{0x81, byte(len(msg))}, msg...)); err != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { close(done); srv.Close() })
	return srv.URL
}

// settleAct runs an action the way the MCP tools do (baseline, action,
// Settle, change report) and returns the report and how long it all took.
func settleAct(t *testing.T, b *Browser, do func() error) (string, time.Duration) {
	t.Helper()
	b.Baseline(t.Context(), "")
	seq, navs := b.Seq(), b.Navs("")
	start := time.Now()
	if err := do(); err != nil {
		t.Fatal(err)
	}
	note := b.Settle(t.Context(), "", navs, 10*time.Second)
	out, err := settleChanges(t, b, seq)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(note + "\n" + out), time.Since(start)
}

func settleChanges(t *testing.T, b *Browser, seq int64) (string, error) {
	return b.Changes(t.Context(), "", seq, 1500, true)
}

func clickOn(t *testing.T, b *Browser, sel string) func() error {
	return func() error { return b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}) }
}

// TestRealSettleNeverIdlePages: a page whose DOM changes every 50 ms, with a
// long poll always open and a WebSocket message every 50 ms, never goes
// quiet. An action there still returns, in about the time Settle's caps
// allow, and its own effect is in the report. A click that starts a request
// that never answers waits only as long as the change report's limit.
func TestRealSettleNeverIdlePages(t *testing.T) {
	api := settleAPI(t)
	busy := fmt.Sprintf(`<title>Busy</title><main><h1>Busy</h1><p id=tick>0</p><p id=ws>-</p><div id=out></div>
<button id=go onclick="out.innerHTML='<button>Done</button>'">Go</button>
<button id=wait onclick="fetch(API + '/poll'); out.innerHTML='<button>Waiting</button>'">Wait</button></main>
<script>const API = %q;
setInterval(() => tick.textContent = Date.now(), 50);
(async function poll() { for (;;) { try { await fetch(API + '/poll'); } catch (e) { await new Promise((r) => setTimeout(r, 100)); } } })();
const s = new WebSocket(API.replace('http', 'ws') + '/ws'); s.onmessage = (e) => ws.textContent = e.data;</script>`, api)
	b, base := realBrowser(t, map[string]string{"/busy": busy})
	open(t, b, base+"/busy")
	time.Sleep(300 * time.Millisecond) // the socket and the poll are open
	if got := jsValue(t, b, "ws.textContent"); got == "-" {
		t.Fatal("the WebSocket sent nothing")
	}
	out, took := settleAct(t, b, clickOn(t, b, "#go"))
	t.Logf("click on a never-idle page: %v\n%s", took, out)
	if !strings.Contains(out, "Done") {
		t.Errorf("the click's own change is not in the report:\n%s", out)
	}
	if took > 1500*time.Millisecond {
		t.Errorf("a click on a never-idle page took %v", took)
	}
	out, took = settleAct(t, b, clickOn(t, b, "#wait"))
	t.Logf("click that starts a request that never answers: %v\n%s", took, out)
	if !strings.Contains(out, "Waiting") {
		t.Errorf("the click's own change is not in the report:\n%s", out)
	}
	if took > 3500*time.Millisecond {
		t.Errorf("a click whose request never answers took %v", took)
	}
}

// TestRealSettleNavigations: a click that navigates, at once, from a timer,
// after changing the page, or by a form post to a slow server, reports the
// page it lands on, not the one it left.
func TestRealSettleNavigations(t *testing.T) {
	api := settleAPI(t)
	start := fmt.Sprintf(`<title>Start</title><main aria-label=Start><h1>Start</h1>
<a id=slow href="%s/slow">Slow</a>
<button id=t0 onclick="setTimeout(() => location = '/next', 0)">T0</button>
<button id=t60 onclick="setTimeout(() => location = '/next', 60)">T60</button>
<button id=t110 onclick="setTimeout(() => location = '/next', 110)">T110</button>
<button id=t140 onclick="setTimeout(() => location = '/next', 140)">T140</button>
<button id=mut onclick="this.textContent = 'Saving'; setTimeout(() => location = '/next', 100)">Save</button>
<button id=fetchnav onclick="fetch('%s/wait').then(() => location = '/next')">Sign in</button>
<form method=post action="%s/posted"><button id=post>Post</button></form></main>`, api, api, api)
	b, base := realBrowser(t, map[string]string{"/start": start, "/next": `<title>Next page</title><main aria-label="Next page"><h1>Next page</h1></main>`})
	for _, c := range []struct{ sel, want string }{
		{"#slow", "Slow page"}, {"#t0", "Next page"}, {"#t60", "Next page"}, {"#t110", "Next page"},
		{"#t140", "Next page"}, {"#mut", "Next page"}, {"#fetchnav", "Next page"}, {"#post", "Posted page"},
	} {
		open(t, b, base+"/start")
		out, took := settleAct(t, b, clickOn(t, b, c.sel))
		t.Logf("%s: %v\n%s", c.sel, took, out)
		if !strings.Contains(out, c.want) || strings.Contains(out, "Start") {
			t.Errorf("%s: the report is not about %q:\n%s", c.sel, c.want, out)
		}
	}
}

// TestRealSettlePopups: a click that opens a popup, at once or from a short
// timer, returns with the popup's tab already known.
func TestRealSettlePopups(t *testing.T) {
	b, base := realBrowser(t, map[string]string{
		"/opener": `<title>Opener</title><main><button id=now onclick="window.open('/pop')">Now</button>
<button id=late onclick="setTimeout(() => window.open('/pop'), 100)">Late</button></main>`,
		"/pop": `<title>Pop</title><main><h1>Pop</h1></main>`,
	})
	open(t, b, base+"/opener")
	_, opener := b.Tabs()
	for _, sel := range []string{"#now", "#late"} {
		// The popup became the active tab: act on the opener again.
		if err := b.SwitchTab(t.Context(), opener); err != nil {
			t.Fatal(err)
		}
		before, _ := b.Tabs()
		out, took := settleAct(t, b, clickOn(t, b, sel))
		after, _ := b.Tabs()
		t.Logf("%s: %v, tabs %d -> %d\n%s", sel, took, len(before), len(after), out)
		if len(after) != len(before)+1 {
			t.Errorf("%s: the popup's tab is not known when the click returns (%d tabs, was %d)", sel, len(after), len(before))
		}
		if took > 1500*time.Millisecond {
			t.Errorf("%s: a click that opens a popup took %v", sel, took)
		}
	}
}

// TestRealSettleDebouncedInput: filling a search box whose page waits 250 ms
// after the last key before it searches (by a fetch, or in the page) reports
// the results, as the fixed wait before did. A field without a handler
// stays quick.
func TestRealSettleDebouncedInput(t *testing.T) {
	api := settleAPI(t)
	b, base := realBrowser(t, map[string]string{
		"/fetch": fmt.Sprintf(`<title>Search</title><main><input type=search id=q aria-label=Search><div id=res></div></main>
<script>const API = %q; let t;
q.oninput = () => { clearTimeout(t); t = setTimeout(async () => { const r = await fetch(API + '/search?q=' + encodeURIComponent(q.value)); res.innerHTML = '<button>' + await r.text() + '</button>'; }, 250); };</script>`, api),
		"/local": `<title>Filter</title><main><input type=search id=q aria-label=Filter><div id=res></div></main>
<script>let t; q.oninput = () => { clearTimeout(t); t = setTimeout(() => { res.innerHTML = '<button>Filtered ' + q.value + '</button>'; }, 250); };</script>`,
		"/plain": `<title>Plain</title><main><label>Email <input id=q type=email></label></main>`,
	})
	for _, c := range []struct{ path, want string }{{"/fetch", "3 results for lamp"}, {"/local", "Filtered lamp"}, {"/plain", ""}} {
		open(t, b, base+c.path)
		out, took := settleAct(t, b, func() error { return b.Fill(t.Context(), "", Target{Selector: "#q"}, "lamp") })
		t.Logf("fill %s: %v\n%s", c.path, took, out)
		if c.want != "" && !strings.Contains(out, c.want) {
			t.Errorf("fill %s: the debounced result is not in the report:\n%s", c.path, out)
		}
	}
}
