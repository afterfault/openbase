//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// compileSite serves the fixture workflows compile is tested and measured
// on: a product search over a JSON API (XHR), a note form whose POST needs a
// fresh CSRF token, a GraphQL query, and a page reached by a link. renamed
// renames the docs link; costField renames the search API's price field.
type compileSite struct {
	url       string
	renamed   atomic.Bool
	costField atomic.Bool
	mu        sync.Mutex
	tokens    map[string]bool
	issued    []string
	notes     []string
	searches  atomic.Int64
}

func newCompileSite(t *testing.T, host string) *compileSite {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	s := &compileSite{url: "http://" + ln.Addr().String(), tokens: map[string]bool{}}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}

const searchPage = `<!doctype html><title>Shop</title><main><label for="q-8f3a9c2b1d7e">Search products</label>
<input id="q-8f3a9c2b1d7e" class="css-9x8y7z"> <button class="css-1x2y3z" onclick="go()">Search</button><ul id="out"></ul></main>
<script>
async function go() {
  var q = document.getElementById('q-8f3a9c2b1d7e').value;
  var r = await fetch('/api/search?q=' + encodeURIComponent(q) + '&page=1', {headers: {accept: 'application/json'}});
  var d = await r.json();
  document.getElementById('out').innerHTML = d.items.map(function (i) { return '<li>' + i.name + '</li>'; }).join('') + '<li>results</li>';
}
// Like a search widget that takes over its form once used, typing replaces
// the button with a copy: a ref to the old one goes stale.
var swapped = false;
document.getElementById('q-8f3a9c2b1d7e').addEventListener('input', function () {
  if (swapped) return;
  swapped = true;
  var b = document.querySelector('button');
  b.replaceWith(b.cloneNode(true));
});
</script>`

const notesPage = `<!doctype html><title>Notes</title><meta name="csrf-token" content="TOKEN">
<main><label for="title-a1b2c3">Note title</label><input id="title-a1b2c3"> <button onclick="save()">Save</button><p id="done"></p></main>
<script>
async function save() {
  var t = document.querySelector('meta[name=csrf-token]').content;
  var r = await fetch('/api/notes', {method: 'POST', headers: {'content-type': 'application/json', 'x-csrf-token': t},
    body: JSON.stringify({title: document.getElementById('title-a1b2c3').value})});
  var d = await r.json();
  document.getElementById('done').textContent = 'saved ' + d.id;
}
</script>`

const booksPage = `<!doctype html><title>Books</title><main><label for="g-77f3a1">Genre</label>
<select id="g-77f3a1"><option value="sf">Science fiction</option><option value="fantasy">Fantasy</option></select>
<button onclick="show()">Show books</button><ul id="out"></ul></main>
<script>
async function show() {
  var g = document.getElementById('g-77f3a1').value;
  var r = await fetch('/graphql', {method: 'POST', headers: {'content-type': 'application/json'},
    body: JSON.stringify({query: 'query Books($genre: String!) { books(genre: $genre) { title author } }', variables: {genre: g}})});
  var d = await r.json();
  document.getElementById('out').innerHTML = d.data.books.map(function (b) { return '<li>' + b.title + '</li>'; }).join('') + '<li>listed</li>';
}
</script>`

var books = map[string][]map[string]string{
	"sf":      {{"title": "Dune", "author": "Frank Herbert"}, {"title": "Hyperion", "author": "Dan Simmons"}},
	"fantasy": {{"title": "Earthsea", "author": "Ursula K. Le Guin"}},
}

