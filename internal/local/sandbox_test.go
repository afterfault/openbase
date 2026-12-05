// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// restrictUserNS makes this machine look like one whose AppArmor keeps
// programs without a profile from creating user namespaces, for lacksSandbox.
func restrictUserNS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("AppArmor is Linux only")
	}
	setting, wait, profile := apparmorUserNS, sandboxProbeWait, apparmorProfile
	t.Cleanup(func() { apparmorUserNS, sandboxProbeWait, apparmorProfile = setting, wait, profile })
	apparmorUserNS = filepath.Join(t.TempDir(), "apparmor_restrict_unprivileged_userns")
	if err := os.WriteFile(apparmorUserNS, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeProgram makes a shell script at path that runs body.
func writeProgram(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// stubBrowser is a program that stands in for a browser: a shell script
// that runs body. It leaves no core dump behind when it kills itself.
func stubBrowser(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chrome")
	writeProgram(t, path, "ulimit -c 0; "+body)
	return path
}

func TestSandboxHint(t *testing.T) {
	path := "/home/me/.openbase/browsers/131.0.6778.264/chrome-linux64/chrome"
	hint := sandboxHint(path)
	for _, want := range []string{
		"Ubuntu 23.10 and later",
		"AppArmor profile: " + apparmorCommand(path),
		"sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0",
	} {
		if !strings.Contains(hint, want) {
			t.Errorf("sandboxHint lacks %q:\n%s", want, hint)
		}
	}
	if strings.Contains(hint, "\n") || strings.Contains(hint, "--no-sandbox") {
		t.Errorf("the hint has a newline or offers to run without the sandbox: %q", hint)
	}
}

// The command the hint prints is one line that runs as it is: with sudo
// standing aside, it writes the profile for the browser, and AppArmor
// accepts the file. (Loading a profile takes root, so this only parses it;
// where AppArmor is not installed the check stands aside too.)
func TestApparmorCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX shell")
	}
	profile := apparmorProfile
	apparmorProfile = filepath.Join(t.TempDir(), apparmorName)
	t.Cleanup(func() { apparmorProfile = profile })

	bin := t.TempDir() // comes first on PATH: sudo stands aside
	writeProgram(t, filepath.Join(bin, "sudo"), `exec "$@"`)
	parser := ""
	if p, err := exec.LookPath("apparmor_parser"); err == nil {
		parser = p
	} else if _, err := os.Stat("/usr/sbin/apparmor_parser"); err == nil {
		parser = "/usr/sbin/apparmor_parser"
	}
	if parser == "" {
		writeProgram(t, filepath.Join(bin, "apparmor_parser"), "exit 0")
	} else {
		writeProgram(t, filepath.Join(bin, "apparmor_parser"), `exec `+shellQuote(parser)+` -Q -T -K "$@"`)
	}

	for _, c := range []struct {
		name   string
		path   string
		attach string // the line that names the program
	}{
		{"plain", "/home/me/.openbase/browsers/131.0.6778.264/chrome-linux64/chrome",
			"profile openbase-chrome /home/me/.openbase/browsers/131.0.6778.264/chrome-linux64/chrome flags=(unconfined) {"},
		{"a space", "/home/jane doe/chrome",
			`profile openbase-chrome "/home/jane doe/chrome" flags=(unconfined) {`},
		{"an apostrophe", "/home/o'brien/chrome",
			"profile openbase-chrome /home/o'brien/chrome flags=(unconfined) {"},
		{"a percent sign", "/home/100%/chrome",
			"profile openbase-chrome /home/100%/chrome flags=(unconfined) {"},
	} {
		cmd := apparmorCommand(c.path)
		if strings.Contains(cmd, "\n") {
			t.Errorf("%s: the command is not one line: %q", c.name, cmd)
			continue
		}
		sh := exec.Command("sh", "-c", cmd)
		sh.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		if out, err := sh.CombinedOutput(); err != nil {
			t.Errorf("%s: the command failed: %v\n%s\n%s", c.name, err, out, cmd)
			continue
		}
		want := "abi <abi/4.0>,\n" +
			"include <tunables/global>\n" +
			c.attach + "\n" +
			"  userns,\n" +
			"  include if exists <local/openbase-chrome>\n" +
			"}\n"
		if got, err := os.ReadFile(apparmorProfile); err != nil || string(got) != want {
			t.Errorf("%s: the profile written is\n%q (%v)\nwant\n%q", c.name, got, err, want)
		}
	}
}

