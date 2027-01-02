// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A safe-action session holds state-changing requests for a decision
// (docs/safe-actions.md). A held page load cannot finish, and Chromium
// suspends the commands it routes to that page until it does, so an action
// that waited for it would wait for the whole hold and then report the
// error page of a request it never saw. Instead the action returns once the
// hold shows up, saying what is held and how to decide it; the connection
// remembers it and reports its outcome (a timeout, or a decision made
// elsewhere) on the next call to the session.

// holdPoll is how often an action looks for requests it got held.
const holdPoll = 200 * time.Millisecond

// blocksPage reports whether a held request is a page or frame load, which
// stops the page until it is decided.
func blocksPage(a contract.Action) bool { return a.ResourceType == "Document" }

// heldLine is what an action reports about a request it got held.
func heldLine(a contract.Action, now time.Time) string {
	line := fmt.Sprintf("request held: %s (%s %s), awaiting a decision; approve or reject it with decide_action, or list_pending_actions", a.ID, a.Method, a.URL)
	if a.ExpiresAt != nil {
		what := "rejected"
		if a.OnTimeout == "approve" {
			what = "approved and sent"
		}
		line += fmt.Sprintf("\nwith no decision it is %s automatically in %s", what, a.ExpiresAt.Sub(now).Round(time.Second))
	}
	return line
}

func heldText(list []contract.Action, now time.Time) string {
	lines := make([]string, len(list))
	for i, a := range list {
		lines[i] = heldLine(a, now)
	}
	return strings.Join(lines, "\n")
}

// outcomeLine reports what became of a request an action got held.
func outcomeLine(a contract.Action) string {
	what := fmt.Sprintf("held request %s (%s %s)", a.ID, a.Method, a.URL)
	switch {
	case a.DecidedBy == "timeout" && a.Status == contract.ActionApproved:
		return what + " timed out with no decision and was approved automatically: it was sent"
	case a.DecidedBy == "timeout":
		return what + " timed out with no decision and was rejected: nothing was sent"
	case a.Status == contract.ActionApproved:
		return fmt.Sprintf("%s was approved by %s: it was sent", what, a.DecidedBy)
	case a.Status == contract.ActionGone:
		return what + " was dropped: the page closed before a decision, so nothing was sent"
	}
	return fmt.Sprintf("%s was %s by %s%s: nothing was sent", what, a.Status, a.DecidedBy, reasonText(a.Reason))
}

// errPageHeld refuses a browser tool while a held page load stops the page.
type errPageHeld struct{ a contract.Action }

func (e errPageHeld) Error() string {
	return fmt.Sprintf("the page is waiting for a decision on held request %s (%s %s) and cannot act until then; approve or reject it with decide_action (list_pending_actions shows it)", e.a.ID, e.a.Method, e.a.URL)
}

// browserSession resolves the session a browser tool acts on and its
// browser connection. In a safe-action session it also returns the pending
// actions, and refuses while one of them holds a page load. opening is the
// page the call is about to load into a tab, if it says before it starts:
// that tab's crashed page is not reloaded first (browser.Recover).
func (k *call) browserSession(ctx context.Context, id string, opening ...browser.Opening) (store.Session, *browser.Browser, []contract.Action, error) {
	if k.s.local != nil {
		b, notes, err := k.s.local.browser(ctx, id)
		if err != nil {
			return store.Session{}, nil, nil, err
		}
		k.notes = append(k.notes, notes...)
		r := k.s.local.localRecord()
		k.session = r.ID
		pending, err := k.s.pendingHolds(ctx, k, r)
		if err != nil {
			return r, nil, nil, err
		}
		k.notes = append(k.notes, b.Recover(ctx, opening...)...)
		k.on(b)
		k.armWatch()
		return r, b, pending, nil
	}
	r, err := k.sessionID(ctx, id)
	if err != nil {
		return r, nil, nil, err
	}
	pending, err := k.s.pendingHolds(ctx, k, r)
	if err != nil {
		return r, nil, nil, err
	}
	b, err := k.s.driver.Get(ctx, r.ID)
	if err != nil {
		return r, nil, nil, err
	}
	if err := k.tabGate(ctx, r, b); err != nil {
		return r, nil, nil, err
	}
	b.SetPace(inputPace(r.Observe))
	// A crashed page is reloaded before the call uses it, and the response
	// says so; not the page the call replaces, nor a tab another owner has.
	var keep func(string) bool
	if k.req != nil && k.c != nil {
		owners, err := k.s.d.DB.TabOwners(ctx, r.ID)
		if err != nil {
			return r, nil, nil, err
		}
		keep = k.mayDrive(owners, b)
	}
	k.notes = append(k.notes, b.RecoverTabs(ctx, keep, opening...)...)
	k.on(b)
	if r.Observe.SafeActions == nil {
		// A held action can wait for a person's decision: no page deadline.
		k.armWatch()
	}
	k.keepBodies(ctx, b)
	return r, b, pending, nil
}

