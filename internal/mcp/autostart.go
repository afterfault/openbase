// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// noSession is the error for a page tool called with no session to act on.
const noSession = "no current session: navigate to a URL starts one, or call session_create (or pass sessionId)"

// startsSession reports whether a call to the tool replaces a current
// session that failed: it needs a page to act on or read. Only navigate
// starts a session when the connection has none, or when its current one
// was released. Session, run and diagnostic tools never start one.
func startsSession(tool string, driving bool) bool {
	switch tool {
	case "snapshot", "screenshot", "extract", "query", "wait_for", "tabs":
		return true
	}
	return driving
}

// replaceable reports whether an ended session is replaced by the next call
// that needs a page: it failed or ran out its time. A released session was
// ended on purpose and is not.
func replaceable(r store.Session) bool {
	switch r.Status {
	case store.Failed, store.TimedOut, store.Completed:
		return endReason(r, time.Now()) != "released"
	}
	return false
}

// replace answers a call whose session r has ended: a call that needs a page
// gets a new session in r's place when r failed or timed out; navigate also
// gets one, with the defaults, when r ended any other way (released); any
// other call gets the ended message.
//
// A call that names an ended session (named) gets one too: agents keep
// passing the id they were given. It takes r's context and tabs only when
// this connection may use r (ours). Later calls naming r go to the session
// that replaced it (conn.replaced).
func (k *call) replace(ctx context.Context, r store.Session, tool string, force, starts, named, ours bool) (store.Session, error) {
	var id string
	var err error
	switch restart(k.tool, starts, named, ours, r) {
	case restartInPlace:
		id, err = k.autoStart(ctx, &r, "")
	case restartFresh:
		id, err = k.autoStart(ctx, nil, fmt.Sprintf("session %s ended (%s)", r.ID, endReason(r, time.Now())))
	default:
		return r, k.ended(ctx, r)
	}
	if err != nil {
		return r, err
	}
	k.replaced(r.ID, id)
	return k.sessionFor(ctx, id, tool, force)
}

// replaced records that session id now goes to session by, for calls that
// keep naming id.
func (k *call) replaced(id, by string) {
	k.c.mu.Lock()
	defer k.c.mu.Unlock()
	if k.c.replaced == nil {
		k.c.replaced = map[string]string{}
	}
	k.c.replaced[id] = by
}

// replacement is the session that replaced id for this connection, following
// replacements of replacements to the last one, or id. Every session on the
// way is then recorded as replaced by that last one, so the chain stays
// short however often a session is replaced.
func (k *call) replacement(id string) string {
	k.c.mu.Lock()
	defer k.c.mu.Unlock()
	path := []string{}
	seen := map[string]bool{id: true}
	for {
		by := k.c.replaced[id]
		if by == "" || seen[by] {
			break
		}
		path = append(path, id)
		seen[by] = true
		id = by
	}
	for _, p := range path {
		k.c.replaced[p] = id
	}
	return id
}

// How a call replaces the ended session it would have used.
const (
	restartNone    = iota // the call fails with the ended message
	restartInPlace        // a new session takes r's context, viewport and tabs
	restartFresh          // a new session with the defaults
)

// restart decides how a call to tool replaces its ended session r. starts
// is false for a call that needs no page: it never gets a new one. A session
// still starting is waited for, not replaced.
//
// The connection's current session (named false) is replaced in place when
// it failed or timed out; navigate also starts afresh after it ended any
// other way (released). A session the call names is replaced when it failed
// or timed out: in place when this connection may use it (ours), else afresh,
// so a session another client started never lends its context and logins. A
// released session the call names is replaced only by navigate: a release is
// deliberate, so other calls get the ended message.
func restart(tool string, starts, named, ours bool, r store.Session) int {
	switch {
	case !starts || r.Status == store.Pending || r.Status == store.Running:
		return restartNone
	case replaceable(r) && (ours || !named):
		return restartInPlace
	case (named && replaceable(r)) || tool == "navigate":
		return restartFresh
	}
	return restartNone
}

