// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeChrome is a browser whose pipe the test plays: what it is sent comes
// out of in, and out is what it says.
func fakeChrome(t *testing.T) (c *Chrome, in io.Reader, out io.Writer) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = inR.Close(); _ = outW.Close() })
	return &Chrome{done: make(chan struct{}), mux: newCDPMux(inW, outR)}, inR, outW
}

// A browser can freeze with its process alive and its pipe open. answers
// cannot tell; responds can.
func TestRespondsTellsAFrozenBrowser(t *testing.T) {
	// Not even reading its pipe, as a frozen process is.
	c, _, _ := fakeChrome(t)
	if !c.answers() {
		t.Fatal("the fake browser is not running")
	}
	start := time.Now()
	if c.responds(t.Context(), 100*time.Millisecond) {
		t.Fatal("a frozen browser counts as answering")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("it took %s to tell", took)
	}
	// A caller that gives up proves nothing about the browser.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if !c.responds(gone, time.Second) {
		t.Fatal("a cancelled check counts as a frozen browser")
	}

	// Slow to answer the question, but saying other things: alive.
	c, in, out := fakeChrome(t)
	go func() { _, _ = io.Copy(io.Discard, in) }()
	go func() {
		time.Sleep(30 * time.Millisecond)
		_, _ = out.Write([]byte(`{"method":"Target.targetInfoChanged","params":{}}` + "\x00"))
	}()
	if !c.responds(t.Context(), 300*time.Millisecond) {
		t.Fatal("a slow browser counts as frozen")
	}
}

// The last daemon's log can still be open in a browser helper that outlived
// it, and Windows then refuses to rename it. A new daemon must start anyway.
func TestDaemonLogWhenTheOldOneCannotMove(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	open := func() string {
		t.Helper()
		f, err := daemonLog(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		return f.Name()
	}
	if got := open(); got != path {
		t.Fatalf("first log %s, want %s", got, path)
	}
	if got := open(); got != path {
		t.Fatalf("second log %s, want %s", got, path)
	}
	if _, err := os.Stat(path + ".old"); err != nil {
		t.Fatalf("the log before is not kept: %v", err)
	}
	// Nothing can be renamed over a folder with something in it.
	if err := os.Remove(path + ".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path+".old", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := open()
	if got == path || filepath.Dir(got) != dir {
		t.Fatalf("log %s, want another file in %s", got, dir)
	}
	// It goes once a later daemon starts.
	time.Sleep(2 * time.Millisecond)
	if next := open(); next == got {
		t.Fatalf("log %s used twice", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "daemon-*.log")); len(left) != 1 {
		t.Fatalf("logs left: %v", left)
	}
}
