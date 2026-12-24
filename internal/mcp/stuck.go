// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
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
	// A script or promise of the agent's own may take a while, but one that
	// never ends must not hold the tab for good.
	"evaluate": 2 * time.Minute,
	// Three viewports, each with its own load.
	"check_page": 4 * time.Minute,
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

// pageStuck is a page tool that got no answer from the page in time. page is
// how the page was found, and left, afterwards (browser.Unstick).
type pageStuck struct {
	tool  string
	after time.Duration
	page  browser.PageState
}

func (e *pageStuck) Error() string {
	switch e.page {
	case browser.PageAnswers:
		why := "it was busy, for example still rendering"
		if e.tool == "evaluate" {
			why = "the expression's promise may never settle"
		}
		return fmt.Sprintf("%s did not finish in %s, but the page answers now: %s. The session is fine: call it again (wait_for waits for a page that is still changing)", e.tool, e.after.Round(time.Second), why)
	case browser.PageBusy:
		return fmt.Sprintf("%s got no answer from the page in %s: a script on it keeps the page busy (a heavy page while it loads or streams, or a loop). The session is fine: wait a little, then call %s again. If the page still gives no answer then, OpenBase stops that script so the tab can be used again", e.tool, e.after.Round(time.Second), e.tool)
	case browser.PageKept:
		return fmt.Sprintf("%s got no answer from the page in %s, and an earlier call got none either: a script on it keeps the page busy. It was left running, because a person has control of the browser or the tab is another agent's. Wait, or open the URL in a new tab (tabs action=open)", e.tool, e.after.Round(time.Second))
	case browser.PageFreed:
		return fmt.Sprintf("%s got no answer from the page in %s: a script on it ran without a pause. That script was stopped and the page answers again, logins included, but what it was doing is cut off: text that was still arriving may be incomplete. Load the page again (navigate reload), or repeat what you asked it, before relying on what it shows", e.tool, e.after.Round(time.Second))
	}
	return fmt.Sprintf("%s got no answer from the page in %s, and stopping the page's script did not help: calls on this tab will hang too. "+
		"Open the URL in a new tab (tabs action=open), which keeps the session and its logins, and close this one (tabs action=close). "+
		"If the new tab hangs as well, start a fresh browser with session_create (session_release frees this one)", e.tool, e.after.Round(time.Second))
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

// stuck is the call's error, or the page deadline when that ended it. After a
// deadline it frees the page if it can, so the agent need not give up the
// session, and logs what it found: a hang leaves no other trace.
func (k *call) stuck(run context.Context, err error) error {
	var ps *pageStuck
	if err == nil || !errors.As(context.Cause(run), &ps) {
		return err
	}
	out := *ps
	if k.b != nil && k.page != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(run), 8*browser.PingWait)
		defer cancel()
		out.page = k.b.Unstick(ctx, k.page, k.began, k.mayStop)
	}
	if k.s != nil && k.s.log != nil {
		k.s.log.Warn("a page gave a tool no answer in time", "tool", k.tool, "session", k.session, "after", ps.after.String(), "page", pageStates[out.page])
	}
	return &out
}

// on notes the browser a call acts on and its tab. The tab is fixed here: the
// active one can be another by the time a deadline passes.
func (k *call) on(b *browser.Browser) {
	k.b, k.began = b, time.Now()
	if k.req != nil && k.req.Params != nil {
		tab, _ := k.callTab()
		k.page, _ = b.TargetOf(tab)
	}
}

// mayStop reports whether the call may stop the script of the page it acts
// on. Stopping one is driving, also when the call only read the page: not
// while a person has control, nor in a tab another owner has. When that
// cannot be told, it may not.
func (k *call) mayStop(ctx context.Context) bool {
	if k.tool == "check_page" { // its page is in a throwaway tab, closed by now
		return false
	}
	if k.s.local != nil {
		c, _ := k.s.local.control()
		return c.Holder != store.HolderHuman
	}
	if k.s.d.DB == nil {
		return false
	}
	c, err := k.s.d.DB.Control(ctx, k.session)
	if err != nil || c.Holder == store.HolderHuman {
		return false
	}
	owners, err := k.s.d.DB.TabOwners(ctx, k.session)
	if err != nil {
		return false
	}
	if len(owners) == 0 {
		return true
	}
	tabs, _ := k.b.Tabs()
	return stopAllowed(owners, tabs, k.page, k.principal())
}

// stopAllowed is the check of a driving call, linked tabs included: a tab can
// script the page that opened it.
func stopAllowed(owners []store.TabOwner, tabs []browser.Tab, page, me string) bool {
	refused, err := tabRefusal(owners, tabs, page, me, true)
	return err == nil && refused == nil
}

// noteStopped puts a warning on every result from a page whose script was
// stopped, until the tab loads a page again. The page itself looks whole, so
// an agent would otherwise take a cut-off answer for the full one.
func (k *call) noteStopped(err error) {
	if err != nil || k.b == nil || k.page == "" || k.tool == "tabs" {
		return
	}
	k.b.Answered(k.page)
	if n := k.b.StoppedNote(k.page); n != "" {
		k.notes = append(k.notes, n)
	}
}

// pageStates name a page's state in the log.
var pageStates = map[browser.PageState]string{
	browser.PageHung: "hung", browser.PageBusy: "busy", browser.PageKept: "busy, left running", browser.PageAnswers: "answers", browser.PageFreed: "freed",
}
