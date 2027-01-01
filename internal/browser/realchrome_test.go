// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests drive a real Chromium. They find one through
// OPENBASE_TEST_CHROME, Playwright's download or PATH (skipping snap builds,
// whose confined /tmp hides the profile directory). Without one they skip on
// a developer machine and fail on CI (CI=true), where they must run; a
// Chromium named in OPENBASE_TEST_CHROME, or any on CI, must start.

// onCI reports a CI run, where a missing or broken Chromium is a failure.
func onCI() bool { return os.Getenv("CI") == "true" }

func testChrome(t *testing.T) (bin string, required bool) {
	t.Helper()
	if p := os.Getenv("OPENBASE_TEST_CHROME"); p != "" {
		return p, true
	}
	if home, err := os.UserHomeDir(); err == nil {
		if m, _ := filepath.Glob(filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome")); len(m) > 0 {
			return m[len(m)-1], onCI()
		}
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(n); err == nil && !snapped(p) {
			return p, onCI()
		}
	}
	if onCI() {
		t.Fatal("no Chromium on CI: set OPENBASE_TEST_CHROME to a non-snap Chromium (the runners use Chrome for Testing)")
	}
	t.Skip("no Chromium: set OPENBASE_TEST_CHROME to run the real-browser tests")
	return "", false
}

// snapped reports a snap build or its wrapper.
func snapped(p string) bool {
	if strings.HasPrefix(p, "/snap/") {
		return true
	}
	if r, err := filepath.EvalSymlinks(p); err == nil && (strings.HasPrefix(r, "/snap/") || r == "/usr/bin/snap") {
		return true
	}
	b, err := os.ReadFile(p)
	return err == nil && len(b) < 64<<10 && strings.Contains(string(b), "/snap/")
}

// realBrowser starts a headless Chromium and a server for pages (path to
// HTML), and returns a Browser on it and the server's base URL.
func realBrowser(t *testing.T, pages map[string]string) (*Browser, string) {
	t.Helper()
	return realBrowserWith(t, pages, nil, ShimOff)
}

// realBrowserArgs is realBrowser with extra Chromium flags.
func realBrowserArgs(t *testing.T, pages map[string]string, flags ...string) (*Browser, string) {
	t.Helper()
	return realBrowserWith(t, pages, flags, ShimOff)
}

// realBrowserWith is realBrowser with extra Chromium flags and a WebMCP
// shim mode.
func realBrowserWith(t *testing.T, pages map[string]string, flags []string, shim ShimMode) (*Browser, string) {
	t.Helper()
	bin, required := testChrome(t)
	dir, err := os.MkdirTemp("", "openbase-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	args := append([]string{"--headless=new", "--no-sandbox", "--disable-gpu", "--remote-debugging-port=0", "--user-data-dir=" + dir}, flags...)
	cmd := exec.Command(bin, append(args, "about:blank")...) // #nosec G204 -- the test's own Chromium and flags
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	var ws string
	for i := 0; i < 150 && ws == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		if b, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort")); err == nil {
			if l := strings.Split(strings.TrimSpace(string(b)), "\n"); len(l) == 2 {
				ws = "ws://127.0.0.1:" + l[0] + l[1]
			}
		}
	}
	if ws == "" {
		if !required {
			t.Skipf("%s did not start in 15 s; set OPENBASE_TEST_CHROME to a Chromium that runs here", bin)
		}
		t.Fatal("chrome did not start")
	}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		page := pages[r.URL.Path]
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)
	d := NewDriver(func(context.Context, string) (string, string, error) { return ws, "", nil }, slog.New(slog.DiscardHandler))
	d.SetWebMCPShim(shim)
	t.Cleanup(d.Close)
	// The driver bounds each CDP handshake at wsrelay.LocalHandshake (5 s). A
	// loaded CI host (go test -race runs packages in parallel) can take longer
	// than that to answer a fresh Chrome's first handshake, so keep trying
	// within the test's own 30 s budget instead of failing on the first try.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var b *Browser
	for {
		if b, err = d.Get(ctx, "s1"); err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b, srv.URL
}

