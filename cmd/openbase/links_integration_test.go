// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/auth"
)

// TestLiveAndMediaLinks checks the links a session hands out: none carries
// the signing key; each opens only its own session; a watch link cannot send
// input; links expire; revoking a session's links closes the views they
// opened and stops the old links working.
func TestLiveAndMediaLinks(t *testing.T) {
	f := newStack(t)
	a := f.create(t, f.key, "{}")
	b := f.create(t, f.key, "{}")
	signer := auth.NewSigner(f.secret)
	type debug struct {
		DebuggerURL, DebuggerFullscreenURL, DebuggerViewURL string
		Pages                                               []struct{ ID, DebuggerFullscreenURL string }
	}
	// links holds a session's control links and, as DebuggerViewURL, the
	// watch link from access=view.
	links := func(id string) debug {
		var d, v debug
		f.json(t.Context(), "GET", "/v1/sessions/"+id+"/debug", f.key, "").expect(t, 200, &d)
		f.json(t.Context(), "GET", "/v1/sessions/"+id+"/debug?access=view", f.key, "").expect(t, 200, &v)
		d.DebuggerViewURL = v.DebuggerURL
		return d
	}
	path := func(link string) string {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		return u.RequestURI()
	}
	tok := func(l string) string { u, _ := url.Parse(l); return u.Query().Get("live") }
	da, db := links(a.ID), links(b.ID)

	t.Run("no link carries the signing key", func(t *testing.T) {
		for _, l := range []string{da.DebuggerURL, da.DebuggerFullscreenURL, da.DebuggerViewURL, da.Pages[0].DebuggerFullscreenURL} {
			if strings.Contains(l, a.SigningKey) || strings.Contains(l, "signingKey") || !strings.Contains(l, "live=") {
				t.Fatalf("link %s", l)
			}
		}
	})

	t.Run("access=view gives only watch links", func(t *testing.T) {
		var v debug
		f.json(t.Context(), "GET", "/v1/sessions/"+a.ID+"/debug?access=view", f.key, "").expect(t, 200, &v)
		for _, l := range []string{v.DebuggerURL, v.DebuggerFullscreenURL, v.Pages[0].DebuggerFullscreenURL} {
			if g, ok := signer.VerifyLiveGrant(a.ID, tok(l), 0, time.Now()); !ok || g.Control {
				t.Fatalf("link %s: valid %v, grant %+v", l, ok, g)
			}
		}
		if g, ok := signer.VerifyLiveGrant(a.ID, tok(da.DebuggerURL), 0, time.Now()); !ok || !g.Control {
			t.Fatalf("the default links are not control links: valid %v, grant %+v", ok, g)
		}
		f.json(t.Context(), "GET", "/v1/sessions/"+a.ID+"/debug?access=admin", f.key, "").expect(t, 400, nil)
	})

	t.Run("a link opens only its own session", func(t *testing.T) {
		for name, q := range map[string]string{
			"A's control link": tok(da.DebuggerURL), "A's view link": tok(da.DebuggerViewURL), "empty": "",
			"A's link, view made control": strings.Replace(tok(da.DebuggerViewURL), ".v.", ".c.", 1),
		} {
			t.Run(name, func(t *testing.T) {
				f.json(t.Context(), "GET", "/live/"+b.ID+"/pages?live="+url.QueryEscape(q), "", "").expect(t, 401, nil)
			})
		}
		f.json(t.Context(), "GET", strings.Replace(path(db.DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
	})

	t.Run("an open view renews its link", func(t *testing.T) {
		r := f.json(t.Context(), "GET", strings.Replace(path(da.DebuggerViewURL), "?", "/pages?", 1), "", "")
		r.expect(t, 200, nil)
		next := r.header.Get("X-OpenBase-Live")
		if g, ok := signer.VerifyLiveGrant(a.ID, next, 0, time.Now()); !ok || g.Control {
			t.Fatalf("renewed token %q is not a view token of A", next)
		}
	})

	t.Run("a watch link cannot send input", func(t *testing.T) {
		send := func(link string) string {
			c := openLive(t, f, path(link))
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			msg, _ := json.Marshal(map[string]any{"id": 7, "method": "Input.dispatchKeyEvent", "params": map[string]any{"type": "keyDown", "key": "a"}})
			if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
				t.Fatal(err)
			}
			for {
				_, data, err := c.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var reply struct {
					ID    int64
					Error *struct{ Message string }
				}
				if json.Unmarshal(data, &reply) == nil && reply.ID == 7 {
					if reply.Error != nil {
						return reply.Error.Message
					}
					return ""
				}
			}
		}
		if got := send(da.DebuggerViewURL); !strings.Contains(got, "not available") {
			t.Fatalf("watch link sent input (reply %q)", got)
		}
		if got := send(da.DebuggerURL); got != "" {
			t.Fatalf("control link could not send input: %s", got)
		}
		f.json(t.Context(), "POST", "/live/"+a.ID+"/actions/x/approve?live="+url.QueryEscape(tok(da.DebuggerViewURL)), "", "{}").expect(t, 403, nil)
	})

	t.Run("links expire", func(t *testing.T) {
		old := signer.LiveToken(a.ID, 0, time.Now().Add(-time.Second).Unix(), auth.LivePerson)
		f.json(t.Context(), "GET", "/live/"+a.ID+"/pages?live="+url.QueryEscape(old), "", "").expect(t, 401, nil)
		exp := time.Now().Add(-time.Second).Unix()
		media := fmt.Sprintf("/v1/sessions/%s/replays/0/segments/0?expires=%d&token=%s", a.ID, exp, signer.MediaToken(a.ID, 0, exp))
		f.call(t.Context(), "GET", media, "", nil, nil).expect(t, 401, nil)
		// A current token passes authentication: the session has no
		// recording yet, so the segment is not found.
		exp = time.Now().Add(time.Minute).Unix()
		fresh := fmt.Sprintf("/v1/sessions/%s/replays/0/segments/0?expires=%d&token=%s", a.ID, exp, signer.MediaToken(a.ID, 0, exp))
		f.call(t.Context(), "GET", fresh, "", nil, nil).expect(t, 404, nil)
		f.call(t.Context(), "GET", strings.Replace(fresh, a.ID, b.ID, 1), "", nil, nil).expect(t, 401, nil)
		f.call(t.Context(), "GET", strings.Replace(fresh, "expires="+strconv.FormatInt(exp, 10), "expires="+strconv.FormatInt(exp+86400, 10), 1), "", nil, nil).expect(t, 401, nil)
	})

	t.Run("handoff links last minutes", func(t *testing.T) {
		f.json(t.Context(), "POST", "/v1/x/sessions/"+a.ID+"/handoffs", f.key, `{"message":"m","ttlSeconds":7200}`).expect(t, 400, nil)
	})

	t.Run("revoking closes views and old links", func(t *testing.T) {
		view := openLive(t, f, path(da.DebuggerViewURL))
		var hand struct{ URL string }
		f.json(t.Context(), "POST", "/v1/x/sessions/"+a.ID+"/handoffs", f.key, `{"message":"m"}`).expect(t, 201, &hand)
		// Another project cannot revoke A's links.
		f.json(t.Context(), "POST", "/v1/x/sessions/"+a.ID+"/links/revoke", f.otherKey, "").expect(t, 404, nil)
		var got struct{ Revoked bool }
		f.json(t.Context(), "POST", "/v1/x/sessions/"+a.ID+"/links/revoke", f.key, "").expect(t, 200, &got)
		if code := closeCode(t, view, 10*time.Second); code != 4001 {
			t.Fatalf("open view after revoke: close code %d, want 4001", code)
		}
		f.json(t.Context(), "GET", strings.Replace(path(da.DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 401, nil)
		exp := time.Now().Add(time.Minute).Unix()
		f.call(t.Context(), "GET", fmt.Sprintf("/v1/sessions/%s/replays/0/segments/0?expires=%d&token=%s", a.ID, exp, signer.MediaToken(a.ID, 0, exp)), "", nil, nil).expect(t, 401, nil)
		h, _ := url.Parse(hand.URL)
		var state struct{ Done bool }
		id := strings.TrimPrefix(h.Path, "/handoff/")
		f.json(t.Context(), "GET", "/handoff/"+id+"/state?token="+url.QueryEscape(h.Query().Get("token")), "", "").expect(t, 200, &state)
		if !state.Done {
			t.Fatal("open handoff survived the revoke")
		}
		// New links work; B's were untouched.
		f.json(t.Context(), "GET", strings.Replace(path(links(a.ID).DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
		f.json(t.Context(), "GET", strings.Replace(path(db.DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
	})

	// After a leak, one call ends every link of every session in the project,
	// and no other project's.
	t.Run("revoking a project's links", func(t *testing.T) {
		other := f.create(t, f.otherKey, "{}")
		var do debug
		f.json(t.Context(), "GET", "/v1/sessions/"+other.ID+"/debug", f.otherKey, "").expect(t, 200, &do)
		fresh := links(a.ID) // issued after A's own revoke
		view := openLive(t, f, path(db.DebuggerViewURL))
		var hand struct{ URL string }
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/handoffs", f.key, `{"message":"m"}`).expect(t, 201, &hand)
		exp := time.Now().Add(time.Minute).Unix()
		media := fmt.Sprintf("/v1/sessions/%s/replays/0/segments/0?expires=%d&token=%s", b.ID, exp, signer.MediaToken(b.ID, 0, exp))
		f.call(t.Context(), "GET", media, "", nil, nil).expect(t, 404, nil) // valid: no recording yet

		f.json(t.Context(), "POST", "/v1/x/links/revoke", "", "").expect(t, 401, nil)
		var got struct {
			Revoked          bool
			ProjectLinkEpoch int64
		}
		f.json(t.Context(), "POST", "/v1/x/links/revoke", f.key, "").expect(t, 200, &got)
		if !got.Revoked || got.ProjectLinkEpoch != 1 {
			t.Fatalf("revoke: %+v", got)
		}
		if code := closeCode(t, view, 10*time.Second); code != 4001 {
			t.Fatalf("open view after the project revoke: close code %d, want 4001", code)
		}
		for _, l := range []string{fresh.DebuggerURL, fresh.DebuggerViewURL, db.DebuggerURL, db.Pages[0].DebuggerFullscreenURL} {
			f.json(t.Context(), "GET", strings.Replace(path(l), "?", "/pages?", 1), "", "").expect(t, 401, nil)
		}
		f.call(t.Context(), "GET", media, "", nil, nil).expect(t, 401, nil)
		h, _ := url.Parse(hand.URL)
		var state struct{ Done bool }
		f.json(t.Context(), "GET", "/handoff/"+strings.TrimPrefix(h.Path, "/handoff/")+"/state?token="+url.QueryEscape(h.Query().Get("token")), "", "").expect(t, 200, &state)
		if !state.Done {
			t.Fatal("open handoff survived the project revoke")
		}
		// New links work, and the other project's never stopped.
		f.json(t.Context(), "GET", strings.Replace(path(links(a.ID).DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
		f.json(t.Context(), "GET", strings.Replace(path(links(b.ID).DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
		f.json(t.Context(), "GET", strings.Replace(path(do.DebuggerURL), "?", "/pages?", 1), "", "").expect(t, 200, nil)
	})
}
