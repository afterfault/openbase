//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/safefile"
)

// atlasFixture serves three sites, each on its own port (its own origin):
// a shop with a search box, a JSON search API, filters and pagination; a
// site with a login form, a signed-in page with personal data and an API
// called with a bearer token; and a listing that rate limits fast readers.
type atlasFixture struct {
	shop, login, listing string
	mu                   sync.Mutex
	hits, limited        map[string]int
	lastList             time.Time
}

const (
	atlasEmail    = "alice.liddell@example.com"
	atlasPassword = "hunter2-Correct-Horse"
	atlasCookie   = "sid0f9e8d7c6b5a4f3e2d1c0b9a8"
	atlasBearer   = "tok_Zx9Qp2Lm8Rt4Vb6Nc1Kd7Hs3"
)

// filler is page content an agent reading the page has to wade through.
func filler(n int) string {
	var sb strings.Builder
	sb.WriteString("<nav>")
	for i := range n {
		fmt.Fprintf(&sb, `<a href="/c/%d">Category %d</a> `, i, i)
	}
	sb.WriteString("</nav><main><h1>Welcome</h1>")
	for i := range n / 4 {
		fmt.Fprintf(&sb, "<p>Paragraph %d about our products, delivery, returns and the many things a store says on its front page.</p>", i)
	}
	return sb.String()
}

func (f *atlasFixture) count(site string, limited bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits[site]++
	if limited {
		f.limited[site]++
	}
}

func (f *atlasFixture) serve(t *testing.T, gw string, site string, h http.HandlerFunc) string {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/favicon.ico" {
			f.count(site, false)
		}
		h(w, r)
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

func newAtlasFixture(t *testing.T, gw string) *atlasFixture {
	f := &atlasFixture{hits: map[string]int{}, limited: map[string]int{}}
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head><title>Fixture</title></head><body>" + body + "</body></html>"))
	}
	f.shop = f.serve(t, gw, "shop", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			page(w, `<form action="/search" method="get" role="search"><input type="search" name="q" aria-label="Search products"><button type="submit">Search</button></form>`+filler(120))
		case "/search":
			page(w, `<form id="filters" action="/search"><select name="sort"><option>price</option><option>name</option></select><label><input type="checkbox" name="instock"> In stock</label></form>
<div id="results">loading</div><a rel="next" href="/search?page=2">Next</a>
<script>fetch('/api/search?q=' + encodeURIComponent(new URLSearchParams(location.search).get('q') || '')).then(r => r.json()).then(d => {
  document.getElementById('results').textContent = d.total + ' results: ' + d.results.map(x => x.name).join(', ');
});</script>`)
		case "/api/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total":2,"results":[{"sku":"A1","name":"Blue kettle","price":20},{"sku":"B2","name":"Red kettle","price":25}]}`))
		default:
			http.NotFound(w, r)
		}
	})
	f.login = f.serve(t, gw, "login", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/account/login":
			page(w, `<form id="signin" method="post" action="/account/session"><label>Email <input type="email" name="email"></label><label>Password <input type="password" name="password"></label><button type="submit">Sign in</button></form>`+filler(80))
		case "/account/session":
			_ = r.ParseForm()
			if r.PostForm.Get("email") != atlasEmail || r.PostForm.Get("password") != atlasPassword {
				http.Error(w, "bad login", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: atlasCookie, Path: "/"})
			http.Redirect(w, r, "/account?user="+atlasEmail, http.StatusSeeOther)
		case "/account":
			page(w, `<h1>Welcome `+atlasEmail+`</h1><div id="me"></div><script>fetch('/api/me', {headers: {Authorization: 'Bearer `+atlasBearer+`'}}).then(r => r.json()).then(d => { document.getElementById('me').textContent = 'Account ' + d.id; });</script>`)
		case "/api/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"email":"` + atlasEmail + `","id":4815162342,"token":"` + atlasBearer + `"}`))
		default:
			http.NotFound(w, r)
		}
	})
	f.listing = f.serve(t, gw, "listing", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/items" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		fast := !f.lastList.IsZero() && time.Since(f.lastList) < 1500*time.Millisecond
		if fast {
			f.limited["listing"]++
		} else {
			f.lastList = time.Now()
		}
		f.mu.Unlock()
		if fast {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		n := r.URL.Query().Get("page")
		page(w, "<h1>Items page "+n+"</h1><ul><li>Item one</li><li>Item two</li></ul><a rel=\"next\" href=\"/items?page=next\">Next</a>")
	})
	return f
}

