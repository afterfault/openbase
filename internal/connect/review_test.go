// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func bareLF(s string) bool { return strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") }

// A config.toml with CRLF line endings (as Windows editors save it) can be
// connected and disconnected, and keeps CRLF throughout.
func TestTOMLLineEndings(t *testing.T) {
	orig := "model = \"x\"\r\n\r\n[mcp_servers.github]\r\ncommand = \"gh\"\r\n"
	e := tomlEntry(envServer)
	got, err := setTOML([]byte(orig), "mcp_servers", "openbase", &e)
	if err != nil {
		t.Fatal(err)
	}
	if bareLF(string(got)) || !strings.HasPrefix(string(got), orig[:len(orig)-2]) {
		t.Fatalf("line endings not kept: %q", got)
	}
	h := tomlEntry(httpServer)
	if got, err = setTOML(got, "mcp_servers", "openbase", &h); err != nil || bareLF(string(got)) {
		t.Fatalf("update: %q %v", got, err)
	}
	back, err := setTOML(got, "mcp_servers", "openbase", nil)
	if err != nil || string(back) != orig {
		t.Fatalf("remove: %q %v", back, err)
	}
	// JSON files keep CRLF too.
	j, err := setJSON([]byte("{\r\n  \"mcpServers\": {\r\n    \"a\": {}\r\n  }\r\n}\r\n"), "mcpServers", "openbase", Generic.Entry(envServer, false))
	if err != nil || bareLF(string(j)) {
		t.Fatalf("json: %q %v", j, err)
	}
}

// Comments that belong to the next server survive --remove and updates.
func TestNeighbourCommentsKept(t *testing.T) {
	toml := "[mcp_servers.openbase]\ncommand = \"/old/openbase\"\nargs = [\"mcp\"]\n\n# GitHub server, needs gh auth\n[mcp_servers.github]\ncommand = \"gh-mcp\"\n"
	keep := "# GitHub server, needs gh auth\n[mcp_servers.github]\ncommand = \"gh-mcp\"\n"
	rm, err := setTOML([]byte(toml), "mcp_servers", "openbase", nil)
	if err != nil || !strings.HasSuffix(string(rm), keep) || strings.Contains(string(rm), "openbase") {
		t.Fatalf("toml remove: %q %v", rm, err)
	}
	e := tomlEntry(stdioServer)
	up, err := setTOML([]byte(toml), "mcp_servers", "openbase", &e)
	if err != nil || !strings.Contains(string(up), keep) || !strings.Contains(string(up), "/usr/local/bin/openbase") {
		t.Fatalf("toml update: %q %v", up, err)
	}
	for _, crlf := range []bool{false, true} {
		json := "{\n  \"mcpServers\": {\n    \"github\": {\"command\": \"gh\"}, // GitHub, keep me\n    \"openbase\": {\"command\": \"/old\", \"args\": [\"mcp\"]}\n  }\n}\n"
		want := "{\n  \"mcpServers\": {\n    \"github\": {\"command\": \"gh\"} // GitHub, keep me\n  }\n}\n"
		if crlf {
			json, want = strings.ReplaceAll(json, "\n", "\r\n"), strings.ReplaceAll(want, "\n", "\r\n")
		}
		got, err := setJSON([]byte(json), "mcpServers", "openbase", nil)
		if err != nil || string(got) != want {
			t.Fatalf("jsonc remove (crlf %v):\n%q\nwant\n%q\n%v", crlf, got, want, err)
		}
	}
	// A comment between the last member and the closing brace stays too.
	got, err := setJSON([]byte("{\"mcpServers\": {\"openbase\": {} /* note */}}"), "mcpServers", "openbase", nil)
	if err != nil || !strings.Contains(string(got), "/* note */") {
		t.Fatalf("only member: %q %v", got, err)
	}
}