// pendingHolds is what a safe-action session holds now, and errPageHeld
// while one of them holds a page load; nil for a session without holds.
func (s *Server) pendingHolds(ctx context.Context, k *call, r store.Session) ([]contract.Action, error) {
	if r.Observe.SafeActions == nil {
		return nil, nil
	}
	pending, err := s.sessionActions(ctx, r, contract.ActionPending)
	if err != nil {
		return nil, err
	}
	for _, a := range pending {
		if blocksPage(a) {
			k.c.track(r.ID, a)
			return nil, errPageHeld{a}
		}
	}
	return pending, nil
}

// sessionActions lists a session's held requests, only those with status
// when it is not "": the server's, or in local mode the local browser
// daemon's.
func (s *Server) sessionActions(ctx context.Context, r store.Session, status string) ([]contract.Action, error) {
	if s.local != nil {
		return s.local.actions(ctx, status)
	}
	return s.d.Sessions.Actions(ctx, r, status, 0)
}

// actHeld is act in a safe-action session. before is what was pending
// before the action: only requests held since are the action's.
func (s *Server) actHeld(ctx context.Context, k *call, r store.Session, before []contract.Action, run func(context.Context) (result, error)) (result, error) {
	var res result
	held, blocked, err := s.watchHolds(ctx, r, actionIDs(before), func(ctx context.Context) error {
		var err error
		res, err = run(ctx)
		return err
	})
	if len(held) == 0 {
		return res, err
	}
	k.c.track(r.ID, held...)
	text := heldText(held, time.Now())
	if s.local != nil {
		// In local mode the agent can only refuse: a person approves.
		text = strings.ReplaceAll(text, "approve or reject it with decide_action", "refuse it with reject_action; only a person approves, on the confirmation page openbase b approve <id> opens on this machine's screen")
	}
	switch {
	case blocked:
		return result{text: text}, nil
	case err != nil:
		return result{text: text + "\n" + describe(err)}, nil
	}
	res.text = text + "\n" + res.text
	return res, nil
}

func actionIDs(list []contract.Action) map[string]bool {
	ids := make(map[string]bool, len(list))
	for _, a := range list {
		ids[a.ID] = true
	}
	return ids
}

// watchHolds runs run while watching the session for requests it gets
// held (those not in known). It returns once run does, or as soon as one
// of them is a page load (blocked): the page waits for the decision, and
// so would the rest of run, which is cancelled. run's error is only
// returned when it finished.
func (s *Server) watchHolds(ctx context.Context, r store.Session, known map[string]bool, run func(context.Context) error) (held []contract.Action, blocked bool, err error) {
	since := func() []contract.Action { return s.heldSince(ctx, r, known) }
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(actx) }()
	tick := time.NewTicker(holdPoll)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return since(), false, err
		case <-tick.C:
			list := since()
			for _, a := range list {
				if blocksPage(a) {
					return list, true, nil
				}
			}
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

