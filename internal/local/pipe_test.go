// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func needDisplay(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("the on-screen browser opens a window: run under xvfb-run")
	}
}

// listening returns the TCP sockets in LISTEN state on this machine, by
// inode (Linux).
func listening(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) > 9 && fields[3] == "0A" {
				out[fields[9]] = true
			}
		}
		_ = fh.Close()
	}
	return out
}

// listeners counts the listening TCP sockets held by the processes whose
// command line names profileDir (Linux).
func listeners(t *testing.T, profileDir string) (procs, n int, cmdlines []string) {
	t.Helper()
	listen := listening(t)
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		// Chrome rewrites its process title: arguments may end in a space.
		args := strings.ReplaceAll(string(cmd), "\x00", " ") + " "
		if err != nil || !strings.Contains(args, "--user-data-dir="+profileDir+" ") {
			continue
		}
		procs++
		cmdlines = append(cmdlines, args)
		fds, _ := os.ReadDir(filepath.Join("/proc", e.Name(), "fd"))
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join("/proc", e.Name(), "fd", fd.Name()))
			if err == nil && strings.HasPrefix(l, "socket:[") && listen[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] {
				n++
			}
		}
	}
	return procs, n, cmdlines
}

// The daemon's browsers, headless and on-screen, speak CDP over a pipe: no
// debugging port listens, so nothing but the daemon can drive them.
func TestBrowsersOpenNoDebuggingPort(t *testing.T) {
	chrome := testChrome(t)
	dir, _ := startDaemon(t, DaemonOptions{Grace: time.Minute, Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	profiles := []string{DefaultProfile}
	if _, err := c.Lease(ctx, DefaultProfile, false, chrome); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" || os.Getenv("DISPLAY") != "" {
		if _, err := c.LeaseWindow(ctx, DefaultProfile, chrome); err != nil {
			t.Fatal(err)
		}
		profiles = append(profiles, DefaultProfile+windowSuffix)
	} else {
		t.Log("no display: the on-screen browser is not checked")
	}
	for _, p := range profiles {
		pdir := ProfileDir(dir, p)
		// Drive it, through the daemon, so the browser is surely up.
		b, err := browser.ConnectContext(ctx, "t", CDPEndpoint(mustSocket(t, dir), p, ""), nil)
		if err != nil {
			t.Fatalf("%s: connect through the daemon: %v", p, err)
		}
		if _, err := b.NewTab(ctx, "about:blank"); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		b.Close()
		if _, err := os.Stat(filepath.Join(pdir, "DevToolsActivePort")); !os.IsNotExist(err) {
			t.Fatalf("%s: DevToolsActivePort exists (%v): the browser opened a debugging port", p, err)
		}
		if runtime.GOOS != "linux" {
			continue
		}
		procs, n, cmdlines := listeners(t, pdir)
		if procs == 0 {
			t.Fatalf("%s: found no browser process for %s", p, pdir)
		}
		if n != 0 {
			t.Fatalf("%s: %d listening TCP socket(s) in the browser's processes", p, n)
		}
		for _, cl := range cmdlines {
			if strings.Contains(cl, "--remote-debugging-port") {
				t.Fatalf("%s: a process runs with a debugging port: %s", p, cl)
			}
		}
		if !strings.Contains(strings.Join(cmdlines, "\n"), "--remote-debugging-pipe") {
			t.Fatalf("%s: no process runs with --remote-debugging-pipe", p)
		}
	}

	// The check finds a port when there is one.
	if runtime.GOOS != "linux" {
		return
	}
	// Not t.TempDir: the killed browser's helpers may still be writing.
	ctl, err := os.MkdirTemp("", "oblctl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(ctl) }()
	cmd := exec.Command(chrome, "--headless=new", "--no-sandbox", "--remote-debugging-port=0", "--user-data-dir="+ctl, "about:blank") //nolint:gosec // the test's own browser
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(ctl, "DevToolsActivePort")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the control browser opened no port")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, n, _ := listeners(t, ctl); n == 0 {
		t.Fatal("the check found no listening socket in a browser started with --remote-debugging-port")
	}
}

// A consent page is alone on the screen: it opens only when no other
// on-screen window is open; while it is, no other opens, only its own
// connection reaches the on-screen browser, and no browser may bring a
// window to the front.
func TestConsentWindowIsAlone(t *testing.T) {
	chrome := testChrome(t)
	needDisplay(t)
	dir, _ := startDaemon(t, DaemonOptions{Grace: time.Minute, Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dial := func() *Client {
		t.Helper()
		c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	wantErr := func(what string, err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: got %v, want an error saying %q", what, err, says)
		}
	}
	handoff, consent, agent := dial(), dial(), dial()

	// An agent's headless session.
	rep, err := agent.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	ab, err := browser.ConnectContext(ctx, "agent", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ab.Close()
	atab, err := ab.NewTab(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}

	// A handoff window is open: no consent page.
	hrep, err := handoff.LeaseWindow(ctx, DefaultProfile, chrome)
	if err != nil {
		t.Fatal(err)
	}
	_, err = consent.LeaseConsentWindow(ctx, DefaultProfile, chrome)
	wantErr("consent while a handoff window is open", err, "another OpenBase window is open")
	// Nor while a connection to the on-screen browser stays open after its
	// lease ends.
	hb, err := browser.ConnectContext(ctx, "handoff", hrep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := handoff.ReleaseWindow(ctx, DefaultProfile); err != nil {
		t.Fatal(err)
	}
	_, err = consent.LeaseConsentWindow(ctx, DefaultProfile, chrome)
	wantErr("consent while a window connection is open", err, "another OpenBase window is open")
	hb.Close()

	// Now it opens.
	var crep Reply
	for deadline := time.Now().Add(10 * time.Second); ; {
		if crep, err = consent.LeaseConsentWindow(ctx, DefaultProfile, chrome); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("consent with no other window: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(crep.Endpoint, "token=") {
		t.Fatalf("the consent lease's endpoint carries no token: %s", crep.Endpoint)
	}
	_, err = handoff.LeaseWindow(ctx, DefaultProfile, chrome)
	wantErr("handoff while a consent page is open", err, "consent page is open")
	_, err = handoff.LeaseConsentWindow(ctx, DefaultProfile, chrome)
	wantErr("a second consent page", err, "consent page is open")
	_, err = DialCDP(ctx, CDPEndpoint(mustSocket(t, dir), DefaultProfile+windowSuffix, ""))
	wantErr("the on-screen browser without the consent token", err, "consent page is open")
	_, err = DialCDP(ctx, CDPEndpoint(mustSocket(t, dir), DefaultProfile+windowSuffix, "00"))
	wantErr("the on-screen browser with a wrong token", err, "consent page is open")
	cb, err := browser.ConnectContext(ctx, "consent", crep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctab, err := cb.NewTab(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	if err := cb.BringToFront(ctx, ctab); err != nil {
		t.Fatalf("the consent page's own connection cannot bring it to the front: %v", err)
	}
	wantErr("an agent session brings a window to the front", ab.BringToFront(ctx, atab), "consent page is open")

	// Answered: everything is back.
	cb.Close()
	if err := consent.ReleaseWindow(ctx, DefaultProfile); err != nil {
		t.Fatal(err)
	}
	if err := ab.BringToFront(ctx, atab); err != nil {
		t.Fatalf("bring to front after the consent page closed: %v", err)
	}
	if _, err := handoff.LeaseWindow(ctx, DefaultProfile, chrome); err != nil {
		t.Fatalf("handoff after the consent page closed: %v", err)
	}
	if err := handoff.ReleaseWindow(ctx, DefaultProfile); err != nil {
		t.Fatal(err)
	}

	// A consent client that goes away takes its gate with it. (The daemon
	// notices closed connections a moment later.)
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err = consent.LeaseConsentWindow(ctx, DefaultProfile, chrome); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("consent after the handoff window closed: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	consent.Close()
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err = handoff.LeaseWindow(ctx, DefaultProfile, chrome); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("handoff after the consent client went away: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