func (s *compileSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/search":
		_, _ = io.WriteString(w, searchPage)
	case "/api/search":
		s.searches.Add(1)
		q := r.URL.Query().Get("q")
		field := "price"
		if s.costField.Load() {
			field = "cost"
		}
		reply(map[string]any{"total": 2, "items": []map[string]any{{"name": q + " one", field: 10.5}, {"name": q + " two", field: 20}}})
	case "/notes":
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		tok := hex.EncodeToString(b)
		s.mu.Lock()
		s.tokens[tok] = true
		s.issued = append(s.issued, tok)
		s.mu.Unlock()
		_, _ = io.WriteString(w, strings.Replace(notesPage, "TOKEN", tok, 1))
	case "/api/notes":
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method != http.MethodPost || !s.tokens[r.Header.Get("X-Csrf-Token")] {
			w.WriteHeader(http.StatusForbidden)
			reply(map[string]string{"error": "bad token"})
			return
		}
		delete(s.tokens, r.Header.Get("X-Csrf-Token")) // one use
		var in struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.notes = append(s.notes, in.Title)
		reply(map[string]any{"id": len(s.notes), "title": in.Title})
	case "/books":
		_, _ = io.WriteString(w, booksPage)
	case "/graphql":
		var in struct {
			Query     string
			Variables map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		reply(map[string]any{"data": map[string]any{"books": books[in.Variables["genre"]]}})
	case "/docs":
		name := "Pricing"
		if s.renamed.Load() {
			name = "Plans"
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><title>Docs</title><nav><a class="sc-bdVaJa" href="/docs/pricing">%s</a> <a href="/docs/faq">FAQ</a></nav>`, name)
	case "/docs/pricing":
		_, _ = io.WriteString(w, `<!doctype html><title>Pricing</title><main><h1>Pricing</h1><p>Team plan: 12 dollars a month.</p></main>`)
	default:
		http.NotFound(w, r)
	}
}

func (s *compileSite) noteList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.notes...)
}

// compileAPI calls the control plane's HTTP API with the project's key.
func compileAPI(t *testing.T, f *stack, method, path string, body any, out any) int {
	t.Helper()
	return compileAPIAs(t, f, f.key, method, path, body, out)
}

func compileAPIAs(t *testing.T, f *stack, key, method, path string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, f.base+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-BB-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	if out != nil {
		if s, ok := out.(*string); ok {
			*s = string(raw)
		} else if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
		}
	}
	return res.StatusCode
}

type compiledRun struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionId"`
	Status    string          `json:"status"`
	Version   int             `json:"version"`
	Promoted  int             `json:"promoted"`
	Candidate int             `json:"candidate"`
	Error     string          `json:"error"`
	Output    json.RawMessage `json:"output"`
	Need      struct {
		Kind     string   `json:"kind"`
		Step     string   `json:"step"`
		Selector string   `json:"selector"`
		Snapshot string   `json:"snapshot"`
		Expected []string `json:"expected"`
		Got      []string `json:"got"`
	} `json:"need"`
}

func runCompiled(t *testing.T, f *stack, name string, params map[string]any, repair string) (compiledRun, time.Duration) {
	t.Helper()
	var r compiledRun
	start := time.Now()
	code := compileAPI(t, f, "POST", "/v1/x/compiled/"+name+"/run", map[string]any{"params": params, "repair": repair, "waitMs": 120000}, &r)
	if code != http.StatusOK {
		t.Fatalf("run %s: %d %+v", name, code, r)
	}
	// A run that ended has given its session back: a caller may start
	// the next run at once, within the project's concurrency limit.
	if r.SessionID != "" && (r.Status == "succeeded" || r.Status == "failed") {
		sess, err := f.db.Get(t.Context(), f.project, r.SessionID)
		if err != nil {
			t.Fatalf("run %s: session %s: %v", name, r.SessionID, err)
		}
		if sess.Live() {
			t.Fatalf("run %s answered %s while its session %s was still %s", name, r.Status, r.SessionID, sess.Status)
		}
	}
	return r, time.Since(start)
}

// dumpRun logs what the recorded run of a compiled function stored.
func dumpRun(t *testing.T, f *stack, name string) {
	fn, err := f.db.CompiledFn(t.Context(), f.project, name)
	if err != nil {
		t.Log(err)
		return
	}
	steps, err := f.db.Steps(t.Context(), f.project, fn.SourceRun, 0, 100)
	t.Logf("run %s: %d steps, err %v", fn.SourceRun, len(steps), err)
	for _, s := range steps {
		t.Logf("step %d %s in=%s out=%.3000s", s.Seq, s.Name, s.Input, s.Output)
	}
}

// record runs a workflow as an agent would over MCP, on a fresh connection
// (its own run), and compiles it under name.
func record(t *testing.T, f *stack, name string, steps func(a agent)) string {
	t.Helper()
	a := connectHTTP(t, f, f.key)
	a.call("run_start", map[string]any{"task": "record " + name, "compile": true})
	a.call("session_create", map[string]any{})
	steps(a)
	out, _ := a.call("compile_run", map[string]any{"name": name})
	a.call("session_release", map[string]any{})
	return out
}

// TestCompile records four workflows on fixture sites, compiles them, runs
// them without a model, and repairs one step when the site changes: a
// renamed link (a locator repair answered by the caller) and a renamed API
// field (a shape repair answered by the repair command).
func TestCompile(t *testing.T) {
	network := "openbase-compile-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=compile", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := newCompileSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	repairer := filepath.Join(t.TempDir(), "repair.sh")
	// The repair command reads the need on stdin and answers with a map.
	// It notes where it ran: an empty directory of its own.
	script := "#!/bin/sh\ncat > \"$0.need\"\n{ pwd; ls -A; } > \"$0.pwd\"\necho 'the price field is now cost:'\necho '{\"map\": {\"items[].price\": \"items[].cost\"}}'\n"
	if err := os.WriteFile(repairer, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_COMPILE_REPAIR_COMMAND", repairer)
	f := newStackOn(t, network)

	// 1. Search over XHR: becomes one protocol call.
	out := record(t, f, "search", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/search"})
		a.call("type", map[string]any{"selector": "#q-8f3a9c2b1d7e", "text": "laptop"})
		a.call("click", map[string]any{"selector": ".css-1x2y3z"})
		a.call("wait_for", map[string]any{"text": "results"})
	})
	for _, want := range []string{"compiled search", `"searchProducts"`, "protocol: call GET /api/search"} {
		if !strings.Contains(out, want) {
			dumpRun(t, f, "search")
			t.Fatalf("compile_run search: no %q in\n%s", want, out)
		}
	}
	// The same by refs, as agents usually act: the button's ref is stale
	// by the click, and the capture describes the element that replaced it.
	out = record(t, f, "search-refs", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/search"})
		snap, _ := a.call("snapshot", map[string]any{})
		ref := func(line string) string {
			for _, l := range strings.Split(snap, "\n") {
				if strings.Contains(l, line) && strings.Contains(l, "[ref=") {
					return strings.TrimSuffix(strings.SplitN(strings.SplitN(l, "[ref=", 2)[1], "]", 2)[0], "]")
				}
			}
			t.Fatalf("no %s in\n%s", line, snap)
			return ""
		}
		box, button := ref(`textbox "Search products"`), ref(`button "Search"`)
		a.call("type", map[string]any{"ref": box, "text": "laptop"})
		a.call("click", map[string]any{"ref": button})
	})
	if !strings.Contains(out, "protocol: call GET /api/search") {
		dumpRun(t, f, "search-refs")
		t.Fatalf("compile_run search-refs:\n%s", out)
	}
	before := site.searches.Load()
	r, _ := runCompiled(t, f, "search", map[string]any{"searchProducts": "desk lamp"}, "none")
	if r.Status != "succeeded" || !strings.Contains(string(r.Output), "desk lamp one") || site.searches.Load() != before+1 {
		t.Fatalf("search run: %+v (searches %d)", r, site.searches.Load()-before)
	}
	var bad struct{ Message string }
	if code := compileAPI(t, f, "POST", "/v1/x/compiled/search/run", map[string]any{"params": map[string]any{"nope": 1}}, &bad); code != http.StatusBadRequest {
		t.Fatalf("unknown input: %d %s", code, bad.Message)
	}

	// The API field changes: the repair command maps it, the run re-checks
	// the output shape and keeps the repair as candidate version 2, which
	// runs use once it is promoted.
	site.costField.Store(true)
	r, _ = runCompiled(t, f, "search", map[string]any{"searchProducts": "chair"}, "none")
	if r.Status != "failed" || !strings.Contains(r.Error, "price") {
		t.Fatalf("a changed field without repair: %+v", r)
	}
	// The repair command runs only for the projects the operator lists.
	if code := compileAPI(t, f, "POST", "/v1/x/compiled/search/run", map[string]any{"repair": "command"}, &bad); code != http.StatusBadRequest || !strings.Contains(bad.Message, "OPENBASE_COMPILE_REPAIR_PROJECTS") {
		t.Fatalf("a repair command for a project not listed: %d %s", code, bad.Message)
	}
	f.stop()
	t.Setenv("OPENBASE_COMPILE_REPAIR_PROJECTS", f.project)
	f.start(t)
	if code := compileAPIAs(t, f, f.otherKey, "POST", "/v1/x/compiled/search/run", map[string]any{"repair": "command"}, &bad); code != http.StatusBadRequest || !strings.Contains(bad.Message, "OPENBASE_COMPILE_REPAIR_PROJECTS") {
		t.Fatalf("another project's repair command: %d %s", code, bad.Message)
	}
	r, _ = runCompiled(t, f, "search", map[string]any{"searchProducts": "chair"}, "command")
	if r.Status != "succeeded" || r.Promoted != 0 || r.Candidate != 2 || !strings.Contains(string(r.Output), `"price":10.5`) {
		t.Fatalf("shape repair: %+v", r)
	}
	need, _ := os.ReadFile(repairer + ".need")
	if !strings.Contains(string(need), "items[].cost") || strings.Contains(string(need), f.key) {
		t.Fatalf("the repair command was asked:\n%s", need)
	}
	ran, _ := os.ReadFile(repairer + ".pwd")
	if dir := strings.Fields(string(ran)); len(dir) != 1 || !strings.Contains(dir[0], "openbase-repair-") {
		t.Fatalf("the repair command ran in %q, want an empty directory of its own", ran)
	} else if _, err := os.Stat(dir[0]); !os.IsNotExist(err) {
		t.Fatalf("the repair command's directory was left behind: %v", err)
	}
	r, _ = runCompiled(t, f, "search", map[string]any{"searchProducts": "chair"}, "none")
	if r.Status != "failed" || r.Version != 1 {
		t.Fatalf("a candidate was used before it was promoted: %+v", r)
	}
	var promoted struct{ Manifest struct{ Version int } }
	if code := compileAPI(t, f, "POST", "/v1/x/compiled/search/versions/2/promote", nil, &promoted); code != http.StatusOK || promoted.Manifest.Version != 2 {
		t.Fatalf("promote: %d %+v", code, promoted)
	}
	if code := compileAPI(t, f, "POST", "/v1/x/compiled/search/versions/2/promote", nil, &bad); code != http.StatusConflict {
		t.Fatalf("promote twice: %d %s", code, bad.Message)
	}
	r, _ = runCompiled(t, f, "search", map[string]any{"searchProducts": "chair"}, "none")
	if r.Status != "succeeded" || r.Version != 2 {
		t.Fatalf("version 2 run: %+v", r)
	}

	// 2. A form POST with a CSRF token: the token is read fresh each run.
	out = record(t, f, "notes", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/notes"})
		a.call("type", map[string]any{"selector": "#title-a1b2c3", "text": "first note"})
		a.call("click", map[string]any{"selector": "button"})
		a.call("wait_for", map[string]any{"text": "saved"})
	})
	if !strings.Contains(out, "call POST /api/notes") {
		t.Fatalf("compile_run notes:\n%s", out)
	}
	for _, title := range []string{"second note", "third note"} {
		r, _ = runCompiled(t, f, "notes", map[string]any{"noteTitle": title}, "none")
		if r.Status != "succeeded" || !strings.Contains(string(r.Output), title) {
			t.Fatalf("notes run: %+v", r)
		}
	}
	if got := strings.Join(site.noteList(), ","); got != "first note,second note,third note" {
		t.Fatalf("notes saved: %s", got)
	}
	// No CSRF token the site issued is kept in the function or its
	// Playwright program: the runner reads a fresh one each time.
	var manifest, program string
	compileAPI(t, f, "GET", "/v1/x/compiled/notes", nil, &manifest)
	compileAPI(t, f, "GET", "/v1/x/compiled/notes/versions/1/playwright", nil, &program)
	site.mu.Lock()
	issued := slices.Clone(site.issued)
	site.mu.Unlock()
	if len(issued) < 3 {
		t.Fatalf("the site issued %d tokens", len(issued))
	}
	for _, tok := range issued {
		if strings.Contains(manifest, tok) || strings.Contains(program, tok) {
			t.Fatalf("token %s is kept in the function:\n%s\n%s", tok, manifest, program)
		}
	}
	if !strings.Contains(manifest, "{{fresh:") {
		t.Fatalf("the notes function does not read a fresh token:\n%s", manifest)
	}

	// 3. A GraphQL query: a read, so a protocol step that is not mutating.
	out = record(t, f, "books", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/books"})
		a.call("select_option", map[string]any{"selector": "#g-77f3a1", "values": []string{"fantasy"}})
		a.call("click", map[string]any{"selector": "button"})
		a.call("wait_for", map[string]any{"text": "listed"})
	})
	if !strings.Contains(out, "call POST /graphql") {
		t.Fatalf("compile_run books:\n%s", out)
	}
	r, _ = runCompiled(t, f, "books", map[string]any{"genre": "sf"}, "none")
	if r.Status != "succeeded" || !strings.Contains(string(r.Output), "Hyperion") {
		t.Fatalf("books run: %+v", r)
	}

	// 4. A link and a read: UI steps. The link is renamed; the run pauses
	// at that one step, the caller answers, and version 2 is promoted.
	out = record(t, f, "pricing", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/docs"})
		a.call("click", map[string]any{"selector": "a.sc-bdVaJa"})
		a.call("extract", map[string]any{"selector": "main", "format": "text"})
	})
	if !strings.Contains(out, `ui: click link "Pricing"`) {
		t.Fatalf("compile_run pricing:\n%s", out)
	}
	if strings.Contains(out, "sc-bdVaJa") {
		t.Fatalf("a generated class was kept:\n%s", out)
	}
	r, _ = runCompiled(t, f, "pricing", nil, "none")
	if r.Status != "succeeded" || !strings.Contains(string(r.Output), "12 dollars") {
		t.Fatalf("pricing run: %+v", r)
	}
	site.renamed.Store(true)
	a := connectHTTP(t, f, f.key)
	paused, _ := a.call("run_function", map[string]any{"function": "pricing", "waitMs": 60000})
	if !strings.Contains(paused, "paused at s2") || !strings.Contains(paused, `role=link[name="Pricing"][exact]`) || !strings.Contains(paused, "Plans") {
		t.Fatalf("run_function did not pause at the link:\n%s", paused)
	}
	runID := strings.Fields(strings.TrimPrefix(paused, "run "))[0]
	runID = strings.TrimSuffix(runID, ":")
	// An answer that uses a class name is refused; the run stays paused
	// for a better one.
	if msg := a.fail("repair_step", map[string]any{"runId": runID, "selector": "a.sc-bdVaJa"}); !strings.Contains(msg, "class") {
		t.Fatalf("class selector answer: %s", msg)
	}
	var st compiledRun
	compileAPI(t, f, "GET", "/v1/x/compiled-runs/"+runID, nil, &st)
	if st.Status != "paused" {
		t.Fatalf("after a refused answer: %+v", st)
	}
	done, _ := a.call("repair_step", map[string]any{"runId": runID, "selector": `role=link[name="Plans"][exact]`, "waitMs": 60000})
	if !strings.Contains(done, "succeeded") || !strings.Contains(done, "promoted version 2") || !strings.Contains(done, "12 dollars") {
		t.Fatalf("repair_step:\n%s", done)
	}
	r, _ = runCompiled(t, f, "pricing", nil, "none")
	if r.Status != "succeeded" || r.Version != 2 {
		t.Fatalf("pricing version 2: %+v", r)
	}
	var vs struct {
		Versions []struct {
			Version int    `json:"version"`
			Reason  string `json:"reason"`
		} `json:"versions"`
	}
	compileAPI(t, f, "GET", "/v1/x/compiled/pricing/versions", nil, &vs)
	if len(vs.Versions) != 2 {
		t.Fatalf("versions %+v", vs)
	}
	var ts string
	compileAPI(t, f, "GET", "/v1/x/compiled/pricing/versions/2/playwright", nil, &ts)
	if !strings.Contains(ts, `getByRole("link", { name: "Plans", exact: true })`) {
		t.Fatalf("playwright:\n%s", ts)
	}
	// Another project sees none of it: not the function, not its runs,
	// and it cannot compile this project's recorded run.
	other := connectHTTP(t, f, f.otherKey)
	if msg := other.fail("run_function", map[string]any{"function": "pricing"}); !strings.Contains(strings.ToLower(msg), "not found") {
		t.Fatalf("another project ran the function: %s", msg)
	}
	fn, err := f.db.CompiledFn(t.Context(), f.project, "pricing")
	if err != nil {
		t.Fatal(err)
	}
	var body string
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/x/compiled/pricing"},
		{"GET", "/v1/x/compiled-runs/" + r.ID},
		{"POST", "/v1/x/compiled-runs/" + r.ID + "/repair"},
		{"POST", "/v1/x/runs/" + fn.SourceRun + "/compile"},
		{"DELETE", "/v1/x/compiled/pricing"},
	} {
		var in any
		switch {
		case strings.HasSuffix(c.path, "/compile"):
			in = map[string]any{"name": "stolen"}
		case strings.HasSuffix(c.path, "/repair"):
			in = map[string]any{"abort": true}
		}
		if code := compileAPIAs(t, f, f.otherKey, c.method, c.path, in, &body); code != http.StatusNotFound {
			t.Fatalf("another project: %s %s answered %d %s", c.method, c.path, code, body)
		}
	}
	if _, err := f.db.CompiledFn(t.Context(), f.project, "pricing"); err != nil {
		t.Fatalf("the function is gone after another project's delete: %v", err)
	}
}