// heldSince lists the session's pending actions not in known.
func (s *Server) heldSince(ctx context.Context, r store.Session, known map[string]bool) []contract.Action {
	list, err := s.sessionActions(ctx, r, contract.ActionPending)
	if err != nil {
		return nil
	}
	var out []contract.Action
	for _, a := range list {
		if !known[a.ID] {
			out = append(out, a)
		}
	}
	return out
}

// later leaves a note for the connection's next call to a session: the
// result of work that finished after its call returned.
func (c *conn) later(session, note string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.notes == nil {
		c.notes = map[string][]string{}
	}
	if len(c.notes[session]) >= 20 {
		c.notes[session] = c.notes[session][1:]
	}
	c.notes[session] = append(c.notes[session], note)
}

// takeNotes returns the notes left for a session, once.
func (c *conn) takeNotes(session string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.notes[session]
	delete(c.notes, session)
	return strings.Join(list, "\n")
}

// track remembers actions a call reported held, for holdNotes.
func (c *conn) track(session string, list ...contract.Action) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string][]contract.Action{}
	}
next:
	for _, a := range list {
		for _, x := range c.held[session] {
			if x.ID == a.ID {
				continue next
			}
		}
		if len(c.held[session]) >= 100 {
			c.held[session] = c.held[session][1:]
		}
		c.held[session] = append(c.held[session], a)
	}
}

// untrack forgets an action the connection decided itself.
func (c *conn) untrack(session, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.held[session]
	for i, x := range list {
		if x.ID == id {
			c.held[session] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(c.held[session]) == 0 {
		delete(c.held, session)
	}
}

// holdNotes reports what became of the requests this connection was told
// were held in the call's session, once each: timed out, or decided by
// someone else. Pending ones stay tracked.
func (s *Server) holdNotes(ctx context.Context, k *call) string {
	if k.session == "" {
		return ""
	}
	k.c.mu.Lock()
	tracked := append([]contract.Action(nil), k.c.held[k.session]...)
	k.c.mu.Unlock()
	if len(tracked) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var list []contract.Action
	if s.local != nil {
		var err error
		if list, err = s.local.actions(ctx, ""); err != nil {
			return ""
		}
		return s.outcomes(k, tracked, list)
	}
	r, err := s.d.DB.Get(ctx, k.project.ID, k.session)
	if err != nil {
		return ""
	}
	if r.Status == store.Running {
		if list, err = s.d.Sessions.Actions(ctx, r, "", 0); err != nil {
			return ""
		}
	} else {
		// The session ended: its records are stored.
		for _, a := range tracked {
			if x, err := s.d.DB.SafeAction(ctx, r.ID, a.ID); err == nil {
				list = append(list, x)
			}
		}
	}
	return s.outcomes(k, tracked, list)
}

// outcomes reports the tracked actions list has decided, and stops
// tracking them; pending ones stay tracked.
func (s *Server) outcomes(k *call, tracked, list []contract.Action) string {
	byID := make(map[string]contract.Action, len(list))
	for _, a := range list {
		byID[a.ID] = a
	}
	var notes []string
	for _, a := range tracked {
		x, ok := byID[a.ID]
		if ok && x.Status == contract.ActionPending {
			continue
		}
		if ok {
			notes = append(notes, outcomeLine(x))
		}
		k.c.untrack(k.session, a.ID)
	}
	return strings.Join(notes, "\n")
}

// withHoldNotes puts the notes before a tool's text.
func withHoldNotes(notes, text string) string {
	switch {
	case notes == "":
		return text
	case text == "":
		return notes
	}
	return notes + "\n" + text
}

// inputPace is how the MCP tools pace a session's input: like a person when
// it asked for humanInput, briskly when it runs in stealth, else at once.
func inputPace(o store.ObserveOptions) browser.Pace {
	switch {
	case o.HumanInput:
		return browser.PaceHuman
	case o.Stealth != nil && !o.InstantInput:
		return browser.PaceBrisk
	}
	return browser.PaceInstant
}