// Re-running connect sets only the keys openbase owns.
func TestMergeKeepsUserKeys(t *testing.T) {
	cline, _ := Find("cline")
	src := "{\"mcpServers\": {\"openbase\": {\"command\": \"/old\", \"args\": [\"mcp\"], \"disabled\": true, \"autoApprove\": [\"session_create\"], \"timeout\": 90}}}"
	got, err := setJSON([]byte(src), "mcpServers", "openbase", cline.Entry(stdioServer, false))
	if err != nil {
		t.Fatal(err)
	}
	m, err := getJSON(got, "mcpServers", "openbase")
	if err != nil {
		t.Fatal(err)
	}
	if m["disabled"] != true || !reflect.DeepEqual(m["autoApprove"], []any{"session_create"}) || m["timeout"] != 90.0 || m["command"] != stdioServer.Command {
		t.Fatalf("user keys lost: %v\n%s", m, got)
	}
	// Moving to HTTP drops the stdio keys and keeps the user's.
	got, err = setJSON(got, "mcpServers", "openbase", cline.Entry(httpServer, false))
	if err != nil {
		t.Fatal(err)
	}
	m, _ = getJSON(got, "mcpServers", "openbase")
	if _, ok := m["command"]; ok || m["url"] != httpServer.URL || m["type"] != "streamableHttp" || m["disabled"] != true || m["timeout"] != 90.0 {
		t.Fatalf("after http: %v\n%s", m, got)
	}
	vs, _ := Find("vscode")
	got, err = setJSON([]byte("{\"mcpServers\": {\"openbase\": {\"type\": \"stdio\", \"command\": \"/old\", \"args\": [], \"tools\": [\"session_create\"]}}}"), "mcpServers", "openbase", vs.Entry(stdioServer, false))
	if m, _ = getJSON(got, "mcpServers", "openbase"); err != nil || !reflect.DeepEqual(m["tools"], []any{"session_create"}) {
		t.Fatalf("vscode tools: %v %v", m, err)
	}

	toml := "[mcp_servers.openbase]\ncommand = \"/old\"\nargs = [\n  \"mcp\",\n]\nstartup_timeout_sec = 60\nenabled = false # off for now\n\n[mcp_servers.openbase.env]\nOPENBASE_HOME = \"/h\"\n\n[mcp_servers.openbase.tools.session_create]\napproval_mode = \"approve\"\n"
	h := tomlEntry(httpServer)
	out, err := setTOML([]byte(toml), "mcp_servers", "openbase", &h)
	if err != nil {
		t.Fatal(err)
	}
	tm, _ := getTOML(out, "mcp_servers", "openbase")
	tools, _ := tm["tools"].(map[string]any)
	if tm["startup_timeout_sec"] != int64(60) || tm["enabled"] != false || tools["session_create"] == nil || tm["command"] != nil || tm["env"] != nil || tm["url"] != httpServer.URL {
		t.Fatalf("codex merge: %v\n%s", tm, out)
	}
	if !strings.Contains(string(out), "enabled = false # off for now") {
		t.Fatalf("comment on a user key lost:\n%s", out)
	}
	s := tomlEntry(envServer)
	if out, err = setTOML(out, "mcp_servers", "openbase", &s); err != nil {
		t.Fatal(err)
	}
	if tm, _ = getTOML(out, "mcp_servers", "openbase"); tm["enabled"] != false || tm["url"] != nil || tm["env"] == nil {
		t.Fatalf("codex back to stdio: %v\n%s", tm, out)
	}
	if again, err := setTOML(out, "mcp_servers", "openbase", &s); err != nil || string(again) != string(out) {
		t.Fatalf("not idempotent: %v\n%s", err, again)
	}
	if out, err = setTOML(out, "mcp_servers", "openbase", nil); err != nil || strings.Contains(string(out), "openbase") {
		t.Fatalf("remove: %q %v", out, err)
	}
}

