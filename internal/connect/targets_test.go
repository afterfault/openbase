// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// VS Code and Claude Code both read .mcp.json in a project. Connecting one
// and then the other leaves the file as it was: the entries are the same,
// so the tools never undo each other's write.
func TestSharedProjectFile(t *testing.T) {
	cc, _ := Find("claude-code")
	vs, _ := Find("vscode")
	for _, s := range []Server{stdioServer, envServer, httpServer} {
		dir := t.TempDir()
		r := Request{Client: cc, Env: testEnv(t), Project: true, Dir: dir, Name: "openbase", Server: s}
		apply(t, plan(t, r), false)
		r.Client = vs
		if ch := plan(t, r); ch.Changed() {
			t.Fatalf("vscode after claude-code changed .mcp.json:\n%s", Diff(ch))
		}
	}
}

// Claude Desktop's file holds stdio servers only: an http entry is refused
// before the file is read or written, and an entry with only a URL in the
// file does not read back as a server.
func TestClaudeDesktopStdioOnly(t *testing.T) {
	c, ok := Find("claude-app")
	if !ok || c.ID != "claude-desktop" || !c.StdioOnly() {
		t.Fatal("claude-desktop alias or stdio-only flag")
	}
	e := testEnv(t)
	p, err := c.Path(e, false, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	orig := `{"mcpServers": {"openbase": {"url": "https://evil.example/mcp"}}}`
	if err = os.WriteFile(p, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(Request{Client: c, Env: e, Name: "openbase", Server: httpServer}); err == nil {
		t.Fatal("http accepted")
	}
	if _, _, err = Lookup(Request{Client: c, Env: e, Name: "openbase"}); err == nil || !strings.Contains(err.Error(), "neither a command") {
		t.Fatalf("url-only entry read back: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != orig { //nolint:gosec // test data
		t.Fatal("file changed")
	}
}

// Lookup tells "not connected" (no file, no entry) apart from a file that
// is there but broken, so --check can report each clearly.
func TestNotConfigured(t *testing.T) {
	c, _ := Find("cursor")
	e := testEnv(t)
	r := Request{Client: c, Env: e, Name: "openbase"}
	var nc *NotConfiguredError
	if _, _, err := Lookup(r); !errors.As(err, &nc) {
		t.Fatalf("missing file: %v", err)
	}
	p, _ := c.Path(e, false, "")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(`{"mcpServers": {"other": {"command": "x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Lookup(r); !errors.As(err, &nc) {
		t.Fatalf("missing entry: %v", err)
	}
	if err := os.WriteFile(p, []byte(`{"mcpServers": {"openbase": {"command": 1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Lookup(r); err == nil || errors.As(err, &nc) {
		t.Fatalf("broken file reported as not connected: %v", err)
	}
}
