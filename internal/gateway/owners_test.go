// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// owners is a session's owned tabs that tests change while gates read them.
type owners struct {
	mu    sync.Mutex
	m     map[string]TabOwner
	err   error
	reads atomic.Int64
}

func (o *owners) load(context.Context, string) (map[string]TabOwner, error) {
	o.reads.Add(1)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return nil, o.err
	}
	m := make(map[string]TabOwner, len(o.m))
	for k, v := range o.m {
		m[k] = v
	}
	return m, nil
}

func (o *owners) set(page string, t TabOwner) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]TabOwner{}
	}
	if t.Owner == "" {
		delete(o.m, page)
	} else {
		o.m[page] = t
	}
}

func cdp(id int, method, session string, params map[string]any) []byte {
	m := map[string]any{"id": id, "method": method}
	if session != "" {
		m["sessionId"] = session
	}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return b
}

// code is the refusal code of a gate reply ("" when the message passes).
func code(t *testing.T, reply []byte) string {
	t.Helper()
	if reply == nil {
		return ""
	}
	var r struct {
		Error struct{ Message string }
	}
	if err := json.Unmarshal(reply, &r); err != nil {
		t.Fatalf("reply %s: %v", reply, err)
	}
	c, _, _ := strings.Cut(r.Error.Message, ":")
	return c
}

func attached(g *ownerGate, parent, session, target, typ string) {
	m := map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": session,
		"targetInfo": map[string]any{"targetId": target, "type": typ}}}
	if parent != "" {
		m["sessionId"] = parent
	}
	b, _ := json.Marshal(m)
	tap := g.tap()()
	_, _ = tap.Write(b)
	tap.Finish()
}

func TestOwnerGateNoOwnersIsToday(t *testing.T) {
	if newOwnerGate("s", "agent:a", "", nil) != nil {
		t.Fatal("a gateway without TabOwners must not gate")
	}
	var g *ownerGate
	if g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "x", nil)) != nil || g.tap() != nil {
		t.Fatal("a nil gate refused")
	}
	o := &owners{}
	g = newOwnerGate("s", "", "", o.load)
	for _, m := range []string{"Input.dispatchMouseEvent", "Page.navigate", "Browser.close", "Runtime.evaluate", "DOM.getDocument"} {
		if c := code(t, g.refuse(t.Context(), cdp(1, m, "unknown-session", nil))); c != "" {
			t.Errorf("%s refused with no owned tabs: %s", m, c)
		}
	}
}

