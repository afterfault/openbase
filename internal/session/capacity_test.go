// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/runtime"
)

func TestHostCapacity(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		name                     string
		host                     runtime.Host
		memory, nanoCPUs         int64
		wantSessions, wantStarts int
	}{
		{"memory bound", runtime.Host{CPUs: 8, Memory: 62 * gib}, 4 * gib, 2e9, 13, 4},
		{"cpu bound", runtime.Host{CPUs: 8, Memory: 62 * gib}, 2 * gib, 2e9, 16, 4},
		{"small host", runtime.Host{CPUs: 2, Memory: 4 * gib}, 2 * gib, 2e9, 1, 1},
		{"one cpu", runtime.Host{CPUs: 1, Memory: 16 * gib}, 1 * gib, 1e9, 4, 2},
		{"unset limits", runtime.Host{CPUs: 4, Memory: 64 * gib}, 0, 0, 16, 2},
	} {
		sessions, starting := HostCapacity(c.host, c.memory, c.nanoCPUs)
		if sessions != c.wantSessions || starting != c.wantStarts {
			t.Errorf("%s: HostCapacity = %d sessions, %d starting; want %d, %d", c.name, sessions, starting, c.wantSessions, c.wantStarts)
		}
	}
}

// Every start failure names its cause when the runtime's error shows one.
func TestStartDetailNamesTheCause(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("docker create: %w", context.DeadlineExceeded):                                                                          "docker create timed out: the start timeout",
		fmt.Errorf("docker start: %w", context.DeadlineExceeded):                                                                           "docker start timed out: the start timeout",
		context.DeadlineExceeded:                                                                                                           "could not start session container: the start timeout",
		errors.New("docker start: Error response from daemon: fork/exec /usr/bin/runc: cannot allocate memory"):                            "out of memory on the session host: docker start:",
		errors.New("docker create: Error response from daemon: all predefined address pools have been fully subnetted"):                    "address pool exhausted: docker create:",
		errors.New("docker start: Error response from daemon: driver failed programming external connectivity: port is already allocated"): "ports exhausted:",
		errors.New("docker create: Error response from daemon: No such image: openbase/browser:gone"):                                      "browser image missing (OPENBASE_BROWSER_IMAGE): docker create:",
	} {
		if d := startDetail(err); !strings.Contains(d, want) {
			t.Errorf("startDetail(%v) = %q, want it to contain %q", err, d, want)
		}
	}
}
