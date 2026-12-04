// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A page whose scripts never yield (a bot-check page that spins, a runaway
// loop) leaves the browser's answers waiting with no end: a screenshot or a
// snapshot then hangs until the MCP client gives up. Page tools get a
// deadline once they have their browser, so the agent hears why and can
// start a fresh browser instead of waiting on the same page again.

// stuckAfter is how long a page tool may run once it has its browser,
// before any timeoutMs or timeMs it was given. Starting a session is not
// counted: the clock starts when the call has its browser.
var stuckAfter = map[string]time.Duration{
	"snapshot": time.Minute, "screenshot": time.Minute, "extract": time.Minute, "query": time.Minute, "tabs": time.Minute,
	"wait_for": time.Minute, "handle_dialog": time.Minute,
	"click": time.Minute, "type": time.Minute, "fill": time.Minute, "select_option": time.Minute,
	"hover": time.Minute, "drag": time.Minute, "press": time.Minute, "scroll": time.Minute,
	"site_tools": time.Minute, "site_tool_call": time.Minute,
	"navigate": 90 * time.Second,
}

// stuckLimit is a call's page deadline: the tool's base plus the waits its
// arguments ask for (each at most the 120 s the tools allow). Zero: none.
func stuckLimit(tool string, args json.RawMessage) time.Duration {
	base, ok := stuckAfter[tool]
	if !ok {
		return 0
	}
	var in struct {
		TimeoutMs int `json:"timeoutMs"`
		TimeMs    int `json:"timeMs"`
	}
	_ = json.Unmarshal(args, &in)
	waits := min(max(in.TimeoutMs, 0), 120000) + min(max(in.TimeMs, 0), 120000)
	return base + time.Duration(waits)*time.Millisecond
}

// pageStuck is a page tool that got no answer from the page in time.
type pageStuck struct {
	tool  string
	after time.Duration
}

func (e *pageStuck) Error() string {
	return fmt.Sprintf("%s got no answer from the page in %s: a script on the page may be stuck in a loop (bot-check pages do this) or the tab hung, "+
		"so calls on this page will likely hang too. Start a fresh browser with session_create (session_release frees this one), then open the URL again", e.tool, e.after.Round(time.Second))
}

// watch gives the call its page deadline. The clock starts when arm runs,
// which browserSession does once the call has its browser; done stops it.
func (k *call) watch(ctx context.Context, args json.RawMessage) (run context.Context, done func()) {
	d := stuckLimit(k.tool, args)
	if d <= 0 {
		return ctx, func() {}
	}
	run, cancel := context.WithCancelCause(ctx)
	var timer *time.Timer
	k.arm = func() {
		if timer == nil {
			timer = time.AfterFunc(d, func() { cancel(&pageStuck{tool: k.tool, after: d}) })
		}
	}
	return run, func() {
		if timer != nil {
			timer.Stop()
		}
		cancel(nil)
	}
}

// armWatch starts the call's page deadline, if it has one.
func (k *call) armWatch() {
	if k.arm != nil {
		k.arm()
		k.arm = nil
	}
}

// stuck is the call's error, or the page deadline when that ended it.
func stuck(run context.Context, err error) error {
	var ps *pageStuck
	if err != nil && errors.As(context.Cause(run), &ps) {
		return ps
	}
	return err
}
