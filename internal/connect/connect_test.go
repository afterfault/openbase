// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var (
	stdioServer = Server{Command: "/usr/local/bin/openbase", Args: []string{"mcp"}}
	envServer   = Server{Command: "/usr/local/bin/openbase", Args: []string{"mcp"}, Env: map[string]string{"OPENBASE_URL": "https://ob.example.com", "OPENBASE_API_KEY": "ob_test_key"}}
	httpServer  = Server{URL: "http://127.0.0.1:8080/mcp", Headers: map[string]string{"Authorization": "Bearer ob_test_key"}}
)

func testEnv(t *testing.T) Env {
	t.Helper()
	home := t.TempDir()
	return Env{GOOS: runtime.GOOS, Home: home, Getenv: func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME", "APPDATA":
			return filepath.Join(home, "cfg")
		}
		return ""
	}, Exists: func(string) bool { return false }}
}

type scope struct {
	name    string
	project bool
}

func scopes(c *Client) []scope {
	s := []scope{{"user", false}}
	if c.HasProject() {
		s = append(s, scope{"project", true})
	}
	return s
}

func plan(t *testing.T, r Request) Change {
	t.Helper()
	ch, err := Plan(r)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func apply(t *testing.T, ch Change, secret bool) string {
	t.Helper()
	b, err := Apply(ch, secret, time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Each client's file, written from nothing, matches its golden file, and
// reading it back gives the server that was written.
func TestGolden(t *testing.T) {
	for _, c := range Clients() {
		for _, sc := range scopes(c) {
			for _, tr := range []struct {
				name string
				s    Server
			}{{"stdio", stdioServer}, {"env", envServer}, {"http", httpServer}} {
				t.Run(c.ID+"/"+sc.name+"/"+tr.name, func(t *testing.T) {
					r := Request{Client: c, Env: testEnv(t), Project: sc.project, Dir: t.TempDir(), Name: "openbase", Server: tr.s}
					if c.StdioOnly() && tr.s.HTTP() {
						// The tool's file takes no remote servers: refuse, write nothing.
						if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "stdio") {
							t.Fatalf("http entry for a stdio-only client: %v", err)
						}
						if _, err := Snippet(c, tr.s, sc.project, "openbase"); err == nil {
							t.Fatal("snippet for a stdio-only client over http")
						}
						return
					}
					ch := plan(t, r)
					if ch.Existed || !ch.Changed() {
						t.Fatalf("existed %v changed %v", ch.Existed, ch.Changed())
					}
					golden := filepath.Join("testdata", c.ID+"-"+sc.name+"-"+tr.name+".golden")
					if *update {
						if err := os.WriteFile(golden, ch.After, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					want, err := os.ReadFile(golden) //nolint:gosec // test data
					if err != nil {
						t.Fatal(err)
					}
					if string(ch.After) != string(want) {
						t.Fatalf("got\n%s\nwant\n%s", ch.After, want)
					}
					apply(t, ch, false)
					got, _, err := Lookup(r)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, tr.s) {
						t.Fatalf("read back %+v, wrote %+v", got, tr.s)
					}
					if again := plan(t, r); again.Changed() {
						t.Fatalf("second run changed the file:\n%s", Diff(again))
					}
				})
			}
		}
	}
}

// existing returns a file of the client's kind with another server, another
// setting and (for JSON) comments and a trailing comma.
func existing(c *Client, project bool) string {
	if c.TOML {
		return "# my codex settings\nmodel = \"gpt-6.2-sol\"\n\n[mcp_servers.github]\ncommand = \"gh-mcp\"\nargs = [\"serve\"]\n\n[mcp_servers.github.env]\nTOKEN = \"x\"\n\n[profiles.fast]\nmodel = \"o9\"\n"
	}
	return "// settings, edited by hand\n{\n    \"theme\": \"dark\", /* keep */\n    \"" + c.Key(project) + "\": {\n        // the GitHub server\n        \"github\": {\"command\": \"gh-mcp\", \"args\": [\"serve\"]},\n    },\n    \"z\": [1, 2,],\n}\n"
}

func TestMergeKeepsEverythingElse(t *testing.T) {
	for _, c := range Clients() {
		for _, sc := range scopes(c) {
			for _, eol := range []string{"lf", "crlf"} {
				t.Run(c.ID+"/"+sc.name+"/"+eol, func(t *testing.T) {
					r := Request{Client: c, Env: testEnv(t), Project: sc.project, Dir: t.TempDir(), Name: "openbase", Server: stdioServer}
					p, err := c.Path(r.Env, sc.project, r.Dir)
					if err != nil {
						t.Fatal(err)
					}
					orig := existing(c, sc.project)
					if eol == "crlf" {
						orig = strings.ReplaceAll(orig, "\n", "\r\n")
					}
					if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(p, []byte(orig), 0o640); err != nil {
						t.Fatal(err)
					}
					ch := plan(t, r)
					after := string(ch.After)
					if eol == "crlf" && bareLF(after) {
						t.Errorf("mixed line endings:\n%q", after)
					}
					// Every original line except closing brackets survives as is.
					for _, l := range strings.Split(orig, "\n") {
						if !strings.Contains(after, l) {
							t.Errorf("line %q was lost:\n%s", l, after)
						}
					}
					if d := Diff(ch); !strings.Contains(d, "+") || strings.Contains(d, "\n-        \"github\"") {
						t.Errorf("unexpected diff:\n%s", d)
					}
					backup := apply(t, ch, false)
					if b, err := os.ReadFile(backup); err != nil || string(b) != orig { //nolint:gosec // test data
						t.Fatalf("backup %s: %q, %v", backup, b, err)
					}
					if st, err := os.Stat(p); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o640 {
						t.Fatalf("mode not kept: %v %v", st.Mode(), err)
					}
					got, _, err := Lookup(r)
					if err != nil || !reflect.DeepEqual(got, stdioServer) {
						t.Fatalf("lookup %+v %v", got, err)
					}
					other := r
					other.Name = "github"
					if g, _, err := Lookup(other); err != nil || g.Command != "gh-mcp" {
						t.Fatalf("other server: %+v %v", g, err)
					}
					// Idempotent.
					if again := plan(t, r); again.Changed() {
						t.Fatalf("second run changed the file:\n%s", Diff(again))
					}
					// An update replaces only the entry.
					want := httpServer
					if c.StdioOnly() {
						want = envServer
					}
					r.Server = want
					upd := plan(t, r)
					apply(t, upd, true)
					if got, _, err = Lookup(r); err != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("after update %+v %v", got, err)
					}
					if st, _ := os.Stat(p); runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
						t.Fatalf("a file holding a key is readable by others: %v", st.Mode())
					}
					// Remove gives back the original file.
					r.Remove = true
					rm := plan(t, r)
					apply(t, rm, false)
					final, _ := os.ReadFile(p) //nolint:gosec // test data
					if string(final) != orig {
						t.Fatalf("after remove\n%s\nwant\n%s", final, orig)
					}
					if again := plan(t, r); again.Changed() {
						t.Fatal("removing twice changed the file")
					}
				})
			}
		}
	}
}

func TestRefusesFilesItCannotEdit(t *testing.T) {
	jsonCases := map[string]string{
		"truncated":      "{\"mcpServers\": {\"a\": {",
		"not an object":  "[1, 2]",
		"servers array":  "{\"mcpServers\": []}",
		"duplicate key":  "{\"mcpServers\": {}, \"mcpServers\": {}}",
		"duplicate name": "{\"mcpServers\": {\"openbase\": {}, \"openbase\": {}}}",
		"open comment":   "{\"mcpServers\": {}} /* ",
		"garbage":        "mcpServers = 1",
	}
	tomlCases := map[string]string{
		"bad toml":    "[mcp_servers.openbase\ncommand = 1",
		"not a table": "mcp_servers = 3\n",
		"inline":      "[mcp_servers]\nopenbase = { command = \"x\", args = [] }\n",
		"dotted":      "mcp_servers.openbase.command = \"x\"\n",
	}
	for _, c := range Clients() {
		cases := jsonCases
		if c.TOML {
			cases = tomlCases
		}
		for name, body := range cases {
			body = strings.ReplaceAll(body, "mcpServers", c.Key(false))
			t.Run(c.ID+"/"+name, func(t *testing.T) {
				r := Request{Client: c, Env: testEnv(t), Dir: t.TempDir(), Name: "openbase", Server: stdioServer}
				p, _ := c.Path(r.Env, false, r.Dir)
				_ = os.MkdirAll(filepath.Dir(p), 0o700)
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := Plan(r)
				if err == nil {
					t.Fatal("accepted")
				}
				if !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "nothing was changed") {
					t.Fatalf("unclear error: %v", err)
				}
				if b, _ := os.ReadFile(p); string(b) != body { //nolint:gosec // test data
					t.Fatal("file changed")
				}
			})
		}
	}
}

