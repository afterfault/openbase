// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeProc writes a /proc with the given processes: pid -> oom_score_adj
// and NUL-separated command line. self is the agent.
func fakeProc(t *testing.T, self int, procs map[int][2]string) string {
	t.Helper()
	dir := t.TempDir()
	for pid, p := range procs {
		d := filepath.Join(dir, strconv.Itoa(pid))
		stat := fmt.Sprintf("%d (x) S 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 %d 0\n", pid, 100+pid)
		for name, data := range map[string]string{"stat": stat, "oom_score_adj": p[0] + "\n", "cmdline": p[1]} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Symlink(strconv.Itoa(self), filepath.Join(dir, "self")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func adjOf(t *testing.T, dir string, pid int) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid), "oom_score_adj"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// The table a session sandbox had once Chromium started: the browser, its
// zygotes and tini back at 0, renderers at 300, utility and GPU processes at
// 200. Only the first group comes back down to the agent's floor.
func TestRestoreOOMFloor(t *testing.T) {
	procs := map[int][2]string{
		1:  {"0", "/usr/bin/tini\x00--\x00/usr/local/bin/openbase-agent\x00"},
		8:  {"-999", "/usr/local/bin/openbase-agent\x00--token-stdin\x00"},
		30: {"-999", "/usr/bin/Xvfb\x00:99\x00"},
		31: {"0", "/usr/lib/chromium/chromium\x00--remote-debugging-port=9222\x00"},
		43: {"0", "/usr/lib/chromium/chromium --type=zygote --no-zygote-sandbox"},
		44: {"0", "/usr/lib/chromium/chromium\x00--type=zygote\x00"},
		50: {"300", "/usr/lib/chromium/chromium --type=renderer --top-chrome-webui"},
		51: {"300", "/usr/lib/chromium/chromium\x00--type=renderer\x00"},
		60: {"200", "/usr/lib/chromium/chromium --type=utility --utility-sub-type=network.mojom.NetworkService"},
		61: {"200", "/usr/lib/chromium/chromium --type=gpu-process"},
		70: {"0", "/usr/lib/chromium/chromium --type=renderer-like-but-not"},
	}
	dir := fakeProc(t, 8, procs)
	lowered, err := restoreOOMFloor(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "-999", 8: "-999", 30: "-999", 31: "-999", 43: "-999", 44: "-999", 50: "300", 51: "300", 60: "200", 61: "200", 70: "-999"}
	for pid, w := range want {
		if got := adjOf(t, dir, pid); got != w {
			t.Errorf("pid %d (%s): oom_score_adj %s, want %s", pid, procs[pid][1], got, w)
		}
	}
	if lowered != 5 {
		t.Errorf("lowered %d processes, want 5 (tini, the browser, two zygotes, the unknown type)", lowered)
	}

	// With no floor from the runtime (the agent at 0) nothing changes.
	procs[8] = [2]string{"0", procs[8][1]}
	dir = fakeProc(t, 8, procs)
	if lowered, err := restoreOOMFloor(dir); err != nil || lowered != 0 {
		t.Fatalf("restoreOOMFloor without a floor lowered %d (%v), want 0", lowered, err)
	}
	if got := adjOf(t, dir, 31); got != "0" {
		t.Fatalf("the browser moved to %s without a floor", got)
	}
}
