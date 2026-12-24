// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	pages "github.com/afterfault/openbase/internal/browser"
)

// localChrome is the browser for the local mode tests.
func localChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("OPENBASE_TEST_CHROME"); p != "" {
		return p
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("no browser on CI: set OPENBASE_TEST_CHROME")
	}
	t.Skip("set OPENBASE_TEST_CHROME to run the local mode tests")
	return ""
}

type localEnv struct {
	t   *testing.T
	bin string
	env []string
}

func newLocalEnv(t *testing.T) *localEnv {
	chrome := localChrome(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbase")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	state, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	e := &localEnv{t: t, bin: bin}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "OPENBASE_") && !strings.HasPrefix(kv, "HOME=") {
			e.env = append(e.env, kv)
		}
	}
	// A home with nothing saved: no server is configured.
	e.env = append(e.env, "HOME="+dir, "OPENBASE_LOCAL_DIR="+state, "OPENBASE_CHROME="+chrome)
	t.Cleanup(func() {
		// The daemon exits by itself a minute after its last client; the
		// test does not wait for that.
		if out, err := exec.Command(bin, "browser", "status").CombinedOutput(); err == nil {
			_ = out
		}
		if pid := daemonPid(state); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		time.Sleep(500 * time.Millisecond)
		_ = os.RemoveAll(state)
	})
	return e
}

// daemonPid reads the daemon's pid from its log.
func daemonPid(state string) int {
	b, _ := os.ReadFile(filepath.Join(state, "daemon.log"))
	m := regexp.MustCompile(`local browser daemon listening.* pid=(\d+)`).FindAllSubmatch(b, -1)
	if len(m) == 0 {
		return 0
	}
	var pid int
	_, _ = fmt.Sscan(string(m[len(m)-1][1]), &pid)
	return pid
}

type localMCP struct {
	t   *testing.T
	cs  *sdk.ClientSession
	cmd *exec.Cmd
}

func (e *localEnv) start(extra ...string) (*localMCP, time.Duration) {
	e.t.Helper()
	cmd := exec.Command(e.bin, "mcp")
	cmd.Env = append(append([]string{}, e.env...), extra...)
	cmd.Stderr = os.Stderr
	began := time.Now()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "local-test"}, nil).Connect(e.t.Context(), &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	took := time.Since(began)
	m := &localMCP{t: e.t, cs: cs, cmd: cmd}
	e.t.Cleanup(func() { _ = cs.Close() })
	return m, took
}

func (m *localMCP) call(name string, args map[string]any) (string, *sdk.CallToolResult) {
	m.t.Helper()
	ctx, cancel := context.WithTimeout(m.t.Context(), time.Minute)
	defer cancel()
	res, err := m.cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		m.t.Fatalf("%s: %v", name, err)
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n"), res
}

func (m *localMCP) ok(name string, args map[string]any) string {
	m.t.Helper()
	text, res := m.call(name, args)
	if res.IsError {
		m.t.Fatalf("%s failed: %s", name, text)
	}
	return text
}