func TestOwnerGateBrowserConnection(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "human"})
	o.set("P2", TabOwner{Owner: "agent:a"})
	o.set("P3", TabOwner{Owner: "agent:b"})
	o.set("P4", TabOwner{Owner: "agent:b", Private: true})
	g := newOwnerGate("s", "agent:a", "", o.load)
	ctx := t.Context()
	attached(g, "", "S1", "P1", "page")
	attached(g, "", "S2", "P2", "page")
	attached(g, "", "S3", "P3", "page")
	attached(g, "", "S5", "P5", "page") // unowned
	attached(g, "", "W1", "SW", "service_worker")
	attached(g, "S1", "F1", "IFRAME1", "iframe") // a frame of the human's tab
	attached(g, "", "B", "BROWSER", "browser")
	cases := []struct {
		name, method, session string
		params                map[string]any
		want                  string
	}{
		{"own tab input", "Input.dispatchKeyEvent", "S2", nil, ""},
		{"own tab navigate", "Page.navigate", "S2", nil, ""},
		{"unowned tab input", "Input.dispatchMouseEvent", "S5", nil, ""},
		{"human tab input", "Input.dispatchKeyEvent", "S1", nil, "tab_owned_by_other"},
		{"human tab insertText", "Input.insertText", "S1", nil, "tab_owned_by_other"},
		{"human tab read", "DOM.getDocument", "S1", nil, ""},
		{"human tab screenshot", "Page.captureScreenshot", "S1", nil, ""},
		{"human tab evaluate", "Runtime.evaluate", "S1", nil, "tab_owned_by_other"},
		{"human tab emulation", "Emulation.setDeviceMetricsOverride", "S1", nil, "tab_owned_by_other"},
		{"human tab fetch", "Fetch.enable", "S1", nil, "tab_owned_by_other"},
		{"human tab init script", "Page.addScriptToEvaluateOnNewDocument", "S1", nil, "tab_owned_by_other"},
		{"human tab frame input", "Input.dispatchKeyEvent", "F1", nil, "tab_owned_by_other"},
		{"human tab frame read", "DOM.getDocument", "F1", nil, ""},
		{"human tab frame by target", "Target.closeTarget", "", map[string]any{"targetId": "IFRAME1"}, "tab_owned_by_other"},
		{"other agent tab input", "Input.dispatchTouchEvent", "S3", nil, "tab_owned_by_other"},
		{"close human tab", "Target.closeTarget", "", map[string]any{"targetId": "P1"}, "tab_owned_by_other"},
		{"activate human tab", "Target.activateTarget", "", map[string]any{"targetId": "P1"}, "tab_owned_by_other"},
		{"close own tab", "Target.closeTarget", "", map[string]any{"targetId": "P2"}, ""},
		{"attach to human tab", "Target.attachToTarget", "", map[string]any{"targetId": "P1", "flatten": true}, ""},
		{"attach to private tab", "Target.attachToTarget", "", map[string]any{"targetId": "P4", "flatten": true}, "tab_private"},
		{"legacy message to human tab", "Target.sendMessageToTarget", "", map[string]any{"targetId": "P1", "message": "{}"}, "tab_owned_by_other"},
		{"legacy message by session", "Target.sendMessageToTarget", "", map[string]any{"sessionId": "S1", "message": "{}"}, "tab_owned_by_other"},
		{"legacy message unknown session", "Target.sendMessageToTarget", "", map[string]any{"sessionId": "nope", "message": "{}"}, "tab_owner_unknown_target"},
		{"expose protocol on human tab", "Target.exposeDevToolsProtocol", "", map[string]any{"targetId": "P1"}, "tab_owned_by_other"},
		{"new tab", "Target.createTarget", "", map[string]any{"url": "about:blank"}, ""},
		{"browser close", "Browser.close", "", nil, "tab_owned_by_other"},
		{"clear cookies", "Network.clearBrowserCookies", "S2", nil, "tab_owned_by_other"},
		{"storage clear", "Storage.clearCookies", "", nil, "tab_owned_by_other"},
		{"unknown session input", "Input.dispatchKeyEvent", "forged", nil, "tab_owner_unknown_target"},
		{"unknown session read with a private tab", "DOM.getDocument", "forged", nil, "tab_private"},
		{"worker evaluate", "Runtime.evaluate", "W1", nil, "tab_owner_unknown_target"},
		{"browser session", "Target.getTargets", "B", nil, ""},
		{"browser session close human", "Target.closeTarget", "B", map[string]any{"targetId": "P1"}, "tab_owned_by_other"},
		{"detach", "Target.detachFromTarget", "", map[string]any{"sessionId": "S1"}, ""},
	}
	for i, c := range cases {
		if got := code(t, g.refuse(ctx, cdp(i+1, c.method, c.session, c.params))); got != c.want {
			t.Errorf("%s: %s got %q, want %q", c.name, c.method, got, c.want)
		}
	}
}

func TestOwnerGateErrorReply(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "human"})
	g := newOwnerGate("s", "agent:a", "", o.load)
	attached(g, "", "S1", "P1", "page")
	reply := g.refuse(t.Context(), cdp(7, "Input.dispatchKeyEvent", "S1", nil))
	var r struct {
		ID        int    `json:"id"`
		SessionID string `json:"sessionId"`
		Error     struct {
			Code    int
			Message string
		}
	}
	if err := json.Unmarshal(reply, &r); err != nil || r.ID != 7 || r.SessionID != "S1" || r.Error.Code != -32000 ||
		!strings.Contains(r.Error.Message, "tab P1 is owned by human") {
		t.Fatalf("reply %s", reply)
	}
}

func TestOwnerGatePrivateTab(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "agent:b", Private: true})
	g := newOwnerGate("s", "agent:a", "", o.load)
	mine := newOwnerGate("s", "agent:b", "", o.load)
	attached(g, "", "S1", "P1", "page")
	attached(mine, "", "S1", "P1", "page")
	for _, m := range []string{"DOM.getDocument", "Page.captureScreenshot", "Runtime.getProperties", "Input.dispatchKeyEvent"} {
		if c := code(t, g.refuse(t.Context(), cdp(1, m, "S1", nil))); c != "tab_private" {
			t.Errorf("%s on another's private tab: %q", m, c)
		}
		if c := code(t, mine.refuse(t.Context(), cdp(1, m, "S1", nil))); c != "" {
			t.Errorf("%s on own private tab: %q", m, c)
		}
	}
	if c := code(t, g.refuse(t.Context(), cdp(1, "Target.detachFromTarget", "", map[string]any{"sessionId": "S1"}))); c != "" {
		t.Errorf("detach from a private tab refused: %q", c)
	}
}

