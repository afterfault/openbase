// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentify(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name, flag string
		getenv     func(string) string
		want       Caller
	}{
		{"flag wins", "qa-1", env("OPENBASE_SESSION", "other", "CLAUDE_CODE_SESSION_ID", "abc"), Caller{Session: "qa-1", Why: "--session"}},
		{"env", "", env("OPENBASE_SESSION", "nightly.run_2", "CLAUDE_CODE_SESSION_ID", "abc"), Caller{Session: "nightly.run_2", Why: "OPENBASE_SESSION"}},
		{"claude code", "", env("CLAUDE_CODE_SESSION_ID", "7dbe2c4b-9751-4772", "CLAUDE_PID", "4242"),
			Caller{Session: "claude-7dbe2c4b-9751-4772", Anchor: 4242, Why: "CLAUDE_CODE_SESSION_ID"}},
		{"claude code, odd characters dropped", "", env("CLAUDE_CODE_SESSION_ID", "--a/b c", "CLAUDE_PID", "x"),
			Caller{Session: "claude-abc", Why: "CLAUDE_CODE_SESSION_ID"}},
	}
	for _, c := range cases {
		got, err := Identify(c.flag, c.getenv)
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	for _, bad := range []string{"-x", "a b", "a/b", strings.Repeat("a", 65), "../x"} {
		if _, err := Identify(bad, env()); err == nil {
			t.Errorf("session %q: no error", bad)
		}
	}
	// With nothing set, the session follows a process that is not a shell.
	got, err := Identify("", env())
	if err != nil || !strings.HasPrefix(got.Session, "pid-") || got.Anchor <= 0 {
		t.Fatalf("fallback: %+v, %v", got, err)
	}
}

func TestAnchorProcess(t *testing.T) {
	// claude.exe (10) > cmd.exe (11) > pwsh.exe (12) > openbase.exe (13)
	tree := map[int]struct {
		parent int
		name   string
	}{10: {1, "claude.exe"}, 11: {10, "cmd.exe"}, 12: {11, "pwsh.exe"}, 13: {12, "openbase.exe"},
		20: {1, "-bash"}, 30: {29, "node"}, 31: {30, "bash"}}
	look := func(pid int) (int, string, error) {
		p, ok := tree[pid]
		if !ok {
			return 0, "", errors.New("gone")
		}
		return p.parent, p.name, nil
	}
	for _, c := range []struct{ from, want int }{{12, 10}, {13, 10}, {10, 10}, {31, 30}, {20, 20}, {99, 99}} {
		if got, _ := anchorProcess(c.from, look); got != c.want {
			t.Errorf("from %d: got %d, want %d", c.from, got, c.want)
		}
	}
}

