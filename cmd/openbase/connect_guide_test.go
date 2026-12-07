// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One command connects the agent: the MCP entry, the openbase skill and the
// rule section; --remove takes all three out again.
func TestConnectInstallsSkillAndRule(t *testing.T) {
	home := connectEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	skill := filepath.Join(home, ".claude", "skills", "openbase", "SKILL.md")
	rule := filepath.Join(home, ".claude", "CLAUDE.md")

	out, err := runConnect("claude-code", "--local", "--command", "/usr/local/bin/openbase", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Skill: dry run, would have installed") || !strings.Contains(out, "Rule: dry run") {
		t.Fatalf("dry run output:\n%s", out)
	}
	if _, err := os.Stat(skill); !os.IsNotExist(err) {
		t.Fatal("--dry-run wrote the skill")
	}

	out, err = runConnect("claude-code", "--local", "--command", "/usr/local/bin/openbase")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Skill: installed "+skill) || !strings.Contains(out, "Rule: added a section") {
		t.Fatalf("output:\n%s", out)
	}
	b, err := os.ReadFile(rule)
	if err != nil || !strings.Contains(string(b), "<!-- openbase:begin") {
		t.Fatalf("rule file: %q %v", b, err)
	}

	out, err = runConnect("claude-code", "--local", "--command", "/usr/local/bin/openbase")
	if err != nil || !strings.Contains(out, "already connected") || !strings.Contains(out, "is up to date") {
		t.Fatalf("second run: %v\n%s", err, out)
	}

	if out, err = runConnect("claude-code", "--remove"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skill); !os.IsNotExist(err) {
		t.Fatalf("skill still there after --remove:\n%s", out)
	}
	if b, _ := os.ReadFile(rule); strings.Contains(string(b), "openbase") {
		t.Fatalf("rule still there after --remove: %q", b)
	}
}

func TestConnectNoSkillNoRule(t *testing.T) {
	home := connectEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	out, err := runConnect("claude-code", "--local", "--command", "/usr/local/bin/openbase", "--no-skill", "--no-rule")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Skill:") || strings.Contains(out, "Rule:") {
		t.Fatalf("output:\n%s", out)
	}
	for _, p := range []string{filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".claude", "CLAUDE.md")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s was written", p)
		}
	}
	if _, err := runConnect("--check", "claude-code", "--no-skill"); err == nil {
		t.Fatal("--no-skill with --check was accepted")
	}
}