func localFixture(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprint(w, `<title>Local fixture</title><h1>Local fixture</h1><a href="/form">Open the form</a>`)
		case "/form":
			_, _ = fmt.Fprint(w, `<title>Form</title><label>Name <input id="name"></label><button onclick="document.getElementById('out').textContent='Hello '+document.getElementById('name').value">Greet</button><p id="out"></p>`)
		default:
			_, _ = fmt.Fprintf(w, "<title>%s</title><h1>page %s</h1>", r.URL.Path, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// localRef finds an element's ref in a snapshot: the tree view's
// `role "name" [ref=e42]` or the compact view's `[e42] role name`.
var localRef = func(snap, role, name string) string {
	m := regexp.MustCompile(regexp.QuoteMeta(role+" \""+name) + `[^\n]*\[ref=(e\d+)\]`).FindStringSubmatch(snap)
	if m == nil {
		m = regexp.MustCompile(`\[(e\d+)\] ` + regexp.QuoteMeta(role+" "+name)).FindStringSubmatch(snap)
	}
	if m == nil {
		return ""
	}
	return m[1]
}

// openbase mcp with no settings drives a browser on this machine: it answers
// at once without starting anything, then navigates (to localhost too),
// reads, clicks by ref, fills, screenshots, and survives a browser crash.
func TestLocalMCP(t *testing.T) {
	e := newLocalEnv(t)
	site := localFixture(t)
	a, took := e.start()
	t.Logf("initialize answered in %s", took)
	if took > 5*time.Second {
		t.Fatalf("initialize took %s", took)
	}
	if _, err := os.Stat(filepath.Join(strings.TrimPrefix(e.env[len(e.env)-2], "OPENBASE_LOCAL_DIR="), "openbase.sock")); err == nil {
		t.Fatal("initialize started the daemon")
	}
	status := a.ok("openbase_status", nil)
	if !strings.Contains(status, "mode: local, auto: this machine's browser (no OpenBase server is configured)") || !strings.Contains(status, "daemon: not running") {
		t.Fatalf("status: %s", status)
	}

	// openbase_status said the mode, so later results say it only in _meta.
	nav, res := a.call("navigate", map[string]any{"url": site.URL + "/"})
	if res.IsError || !strings.Contains(nav, "Local fixture") || strings.Contains(nav, "mode: local") {
		t.Fatalf("navigate: %s", nav)
	}
	if m, _ := res.Meta["openbase"].(map[string]any); m["mode"] != "local" {
		t.Fatalf("navigate meta: %v", res.Meta)
	}
	snap := a.ok("snapshot", nil)
	// The core profile does not list compact or maxChars; a call that
	// passes them is still served.
	if tree := a.ok("snapshot", map[string]any{"compact": false, "maxChars": 4000}); !strings.Contains(tree, "[ref=") {
		t.Fatalf("snapshot compact: false gave the compact view: %s", tree)
	}
	link := localRef(snap, "link", "Open the form")
	if link == "" {
		t.Fatalf("no ref for the link in %s", snap)
	}
	if out := a.ok("click", map[string]any{"ref": link}); !strings.Contains(out, "/form") {
		t.Fatalf("click by ref: %s", out)
	}
	snap = a.ok("snapshot", nil)
	field, button := localRef(snap, "textbox", "Name"), localRef(snap, "button", "Greet")
	if field == "" || button == "" {
		t.Fatalf("no refs on the form: %s", snap)
	}
	a.ok("fill", map[string]any{"ref": field, "value": "Ada"})
	a.ok("click", map[string]any{"ref": button})
	if out := a.ok("extract", map[string]any{"selector": "#out"}); !strings.Contains(out, "Hello Ada") {
		t.Fatalf("after fill and click: %s", out)
	}
	_, shot := a.call("screenshot", nil)
	if shot.IsError || len(shot.Content) < 1 {
		t.Fatalf("screenshot: %+v", shot.Content)
	}
	var img *sdk.ImageContent
	var said string
	for _, c := range shot.Content {
		switch c := c.(type) {
		case *sdk.ImageContent:
			img = c
		case *sdk.TextContent:
			said += c.Text
		}
	}
	if img == nil || len(img.Data) < 1000 {
		t.Fatalf("screenshot content: %+v", shot.Content)
	}
	// The viewport is wider than the image: an agent that measures in the
	// image has to know, since drag and scroll take page pixels.
	if w := pages.ImageWidth(img.Data); w != pages.ShotWidth || !strings.Contains(said, "to 1280 px wide") {
		t.Fatalf("a %d px wide screenshot that says %q", w, said)
	}

	// A browser crash: the next call starts it again and says so.
	status = a.ok("openbase_status", nil)
	m := regexp.MustCompile(`browser process: profile default, pid (\d+)`).FindStringSubmatch(status)
	if m == nil {
		t.Fatalf("no browser pid in %s", status)
	}
	var pid int
	_, _ = fmt.Sscan(m[1], &pid)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	time.Sleep(time.Second)
	nav = a.ok("navigate", map[string]any{"url": site.URL + "/"})
	if !strings.Contains(nav, "started again") || !strings.Contains(nav, "Local fixture") {
		t.Fatalf("navigate after a crash: %s", nav)
	}

	// Server tools are not listed, and say what they need.
	out, res := a.call("record_flow", map[string]any{})
	if !res.IsError || !strings.Contains(out, "needs an OpenBase server") {
		t.Fatalf("record_flow: %s", out)
	}
}

// Every tool local mode lists answers there. The handlers are the server's,
// and one that reaches for the server's store or sessions panics in local
// mode: wait_for did, on every call. A tool added to local mode needs its
// arguments here.
func TestLocalMCPEveryToolAnswers(t *testing.T) {
	e := newLocalEnv(t)
	site := localFixture(t)
	m, _ := e.start("OPENBASE_MCP_PROFILE=full")
	calls := map[string]map[string]any{
		"navigate":             {"url": site.URL + "/form"},
		"snapshot":             {},
		"query":                {"selector": "button"},
		"extract":              {},
		"screenshot":           {},
		"evaluate":             {"expression": "1+1"},
		"click":                {"selector": "button"},
		"hover":                {"selector": "button"},
		"drag":                 {"sourceSelector": "button", "dx": 5},
		"type":                 {"selector": "#name", "text": "Ada"},
		"fill":                 {"selector": "#name", "value": "Ada"},
		"press":                {"key": "Tab"},
		"scroll":               {"dy": 10},
		"tabs":                 {},
		"wait_for":             {"text": "Name"},
		"console_logs":         {},
		"network_requests":     {},
		"permissions_grant":    {"origin": site.URL, "permissions": []string{"geolocation"}},
		"site_tools":           {},
		"openbase_status":      {},
		"session_info":         {},
		"sessions_list":        {},
		"session_create":       {},
		"control_state":        {},
		"annotations":          {},
		"list_pending_actions": {},
		"check_page":           {"url": site.URL + "/form"},
		// These have nothing to act on here: an error that says so is an answer.
		"select_option":  {"selector": "#name", "values": []string{"x"}},
		"handle_dialog":  {"accept": true},
		"site_tool_call": {"name": "none"},
		"approve_action": {"actionId": "act_none"},
		"reject_action":  {"actionId": "act_none"},
		"decide_action":  {"actionId": "act_none", "decision": "reject"},
	}
	refused := map[string]bool{"select_option": true, "handle_dialog": true, "site_tool_call": true,
		"approve_action": true, "reject_action": true, "decide_action": true, "list_pending_actions": true}
	// These wait for a person at the machine's screen.
	person := map[string]bool{"handoff": true, "live_view": true, "wait_for_human": true}
	list, err := m.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tool := range list.Tools {
		listed[tool.Name] = true
		args, known := calls[tool.Name]
		if person[tool.Name] || tool.Name == "session_release" {
			continue
		}
		if !known {
			t.Errorf("%s is listed in local mode and not called here: add its arguments", tool.Name)
			continue
		}
		m.ok("navigate", calls["navigate"])
		text, res := m.call(tool.Name, args)
		if strings.Contains(text, "internal error") || (res.IsError && !refused[tool.Name]) {
			t.Errorf("%s: %s", tool.Name, text)
		}
	}
	for name := range calls {
		if !listed[name] {
			t.Errorf("%s is called here and local mode does not list it", name)
		}
	}
	m.ok("navigate", calls["navigate"])
	if out := m.ok("wait_for", map[string]any{"timeMs": 300}); !strings.Contains(out, "waited 300ms") {
		t.Errorf("wait_for timeMs: %s", out)
	}
	if out, res := m.call("wait_for", map[string]any{"text": "never there", "timeoutMs": 300}); !res.IsError || strings.Contains(out, "internal error") {
		t.Errorf("wait_for a text that never comes: %s", out)
	}
	m.ok("session_release", nil)
}

// Many MCP processes share one browser, each in its own context: one that
// closes its tabs or dies does not touch the others.
func TestLocalMCPManyClients(t *testing.T) {
	e := newLocalEnv(t)
	site := localFixture(t)
	var cs []*localMCP
	for range 3 {
		m, _ := e.start()
		cs = append(cs, m)
	}
	done := make(chan string, 3)
	for i, m := range cs {
		go func() {
			text, res := m.call("navigate", map[string]any{"url": fmt.Sprintf("%s/client%d", site.URL, i)})
			if res.IsError {
				done <- text
				return
			}
			done <- ""
		}()
	}
	for range 3 {
		if msg := <-done; msg != "" {
			t.Fatal(msg)
		}
	}
	pids := map[string]bool{}
	for i, m := range cs {
		tabs := m.ok("tabs", nil)
		if strings.Count(tabs, site.URL) != 1 || !strings.Contains(tabs, fmt.Sprintf("/client%d", i)) {
			t.Fatalf("client %d tabs: %s", i, tabs)
		}
		st := m.ok("openbase_status", nil)
		pid := regexp.MustCompile(`browser process: profile default, pid (\d+), (\d+) sessions`).FindStringSubmatch(st)
		if pid == nil {
			t.Fatalf("status: %s", st)
		}
		pids[pid[1]] = true
	}
	if len(pids) != 1 {
		t.Fatalf("clients run %d browsers, want one shared", len(pids))
	}
	// Client 1 opens a tab and closes its first; client 2's process dies.
	cs[1].ok("tabs", map[string]any{"action": "open", "url": site.URL + "/client1-b"})
	cs[1].ok("tabs", map[string]any{"action": "close", "tab": "t1"})
	_ = cs[2].cmd.Process.Kill()
	time.Sleep(time.Second)

	tabs := cs[0].ok("tabs", nil)
	if strings.Count(tabs, site.URL) != 1 || !strings.Contains(tabs, "/client0") {
		t.Fatalf("client 0 after the others: %s", tabs)
	}
	if out := cs[0].ok("navigate", map[string]any{"url": site.URL + "/client0-again"}); !strings.Contains(out, "client0-again") {
		t.Fatalf("client 0 navigate: %s", out)
	}
	tabs = cs[1].ok("tabs", nil)
	if strings.Count(tabs, site.URL) != 1 || !strings.Contains(tabs, "/client1-b") {
		t.Fatalf("client 1: %s", tabs)
	}
	st := cs[0].ok("openbase_status", nil)
	if !strings.Contains(st, "2 sessions") {
		t.Fatalf("status after a client died: %s", st)
	}
}

// With a server configured that does not answer, auto mode browses locally
// and says why; asking for a server session falls back with a note.
func TestLocalMCPDeadServer(t *testing.T) {
	e := newLocalEnv(t)
	site := localFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String()
	_ = ln.Close()
	a, _ := e.start("OPENBASE_MODE=auto", "OPENBASE_URL="+dead, "OPENBASE_API_KEY=test-key")
	nav := a.ok("navigate", map[string]any{"url": site.URL + "/"})
	if !strings.Contains(nav, "Local fixture") || !strings.HasSuffix(nav, "mode: local (this machine's browser)") {
		t.Fatalf("navigate: %s", nav)
	}
	out := a.ok("session_create", map[string]any{"where": "remote"})
	if !strings.Contains(out, "did not answer") || !strings.Contains(out, "this session is local") {
		t.Fatalf("session_create where remote: %s", out)
	}
	out, res := a.call("record_flow", map[string]any{})
	if !res.IsError || !strings.Contains(out, "did not answer") || !strings.Contains(out, "mode: remote") {
		t.Fatalf("record_flow with a dead server: %s", out)
	}
	t.Logf("navigate:\n%s\nsession_create where remote:\n%s", nav, out)
}