func TestOwnerGateAttachReplyBeforeEvent(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "human"})
	g := newOwnerGate("s", "agent:a", "", o.load).withLinks(pagesOf("P1"))
	ctx := t.Context()
	for id, target := range map[int]string{1: "P1", 2: "SOMEWORKER"} {
		if c := code(t, g.refuse(ctx, cdp(id, "Target.attachToTarget", "", map[string]any{"targetId": target, "flatten": true}))); c != "" {
			t.Fatalf("attach %s: %q", target, c)
		}
	}
	for id, s := range map[int]string{1: "A1", 2: "A2"} {
		tap := g.tap()()
		_, _ = fmt.Fprintf(tap, `{"id":%d,"result":{"sessionId":%q}}`, id, s)
		tap.Finish()
	}
	if c := code(t, g.refuse(ctx, cdp(3, "Input.dispatchKeyEvent", "A1", nil))); c != "tab_owned_by_other" {
		t.Errorf("input through an attach reply: %q", c)
	}
	if c := code(t, g.refuse(ctx, cdp(4, "Input.dispatchKeyEvent", "A2", nil))); c != "tab_owner_unknown_target" {
		t.Errorf("input to an attached target that is no known tab: %q", c)
	}
	// A reply for an id the client never sent maps nothing.
	tap := g.tap()()
	_, _ = tap.Write([]byte(`{"id":99,"result":{"sessionId":"F"}}`))
	tap.Finish()
	if c := code(t, g.refuse(ctx, cdp(5, "Input.dispatchKeyEvent", "F", nil))); c != "tab_owner_unknown_target" {
		t.Errorf("reply to no attach: %q", c)
	}
	// Detach forgets the session.
	tap = g.tap()()
	_, _ = tap.Write([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"A1"}}`))
	tap.Finish()
	if c := code(t, g.refuse(ctx, cdp(6, "DOM.getDocument", "A1", nil))); c != "" {
		t.Errorf("read on a detached session with no private tab: %q", c)
	}
	if c := code(t, g.refuse(ctx, cdp(7, "Input.dispatchKeyEvent", "A1", nil))); c != "tab_owner_unknown_target" {
		t.Errorf("input on a detached session: %q", c)
	}
}

func TestOwnerGateLargeMessagesSkipped(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "human"})
	g := newOwnerGate("s", "agent:a", "", o.load)
	tap := g.tap()()
	big := `{"method":"Target.attachedToTarget","params":{"sessionId":"X","targetInfo":{"targetId":"P9","type":"page","title":"` +
		strings.Repeat("a", ownerTapLimit) + `"}}}`
	_, _ = tap.Write([]byte(big))
	tap.Finish()
	if c := code(t, g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "X", nil))); c != "tab_owner_unknown_target" {
		t.Errorf("an unread session must stay unknown: %q", c)
	}
}

func TestOwnerGatePageConnection(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "human"})
	g := newOwnerGate("s", "agent:a", "P1", o.load).withLinks(pagesOf("P1", "P2"))
	if c := code(t, g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "", nil))); c != "tab_owned_by_other" {
		t.Errorf("input on the human's page connection: %q", c)
	}
	// A session the gate never saw attach is no known tab
	// (TestOwnerGatePageConnectionAttach maps attached ones).
	if c := code(t, g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "frame-session", nil))); c != "tab_owner_unknown_target" {
		t.Errorf("input on an unmapped session of a page connection: %q", c)
	}
	if c := code(t, g.refuse(t.Context(), cdp(1, "DOM.getDocument", "", nil))); c != "" {
		t.Errorf("read: %q", c)
	}
	other := newOwnerGate("s", "agent:a", "P2", o.load).withLinks(pagesOf("P1", "P2"))
	if c := code(t, other.refuse(t.Context(), cdp(1, "Target.closeTarget", "", map[string]any{"targetId": "P1"}))); c != "tab_owned_by_other" {
		t.Errorf("closing the human's tab from another page connection: %q", c)
	}
	if c := code(t, other.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "", nil))); c != "" {
		t.Errorf("input on an unowned page: %q", c)
	}
}

