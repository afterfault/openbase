// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// session_create's error for a login another session holds names that
// session and the call that goes on with it.
func TestContextHeld(t *testing.T) {
	live := store.Session{ID: "s1", Status: store.Running, CreatorKey: "k", CreatorClient: "claude"}
	ended := live
	ended.Status = store.Completed
	assistant := live
	assistant.CreatorKey = store.OAuthMCPKey("0123456789")
	for name, c := range map[string]struct {
		r        store.Session
		err      error
		key      string
		has, not string
	}{
		"own":       {live, nil, "k", "session_use with sessionId=s1;", "force"},
		"another":   {live, nil, "other", "session_use with sessionId=s1 and force=true", "in a few seconds"},
		"signed in": {assistant, nil, "other", "(started by claude (an assistant that signed in, 01234567))", "API key"},
		"saving":    {ended, nil, "k", "in a few seconds", "session_use"},
		"let go":    {store.Session{}, contract.ErrNotFound, "k", "in a few seconds", "session_use"},
		"released":  {live, nil, "k", "session_release with sessionId=s1", "force"},
	} {
		if msg := heldBy("personal", c.r, c.err, c.key, "claude").Error(); !strings.Contains(msg, `"personal"`) || !strings.Contains(msg, c.has) || strings.Contains(msg, c.not) {
			t.Errorf("%s: %s", name, msg)
		}
	}
}

// A session started without a login says which logins the project has saved.
func TestLoginsNote(t *testing.T) {
	saved := func(name string, saved bool) store.ContextSummary {
		c := store.ContextSummary{Saved: saved}
		if name != "" {
			c.Name = &name
		}
		return c
	}
	if s := loginsNote([]store.ContextSummary{saved("empty", false), saved("", true)}); s != "" {
		t.Fatalf("no named saved login: %q", s)
	}
	list := []store.ContextSummary{saved("empty", false)}
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		list = append(list, saved(n, true))
	}
	if s := loginsNote(list); !strings.Contains(s, `"a", "b", "c", "d", "e";`) || strings.Contains(s, "empty") {
		t.Fatalf("note: %q", s)
	}
}
