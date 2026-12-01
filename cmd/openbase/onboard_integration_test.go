// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/afterfault/openbase/internal/cookies"
)

// siteServer is the site a person signs in to: every page view sets the
// sid cookie to signed-in-by-human, or with ?as=V a cookie "as" with value V;
// served reports whether a page with that value was served.
func siteServer(t *testing.T, host string) (string, func(as string) bool) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	var mu sync.Mutex
	served := map[string]bool{}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// ?slow=N answers after N seconds, for a page that takes a while.
		if n, err := strconv.Atoi(r.URL.Query().Get("slow")); err == nil && n > 0 {
			select {
			case <-time.After(time.Duration(n) * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		v := r.URL.Query().Get("as")
		if v == "" {
			v = "signed-in-by-human"
		}
		mu.Lock()
		served[v] = true
		mu.Unlock()
		c := &http.Cookie{Name: "sid", Value: v, Path: "/", HttpOnly: true, Expires: time.Now().Add(24 * time.Hour)}
		if r.URL.Query().Has("as") {
			// A cookie of its own (a session cookie, which the agent saves
			// from the live browser over CDP), so a restored tab loading "/"
			// cannot hide whether the abandoned login was saved.
			c = &http.Cookie{Name: "as", Value: v, Path: "/", HttpOnly: true}
		}
		http.SetCookie(w, c)
		_, _ = w.Write([]byte("<title>Sign in</title><p>Welcome</p>"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String(), func(as string) bool {
		mu.Lock()
		defer mu.Unlock()
		return served[as]
	}
}

// browserCookies opens a session on the context and returns its cookies.
func browserCookies(t *testing.T, f *stack, contextID string) map[string]string {
	t.Helper()
	b := f.create(t, f.key, `{"browserSettings":{"context":{"id":"`+contextID+`","persist":false}}}`)
	defer f.release(t, f.key, b.ID)
	c := dial(t, b.ConnectURL)
	defer func() { _ = c.CloseNow() }()
	var got struct {
		Cookies []struct{ Name, Value, Domain string }
	}
	cdp(t, c, "Storage.getCookies", map[string]any{}, "", &got)
	out := map[string]string{}
	for _, k := range got.Cookies {
		out[strings.TrimPrefix(k.Domain, ".")+"/"+k.Name] = k.Value
	}
	return out
}

type contextRow struct {
	ID           string
	Name         *string
	Saved, InUse bool
}

func (f *stack) contexts(t *testing.T, key, query string) []contextRow {
	t.Helper()
	var v struct{ Data []contextRow }
	f.json(t.Context(), "GET", "/v1/x/contexts"+query, key, "").expect(t, 200, &v)
	return v.Data
}

// runLogin starts openbase login and returns the sign-in link it prints.
func runLogin(ctx context.Context, t *testing.T, args ...string) (link string, out *syncWriter, done chan error) {
	t.Helper()
	out = newOut()
	done = make(chan error, 1)
	go func() { done <- run(ctx, append([]string{"login"}, args...), out) }()
	pattern := regexp.MustCompile(`http://\S+/handoff/[0-9a-f-]{36}\?token=\S+`)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if m := pattern.FindString(out.String()); m != "" {
			return m, out, done
		}
		select {
		case err := <-done:
			t.Fatalf("login ended before printing a sign-in link: %v\n%s", err, out.String())
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatalf("no sign-in link:\n%s", out.String())
	return "", nil, nil
}

func TestOnboard(t *testing.T) {
	network := "openbase-onboard-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=onboard", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, served := siteServer(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_HOME", t.TempDir())
	siteHost := strings.TrimPrefix(site, "http://")
	siteHost = siteHost[:strings.LastIndex(siteHost, ":")]

	t.Run("handoff and context endpoints", func(t *testing.T) {
		b := f.create(t, f.key, `{}`)
		path := "/v1/x/sessions/" + b.ID + "/handoffs"
		f.json(t.Context(), "POST", path, f.key, `{}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", path, f.key, `{"message":"   "}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", path, f.key, `{"message":"x","ttlSeconds":30}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", path, f.otherKey, `{"message":"x"}`).expect(t, 404, nil)
		f.json(t.Context(), "POST", "/v1/x/sessions/not-a-uuid/handoffs", f.key, `{"message":"x"}`).expect(t, 404, nil)
		var h struct {
			ID, URL, SessionID string
			Done, Expired      bool
			AllowInput         bool
		}
		f.json(t.Context(), "POST", path, f.key, `{"message":"Sign in","ttlSeconds":120,"allowInput":false}`).expect(t, 201, &h)
		if h.ID == "" || !strings.HasPrefix(h.URL, f.base+"/handoff/"+h.ID+"?token=") || h.AllowInput || h.Done || h.Expired {
			t.Fatalf("handoff %+v", h)
		}
		var got struct {
			ID, SessionID, URL string
			Done, Expired      bool
		}
		f.json(t.Context(), "GET", "/v1/x/handoffs/"+h.ID, f.key, "").expect(t, 200, &got)
		if got.ID != h.ID || got.SessionID != b.ID || got.Done || got.URL != "" {
			t.Fatalf("handoff state %+v", got)
		}
		f.json(t.Context(), "GET", "/v1/x/handoffs/"+h.ID, f.otherKey, "").expect(t, 404, nil)
		token := h.URL[strings.Index(h.URL, "token=")+6:]
		f.json(t.Context(), "POST", "/handoff/"+h.ID+"/done?token="+url.QueryEscape(token), "", `{}`).expect(t, 200, nil)
		f.json(t.Context(), "GET", "/v1/x/handoffs/"+h.ID, f.key, "").expect(t, 200, &got)
		if !got.Done {
			t.Fatal("handoff not done after Done")
		}
		f.release(t, f.key, b.ID)
		f.json(t.Context(), "POST", path, f.key, `{"message":"x"}`).expect(t, 409, nil)

		f.json(t.Context(), "POST", "/v1/contexts", f.key, `{"name":"listed"}`).expect(t, 201, nil)
		f.json(t.Context(), "POST", "/v1/contexts", f.otherKey, `{"name":"listed"}`).expect(t, 201, nil)
		if l := f.contexts(t, f.key, "?name=listed"); len(l) != 1 || *l[0].Name != "listed" || l[0].Saved || l[0].InUse {
			t.Fatalf("contexts by name: %+v", l)
		}
		if l := f.contexts(t, f.key, "?name=nothing"); len(l) != 0 {
			t.Fatal("name filter")
		}
		// Names are unique per project.
		f.json(t.Context(), "POST", "/v1/contexts", f.key, `{"name":"listed"}`).expect(t, 409, nil)
		// confirmSave needs persist, and only such a session can confirm.
		f.json(t.Context(), "POST", "/v1/sessions", f.key, `{"browserSettings":{"context":{"id":"x","confirmSave":true}}}`).expect(t, 400, nil)
		plain := f.create(t, f.key, `{}`)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+plain.ID+"/context/confirm", f.key, `{}`).expect(t, 409, nil)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+plain.ID+"/context/confirm", f.otherKey, `{}`).expect(t, 404, nil)
		f.release(t, f.key, plain.ID)
		f.json(t.Context(), "GET", "/v1/x/contexts?limit=0", f.key, "").expect(t, 400, nil)
		f.json(t.Context(), "GET", "/v1/x/contexts?name=", f.key, "").expect(t, 400, nil)
	})

	t.Run("login saves what the person signed in to", func(t *testing.T) {
		link, out, done := runLogin(t.Context(), t, site+"/login", "--context", "site", "--no-open")
		l := f.contexts(t, f.key, "?name=site")
		if len(l) != 1 || !l[0].InUse {
			t.Fatalf("login context while signing in: %+v", l)
		}
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		f.json(t.Context(), "POST", u.Path+"/done?"+u.RawQuery, "", `{"note":"signed in"}`).expect(t, 200, nil)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("login: %v\n%s", err, out.String())
			}
		case <-time.After(3 * time.Minute):
			t.Fatalf("login did not finish:\n%s", out.String())
		}
		text := out.String()
		if !strings.Contains(text, "saved context site ("+l[0].ID+")") || !strings.Contains(text, `context: { id: "`+l[0].ID+`", persist: true }`) {
			t.Fatalf("login output:\n%s", text)
		}
		if l = f.contexts(t, f.key, "?name=site"); !l[0].Saved || l[0].InUse {
			t.Fatalf("context after login: %+v", l)
		}
		if got := browserCookies(t, f, l[0].ID); got[siteHost+"/sid"] != "signed-in-by-human" {
			t.Fatalf("the saved context lacks the sign-in cookie: %v", got)
		}
		// Logging in again reuses the context.
		link, out, done = runLogin(t.Context(), t, site+"/", "--context", "site", "--no-open")
		if !strings.Contains(out.String(), "Using context site ("+l[0].ID+")") {
			t.Fatalf("second login did not reuse the context:\n%s", out.String())
		}
		u, _ = url.Parse(link)
		f.json(t.Context(), "POST", u.Path+"/done?"+u.RawQuery, "", `{}`).expect(t, 200, nil)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		list := cliOut(t, "contexts", "list")
		if !strings.Contains(list, l[0].ID) || !strings.Contains(list, "site") {
			t.Fatalf("contexts list:\n%s", list)
		}
	})

	t.Run("interrupted login saves nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		_, out, done := runLogin(ctx, t, site+"/", "--context", "abandoned", "--no-open")
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted login: %v\n%s", err, out.String())
		}
		if l := f.contexts(t, f.key, "?name=abandoned"); len(l) != 0 {
			t.Fatalf("an interrupted login left its new context: %+v", l)
		}
	})

	t.Run("interrupted login keeps an existing context's profile", func(t *testing.T) {
		// "site" was saved signed in above. A login that loads a page setting
		// another cookie and is then cancelled (or expires, or fails) must
		// leave the saved profile exactly as it was.
		l := f.contexts(t, f.key, "?name=site")
		if len(l) != 1 || !l[0].Saved {
			t.Fatalf("site context: %+v", l)
		}
		ctx, cancel := context.WithCancel(t.Context())
		_, out, done := runLogin(ctx, t, site+"/?as=abandoned-login", "--context", "site", "--no-open")
		deadline := time.Now().Add(60 * time.Second)
		for !served("abandoned-login") && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
		if !served("abandoned-login") {
			t.Fatalf("the login session never loaded the page:\n%s", out.String())
		}
		time.Sleep(time.Second) // let the browser store the cookie
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted login: %v\n%s", err, out.String())
		}
		for range 60 {
			if l = f.contexts(t, f.key, "?name=site"); len(l) == 1 && !l[0].InUse {
				break
			}
			time.Sleep(time.Second)
		}
		if len(l) != 1 || !l[0].Saved || l[0].InUse {
			t.Fatalf("site context after the interrupted login: %+v", l)
		}
		if got := browserCookies(t, f, l[0].ID); got[siteHost+"/sid"] != "signed-in-by-human" || got[siteHost+"/as"] != "" {
			t.Fatalf("an interrupted login changed the saved profile: sid=%q as=%q", got[siteHost+"/sid"], got[siteHost+"/as"])
		}
	})

	t.Run("import from a chrome profile", func(t *testing.T) {
		profile := chromeProfile(t, map[string]string{".import.example": "imported-secret", "app.import.example": "host-only-secret", ".other.example": "must-not-import"})
		out := newOut()
		err := run(t.Context(), []string{"login", site + "/", "--import-from", "chrome", "--domain", "import.example", "--profile", profile, "--context", "imported", "--yes"}, out)
		if err != nil {
			t.Fatalf("import: %v\n%s", err, out.String())
		}
		text := out.String()
		if strings.Contains(text, "imported-secret") || strings.Contains(text, "host-only-secret") || strings.Contains(text, "must-not") {
			t.Fatalf("import printed a cookie value or an out-of-scope cookie:\n%s", text)
		}
		if !strings.Contains(text, "Imported 2 cookies into context imported") {
			t.Fatalf("import output:\n%s", text)
		}
		l := f.contexts(t, f.key, "?name=imported")
		got := browserCookies(t, f, l[0].ID)
		if got["import.example/sid"] != "imported-secret" || got["app.import.example/sid"] != "host-only-secret" || got["other.example/sid"] != "" {
			t.Fatalf("imported cookies: %d found", len(got))
		}
		// Without --yes the user must confirm; anything but y imports nothing.
		err = loginCommand(t.Context(), []string{site + "/", "--import-from", "chrome", "--domain", "import.example", "--profile", profile, "--context", "declined"}, out, strings.NewReader("n\n"))
		if err != nil || len(f.contexts(t, f.key, "?name=declined")) != 0 {
			t.Fatalf("declined import: %v", err)
		}
		if err := run(t.Context(), []string{"login", site + "/", "--import-from", "chrome", "--domain", "com", "--profile", profile}, out); err == nil {
			t.Fatal("imported a public suffix")
		}
	})

	t.Run("contexts delete", func(t *testing.T) {
		if out := cliOut(t, "contexts", "delete", "imported"); !strings.Contains(out, "Deleted context imported") {
			t.Fatal(out)
		}
		if len(f.contexts(t, f.key, "?name=imported")) != 0 {
			t.Fatal("context still listed")
		}
		if err := run(t.Context(), []string{"contexts", "delete", "imported"}, newOut()); err == nil {
			t.Fatal("deleted a missing context")
		}
	})
}

func newOut() *syncWriter { return &syncWriter{w: &bytes.Buffer{}} }

func cliOut(t *testing.T, args ...string) string {
	t.Helper()
	out := newOut()
	if err := run(t.Context(), args, out); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

// chromeProfile writes a Linux Chrome profile (schema 24, v10 encryption)
// with one sid cookie per host key.
func chromeProfile(t *testing.T, values map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Default")
	if err := os.MkdirAll(filepath.Join(dir, "Network"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "Network", "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT)", "INSERT INTO meta VALUES('version','24')",
		"CREATE TABLE cookies(host_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER)",
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	expires := (time.Now().Add(24*time.Hour).Unix() + 11644473600) * 1e6
	for host, v := range values {
		h := sha256.Sum256([]byte(host))
		enc, err := cookies.EncryptCBC(cookies.LinuxV10Password, 1, append(h[:], v...))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO cookies VALUES(?,?,'',?,'/',?,0,1,1)", host, "sid", enc, expires); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