func TestOwnerGateReadFailure(t *testing.T) {
	o := &owners{err: errors.New("db down")}
	g := newOwnerGate("s", "agent:a", "P1", o.load).withLinks(pagesOf("P1", "P9"))
	reply := g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "", nil))
	if code(t, reply) != "tab_owner_unknown" || !strings.Contains(string(reply), "retryable") {
		t.Fatalf("input with owners unknown: %s", reply)
	}
	if code(t, g.refuse(t.Context(), cdp(2, "DOM.getDocument", "", nil))) != "" {
		t.Fatal("reads must pass while owners are unknown")
	}
	// A good read, then a failing one: unowned tabs wait for the next good read.
	o.mu.Lock()
	o.err = nil
	o.m = map[string]TabOwner{"P9": {Owner: "human"}}
	o.mu.Unlock()
	time.Sleep(OwnerCacheFor)
	if c := code(t, g.refuse(t.Context(), cdp(3, "Input.dispatchKeyEvent", "", nil))); c != "" {
		t.Fatalf("unowned tab: %q", c)
	}
	o.mu.Lock()
	o.err = errors.New("db down")
	o.mu.Unlock()
	time.Sleep(OwnerCacheFor)
	if c := code(t, g.refuse(t.Context(), cdp(4, "Input.dispatchKeyEvent", "", nil))); c != "tab_owner_unknown" {
		t.Fatalf("unowned tab after a failed read: %q", c)
	}
}

// TestOwnerGateTransferIsEnforcedWithinTheCache gives a tab away while many
// connections send input to it, and checks that no input sent later than
// OwnerCacheFor after the transfer passes, and that reads always pass.
func TestOwnerGateTransferIsEnforcedWithinTheCache(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "agent:a"})
	const conns = 16
	const run = 2 * time.Second
	var gave atomic.Int64 // unix nanos when P1 went to the human; 0 before
	var late, readsRefused, accepted, refusedAfter atomic.Int64
	ctx, cancel := context.WithTimeout(t.Context(), run)
	defer cancel()
	var wg sync.WaitGroup
	for range conns {
		g := newOwnerGate("s", "agent:a", "", o.load)
		attached(g, "", "S", "P1", "page")
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; ctx.Err() == nil; n++ {
				start := time.Now()
				if n%2 == 0 {
					if g.refuse(ctx, cdp(n, "DOM.getDocument", "S", nil)) != nil {
						readsRefused.Add(1)
					}
					continue
				}
				at := gave.Load()
				if g.refuse(ctx, cdp(n, "Input.dispatchKeyEvent", "S", nil)) == nil {
					accepted.Add(1)
					if at != 0 && start.Sub(time.Unix(0, at)) > OwnerCacheFor {
						late.Add(1)
					}
				} else if at != 0 {
					refusedAfter.Add(1)
				}
			}
		}()
	}
	time.Sleep(500 * time.Millisecond)
	o.set("P1", TabOwner{Owner: "human"})
	gave.Store(time.Now().UnixNano())
	wg.Wait()
	if late.Load() != 0 || readsRefused.Load() != 0 {
		t.Fatalf("input accepted later than the cache allows: %d; reads refused: %d", late.Load(), readsRefused.Load())
	}
	if accepted.Load() == 0 || refusedAfter.Load() == 0 {
		t.Fatalf("accepted %d, refused after the transfer %d", accepted.Load(), refusedAfter.Load())
	}
	// Reads are cached: one per connection per OwnerCacheFor, not one per command.
	if r, most := o.reads.Load(), int64(conns)*int64(run/OwnerCacheFor+2); r > most {
		t.Fatalf("%d owner reads, want at most %d", r, most)
	}
}

func TestPrincipal(t *testing.T) {
	for in, want := range map[string]string{
		"":                                  "",
		"  ":                                "",
		"bot":                               "agent:bot",
		"a" + string(rune(0)) + "b\nc":      "agent:abc",
		"x" + string(rune(0x202e)) + "evil": "agent:xevil",
		strings.Repeat("é", 100):            "agent:" + strings.Repeat("é", 80),
	} {
		if got := Principal(in); got != want {
			t.Errorf("Principal(%q) = %q, want %q", in, got, want)
		}
	}
}

// pagesOf lists ids as the browser's page targets, none opened by another
// (what PageOpeners reads).
func pagesOf(ids ...string) func(context.Context) (map[string]string, error) {
	return func(context.Context) (map[string]string, error) {
		m := make(map[string]string, len(ids))
		for _, id := range ids {
			m[id] = ""
		}
		return m, nil
	}
}
