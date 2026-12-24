// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// TestFixedListIsExact pins the fixed list: a tool joins it only in a
// change that edits this test too, so a review sees every addition.
func TestFixedListIsExact(t *testing.T) {
	want := []string{
		"certutil", "git", "launchctl", "open", "rundll32", "schtasks", "secret-tool", "security", "systemctl", "xdg-open",
		"ldd", "iptables-nft-restore", "iptables-restore", "ip6tables-nft-restore", "ip6tables-restore", "nft",
		"ip", // the experimental Firecracker runtime's tap devices
	}
	if len(fixed) != len(want) {
		t.Fatalf("fixed has %d tools, want %d: %v", len(fixed), len(want), fixed)
	}
	for _, name := range want {
		if !fixed[name] {
			t.Errorf("%s is missing from the fixed list", name)
		}
	}
}

func TestFixedFindsIPInASystemFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ip is a Linux tool")
	}
	p, err := Fixed("ip")
	if err != nil {
		t.Skipf("ip is not installed: %v", err)
	}
	if dir := filepath.Dir(p.Path()); !slices.Contains(systemDirs(), dir) {
		t.Fatalf("ip found in %s, outside the system folders", dir)
	}
	// A look-alike name is still refused.
	for _, name := range []string{"ip ", "ip6", "/sbin/ip", "../ip"} {
		if _, err := Fixed(name); err == nil {
			t.Errorf("Fixed(%q) accepted", name)
		}
	}
}

func TestFixedRefusesNamesOffTheList(t *testing.T) {
	for _, name := range []string{"sh", "bash", "./git", "/usr/bin/git", "git/../sh", "", "curl", "GIT"} {
		if _, err := Fixed(name); err == nil {
			t.Errorf("Fixed(%q) accepted", name)
		}
	}
}

func TestFixedNeverRunsFromTheCurrentDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH semantics differ")
	}
	dir := t.TempDir()
	// A planted "git" in a relative PATH entry is what a cloned repository
	// could put there; exec.LookPath refuses it (exec.ErrDot).
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\necho planted\n"), 0o700); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", ".")
	if p, err := Fixed("git"); err == nil && filepath.Dir(p.Path()) == dir {
		t.Fatal("Fixed found ./git through a relative PATH entry")
	}
	if _, err := DevTool("go"); !errors.Is(err, exec.ErrDot) && !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("DevTool through relative PATH: %v", err)
	}
	if _, err := OptIn("git", "test"); !errors.Is(err, exec.ErrDot) {
		t.Fatalf("OptIn bare name through relative PATH: %v", err)
	}
}

// An absolute PATH entry in front (~/.local/bin, a project's bin folder)
// must not choose the program Fixed runs: it reads only system folders.
func TestFixedIgnoresPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs an executable shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\necho planted\n"), 0o700); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	p, err := Fixed("git")
	if err != nil {
		t.Skipf("no git in the system folders: %v", err)
	}
	if filepath.Dir(p.Path()) == dir {
		t.Fatalf("Fixed picked the PATH entry's git: %s", p.Path())
	}
	found := false
	for _, d := range systemDirs() {
		found = found || filepath.Dir(p.Path()) == d
	}
	if !found {
		t.Fatalf("Fixed returned %s, outside %v", p.Path(), systemDirs())
	}
	// DevTool is the PATH lookup, for scripts and tests only.
	if _, err := DevTool("git"); err == nil {
		t.Fatal("DevTool accepted a name off its list")
	}
}

func TestAbs(t *testing.T) {
	for _, p := range []string{"git", "./x", "bin/x", "", "/bin/x\x00y"} {
		if _, err := Abs(p); err == nil {
			t.Errorf("Abs(%q) accepted", p)
		}
	}
	if runtime.GOOS != "windows" {
		p, err := Abs("/usr/bin/../bin/true")
		if err != nil || p.Path() != "/usr/bin/true" {
			t.Errorf("Abs = %q, %v", p.Path(), err)
		}
	}
}

func TestOptInNeedsAReason(t *testing.T) {
	if _, err := OptIn("/bin/true", ""); err == nil {
		t.Error("an opt-in without a reason was accepted")
	}
	if _, err := OptIn("", "flag"); err == nil {
		t.Error("an empty command was accepted")
	}
	p, err := OptIn("./scripts/check.sh", "--allow-scripts")
	if err != nil || p.Path() != "./scripts/check.sh" || p.String() != "./scripts/check.sh (--allow-scripts)" {
		t.Errorf("OptIn path = %v, %v", p, err)
	}
}

func TestZeroProgramRunsNothing(t *testing.T) {
	var p Program
	if err := p.Command(t.Context(), "x").Run(); !errors.Is(err, ErrZero) {
		t.Fatalf("zero Program ran: %v", err)
	}
	bad, _ := Abs("relative")
	if err := bad.Command(t.Context()).Run(); !errors.Is(err, ErrZero) {
		t.Fatalf("failed Abs ran: %v", err)
	}
}

func TestCommandPassesArgumentsWithoutAShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no /bin/echo")
	}
	p, err := Abs("/bin/echo")
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Command(t.Context(), "$(id)", ";", "`id`").Output()
	if err != nil || string(out) != "$(id) ; `id`\n" {
		t.Fatalf("echo = %q, %v", out, err)
	}
}