// meter counts an agent's tool calls (turns) and the characters of their
// arguments and results; tokens are estimated at four characters each.
type meter struct {
	Calls   int   `json:"calls"`
	Chars   int   `json:"chars"`
	Tokens  int   `json:"tokens"`
	Loads   int   `json:"siteRequests"`
	Limited int   `json:"rateLimited"`
	Ms      int64 `json:"wallMs"`
}

func (m *meter) call(a agent, name string, args map[string]any) string {
	a.t.Helper()
	out, _ := a.call(name, args)
	b, _ := json.Marshal(args)
	m.Calls++
	m.Chars += len(b) + len(out)
	m.Tokens = (m.Chars + 3) / 4
	return out
}

var refRe = regexp.MustCompile(`\[ref=(e\d+)\]`)

// refFor finds the ref of the first snapshot line with all the words, as an
// agent reading the snapshot would.
func refFor(t *testing.T, snap string, words ...string) string {
	t.Helper()
	for _, line := range strings.Split(snap, "\n") {
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(line, w)
		}
		if m := refRe.FindStringSubmatch(line); ok && m != nil {
			return m[1]
		}
	}
	t.Fatalf("no element with %q in snapshot:\n%s", words, snap)
	return ""
}

func noteValue(out, pattern string) string {
	m := regexp.MustCompile(pattern).FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	return m[1]
}

// The scripted agent: with no atlas note it snapshots the page to find what
// to act on; with one it acts on the locators the note names. Both runs do
// the same three tasks, each on a new MCP connection.
func atlasRun(t *testing.T, f *stack, fx *atlasFixture, key string) (map[string]*meter, []string) {
	a := connectHTTP(t, f, key)
	res := map[string]*meter{}
	var notes []string
	measure := func(site string, task func(m *meter)) {
		fx.mu.Lock()
		h0, l0 := fx.hits[site], fx.limited[site]
		fx.mu.Unlock()
		m := &meter{}
		start := time.Now()
		task(m)
		m.Ms = time.Since(start).Milliseconds()
		fx.mu.Lock()
		m.Loads, m.Limited = fx.hits[site]-h0, fx.limited[site]-l0
		fx.mu.Unlock()
		res[site] = m
	}

	measure("shop", func(m *meter) {
		out := m.call(a, "navigate", map[string]any{"url": fx.shop + "/", "observe": "none"})
		notes = append(notes, out)
		args := map[string]any{"text": "kettle", "submit": true, "observe": "none"}
		if loc := noteValue(out, `- search: type into (\S+)`); loc != "" {
			args["selector"] = loc
		} else {
			snap := m.call(a, "snapshot", map[string]any{})
			args["ref"] = refFor(t, snap, "searchbox")
		}
		m.call(a, "type", args)
		m.call(a, "wait_for", map[string]any{"text": "2 results"})
	})

	measure("login", func(m *meter) {
		out := m.call(a, "navigate", map[string]any{"url": fx.login + "/account/login", "observe": "none"})
		notes = append(notes, out)
		user := noteValue(out, `user ([^\s,;]+)`)
		pass := noteValue(out, `password ([^\s,;]+)`)
		submit := noteValue(out, `submit ([^\s,;]+)`)
		if user != "" && pass != "" && submit != "" {
			m.call(a, "fill", map[string]any{"fields": []map[string]any{{"selector": user, "value": atlasEmail}, {"selector": pass, "value": atlasPassword}}, "observe": "none"})
			m.call(a, "click", map[string]any{"selector": submit, "observe": "none"})
		} else {
			snap := m.call(a, "snapshot", map[string]any{})
			m.call(a, "fill", map[string]any{"fields": []map[string]any{{"ref": refFor(t, snap, "textbox", "Email"), "value": atlasEmail}, {"ref": refFor(t, snap, "textbox", "Password"), "value": atlasPassword}}, "observe": "none"})
			m.call(a, "click", map[string]any{"ref": refFor(t, snap, "button", "Sign in"), "observe": "none"})
		}
		m.call(a, "wait_for", map[string]any{"text": "Account 4815162342"})
	})

	measure("listing", func(m *meter) {
		var pace time.Duration
		for i := 1; i <= 4; i++ {
			if pace > 0 && i > 1 {
				time.Sleep(pace)
			}
			out := m.call(a, "navigate", map[string]any{"url": fmt.Sprintf("%s/items?page=%d", fx.listing, i), "observe": "none"})
			if i == 1 {
				notes = append(notes, out)
			}
			if d, err := time.ParseDuration(noteValue(out, `keep (\S+) between page loads`)); err == nil && pace == 0 {
				pace = d
			}
			if !strings.Contains(out, fmt.Sprintf("/items?page=%d", i)) || !strings.Contains(out, "verdict ok") {
				t.Fatalf("page %d did not load:\n%s", i, out)
			}
		}
	})
	a.call("session_release", map[string]any{})
	return res, notes
}