func open(t *testing.T, b *Browser, url string) {
	t.Helper()
	if _, err := b.Navigate(t.Context(), "", url, 30*time.Second); err != nil {
		t.Fatal(err)
	}
}

func jsValue(t *testing.T, b *Browser, expr string) string {
	t.Helper()
	raw, err := b.Evaluate(t.Context(), "", expr)
	if err != nil {
		t.Fatalf("evaluate %s: %v", expr, err)
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return fmt.Sprint(v)
}

func snapshotRefs(t *testing.T, b *Browser, role, name string) []string {
	t.Helper()
	snap, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(regexp.QuoteMeta(role+" "+fmt.Sprintf("%q", name)) + ` \[ref=(e\d+)\]`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(snap, -1) {
		out = append(out, m[1])
	}
	return out
}

const rowsHTML = "<ul id=l></ul><p id=out></p><script>" +
	"let rows=['A','B','C'];" +
	"function render(){const l=document.getElementById('l');l.innerHTML='';for(const r of rows){const li=document.createElement('li');li.textContent='Row '+r+' ';const b=document.createElement('button');b.textContent='Delete';b.onclick=()=>{document.getElementById('out').textContent+='deleted '+r+';';rows=rows.filter(x=>x!==r);render();};li.appendChild(b);l.appendChild(li);}}" +
	"render();</script>"

// TestRealStaleRefAmongLookalikesIsRefused: a list re-renders after a row
// is deleted; the ref for row B now matches two "Delete" buttons, so the
// click is refused with the candidates instead of hitting another row.
func TestRealStaleRefAmongLookalikesIsRefused(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/rows": rowsHTML})
	open(t, b, base+"/rows")
	refs := snapshotRefs(t, b, "button", "Delete")
	if len(refs) != 3 {
		t.Fatalf("refs %v", refs)
	}
	ctx := t.Context()
	if err := b.Click(ctx, "", Target{Ref: refs[0]}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	err := b.Click(ctx, "", Target{Ref: refs[1]}, ClickOptions{})
	if out := jsValue(t, b, "document.getElementById('out').textContent"); out != "deleted A;" {
		t.Fatalf("a stale ref acted on a guess: the page did %q (err %v)", out, err)
	}
	if err == nil || !strings.Contains(err.Error(), "not certain") || !regexp.MustCompile(`\(e\d+, e\d+\)`).MatchString(err.Error()) {
		t.Fatalf("error does not list the candidates: %v", err)
	}
}

// TestRealUniqueRefFollowsRerender: an element the page re-renders, with a
// role and name nothing else has, is found again under the same ref.
func TestRealUniqueRefFollowsRerender(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/s": "<div id=w></div><p id=n>0</p><script>let n=0;" +
		"function r(){document.getElementById('w').innerHTML='<button>Save</button>';document.querySelector('#w button').onclick=()=>{n++;document.getElementById('n').textContent=n;r();};}r();</script>"})
	open(t, b, base+"/s")
	refs := snapshotRefs(t, b, "button", "Save")
	if len(refs) != 1 {
		t.Fatalf("refs %v", refs)
	}
	for range 2 {
		if err := b.Click(t.Context(), "", Target{Ref: refs[0]}, ClickOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := jsValue(t, b, "document.getElementById('n').textContent"); n != "2" {
		t.Fatalf("clicks counted %s, want 2", n)
	}
}

// TestRealRefFromEarlierPageIsRefused: Chromium reuses node IDs across
// documents, so a ref from the page before a navigation could name an
// element of the new page. It is refused until a new snapshot.
func TestRealRefFromEarlierPageIsRefused(t *testing.T) {
	for name, second := range map[string]string{
		"same layout":  "<h1>Account</h1><button onclick=\"document.title='DELETED ACCOUNT'\">Delete</button>",
		"other layout": "<h1>Account</h1><p>x</p><p>y</p><button onclick=\"document.title='DELETED ACCOUNT'\">Delete</button>",
	} {
		t.Run(name, func(t *testing.T) {
			b, base := realBrowser(t, map[string]string{
				"/a": "<h1>Drafts</h1><button onclick=\"document.title='A'\">Delete</button>",
				"/b": second,
			})
			open(t, b, base+"/a")
			refs := snapshotRefs(t, b, "button", "Delete")
			if len(refs) != 1 {
				t.Fatalf("refs %v", refs)
			}
			open(t, b, base+"/b")
			err := b.Click(t.Context(), "", Target{Ref: refs[0]}, ClickOptions{})
			if title := jsValue(t, b, "document.title"); title != "" {
				t.Fatalf("a ref from /a acted on /b: title %q", title)
			}
			if err == nil || !strings.Contains(err.Error(), "earlier page") {
				t.Fatalf("want an earlier-page error, got %v", err)
			}
			now := snapshotRefs(t, b, "button", "Delete")
			if len(now) != 1 {
				t.Fatalf("refs %v", now)
			}
			if err := b.Click(t.Context(), "", Target{Ref: now[0]}, ClickOptions{}); err != nil {
				t.Fatal(err)
			}
			if title := jsValue(t, b, "document.title"); title != "DELETED ACCOUNT" {
				t.Fatalf("a fresh ref did not act: title %q", title)
			}
		})
	}
}

const comboHTML = "<nav><ul class='menu'><li><a href='#x' onclick=\"document.getElementById('out').textContent='NAV CLICKED';return false\">Large appliances</a></li></ul></nav>" +
	"<div id=combo role=combobox aria-expanded=false aria-controls=lb tabindex=0 style='width:120px;height:30px' onclick='openList()'>Size</div><p id=out></p>" +
	"<script>function openList(){const lb=document.createElement('div');lb.id='lb';lb.setAttribute('role','listbox');for(const s of ['Small','Large']){const o=document.createElement('div');o.setAttribute('role','option');o.textContent=s;o.onclick=()=>{document.getElementById('combo').textContent=s;document.getElementById('out').textContent='picked '+s;lb.remove();};lb.appendChild(o);}document.body.appendChild(lb);document.getElementById('combo').setAttribute('aria-expanded','true');}</script>"

// TestRealComboboxPicksFromItsOwnPopup: a page menu has "Large appliances";
// select_option(Large) must pick the option in the combobox's listbox, also
// when the value is only part of the option's label.
func TestRealComboboxPicksFromItsOwnPopup(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/c": comboHTML})
	for _, want := range []string{"Large", "Larg"} {
		open(t, b, base+"/c")
		picked, err := b.Select(t.Context(), "", Target{Selector: "#combo"}, []string{want})
		if err != nil {
			t.Fatal(err)
		}
		if out := jsValue(t, b, "document.getElementById('out').textContent"); out != "picked Large" || !slices.Equal(picked, []string{"Large"}) {
			t.Fatalf("select_option(%s) did %q, picked %v", want, out, picked)
		}
	}
}

// TestRealCallsOnOneTabDoNotInterleave: two calls typing into different
// fields of one tab at once must each finish before the other starts.
func TestRealCallsOnOneTabDoNotInterleave(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/f": "<input id=a><input id=bb>"})
	open(t, b, base+"/f")
	ctx := t.Context()
	for i := range 10 {
		jsValue(t, b, "document.getElementById('a').value='';document.getElementById('bb').value='';1")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() { defer wg.Done(); errs[0] = b.Type(ctx, "", Target{Selector: "#a"}, "alice@example.com", false) }()
		go func() { defer wg.Done(); errs[1] = b.Type(ctx, "", Target{Selector: "#bb"}, "hunter2", false) }()
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		if got := jsValue(t, b, "document.getElementById('a').value+'|'+document.getElementById('bb').value"); got != "alice@example.com|hunter2" {
			t.Fatalf("iteration %d: the fields hold %q", i, got)
		}
	}
}

// TestRealSelectorLists: each alternative of a list compiles on its own and
// the matches are united in document order, inside any >> scope.
func TestRealSelectorLists(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/s": "<div id=box class=card><span>Hello</span><p id=in>in</p></div><p id=far>far away</p>" +
		"<a href='#' onclick=\"document.title='LOGIN';return false\">Log in</a>"})
	open(t, b, base+"/s")
	if err := b.Click(t.Context(), "", Target{Selector: "button:has-text(\"Log in\"), a:has-text(\"Log in\")"}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	if title := jsValue(t, b, "document.title"); title != "LOGIN" {
		t.Fatalf("title %q", title)
	}
	for sel, want := range map[string]string{
		"div.card:has-text(\"Hello\") > span, p": "SPAN,P#in,P#far",
		"#box >> span:has-text(\"Hello\"), p":    "SPAN,P#in",
		"p, span:visible":                        "SPAN,P#in,P#far",
	} {
		expr, err := allExpr(sel)
		if err != nil {
			t.Fatal(err)
		}
		if got := jsValue(t, b, "("+expr+").map(e => e.tagName + (e.id ? '#' + e.id : '')).join(',')"); got != want {
			t.Errorf("%s matched %s, want %s", sel, got, want)
		}
	}
}

// TestRealSelectorEdgeCases: forms agents write that Playwright accepts.
func TestRealSelectorEdgeCases(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/s": "<button onclick=\"document.title='SAVE'\">Save</button><a href='#' onclick=\"document.title='ACCT';return false\">Don't have an account?</a>" +
		"<div class=x onclick=\"document.title='DIV'\"><p>m1</p><p>m2</p></div>"})
	open(t, b, base+"/s")
	for sel, want := range map[string]string{
		"role=button[name=\"save\"i]": "SAVE",
		"text=Don't have an account?": "ACCT",
		"a:has-text(Don't)":           "ACCT",
		"div:has(:has-text(\"m1\"))":  "DIV",
	} {
		jsValue(t, b, "document.title='';1")
		if err := b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if title := jsValue(t, b, "document.title"); title != want {
			t.Errorf("%s: title %q, want %q", sel, title, want)
		}
	}
	expr, err := allExpr("p:text-matches(\"m\", \"g\")")
	if err != nil {
		t.Fatal(err)
	}
	if n := jsValue(t, b, "("+expr+").length"); n != "2" {
		t.Fatalf("text-matches with the g flag matched %s of 2", n)
	}
}