// lacksSandbox asks only a machine whose AppArmor restricts user
// namespaces, and then believes only what the browser says as it exits.
func TestLacksSandbox(t *testing.T) {
	restrictUserNS(t)
	sandboxProbeWait = 2 * time.Second
	started := filepath.Join(t.TempDir(), "started")
	// Each browser says so when it was started.
	browser := func(body string) string {
		return stubBrowser(t, "touch "+shellQuote(started)+"; "+body)
	}
	blocked := "echo " + shellQuote(fatalNoSandbox) + " >&2; kill -ABRT $$"

	if !lacksSandbox(context.Background(), browser(blocked)) {
		t.Error("a browser that exits for want of a sandbox: lacksSandbox said no")
	}
	if lacksSandbox(context.Background(), browser("echo '<html><head></head><body></body></html>'")) {
		t.Error("a browser that starts: lacksSandbox said yes")
	}
	if lacksSandbox(context.Background(), browser("echo 'another fatal error' >&2; kill -ABRT $$")) {
		t.Error("a browser that exits for another reason: lacksSandbox said yes")
	}
	if lacksSandbox(context.Background(), browser("exec sleep 30")) {
		t.Error("a browser that neither starts nor exits: lacksSandbox said yes")
	}

	// With the restriction off, or with no such setting on this machine, no
	// browser is started.
	asked := func() bool {
		_ = os.Remove(started)
		if lacksSandbox(context.Background(), browser(blocked)) {
			return true
		}
		_, err := os.Stat(started)
		return err == nil
	}
	if err := os.WriteFile(apparmorUserNS, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if asked() {
		t.Error("with the restriction off: lacksSandbox asked the browser")
	}
	if err := os.Remove(apparmorUserNS); err != nil {
		t.Fatal(err)
	}
	if asked() {
		t.Error("with no such setting: lacksSandbox asked the browser")
	}
}

// The one start lacksSandbox makes ends by itself on a real browser that
// can start, and says nothing about a sandbox then.
func TestLacksSandboxOfAWorkingBrowser(t *testing.T) {
	restrictUserNS(t)
	if lacksSandbox(context.Background(), testChrome(t)) {
		t.Fatal("a browser that starts: lacksSandbox said yes")
	}
}

// Launch explains a browser that exits as it starts because this Linux
// gives it no usable sandbox, from what the browser wrote to stderr.
func TestLaunchExplainsABlockedSandbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX shell")
	}
	path := stubBrowser(t, "echo "+shellQuote(fatalNoSandbox)+" >&2; kill -ABRT $$")
	_, err := Launch(context.Background(), path, "default", filepath.Join(t.TempDir(), "profile"), false, io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), path+" cannot start its sandbox (") || !strings.HasSuffix(err.Error(), "): "+sandboxHint(path)) {
		t.Fatalf("Launch of a browser with no usable sandbox:\n got %v", err)
	}
}

// The stderr a browser is started with goes on to the log as before, and
// keeps its start.
func TestStartLog(t *testing.T) {
	var out bytes.Buffer
	l := &startLog{out: &out}
	first, rest := "No usable sandbox!\n", strings.Repeat("x", startLogLimit)
	if _, err := l.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write([]byte(rest)); err != nil {
		t.Fatal(err)
	}
	if got := string(l.kept); len(got) != startLogLimit || !strings.HasPrefix(got, first) {
		t.Errorf("startLog kept %d bytes starting %q, want %d starting with the first write", len(got), got[:len(first)], startLogLimit)
	}
	if out.String() != first+rest {
		t.Errorf("startLog passed %d bytes on, want %d", out.Len(), len(first)+len(rest))
	}
}
