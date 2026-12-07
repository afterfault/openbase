// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// loginFixture signs a browser in with a cookie and localStorage, and shows
// what a browser holds.
func loginFixture(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/login":
			who := r.URL.Query().Get("as")
			http.SetCookie(w, &http.Cookie{Name: "sid_" + who, Value: "signed-in-" + who, Path: "/", MaxAge: 3600, HttpOnly: true})
			_, _ = fmt.Fprintf(w, `<title>Signed in</title><script>localStorage.setItem("pref_%s", "dark")</script><h1>Signed in as %s</h1>`, who, who)
		case "/whoami":
			var names []string
			for _, c := range r.Cookies() {
				names = append(names, c.Name+"="+c.Value)
			}
			_, _ = fmt.Fprintf(w, `<title>Who</title><p id="c">cookies: %s</p><p id="s"></p><script>document.getElementById("s").textContent = "storage: " + Object.keys(localStorage).sort().join(",")</script>`, strings.Join(names, ";"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A saved login (OPENBASE_LOCAL_LOGIN, or session_create login) outlasts
// the MCP connection that signed in: the next connection that names it
// starts signed in, one that does not starts empty, and two connections
// that sign in at once both keep what they added.
func TestLocalMCPSavedLogin(t *testing.T) {
	e := newLocalEnv(t)
	site := loginFixture(t)
	state := ""
	for _, kv := range e.env {
		if v, ok := strings.CutPrefix(kv, "OPENBASE_LOCAL_DIR="); ok {
			state = v
		}
	}
	who := func(m *localMCP) string {
		m.ok("navigate", map[string]any{"url": site.URL + "/whoami"})
		return m.ok("extract", map[string]any{"selector": "body"})
	}

	a, _ := e.start("OPENBASE_LOCAL_LOGIN=work")
	if out := a.ok("navigate", map[string]any{"url": site.URL + "/login?as=ada"}); !strings.Contains(out, "Signed in as ada") {
		t.Fatalf("login: %s", out)
	}
	if st := a.ok("openbase_status", nil); !strings.Contains(st, "login: work") {
		t.Fatalf("status: %s", st)
	}
	_ = a.cs.Close()
	_ = a.cmd.Wait()

	p := filepath.Join(state, "logins", "work.json")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("no saved login: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("saved login mode %v", fi.Mode().Perm())
	}

	b, _ := e.start("OPENBASE_LOCAL_LOGIN=work")
	if out := who(b); !strings.Contains(out, "sid_ada=signed-in-ada") || !strings.Contains(out, "pref_ada") {
		t.Fatalf("a new connection on the login is not signed in: %s", out)
	}

	// No login: an empty context, even while b is signed in.
	c, _ := e.start()
	if out := who(c); strings.Contains(out, "sid_") || strings.Contains(out, "pref_") {
		t.Fatalf("a connection without a login sees one: %s", out)
	}
	// session_create login: names it for this connection.
	if out := c.ok("session_create", map[string]any{"login": "work"}); !strings.Contains(out, "login: work") {
		t.Fatalf("session_create: %s", out)
	}
	if out := who(c); !strings.Contains(out, "sid_ada=signed-in-ada") {
		t.Fatalf("session_create login: %s", out)
	}
	if _, res := c.call("session_create", map[string]any{"login": "Not/Valid"}); !res.IsError {
		t.Fatal("a bad login name was taken")
	}

	// Two connections that sign in at once both keep what they added.
	var wg sync.WaitGroup
	for _, name := range []string{"bob", "cy"} {
		m, _ := e.start("OPENBASE_LOCAL_LOGIN=work")
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.ok("navigate", map[string]any{"url": site.URL + "/login?as=" + name})
			_ = m.cs.Close()
			_ = m.cmd.Wait()
		}()
	}
	wg.Wait()
	d, _ := e.start("OPENBASE_LOCAL_LOGIN=work")
	out := who(d)
	for _, want := range []string{"sid_ada=signed-in-ada", "sid_bob=signed-in-bob", "sid_cy=signed-in-cy", "pref_bob", "pref_cy"} {
		if !strings.Contains(out, want) {
			t.Fatalf("after two sign-ins at once, %s is missing: %s", want, out)
		}
	}
}

// A saved login that cannot be read fails the call that starts the
// session, says why, and gives the browser lease back: the browser does
// not stay up for a session that never started.
func TestLocalMCPDamagedLoginReleasesTheBrowser(t *testing.T) {
	e := newLocalEnv(t)
	state := ""
	for _, kv := range e.env {
		if v, ok := strings.CutPrefix(kv, "OPENBASE_LOCAL_DIR="); ok {
			state = v
		}
	}
	p := filepath.Join(state, "logins", "broken.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := e.start("OPENBASE_LOCAL_LOGIN=broken")
	out, res := a.call("navigate", map[string]any{"url": "about:blank"})
	if !res.IsError || !strings.Contains(out, "broken") {
		t.Fatalf("a damaged saved login was taken: %s", out)
	}
	if st := a.ok("openbase_status", nil); strings.Contains(st, ", 1 sessions") {
		t.Fatalf("the failed session kept its browser lease:\n%s", st)
	}
}