// TestRealDialogsDoNotBlockTheTab: an action that opens a dialog returns at
// once, handle_dialog answers it while the tab is otherwise idle, and a
// navigation stopped by beforeunload leaves the tab usable.
func TestRealDialogsDoNotBlockTheTab(t *testing.T) {
	b, base := realBrowser(t, map[string]string{
		"/d": "<button id=c onclick=\"document.title=confirm('Delete this item?')?'yes':'no'\">Del</button><button id=m onmousedown=\"alert('down')\">MD</button>",
		// The handler is set while the page loads. Chrome's browser process
		// learns of it a moment later and navigates without asking until then,
		// so one set by the click just before the navigation could be missed.
		// The click is the user activation that the dialog needs.
		"/bu":    "<button id=x>edit</button><script>window.onbeforeunload=e=>{e.preventDefault();e.returnValue='x'}</script>",
		"/other": "<h1>other</h1>",
	})
	ctx := t.Context()
	open(t, b, base+"/d")
	for _, sel := range []string{"#c", "#m"} {
		start := time.Now()
		err := b.Click(ctx, "", Target{Selector: sel}, ClickOptions{})
		var de *DialogError
		if !errors.As(err, &de) || time.Since(start) > 5*time.Second {
			t.Fatalf("click %s: %v after %v", sel, err, time.Since(start))
		}
		if err := b.HandleDialog(ctx, "", true, ""); err != nil {
			t.Fatal(err)
		}
	}
	if title := jsValue(t, b, "document.title"); title != "yes" {
		t.Fatalf("title after accepting the confirm: %q", title)
	}
	open(t, b, base+"/bu")
	if err := b.Click(ctx, "", Target{Selector: "#x"}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := b.Navigate(ctx, "", base+"/other", 5*time.Second)
	var de *DialogError
	if !errors.As(err, &de) || de.Dialog.Type != "beforeunload" {
		t.Fatalf("navigate past beforeunload: %v", err)
	}
	if err := b.HandleDialog(ctx, "", true, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, _, err := b.Snapshot(ctx, "", SnapshotOptions{})
		if err == nil && strings.Contains(snap, "heading \"other\"") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tab unusable after beforeunload: %v %.200s", err, snap)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestRealNewTabFromClick: a link that opens a new tab, fast or slow to
// load, makes that tab the one later calls act on.
func TestRealNewTabFromClick(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = fmt.Fprint(w, "<title>Slow</title>slow")
	}))
	defer slow.Close()
	b, base := realBrowser(t, map[string]string{
		"/p":    "<a id=l href='/next' target=_blank>Open docs</a><a id=s href='" + slow.URL + "/x' target=_blank>Slow docs</a>",
		"/next": "<title>Next</title><h1>next</h1>",
	})
	ctx := t.Context()
	for sel, want := range map[string]string{"#l": "Next", "#s": "Slow"} {
		open(t, b, base+"/p")
		navs := b.Navs("")
		if err := b.Click(ctx, "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Fatal(err)
		}
		b.Settle(ctx, "", navs, 30*time.Second)
		var title string
		for deadline := time.Now().Add(30 * time.Second); title != want && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			_, title, _, _ = b.Page(ctx, "")
		}
		if title != want {
			t.Fatalf("after clicking %s the page is %q, want %q", sel, title, want)
		}
		if tabs, active := b.Tabs(); len(tabs) < 2 || active == tabs[0].ID {
			t.Fatalf("the new tab is not active: %v %s", tabs, active)
		}
		_, _ = b.Navigate(ctx, "", "about:blank", 5*time.Second)
	}
}

