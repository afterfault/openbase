// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// oomOrderProblem reads a sandbox's process table, one "<oom_score_adj>
// <command line>" line per process, and says what is wrong with the order in
// which the kernel's OOM killer would take them, or "" when nothing is. The
// promise: a page that runs out of memory costs its tab, never the session.
// So every renderer, utility and GPU process (Chromium restarts the last two)
// must rank above every other process, the browser, its zygotes, the agent
// and the display and audio servers, whatever their memory: the kernel kills
// the process with the most resident memory plus oom_score_adj thousandths of
// the limit, so the gap must be at least 1000.
func oomOrderProblem(table string) string {
	expendable, needed := 1001, -1001
	var lowest, highest string
	renderers, browser, agent := 0, false, false
	for line := range strings.Lines(table) {
		adjText, cmd, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		adj, err := strconv.Atoi(adjText)
		if err != nil {
			return fmt.Sprintf("unreadable line %q", line)
		}
		switch {
		case strings.Contains(cmd, " --type=renderer"), strings.Contains(cmd, " --type=utility"), strings.Contains(cmd, " --type=gpu-process"):
			if strings.Contains(cmd, " --type=renderer") {
				renderers++
			}
			if adj < expendable {
				expendable, lowest = adj, cmd
			}
		default:
			browser = browser || (strings.HasSuffix(strings.Fields(cmd)[0], "/chromium") && !strings.Contains(cmd, " --type="))
			agent = agent || strings.Contains(cmd, "openbase-agent")
			if adj > needed {
				needed, highest = adj, cmd
			}
		}
	}
	short := func(s string) string { return s[:min(len(s), 80)] }
	switch {
	case renderers == 0 || !browser || !agent:
		return fmt.Sprintf("the table lacks a renderer (%d), the browser process (%t) or the agent (%t), so it proves nothing", renderers, browser, agent)
	case expendable-needed < 1000:
		return fmt.Sprintf("%q at oom_score_adj %d ranks too close to %q at %d: a page that runs out of memory can take it down (want a gap of 1000 or more)",
			short(highest), needed, short(lowest), expendable)
	}
	return ""
}

// The check fails on the order sandboxes had before oom_score_adj was set
// (every process at Docker's 0, Chromium's own 300 and 200 above it), and
// passes on the order the Docker driver now sets.
func TestOOMOrderCheck(t *testing.T) {
	before := `0 /usr/bin/tini -- /usr/local/bin/openbase-agent --token-stdin
0 /usr/local/bin/openbase-agent --token-stdin
0 /usr/bin/Xvfb :99 -screen 0 1280x800x24
0 /usr/lib/chromium/chromium --remote-debugging-address=127.0.0.1 --remote-debugging-port=9222
0 /usr/lib/chromium/chromium --type=zygote --no-zygote-sandbox
200 /usr/lib/chromium/chromium --type=utility --utility-sub-type=network.mojom.NetworkService
200 /usr/lib/chromium/chromium --type=gpu-process
300 /usr/lib/chromium/chromium --type=renderer --top-chrome-webui
300 /usr/lib/chromium/chromium --type=renderer
`
	if oomOrderProblem(before) == "" {
		t.Fatal("the check passed the order that let an out-of-memory page kill the browser")
	}
	after := strings.NewReplacer("\n0 ", "\n-999 ").Replace("\n" + before)
	if p := oomOrderProblem(after); p != "" {
		t.Fatalf("the check failed the order the Docker driver sets: %s", p)
	}
	oneUtilityLow := strings.Replace(after, "200 /usr/lib/chromium/chromium --type=gpu-process", "-999 /usr/lib/chromium/chromium --type=gpu-process", 1)
	if oomOrderProblem(oneUtilityLow) == "" {
		t.Fatal("the check missed a GPU process ranked with the browser")
	}
	noRenderer := strings.ReplaceAll(after, "--type=renderer", "--type=ppapi")
	if oomOrderProblem(noRenderer) == "" {
		t.Fatal("the check passed a table with no renderer in it")
	}
}