// autoStart starts a session for a call that needs a page: with prev nil,
// with the defaults session_create uses (why says why: "" is no session was
// open); in place of prev when it failed, with prev's context and viewport,
// reopening its tabs. The call's result says what happened.
func (k *call) autoStart(ctx context.Context, prev *store.Session, why string) (string, error) {
	s := k.s
	body := map[string]any{"timeout": defaultIdleWindow, "keepAlive": true}
	if idleSleep(s.d.Config) {
		body["idleTimeoutSec"] = sandboxSleepSec
	}
	bs := map[string]any{}
	var urls []string
	if prev != nil {
		if prev.ContextID != "" {
			bs["context"] = map[string]any{"id": prev.ContextID, "persist": prev.ContextPersist}
		}
		if prev.Viewport.Width > 0 && prev.Viewport.Height > 0 {
			bs["viewport"] = map[string]any{"width": prev.Viewport.Width, "height": prev.Viewport.Height}
		}
		k.c.mu.Lock()
		urls = slices.Clone(k.c.tabs[prev.ID])
		k.c.mu.Unlock()
		if len(urls) == 0 {
			// Another replica served its last calls: the server still knows
			// the page it was on.
			if u := s.lastURL(ctx, prev.ID); u != "" {
				urls = []string{u}
			}
		}
	}
	if len(bs) > 0 {
		body["browserSettings"] = bs
	}
	if exit := k.defaultExit(); exit != "" {
		body["egress"] = map[string]any{"exit": exit}
	}
	raw, _ := json.Marshal(body)
	r, err := createRetrying(ctx, func() (store.Session, error) {
		return s.d.API.CreateSession(ctx, k.project, raw, k.c.key, k.c.label)
	})
	if err != nil {
		if prev != nil {
			return "", fmt.Errorf("%w\nstarting a session in its place failed: %s", k.ended(ctx, *prev), describe(err))
		}
		return "", err
	}
	k.use(ctx, r.ID)
	if err := s.d.DB.AddMCPStarted(ctx, k.c.id, r.ID); err != nil {
		s.log.Warn("could not record the session an MCP connection started; it will not be released when the connection ends", "session", r.ID, "error", err.Error())
	}
	if _, err := s.d.DB.ExtendSession(ctx, k.project.ID, r.ID, defaultIdleWindow, true); err != nil {
		return "", err
	}
	if prev == nil {
		if why == "" {
			why = "no session was open"
		}
		k.notes = append(k.notes, fmt.Sprintf("Started session %s with the defaults because %s (session_create sets contextId, viewport, exit, stealth and other options)", r.ID, why)+k.savedLogins(ctx))
		return r.ID, nil
	}
	note := fmt.Sprintf("Started session %s in place of session %s, which ended (%s)", r.ID, prev.ID, endReason(*prev, time.Now()))
	if prev.ContextID != "" {
		note += fmt.Sprintf(" with context %s and its logins", prev.ContextID)
	}
	note += k.reopen(ctx, r.ID, urls)
	k.notes = append(k.notes, note+"; refs from before do not carry over")
	return r.ID, nil
}

// reopen opens urls in session id, the first in its tab and the rest in new
// tabs, and says which opened.
func (k *call) reopen(ctx context.Context, id string, urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	b, err := k.browser(ctx, id)
	if err != nil {
		return "; its tabs could not be reopened: " + describe(err)
	}
	var opened, failed []string
	for i, u := range urls {
		if i == 0 {
			_, err = b.Navigate(ctx, "", u, 30*time.Second)
		} else {
			_, err = b.NewTab(ctx, u)
		}
		if err != nil {
			failed = append(failed, u)
		} else {
			opened = append(opened, u)
		}
	}
	out := ""
	if len(opened) > 0 {
		out += "; reopened " + strings.Join(opened, " ")
	}
	if len(failed) > 0 {
		out += "; could not reopen " + strings.Join(failed, " ")
	}
	return out
}

// defaultExit is the home exit the client asked every session it does not
// configure itself to use (ExitHeader), or "". A session started in place of
// one that ended uses it too: a session's own exit is sealed with its egress
// settings and is not read back here.
func (k *call) defaultExit() string {
	if k.req == nil || k.req.Extra == nil || k.req.Extra.Header == nil {
		return ""
	}
	return strings.TrimSpace(k.req.Extra.Header.Get(ExitHeader))
}
