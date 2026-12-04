// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fakeBrowserEnv makes the test binary a browser stand-in (see fakeBrowser).
const fakeBrowserEnv = "OPENBASE_TEST_FAKE_BROWSER"

func TestMain(m *testing.M) {
	switch os.Getenv(fakeBrowserEnv) {
	case "":
		os.Exit(m.Run())
	case "helper":
		fakeHelper()
	default:
		fakeBrowser()
	}
	os.Exit(0)
}

// fakeBrowser answers every call on the debugging pipe (fd 3 in, fd 4 out)
// and, like Chrome's zygote and renderers, starts a helper that shares its
// stdout and stderr and outlives it for a while.
func fakeBrowser() {
	// Chrome's helpers get no debugging pipe: only the browser holds it.
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	helper := exec.Command(os.Args[0])
	helper.Env = append(os.Environ(), fakeBrowserEnv+"=helper")
	helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
	if err := helper.Start(); err != nil {
		os.Exit(3)
	}
	in, out := bufio.NewReader(os.NewFile(3, "cdp-in")), os.NewFile(4, "cdp-out")
	for {
		msg, err := in.ReadBytes(0)
		if err != nil {
			return
		}
		var call struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(msg[:len(msg)-1], &call)
		b, _ := json.Marshal(map[string]any{"id": call.ID, "result": map[string]any{}})
		if _, err := out.Write(append(b, 0)); err != nil || call.Method == "Browser.close" {
			return
		}
	}
}

// fakeHelper holds the shared output until the test is over (the stop file
// in the directory OPENBASE_TEST_FAKE_STOP names exists), at most a minute.
func fakeHelper() {
	stop := filepath.Join(os.Getenv("OPENBASE_TEST_FAKE_STOP"), "stop")
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(stop); err == nil {
			return
		}
	}
}

// A browser killed while its helper processes still hold its output has
// closed its debugging pipe, although the daemon has not yet seen the
// process exit: the next lease starts a new browser instead of handing out
// the dead one, whose pipe would refuse every connection.
func TestDaemonRestartsABrowserWhosePipeClosed(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stopDir := t.TempDir()
	t.Setenv(fakeBrowserEnv, "browser")
	t.Setenv("OPENBASE_TEST_FAKE_STOP", stopDir)
	// Log is not a file, so Wait waits for the helper (as with Chrome's).
	dir, _ := startDaemon(t, DaemonOptions{Grace: time.Second, Idle: time.Minute, Log: io.Discard})
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(stopDir, "stop"), nil, 0o600) }) //nolint:forbidigo // a marker file in the test's own directory
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rep, err := c.Lease(ctx, DefaultProfile, false, exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(rep.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// The pipe closes as the process dies; the helper keeps Wait from
	// returning for the rest of the test.
	deadline := time.Now().Add(10 * time.Second)
	for {
		again, err := c.Lease(ctx, DefaultProfile, false, exe)
		if err != nil {
			t.Fatal(err)
		}
		if again.Started && again.Pid != rep.Pid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("10 s after the browser died the daemon still leases it: %+v", again)
		}
		time.Sleep(50 * time.Millisecond)
	}
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Browsers) != 1 || st.Browsers[0].Pid == rep.Pid || st.Browsers[0].Leases != 1 {
		t.Fatalf("status after the restart: %+v", st.Browsers)
	}
}