func TestRefTable(t *testing.T) {
	snap := "Tab 1: \"Home\"\nURL: http://x/\n- heading \"Home\" [level=1] [ref=e40]\n  - link \"Next\" [ref=e41] -> /next\n- text: \"plain\"\n- row [ref=e7] [ref=e8]"
	tb := newRefTable(1)
	out, shown := tb.rewrite(snap)
	want := "Tab 1: \"Home\"\nURL: http://x/\n@e1 heading \"Home\" [level=1]\n  @e2 link \"Next\" -> /next\n- text: \"plain\"\n- row [@e3] [@e4]"
	if out != want {
		t.Fatalf("rewrite:\n%s\nwant:\n%s", out, want)
	}
	if len(shown) != 4 || shown[41] != "@e2" {
		t.Fatalf("shown: %v", shown)
	}
	// The same element keeps its number in a later snapshot of the page.
	again, _ := tb.rewrite("- link \"Next\" [ref=e41]\n- button \"New\" [ref=e99]")
	if again != "@e2 link \"Next\"\n@e5 button \"New\"" {
		t.Fatalf("second snapshot: %q", again)
	}
	if got := tb.named("e40: element e41 is covered by e1000; @e2 stays"); got != "@e1: element @e2 is covered by e1000; @e2 stays" {
		t.Fatalf("named: %q", got)
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"localhost:3000":           "http://localhost:3000",
		"localhost":                "http://localhost",
		"app.localhost:8080/x":     "http://app.localhost:8080/x",
		"127.0.0.1:5173/a?b=c":     "http://127.0.0.1:5173/a?b=c",
		"192.168.1.20":             "http://192.168.1.20",
		"[::1]:8080":               "http://[::1]:8080",
		"devbox:3000":              "http://devbox:3000",
		"example.com":              "https://example.com",
		"example.com/path":         "https://example.com/path",
		"https://example.com":      "https://example.com",
		"http://example.com":       "http://example.com",
		"about:blank":              "about:blank",
		"file:///tmp/x.html":       "file:///tmp/x.html",
		"data:text/html,<p>hi</p>": "data:text/html,<p>hi</p>",
	} {
		if got := NormalizeURL(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestFlags(t *testing.T) {
	f, rest, err := flags([]string{"-i", "--timeout", "500", "#x", "-5"}, "--timeout")
	if err != nil || f["--timeout"] != "500" || len(rest) != 2 || rest[1] != "-5" {
		t.Fatalf("%v %v %v", f, rest, err)
	}
	if _, _, err := flags([]string{"--timeout"}, "--timeout"); err == nil {
		t.Fatal("a flag missing its value: no error")
	}
	if err := only(map[string]string{"--nope": ""}, "--full"); err == nil {
		t.Fatal("an unknown flag: no error")
	}
}

func TestPrepare(t *testing.T) {
	tmp := t.TempDir()
	cwd, _ := os.Getwd()
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{"screenshot"}, []string{"screenshot", "--out", filepath.Join(tmp, "openbase-screenshot.png")}},
		{[]string{"screenshot", "shot.png", "--full"}, []string{"screenshot", "--full", "--out", filepath.Join(cwd, "shot.png")}},
		{[]string{"screenshot", "--viewport", "400x300", "@e3", "a.jpg"}, []string{"screenshot", "--viewport", "400x300", "--el", "@e3", "--out", filepath.Join(cwd, "a.jpg")}},
		{[]string{"screenshot", "--selector", "#hero"}, []string{"screenshot", "--el", "#hero", "--out", filepath.Join(tmp, "openbase-screenshot.png")}},
		{[]string{"snapshot", "-i"}, []string{"snapshot", "-i"}},
		{[]string{"snapshot", "-i", "-a"}, []string{"snapshot", "-i", "-o", filepath.Join(tmp, "openbase-annotated.png")}},
		{[]string{"snapshot", "-o", "ann.png"}, []string{"snapshot", "-o", filepath.Join(cwd, "ann.png")}},
		{[]string{"responsive", tmp}, []string{"responsive", "--out", filepath.Join(tmp, "{name}.png")}},
		{[]string{"responsive", "out/home"}, []string{"responsive", "--out", filepath.Join(cwd, "out/home-{name}.png")}},
		{[]string{"pdf"}, []string{"pdf", "--out", filepath.Join(tmp, "openbase-page.pdf")}},
		{[]string{"click", "@e1"}, []string{"click", "@e1"}},
	}
	for _, c := range cases {
		got, _, err := prepare(c.in, tmp)
		if err != nil || strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%v: got %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	js := filepath.Join(tmp, "check.js")
	if err := os.WriteFile(js, []byte("document.title"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, script, err := prepare([]string{"eval", js}, tmp); err != nil || script != "document.title" {
		t.Fatalf("eval: %q %v", script, err)
	}
	for _, bad := range [][]string{{"eval", filepath.Join(tmp, "missing.js")}, {"snapshot", "-o", "x.txt"}, {"screenshot", "--bogus"}} {
		if _, _, err := prepare(bad, tmp); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}
