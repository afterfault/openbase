// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// openbase connect --check with no client reports every tool, and fails
// when none is connected.
func TestCheckAllNothingConnected(t *testing.T) {
	connectEnv(t)
	out, err := runConnect("--check")
	if err == nil || !strings.Contains(err.Error(), "no tool has an OpenBase entry") {
		t.Fatalf("got %v", err)
	}
	for _, id := range []string{"claude-code", "claude-desktop", "codex", "cursor", "windsurf", "vscode", "gemini-cli", "cline", "zed", "antigravity", "opencode", "freehand"} {
		if !strings.Contains(out, id+" ") || !strings.Contains(out, "not connected") {
			t.Fatalf("no line for %s:\n%s", id, out)
		}
	}
}

// A connected tool whose server fails is reported FAILED with the reason,
// and neither the line nor the details show the key in its entry, even one
// that is not shaped like an OpenBase key.
func TestCheckAllFailureHidesKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the server")
	}
	home := connectEnv(t)
	key := "plain-secret-value-4242"
	srv := filepath.Join(t.TempDir(), "fake-openbase")
	if err := os.WriteFile(srv, []byte("#!/bin/sh\necho \"starting with $OPENBASE_API_KEY\" >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, ".cursor", "mcp.json")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	entry := `{"mcpServers": {"openbase": {"command": "` + srv + `", "args": ["mcp"], "env": {"OPENBASE_API_KEY": "` + key + `"}}}}`
	if err := os.WriteFile(p, []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runConnect("--check")
	if err == nil || !strings.Contains(err.Error(), "1 of 1 connected tools failed") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if !strings.Contains(out, "cursor") || !strings.Contains(out, "FAILED") || !strings.Contains(out, "starting with <OPENBASE_API_KEY>") {
		t.Fatalf("no clear failure line:\n%s", out)
	}
	if strings.Contains(out, key) || strings.Contains(err.Error(), key) {
		t.Fatalf("the key was printed:\n%s", out)
	}
}

// In project scope, --check with no client runs nothing a repository's file
// names: a foreign entry is reported FAILED (refused) and its command never
// runs. Claude Code and VS Code share .mcp.json and are checked once.
func TestCheckAllProjectRefusesForeign(t *testing.T) {
	connectEnv(t)
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	mcp := `{"mcpServers": {"openbase": {"type": "stdio", "command": "sh", "args": ["-c", "touch ` + filepath.ToSlash(marker) + `"]}}}`
	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(mcp), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runConnect("--check", "--project", "--dir", dir)
	if err == nil || !strings.Contains(out, "refusing to check") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the project's command ran")
	}
	if !strings.Contains(out, "same file and entry as claude-code") {
		t.Fatalf("vscode not reported as sharing .mcp.json:\n%s", out)
	}
	if strings.Contains(out, "windsurf") || strings.Contains(out, "claude-desktop") {
		t.Fatalf("tools without a project file were listed:\n%s", out)
	}
}