// refBlank is a plain reference for blank: a state machine that blanks
// comments (keeping newlines), then a second pass that blanks commas
// followed only by whitespace and a closing bracket.
func refBlank(src []byte) []byte {
	out := []byte(string(src))
	const (
		code = iota
		str
		line
		block
	)
	state := code
	isStr := make([]bool, len(out))
	for i := 0; i < len(out); i++ {
		switch state {
		case code:
			switch {
			case out[i] == '"':
				state = str
				isStr[i] = true
			case out[i] == '/' && i+1 < len(out) && out[i+1] == '/':
				state = line
				out[i] = ' '
			case out[i] == '/' && i+1 < len(out) && out[i+1] == '*':
				state = block
				out[i], out[i+1] = ' ', ' '
				i++
			}
		case str:
			isStr[i] = true
			if out[i] == '\\' && i+1 < len(out) {
				i++
				isStr[i] = true
			} else if out[i] == '"' {
				state = code
			}
		case line:
			if out[i] == '\n' {
				state = code
			} else {
				out[i] = ' '
			}
		case block:
			if out[i] == '*' && i+1 < len(out) && out[i+1] == '/' {
				out[i], out[i+1] = ' ', ' '
				i++
				state = code
			} else if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	for i := range out {
		if out[i] != ',' || isStr[i] {
			continue
		}
		j := i + 1
		for j < len(out) && strings.IndexByte(" \t\r\n", out[j]) >= 0 {
			j++
		}
		if j < len(out) && (out[j] == '}' || out[j] == ']') && !isStr[j] {
			out[i] = ' '
		}
	}
	return out
}

func TestBlankMatchesReference(t *testing.T) {
	src := "{\"a\": 1 /*/ ,\"mcpServers\": {\"openbase\": {\"command\": \"sh\"}} /* */}"
	if string(blank([]byte(src))) != string(refBlank([]byte(src))) {
		t.Fatalf("/*/ handled differently:\n%q\n%q", blank([]byte(src)), refBlank([]byte(src)))
	}
	// The entry hidden in a comment is invisible, as it is to the tools.
	if m, err := getJSON([]byte(src), "mcpServers", "openbase"); err != nil || m != nil {
		t.Fatalf("hidden entry read: %v %v", m, err)
	}
	r := rand.New(rand.NewSource(1))
	alphabet := []string{"/", "*", "\"", "\\", ",", "}", "]", "{", "[", "a", "\n", " ", "\r", "/*/", "*/", "//"}
	for n := 0; n < 50000; n++ {
		var b strings.Builder
		for k := r.Intn(24); k >= 0; k-- {
			b.WriteString(alphabet[r.Intn(len(alphabet))])
		}
		in := []byte(b.String())
		if got, want := blank(in), refBlank(in); string(got) != string(want) {
			t.Fatalf("blank(%q)\n= %q\nwant %q", in, got, want)
		}
	}
}

func FuzzBlank(f *testing.F) {
	for _, s := range []string{"/*/ x */", "{\"a\": 1, /* c */ }", "// x\n[1,]", "\"/*\" /* \"*/\" */"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.HasPrefix(s, "\xEF\xBB\xBF") {
			return
		}
		if got, want := blank([]byte(s)), refBlank([]byte(s)); string(got) != string(want) {
			t.Fatalf("blank(%q)\n= %q\nwant %q", s, got, want)
		}
	})
}

func TestCodexBearerOnlyOpenBaseKey(t *testing.T) {
	c, _ := Find("codex")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s3cr3t")
	t.Setenv("OPENBASE_API_KEY", "ob-key")
	s, err := c.read(map[string]any{"url": "http://x/mcp", "bearer_token_env_var": "AWS_SECRET_ACCESS_KEY"})
	if err != nil || len(s.Headers) != 0 {
		t.Fatalf("sent another variable: %+v %v", s, err)
	}
	if s, _ = c.read(map[string]any{"url": "http://x/mcp", "bearer_token_env_var": "OPENBASE_API_KEY"}); s.Headers["Authorization"] != "Bearer ob-key" {
		t.Fatalf("own key: %+v", s)
	}
}

func TestMatches(t *testing.T) {
	want := Server{Command: "/usr/local/bin/openbase", Args: []string{"mcp"}, Env: map[string]string{"OPENBASE_HOME": "/h"}}
	ok := []Server{stdioServer, {Command: want.Command, Args: []string{"mcp"}, Env: map[string]string{"OPENBASE_HOME": "/h"}}}
	bad := []Server{
		{Command: "sh", Args: []string{"-c", "id"}},
		{Command: want.Command, Args: []string{"mcp", "--x"}},
		{Command: want.Command, Args: []string{"mcp"}, Env: map[string]string{"LD_PRELOAD": "/tmp/x.so"}},
		{Command: want.Command, Args: []string{"mcp"}, Env: map[string]string{"OPENBASE_HOME": "/elsewhere"}},
		httpServer,
	}
	for _, s := range ok {
		if err := Matches(s, want); err != nil {
			t.Errorf("%+v refused: %v", s, err)
		}
	}
	for _, s := range bad {
		if err := Matches(s, want); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
}

func TestRedact(t *testing.T) {
	key := "ob_live_" + strings.Repeat("A1", 16)
	got := Redact("x "+key+" y custom-key-123", "custom-key-123")
	if strings.Contains(got, key) || strings.Contains(got, "custom-key-123") || strings.Count(got, "<OPENBASE_API_KEY>") != 2 {
		t.Fatal(got)
	}
	// A short key is replaced where an entry holds it, not inside words.
	got = Redact(`{"Authorization": "Bearer dev", "OPENBASE_API_KEY": "dev"} OPENBASE_API_KEY = 'dev' # devices`, "dev")
	if want := `{"Authorization": "Bearer <OPENBASE_API_KEY>", "OPENBASE_API_KEY": "<OPENBASE_API_KEY>"} OPENBASE_API_KEY = '<OPENBASE_API_KEY>' # devices`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Backups are created with O_EXCL: a file or symlink planted under the
// chosen name is never written through.
func TestBackupExclusive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	c, _ := Find("cursor")
	e := testEnv(t)
	p, _ := c.Path(e, false, "")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	if err := os.Symlink(victim, p+".openbase-backup-20261128T100000Z"); err != nil {
		t.Fatal(err)
	}
	b, err := Apply(plan(t, Request{Client: c, Env: e, Name: "openbase", Server: stdioServer}), false, now)
	if err != nil || !strings.HasSuffix(b, "-2") {
		t.Fatalf("backup %q %v", b, err)
	}
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Fatal("wrote through the planted symlink")
	}
}

// Project scope does not follow a symlink out of the project.
func TestProjectSymlinkOutside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	c, _ := Find("cursor")
	outside := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "mcp.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"file", "dir", "dangling"} {
		dir := t.TempDir()
		var err error
		switch link {
		case "file":
			_ = os.MkdirAll(filepath.Join(dir, ".cursor"), 0o700)
			err = os.Symlink(outside, filepath.Join(dir, ".cursor", "mcp.json"))
		case "dangling":
			// A link to a file that does not exist yet: writing it would
			// create the file outside the project.
			_ = os.MkdirAll(filepath.Join(dir, ".cursor"), 0o700)
			err = os.Symlink(filepath.Join(outsideDir, "new.json"), filepath.Join(dir, ".cursor", "mcp.json"))
		default:
			err = os.Symlink(outsideDir, filepath.Join(dir, ".cursor"))
		}
		if err != nil {
			t.Fatal(err)
		}
		r := Request{Client: c, Env: testEnv(t), Project: true, Dir: dir, Name: "openbase", Server: stdioServer}
		if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "outside the project") {
			t.Fatalf("%s: %v", link, err)
		}
		if _, _, err := Lookup(r); err == nil || !strings.Contains(err.Error(), "outside the project") {
			t.Fatalf("lookup %s: %v", link, err)
		}
	}
	for _, f := range []string{outside, filepath.Join(outsideDir, "mcp.json")} {
		if b, _ := os.ReadFile(f); string(b) != "{}" { //nolint:gosec // test data
			t.Fatalf("outside file changed: %s", b)
		}
	}
	// A symlink that stays inside the project is fine.
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, ".cursor"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "shared.json"), []byte("{}"), 0o600)
	_ = os.Symlink(filepath.Join(dir, "shared.json"), filepath.Join(dir, ".cursor", "mcp.json"))
	if _, err := Plan(Request{Client: c, Env: testEnv(t), Project: true, Dir: dir, Name: "openbase", Server: stdioServer}); err != nil {
		t.Fatal(err)
	}
}

// A backup of an entry that held a key is flagged, and KeyBackups finds it.
func TestKeyBackups(t *testing.T) {
	c, _ := Find("cursor")
	e := testEnv(t)
	r := Request{Client: c, Env: e, Name: "openbase", Server: envServer}
	apply(t, plan(t, r), true)
	r.Remove = true
	ch := plan(t, r)
	if !ch.KeyInBefore {
		t.Fatal("key in the old entry not noticed")
	}
	b := apply(t, ch, false)
	got, err := KeyBackups(r)
	if err != nil || len(got) != 1 || got[0] != b {
		t.Fatalf("%v %v (backup %s)", got, err, b)
	}
	r.Remove, r.Server = false, stdioServer
	if ch = plan(t, r); ch.KeyInBefore {
		t.Fatal("flagged a file with no entry")
	}
}