// TestRealSetFilesNamesTheWrongInput: upload_file on an input that is not a
// file input says so.
func TestRealSetFilesNamesTheWrongInput(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/u": "<input id=t type=text><input id=f type=file>"})
	open(t, b, base+"/u")
	err := b.SetFiles(t.Context(), "", Target{Selector: "#t"}, []string{"/etc/hostname"})
	if err == nil || !strings.Contains(err.Error(), "not an <input type=file>") {
		t.Fatalf("got %v", err)
	}
}

func TestRealSetFilesNamesAMissingPath(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/u": "<input id=f type=file multiple>"})
	open(t, b, base+"/u")
	dir := t.TempDir()
	present := filepath.Join(dir, "present.txt")
	if err := os.WriteFile(present, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.txt")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.txt")
	err := b.SetFiles(t.Context(), "", Target{Selector: "#f"}, []string{present, missing, empty})
	if err == nil || !strings.Contains(err.Error(), missing) || strings.Contains(err.Error(), present) || strings.Contains(err.Error(), empty) {
		t.Fatalf("got %v, want an error naming %s only", err, missing)
	}
	if n := jsValue(t, b, "document.querySelector('#f').files.length"); n != "0" {
		t.Fatalf("input holds %s file(s) after the error, want 0", n)
	}
	if err := b.SetFiles(t.Context(), "", Target{Selector: "#f"}, []string{present, empty}); err != nil {
		t.Fatalf("existing files: %v", err)
	}
	if n := jsValue(t, b, "document.querySelector('#f').files.length"); n != "2" {
		t.Fatalf("input holds %s file(s), want 2", n)
	}
}
