// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package localcli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// echoSite answers /echo with the request headers the header and
// useragent commands set, and /page with links, a form and a hidden
// element.
func echoSite(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(rw http.ResponseWriter, r *http.Request) {
		out := map[string]string{}
		for _, h := range []string{"X-Test", "User-Agent", "Sec-Ch-Ua", "Sec-Ch-Ua-Platform", "Sec-Ch-Ua-Mobile"} {
			out[h] = r.Header.Get(h)
		}
		rw.Header().Set("Content-Type", "text/plain")
		_ = json.NewEncoder(rw).Encode(out)
	})
	mux.HandleFunc("/page", func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`<!doctype html><title>Inspect</title>
<a href="/one">First link</a> <a href="https://example.com/two" aria-label="Second"></a>
<form id="signup" action="/join" method="post">
  <label for="em">Email</label><input id="em" name="email" type="email" value="ada@example.com" required>
  <label for="pw">Password</label><input id="pw" name="pw" type="password" value="hunter2">
  <input id="tos" name="tos" type="checkbox" checked>
  <select name="plan"><option value="free">Free</option><option value="pro" selected>Pro</option></select>
  <button id="go" disabled>Join</button>
</form>
<input id="loose" name="q" placeholder="Search">
<p id="ghost" style="display:none">hidden text</p>
<p id="styled" class="big" data-x="1" style="color: rgb(255, 0, 0); font-size: 20px">styled</p>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return strings.Replace(srv.Listener.Addr().String(), "127.0.0.1", "localhost", 1)
}

// echoed reads what /echo got, from the active tab's page.
func echoed(t *testing.T, w *world, session string) map[string]string {
	t.Helper()
	var got map[string]string
	text := w.ok(session, "text")
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("echo page: %v\n%s", err, text)
	}
	return got
}

// fetched reads what /echo gets from a fetch in the active tab.
func fetched(t *testing.T, w *world, session string) map[string]string {
	t.Helper()
	var got map[string]string
	text := w.ok(session, "js", "fetch('/echo').then(r => r.text())")
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("fetch /echo: %v\n%s", err, text)
	}
	return got
}

func TestHeaderAndUserAgent(t *testing.T) {
	w := newWorld(t)
	site := echoSite(t)
	echo := "http://" + site + "/echo"
	const s, other = "hdr", "hdr-other"

	w.ok(s, "goto", echo)
	own := echoed(t, w, s)["User-Agent"]
	if own == "" || echoed(t, w, s)["X-Test"] != "" {
		t.Fatalf("before any override: %v", echoed(t, w, s))
	}
	ownJS := w.ok(s, "useragent")
	if ownJS != own {
		t.Fatalf("useragent prints %q, the browser sends %q", ownJS, own)
	}

	// Headers: set, listed without values, sent on navigation and fetch.
	contains(t, "header", w.ok(s, "header", "X-Test:", "one two"), "Header X-Test set", "1 extra header")
	contains(t, "header list", w.ok(s, "header"), "X-Test: (value hidden")
	if strings.Contains(w.ok(s, "header"), "one two") {
		t.Fatal("header shows a value without --values")
	}
	contains(t, "header --values", w.ok(s, "header", "--values"), "X-Test: one two")
	w.ok(s, "reload")
	if got := echoed(t, w, s)["X-Test"]; got != "one two" {
		t.Fatalf("navigation header: %q", got)
	}
	if got := fetched(t, w, s)["X-Test"]; got != "one two" {
		t.Fatalf("fetch header: %q", got)
	}
	contains(t, "bad header", w.fails(s, "header", "Bad Name: x"), "not a header name")
	contains(t, "no colon", w.fails(s, "header", "X-Test"), "usage: openbase b header")

	// The user agent, with client hints that match it.
	const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	contains(t, "useragent", w.ok(s, "useragent", chromeUA), "User agent set")
	w.ok(s, "reload")
	got := echoed(t, w, s)
	if got["User-Agent"] != chromeUA || !strings.Contains(got["Sec-Ch-Ua"], `"Google Chrome";v="131"`) || got["Sec-Ch-Ua-Platform"] != `"Windows"` || got["Sec-Ch-Ua-Mobile"] != "?0" {
		t.Fatalf("user agent and client hints: %v", got)
	}
	if p := w.ok(s, "js", "navigator.platform + ' ' + navigator.userAgentData.platform + ' ' + navigator.userAgentData.brands.map(b => b.brand).join(',')"); !strings.HasPrefix(p, "Win32 Windows ") || !strings.Contains(p, "Google Chrome") {
		t.Fatalf("navigator: %q", p)
	}
	if ua := w.ok(s, "useragent"); ua != chromeUA {
		t.Fatalf("useragent reads %q", ua)
	}

	// Tabs opened later get both: a new tab, and a popup the page opens.
	w.ok(s, "newtab", echo)
	if got := echoed(t, w, s); got["X-Test"] != "one two" || got["User-Agent"] != chromeUA {
		t.Fatalf("new tab: %v", got)
	}
	w.ok(s, "js", "window.open('/echo'), 1")
	w.ok(s, "wait", "500")
	contains(t, "tabs", w.ok(s, "tabs"), "3")
	w.ok(s, "tab", "3")
	if got := fetched(t, w, s); got["X-Test"] != "one two" || got["User-Agent"] != chromeUA {
		t.Fatalf("popup: %v", got)
	}

	// Other sessions see none of it.
	w.ok(other, "goto", echo)
	if got := echoed(t, w, other); got["X-Test"] != "" || got["User-Agent"] != own {
		t.Fatalf("another session: %v", got)
	}

	// A user agent that is not Chromium sends no client hints.
	const firefoxUA = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	w.ok(s, "useragent", firefoxUA)
	if got := fetched(t, w, s); got["User-Agent"] != firefoxUA || got["Sec-Ch-Ua"] != "" {
		t.Fatalf("firefox user agent: %v", got)
	}

	// Removing one header, clearing, and resetting the user agent.
	w.ok(s, "header", "X-Other: 1")
	contains(t, "remove", w.ok(s, "header", "x-test:"), "Header x-test removed", "1 extra header")
	contains(t, "after remove", w.ok(s, "header"), "X-Other")
	contains(t, "clear", w.ok(s, "header", "--clear"), "cleared")
	if got := w.ok(s, "header"); got != "no extra headers" {
		t.Fatalf("after --clear: %q", got)
	}
	contains(t, "reset", w.ok(s, "useragent", "reset"), "reset")
	if got := fetched(t, w, s); got["X-Test"] != "" || got["User-Agent"] != own {
		t.Fatalf("after clear and reset: %v", got)
	}

	// --json.
	out := w.ok(s, "--json", "header", "X-J: v")
	if !strings.Contains(out, `"headers":["X-J"]`) {
		t.Fatalf("--json: %s", out)
	}
}

func TestInspectCommands(t *testing.T) {
	w := newWorld(t)
	site := echoSite(t)
	const s = "inspect"
	w.ok(s, "goto", "http://"+site+"/page")

	links := w.ok(s, "links")
	contains(t, "links", links, "First link -> http://"+site+"/one", "Second -> https://example.com/two")

	forms := w.ok(s, "forms")
	contains(t, "forms", forms, "Form 1 #signup POST http://"+site+"/join:", `input[email] name=email #em "Email" = "ada@example.com" (required)`,
		"input[password] name=pw #pw \"Password\" = \"(hidden)\"", "name=tos #tos (checked)", `select[select-one] name=plan = "pro"`,
		"button[submit] #go \"Join\"", "(disabled)", "Fields outside a form:", `name=q #loose "Search"`)
	if strings.Contains(forms, "hunter2") {
		t.Fatalf("forms shows a password:\n%s", forms)
	}

	attrs := w.ok(s, "attrs", "#styled")
	contains(t, "attrs", attrs, `class="big"`, `data-x="1"`, `id="styled"`)
	if got := w.ok(s, "css", "#styled", "color"); got != "rgb(255, 0, 0)" {
		t.Fatalf("css: %q", got)
	}
	contains(t, "css several", w.ok(s, "css", "#styled", "font-size", "display"), "font-size: 20px", "display: block")

	for _, c := range []struct{ state, sel, want string }{
		{"visible", "#styled", "true"}, {"visible", "#ghost", "false"}, {"hidden", "#ghost", "true"},
		{"disabled", "#go", "true"}, {"enabled", "#em", "true"}, {"checked", "#tos", "true"},
		{"editable", "#em", "true"}, {"editable", "#tos", "false"}, {"focused", "#em", "false"},
	} {
		if got := w.ok(s, "is", c.state, c.sel); got != c.want {
			t.Fatalf("is %s %s: %q, want %s", c.state, c.sel, got, c.want)
		}
	}
	w.ok(s, "click", "#em")
	if got := w.ok(s, "is", "focused", "#em"); got != "true" {
		t.Fatalf("is focused after a click: %q", got)
	}
	contains(t, "is unknown", w.fails(s, "is", "shiny", "#em"), "unknown state")
	snap := w.ok(s, "snapshot", "-i")
	if got := w.ok(s, "is", "checked", ref(t, snap, "checkbox")); got != "true" {
		t.Fatalf("is with a ref: %q", got)
	}

	contains(t, "storage empty", w.ok(s, "storage"), "localStorage: empty", "sessionStorage: empty")
	contains(t, "storage set", w.ok(s, "storage", "set", "token", "secret value"), "Set token in local storage of http://"+site)
	w.ok(s, "js", "sessionStorage.setItem('tab', 'x'), 1")
	st := w.ok(s, "storage")
	contains(t, "storage", st, "localStorage: 1 key(s)", "token = (12 chars; --values shows it)", "sessionStorage: 1 key(s)")
	if strings.Contains(st, "secret value") {
		t.Fatalf("storage shows a value without --values:\n%s", st)
	}
	contains(t, "storage --values", w.ok(s, "storage", "--values"), `token = "secret value"`, `tab = "x"`)
	w.ok(s, "storage", "remove", "token")
	w.ok(s, "storage", "clear")
	contains(t, "storage cleared", w.ok(s, "storage"), "localStorage: empty", "sessionStorage: empty")
}