// TestSiteAtlas: a first run on three sites teaches the atlas their search
// box, login form, endpoints and rate limit; a second run reads the note
// navigate gives and needs fewer turns and tokens. Nothing personal or
// secret is kept, other projects see nothing, and strict privacy records
// nothing. OPENBASE_ATLAS_MEASURE names a file for the measurements.
func TestSiteAtlas(t *testing.T) {
	network := "openbase-atlas-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=atlas", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	fx := newAtlasFixture(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)

	first, _ := atlasRun(t, f, fx, f.key)

	// The atlas fills in the background; wait for what the second run needs.
	entries := func(key, site string) []map[string]any {
		var v struct{ Entries []map[string]any }
		f.json(t.Context(), "GET", "/v1/x/site-atlas?origin="+site, key, "").expect(t, 200, &v)
		return v.Entries
	}
	has := func(site, kind, key string) bool {
		for _, e := range entries(f.key, site) {
			if e["kind"] == kind && strings.HasPrefix(e["key"].(string), key) {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(30 * time.Second)
	filled := func() bool {
		return has(fx.shop, "affordance", "search:") && has(fx.login, "affordance", "login:") && has(fx.listing, "limit", "429")
	}
	for !filled() {
		if time.Now().After(deadline) {
			t.Fatalf("atlas not filled: shop %v\nlogin %v\nlisting %v", entries(f.key, fx.shop), entries(f.key, fx.login), entries(f.key, fx.listing))
		}
		time.Sleep(500 * time.Millisecond)
	}
	for _, want := range [][3]string{{fx.shop, "endpoint", "GET /api/search"}, {fx.shop, "endpoint", "GET /search"}, {fx.login, "endpoint", "GET /api/me"},
		{fx.shop, "affordance", "pagination:"}, {fx.shop, "affordance", "filter:"}} {
		if !has(want[0], want[1], want[2]) {
			t.Errorf("no %s %s on %s: %v", want[1], want[2], want[0], entries(f.key, want[0]))
		}
	}

	second, notes := atlasRun(t, f, fx, f.key)
	for i, want := range []string{`- search: type into input[name="q"] (form GET /search)`, `- login: user input[name="email"], password input[name="password"], submit button[type="submit"]`, "- pacing: HTTP 429 seen "} {
		if !strings.Contains(notes[i], want) {
			t.Errorf("second run note %d lacks %q:\n%s", i, want, notes[i])
		}
		if lines := strings.Count(notes[i][strings.Index(notes[i], "site atlas for"):], "\n") + 1; lines > 5 {
			t.Errorf("note %d is %d lines", i, lines)
		}
	}
	for _, site := range []string{"shop", "login", "listing"} {
		t.Logf("%s: first run %+v, second run %+v", site, *first[site], *second[site])
		// On the rate-limited site the saving is in requests and retries,
		// not in what the agent reads.
		if site == "listing" {
			if second[site].Loads >= first[site].Loads || second[site].Calls > first[site].Calls {
				t.Errorf("%s: the second run was not cheaper: %+v vs %+v", site, *second[site], *first[site])
			}
			continue
		}
		if second[site].Calls > first[site].Calls || second[site].Tokens >= first[site].Tokens {
			t.Errorf("%s: the second run was not cheaper: %+v vs %+v", site, *second[site], *first[site])
		}
	}
	if second["listing"].Limited != 0 || first["listing"].Limited == 0 {
		t.Errorf("listing: rate limited %d times in the first run, %d in the second", first["listing"].Limited, second["listing"].Limited)
	}
	// Used through the form: the search box and login form are confirmed.
	for _, site := range []string{fx.shop, fx.login} {
		used := false
		for _, e := range entries(f.key, site) {
			used = used || (e["kind"] == "affordance" && e["source"] == "used")
		}
		if !used {
			t.Errorf("no affordance confirmed by use on %s: %v", site, entries(f.key, site))
		}
	}
	if path := os.Getenv("OPENBASE_ATLAS_MEASURE"); path != "" {
		b, _ := json.MarshalIndent(map[string]any{"firstRun": first, "secondRun": second, "notes": notes}, "", "  ")
		if err := safefile.WriteAtomic(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Nothing secret or personal is kept, in any entry of any site.
	for _, site := range []string{fx.shop, fx.login, fx.listing} {
		raw := f.json(t.Context(), "GET", "/v1/x/site-atlas?origin="+site, f.key, "")
		for _, secret := range []string{atlasEmail, "alice", atlasPassword, atlasCookie, atlasBearer, "4815162342", "kettle", "Welcome", "Sign in", "Search products"} {
			if strings.Contains(string(raw.data), secret) {
				t.Fatalf("the atlas for %s kept %q: %s", site, secret, raw.data)
			}
		}
	}

	// The tool reads it; other projects see nothing.
	a := connectHTTP(t, f, f.key)
	out, _ := a.call("site_atlas", map[string]any{"url": fx.shop + "/anything", "kind": "endpoint"})
	if !strings.Contains(out, "GET /api/search?q (json) HTTP 200, auth none, shape ") {
		t.Fatalf("site_atlas:\n%s", out)
	}
	if out, _ := a.call("site_atlas", map[string]any{"origin": fx.login, "kind": "endpoint"}); !strings.Contains(out, "auth bearer") {
		t.Fatalf("site_atlas login endpoints:\n%s", out)
	}
	if e := entries(f.otherKey, fx.shop); len(e) != 0 {
		t.Fatalf("another project sees the atlas: %v", e)
	}

	// Compiled skills register over the API, show in the note, and a program
	// carrying a literal secret is refused.
	hash := strings.Repeat("ab", 32)
	f.json(t.Context(), "PUT", "/v1/x/site-atlas/skills", f.key, `{"origin":"`+fx.login+`","name":"login","ref":"compiled:login.1","version":1,"params":["email","password"],"hash":"`+hash+`","program":{"steps":[{"action":"fill","selector":"input[name=email]","value":"{{email}}"}]}}`).expect(t, 200, nil)
	f.json(t.Context(), "PUT", "/v1/x/site-atlas/skills", f.key, `{"origin":"`+fx.login+`","name":"login","ref":"compiled:login.2","version":2,"hash":"`+hash+`","program":{"steps":[{"action":"fill","password":"`+atlasPassword+`"}]}}`).expect(t, 400, nil)
	b := connectHTTP(t, f, f.key)
	if out, _ := b.call("navigate", map[string]any{"url": fx.login + "/account/login", "observe": "none"}); !strings.Contains(out, "- skills: login v1") {
		t.Fatalf("no skill in the note:\n%s", out)
	}
	b.call("session_release", map[string]any{})

	// Strict privacy: nothing is learned.
	f.json(t.Context(), "PUT", "/v1/x/privacy", f.otherKey, `{"privacy":"strict"}`).expect(t, 200, nil)
	other := connectHTTP(t, f, f.otherKey)
	other.call("navigate", map[string]any{"url": fx.shop + "/"})
	time.Sleep(3 * time.Second)
	if e := entries(f.otherKey, fx.shop); len(e) != 0 {
		t.Fatalf("a strict project taught the atlas: %v", e)
	}
}
