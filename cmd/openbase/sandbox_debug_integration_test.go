// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"fmt"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/session"
)

// TestSandboxDebugLogsDenials runs with OPENBASE_SANDBOX_DEBUG: a system call
// the seccomp profile refuses inside a session's sandbox shows up in that
// session's logs as OpenBase.sandboxDenied, named and attributed.
func TestSandboxDebugLogsDenials(t *testing.T) {
	nr := map[string]int{"amd64": 103, "arm64": 116}[goruntime.GOARCH] // syslog(2)
	if nr == 0 {
		t.Skip("no syslog number for " + goruntime.GOARCH)
	}
	t.Setenv("OPENBASE_SANDBOX_DEBUG", "true")
	f := newStack(t)
	waitFor(t, "the seccomp log reader", 30*time.Second, func() bool {
		return strings.TrimSpace(command(t, "ps", "--filter", "label=openbase.seccomp_log", "--filter", "label=openbase.network="+f.network, "--format", "{{.ID}}")) != ""
	})
	s := f.create(t, f.key, "{}")
	// The sandbox has no CAP_SYSLOG, so the profile refuses syslog(2) with
	// EPERM. The process stays up long enough for its cgroup to be read.
	out := command(t, "exec", "openbase-session-"+s.ID, "perl", "-e", fmt.Sprintf("print syscall(%d, 3, 0, 0), qq{ $!}; sleep 2", nr))
	if !strings.Contains(out, "-1") {
		t.Fatalf("syslog(2) was not refused: %s", out)
	}
	type entry struct {
		Method  string
		Request *struct {
			Params struct {
				Syscall, Arch, Action, Comm, Exe string
				Number, PID                      int
			}
		}
	}
	var denied *entry
	waitFor(t, "the denial in the session's logs", 20*time.Second, func() bool {
		var logs []entry
		f.json(t.Context(), "GET", "/v1/sessions/"+s.ID+"/logs", f.key, "").expect(t, 200, &logs)
		for i, e := range logs {
			if e.Method == session.SandboxDeniedMethod && e.Request != nil && e.Request.Params.Comm == "perl" {
				denied = &logs[i]
				return true
			}
		}
		return false
	})
	p := denied.Request.Params
	if p.Syscall != "syslog" || p.Number != nr || p.Arch != goruntime.GOARCH || p.Action != "errno" || p.Exe != "/usr/bin/perl" || p.PID <= 0 {
		t.Fatalf("denial: %+v", p)
	}
	f.release(t, f.key, s.ID)
}