func TestSyntaxErrorPosition(t *testing.T) {
	_, err := parseJSONC([]byte("{\n  // a comment\n  \"a\": 1\n  \"b\": 2\n}"))
	if err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("got %v", err)
	}
}

func TestJSONCShapes(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"empty file":   {"", "{\n  \"mcpServers\": {\n    \"openbase\": {\n      \"command\": \"ob\",\n      \"args\": []\n    }\n  }\n}\n"},
		"empty object": {"{}", "{\n  \"mcpServers\": {\n    \"openbase\": {\n      \"command\": \"ob\",\n      \"args\": []\n    }\n  }\n}"},
		"null servers": {"{\"mcpServers\": null}", "{\"mcpServers\": {\n  \"openbase\": {\n    \"command\": \"ob\",\n    \"args\": []\n  }\n}}"},
		"tabs and bom": {"\xEF\xBB\xBF{\n\t\"mcpServers\": {\n\t\t\"x\": {}\n\t}\n}\n", "\xEF\xBB\xBF{\n\t\"mcpServers\": {\n\t\t\"x\": {},\n\t\t\"openbase\": {\n\t\t\t\"command\": \"ob\",\n\t\t\t\"args\": []\n\t\t}\n\t}\n}\n"},
		"comment only": {"{\"mcpServers\": { /* none yet */ }}", "{\"mcpServers\": {\n  \"openbase\": {\n    \"command\": \"ob\",\n    \"args\": []\n  } /* none yet */ }}"},
		"replace":      {"{\"mcpServers\": {\"openbase\": {\"url\": \"old\"}, \"y\": 1}}", "{\"mcpServers\": {\"openbase\": {\n    \"command\": \"ob\",\n    \"args\": []\n  }, \"y\": 1}}"},
		"html chars":   {"{}", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := Server{Command: "ob"}
			if name == "html chars" {
				s.Command = "a&b<c>"
			}
			got, err := setJSON([]byte(tc.in), "mcpServers", "openbase", Generic.Entry(s, false))
			if err != nil {
				t.Fatal(err)
			}
			if name == "html chars" {
				if !strings.Contains(string(got), "a&b<c>") {
					t.Fatalf("escaped: %s", got)
				}
				return
			}
			if string(got) != tc.want {
				t.Fatalf("got\n%q\nwant\n%q", got, tc.want)
			}
			if _, err := parseJSONC(got); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUserPaths(t *testing.T) {
	env := func(goos, home string, vars map[string]string) Env {
		return Env{GOOS: goos, Home: home, Getenv: func(k string) string { return vars[k] }, Exists: func(p string) bool {
			return strings.Contains(p, "saoudrizwan") && vars["CLINE_EXT"] != "" ||
				strings.Contains(p, ".codeium") && vars["WINDSURF_LEGACY"] != "" ||
				strings.HasSuffix(p, "opencode.jsonc") && vars["OPENCODE_JSONC"] != ""
		}}
	}
	win := map[string]string{"APPDATA": `C:\Users\me\AppData\Roaming`}
	cases := []struct {
		client string
		e      Env
		want   string
	}{
		{"claude-code", env("linux", "/home/me", nil), "/home/me/.claude.json"},
		{"claude-code", env("linux", "/home/me", map[string]string{"CLAUDE_CONFIG_DIR": "/cfg/claude"}), "/cfg/claude/.claude.json"},
		{"claude-code", env("windows", `C:\Users\me`, win), `C:\Users\me\.claude.json`},
		{"codex", env("darwin", "/Users/me", nil), "/Users/me/.codex/config.toml"},
		{"codex", env("linux", "/home/me", map[string]string{"CODEX_HOME": "/x/codex"}), "/x/codex/config.toml"},
		{"codex", env("windows", `C:\Users\me`, win), `C:\Users\me\.codex\config.toml`},
		{"antigravity", env("linux", "/home/me", nil), "/home/me/.gemini/config/mcp_config.json"},
		{"cursor", env("windows", `C:\Users\me`, win), `C:\Users\me\.cursor\mcp.json`},
		{"windsurf", env("darwin", "/Users/me", nil), "/Users/me/.config/devin/mcp_config.json"},
		{"windsurf", env("linux", "/home/me", map[string]string{"XDG_CONFIG_HOME": "/xdg"}), "/xdg/devin/mcp_config.json"},
		{"windsurf", env("windows", `C:\Users\me`, win), `C:\Users\me\AppData\Roaming\devin\mcp_config.json`},
		{"windsurf", env("linux", "/home/me", map[string]string{"WINDSURF_LEGACY": "1"}), "/home/me/.codeium/windsurf/mcp_config.json"},
		{"devin", env("linux", "/home/me", nil), "/home/me/.config/devin/mcp_config.json"},
		{"claude-desktop", env("darwin", "/Users/me", nil), "/Users/me/Library/Application Support/Claude/claude_desktop_config.json"},
		{"claude-desktop", env("windows", `C:\Users\me`, win), `C:\Users\me\AppData\Roaming\Claude\claude_desktop_config.json`},
		{"claude-desktop", env("linux", "/home/me", nil), "/home/me/.config/Claude/claude_desktop_config.json"},
		{"vscode", env("linux", "/home/me", nil), "/home/me/.copilot/mcp-config.json"},
		{"vscode", env("linux", "/home/me", map[string]string{"COPILOT_HOME": "/c"}), "/c/mcp-config.json"},
		{"gemini-cli", env("windows", `C:\Users\me`, win), `C:\Users\me\.gemini\settings.json`},
		{"cline", env("linux", "/home/me", nil), "/home/me/.cline/data/settings/cline_mcp_settings.json"},
		{"cline", env("darwin", "/Users/me", map[string]string{"CLINE_EXT": "1"}), "/Users/me/Library/Application Support/Code/User/globalStorage/saoudrizwan.claude-dev/settings/cline_mcp_settings.json"},
		{"cline", env("linux", "/home/me", map[string]string{"CLINE_MCP_SETTINGS_PATH": "/p/cline.json"}), "/p/cline.json"},
		{"roo", env("windows", `C:\Users\me`, win), `C:\Users\me\AppData\Roaming\Code\User\globalStorage\rooveterinaryinc.roo-cline\settings\mcp_settings.json`},
		{"roo", env("linux", "/home/me", map[string]string{"XDG_CONFIG_HOME": "/xdg"}), "/xdg/Code/User/globalStorage/rooveterinaryinc.roo-cline/settings/mcp_settings.json"},
		{"zed", env("darwin", "/Users/me", nil), "/Users/me/.config/zed/settings.json"},
		{"zed", env("windows", `C:\Users\me`, win), `C:\Users\me\AppData\Roaming\Zed\settings.json`},
		{"opencode", env("darwin", "/Users/me", nil), "/Users/me/.config/opencode/opencode.json"},
		{"opencode", env("linux", "/home/me", map[string]string{"XDG_CONFIG_HOME": "/xdg"}), "/xdg/opencode/opencode.json"},
		{"opencode", env("windows", `C:\Users\me`, win), `C:\Users\me\.config\opencode\opencode.json`},
		{"opencode", env("linux", "/home/me", map[string]string{"OPENCODE_CONFIG": "/custom/oc.jsonc"}), "/custom/oc.jsonc"},
		{"opencode", env("linux", "/home/me", map[string]string{"OPENCODE_CONFIG_DIR": "/ocdir"}), "/ocdir/opencode.json"},
		{"open-code", env("linux", "/home/me", map[string]string{"OPENCODE_JSONC": "1"}), "/home/me/.config/opencode/opencode.jsonc"},
		{"freehand", env("darwin", "/Users/me", nil), "/Users/me/.freehand/config.json"},
		{"freehand", env("linux", "/home/me", map[string]string{"FREEHAND_HOME": "/fh"}), "/fh/config.json"},
	}
	for _, tc := range cases {
		c, ok := Find(tc.client)
		if !ok {
			t.Fatal(tc.client)
		}
		got, err := c.Path(tc.e, false, "")
		if err != nil || got != tc.want {
			t.Errorf("%s on %s: %q %v, want %q", tc.client, tc.e.GOOS, got, err, tc.want)
		}
	}
}

func TestProjectScope(t *testing.T) {
	for _, id := range []string{"windsurf", "claude-desktop", "cline"} {
		w, _ := Find(id)
		if _, err := w.Path(testEnv(t), true, t.TempDir()); err == nil {
			t.Fatalf("%s has no project file", id)
		}
	}
	for id, want := range map[string]string{"claude-code": ".mcp.json", "codex": ".codex/config.toml", "cursor": ".cursor/mcp.json",
		"vscode": ".mcp.json", "gemini-cli": ".gemini/settings.json", "roo": ".roo/mcp.json", "zed": ".zed/settings.json",
		"antigravity": ".agents/mcp_config.json", "opencode": "opencode.json"} {
		c, _ := Find(id)
		dir := t.TempDir()
		got, err := c.Path(testEnv(t), true, dir)
		if err != nil || got != filepath.Join(dir, filepath.FromSlash(want)) {
			t.Errorf("%s: %s %v", id, got, err)
		}
	}
	if c, ok := Find("Claude"); !ok || c.ID != "claude-code" {
		t.Fatal("alias")
	}
}

func TestApplySafety(t *testing.T) {
	dir := t.TempDir()
	c, _ := Find("cursor")
	e := testEnv(t)
	r := Request{Client: c, Env: e, Name: "openbase", Server: stdioServer}
	p, _ := c.Path(e, false, dir)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := plan(t, r)
	// Someone edits the file between plan and write: refuse.
	if err := os.WriteFile(p, []byte("{\"x\": 1}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ch, false, time.Now()); err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("got %v", err)
	}
	// Two backups in the same second get distinct names.
	now := time.Now()
	ch = plan(t, r)
	b1, err := Apply(ch, false, now)
	if err != nil {
		t.Fatal(err)
	}
	r.Remove = true
	b2, err := Apply(plan(t, r), false, now)
	if err != nil || b1 == b2 || b1 == "" || b2 == "" {
		t.Fatalf("%q %q %v", b1, b2, err)
	}
	// A new file that holds a key is private.
	if runtime.GOOS != "windows" {
		r = Request{Client: c, Env: testEnv(t), Name: "openbase", Server: envServer}
		apply(t, plan(t, r), true)
		p, _ := c.Path(r.Env, false, "")
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
	if _, err := Plan(Request{Client: c, Env: e, Name: "bad name", Server: stdioServer}); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, _, err := Lookup(Request{Client: c, Env: testEnv(t), Name: "openbase"}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("lookup without file: %v", err)
	}
}

func TestSymlinkedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	c, _ := Find("claude-code")
	e := testEnv(t)
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := c.Path(e, false, "")
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	apply(t, plan(t, Request{Client: c, Env: e, Name: "openbase", Server: stdioServer}), false)
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was replaced")
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), "openbase") { //nolint:gosec // test data
		t.Fatal("target not edited")
	}
}

func TestDiff(t *testing.T) {
	ch := Change{Path: "f", Existed: true, Before: []byte("a\nb\nc\nd\ne\nf\ng\nh\n"), After: []byte("a\nb\nc\nd\nX\ne\nf\ng\nh\n")}
	want := "--- a/f\n+++ b/f\n@@ -2,6 +2,7 @@\n b\n c\n d\n+X\n e\n f\n g\n"
	if got := Diff(ch); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if !strings.HasPrefix(Diff(Change{Path: "n", After: []byte("x\n")}), "--- /dev/null") {
		t.Fatal("new file")
	}
	if Diff(Change{Before: []byte("x"), After: []byte("x")}) != "" {
		t.Fatal("no change")
	}
}

func TestSnippet(t *testing.T) {
	c, _ := Find("codex")
	s, err := Snippet(c, envServer, false, "openbase")
	if err != nil || !strings.Contains(s, "[mcp_servers.openbase.env]") {
		t.Fatalf("%s %v", s, err)
	}
	g, err := Snippet(Generic, httpServer, false, "openbase")
	if err != nil || !strings.Contains(g, "\"type\": \"http\"") {
		t.Fatalf("%s %v", g, err)
	}
	if _, err := Generic.Path(testEnv(t), false, ""); err == nil {
		t.Fatal("generic has no file")
	}
}

func TestFirstField(t *testing.T) {
	if got := firstField("Session 0b6f2d43-6a1e-4a7d-9f43-2d1c1c7e8c11 is running."); got != "0b6f2d43-6a1e-4a7d-9f43-2d1c1c7e8c11" {
		t.Fatal(got)
	}
	if firstField("nothing") != "" {
		t.Fatal("found one")
	}
	_ = errors.New
}

func TestOpenCodeMergeClearsOwnedEnvironmentAndKeepsUserFields(t *testing.T) {
	c, ok := Find("opencode")
	if !ok {
		t.Fatal("opencode not found")
	}
	e := testEnv(t)
	r := Request{Client: c, Env: e, Name: "openbase", Server: stdioServer}
	p, err := c.Path(e, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	initial := "{\n  \"mcp\": {\n    \"openbase\": {\n      \"type\": \"local\",\n      \"command\": [\"/old/openbase\", \"mcp\"],\n      \"environment\": {\"OPENBASE_API_KEY\": \"ob_old_key\"},\n      \"enabled\": false,\n      \"timeout\": 10000\n    }\n  }\n}\n"
	if err := os.WriteFile(p, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	ch := plan(t, r)
	if !ch.KeyInBefore {
		t.Fatal("expected KeyInBefore to detect key in OpenCode environment")
	}
	after := string(ch.After)
	if strings.Contains(after, "ob_old_key") || strings.Contains(after, "\"environment\"") {
		t.Fatalf("stale environment was not removed:\n%s", after)
	}
	if !strings.Contains(after, "\"enabled\": false") || !strings.Contains(after, "\"timeout\": 10000") {
		t.Fatalf("user fields were not preserved:\n%s", after)
	}
	apply(t, ch, false)
	got, _, err := Lookup(r)
	if err != nil || !reflect.DeepEqual(got, stdioServer) {
		t.Fatalf("lookup = %+v %v, want %+v", got, err, stdioServer)
	}
}
