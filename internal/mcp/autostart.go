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

// startsSession reports whether a call to the tool starts a session when the
// connection has none, or replaces a current one that failed: it needs a page
// to act on or read. Session, run and diagnostic tools never start one.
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
// gets a new session in r's place when r failed or timed out; any other gets
// the ended message.
func (k *call) replace(ctx context.Context, r store.Session, tool string, force, starts bool) (store.Session, error) {
	if !starts || !replaceable(r) {
		return r, k.ended(ctx, r)
	}
	id, err := k.autoStart(ctx, &r)
	if err != nil {
		return r, err
	}
	return k.sessionFor(ctx, id, tool, force)
}

// autoStart starts a session for a call that needs a page: when the
// connection has none (prev nil), with the defaults session_create uses; in
// place of prev when it failed, with prev's context and viewport, reopening
// its tabs. The call's result says what happened.
func (k *call) autoStart(ctx context.Context, prev *store.Session) (string, error) {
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
	}
	if len(bs) > 0 {
		body["browserSettings"] = bs
	}
	raw, _ := json.Marshal(body)
	r, err := createRetrying(ctx, func() (store.Session, error) {
		return s.d.API.CreateSession(ctx, k.c.project, raw, k.c.key, k.c.label)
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
	if _, err := s.d.DB.ExtendSession(ctx, k.c.project.ID, r.ID, defaultIdleWindow, true); err != nil {
		return "", err
	}
	if prev == nil {
		k.notes = append(k.notes, fmt.Sprintf("no session was open, so this call started session %s (session_create sets contextId, viewport, stealth and other options)", r.ID))
		return r.ID, nil
	}
	note := fmt.Sprintf("session %s ended (%s), so this call started session %s in its place", prev.ID, endReason(*prev, time.Now()), r.ID)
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
