// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func runOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), args, &out)
	return out.String(), err
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runOut(t, args...)
	if err != nil {
		t.Fatalf("openbase %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// TestConnect wires real clients' config files to a running control plane and
// checks each the way the tool would start it: the stdio bridge with the
// file's command and environment, or Streamable HTTP with its headers.
func TestConnect(t *testing.T) {
	f := newStack(t)
	bin := filepath.Join(t.TempDir(), "openbase")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/openbase").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	home := t.TempDir()
	for _, k := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "COPILOT_HOME", "CLINE_MCP_SETTINGS_PATH", "OPENBASE_API_KEY_FILE"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("OPENBASE_HOME", filepath.Join(home, ".openbase"))

	t.Run("llms.txt is served without a key", func(t *testing.T) {
		for path, want := range map[string]string{"/llms.txt": "# OpenBase\n", "/llms-full.txt": "# Set up OpenBase (for agents)"} {
			resp, err := http.Get(f.base + path) //nolint:gosec,noctx // test server URL
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), want) {
				t.Fatalf("GET %s: %d %.80q", path, resp.StatusCode, b)
			}
		}
	})

	t.Run("key from the environment", func(t *testing.T) {
		t.Setenv("OPENBASE_URL", f.base)
		t.Setenv("OPENBASE_API_KEY", f.key)
		clients := []string{"claude-code", "claude-desktop", "codex", "cursor", "gemini-cli", "zed", "antigravity", "windsurf", "vscode", "cline", "roo", "opencode", "freehand"}
		for _, client := range clients {
			out := mustRun(t, "connect", client, "--command", bin)
			if !strings.Contains(out, "keep it private") {
				t.Fatalf("%s: %s", client, out)
			}
			if out = mustRun(t, "connect", client, "--command", bin); !strings.Contains(out, "already connected") {
				t.Fatalf("%s second run: %s", client, out)
			}
			if out = mustRun(t, "connect", "--check", client); !strings.Contains(out, "opened and released a browser session") {
				t.Fatalf("%s check: %s", client, out)
			}
		}
		// Every tool in one go: one ok line each, and the key never shows.
		all := mustRun(t, "connect", "--check")
		if strings.Count(all, " ok ") != len(clients) || strings.Contains(all, "FAILED") || strings.Contains(all, f.key) {
			t.Fatalf("check of every tool:\n%s", all)
		}
		if _, err := runOut(t, "connect", "cursor", "--project", "--dir", t.TempDir(), "--command", bin); err == nil || !strings.Contains(err.Error(), "OPENBASE_API_KEY") {
			t.Fatalf("a project file got the key: %v", err)
		}
		t.Setenv("OPENBASE_API_KEY", "ob_wrong")
		if _, err := runOut(t, "connect", "claude-code", "--name", "wrong", "--command", bin); err == nil || !strings.Contains(err.Error(), "refused the API key") {
			t.Fatalf("a bad key was written: %v", err)
		}
	})

	t.Run("key saved by openbase up", func(t *testing.T) {
		t.Setenv("OPENBASE_URL", "")
		t.Setenv("OPENBASE_API_KEY", "")
		if err := config.SaveCredentials(config.Credentials{URL: f.base, APIKey: f.key}); err != nil {
			t.Fatal(err)
		}
		proj := t.TempDir()
		mustRun(t, "connect", "claude-code", "--project", "--dir", proj, "--command", bin)
		b, err := os.ReadFile(filepath.Join(proj, ".mcp.json")) //nolint:gosec // test file
		if err != nil || strings.Contains(string(b), f.key) || !strings.Contains(string(b), "OPENBASE_HOME") {
			t.Fatalf("project file: %v\n%s", err, b)
		}
		t.Chdir(proj)
		// It was written with --command, so --check refuses it without that flag.
		if _, err := runOut(t, "connect", "--check", "claude-code", "--project"); err == nil || !strings.Contains(err.Error(), "refusing to check") {
			t.Fatalf("checked an entry for another binary: %v", err)
		}
		if out := mustRun(t, "connect", "--check", "claude-code", "--project", "--command", bin); !strings.Contains(out, "opened and released") {
			t.Fatal(out)
		}
		if out := mustRun(t, "connect", "codex", "--project", "--dry-run", "--command", bin); !strings.Contains(out, "+[mcp_servers.openbase]") || !strings.Contains(out, "Dry run") {
			t.Fatalf("dry run: %s", out)
		}
		if _, err := os.Stat(filepath.Join(proj, ".codex")); err == nil {
			t.Fatal("dry run wrote a file")
		}
	})

	t.Run("streamable http", func(t *testing.T) {
		t.Setenv("OPENBASE_URL", f.base)
		t.Setenv("OPENBASE_API_KEY", f.key)
		for _, client := range []string{"codex", "gemini-cli", "windsurf"} {
			mustRun(t, "connect", client, "--transport", "http", "--name", "openbase-http")
			if out := mustRun(t, "connect", "--check", client, "--name", "openbase-http"); !strings.Contains(out, "Streamable HTTP") || !strings.Contains(out, "opened and released") {
				t.Fatalf("%s: %s", client, out)
			}
		}
	})

	t.Run("remove", func(t *testing.T) {
		for _, client := range []string{"codex", "gemini-cli", "windsurf"} {
			mustRun(t, "connect", client, "--remove", "--name", "openbase-http")
			mustRun(t, "connect", client, "--remove")
			if out := mustRun(t, "connect", client, "--remove"); !strings.Contains(out, "nothing to remove") {
				t.Fatalf("%s: %s", client, out)
			}
		}
		b, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml")) //nolint:gosec // test file
		if err != nil || strings.TrimSpace(string(b)) != "" {
			t.Fatalf("codex config after remove: %v %q", err, b)
		}
		if _, err := runOut(t, "connect", "--check", "codex"); err == nil || !strings.Contains(err.Error(), "run openbase connect codex first") {
			t.Fatalf("check after remove: %v", err)
		}
	})
}
