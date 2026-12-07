// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// feed passes one browser message through a gate's tap, as the bridge does.
// A gate with no tap sees nothing.
func feed(g *ownerGate, msg string) {
	mk := g.tap()
	if mk == nil {
		return
	}
	tap := mk()
	_, _ = tap.Write([]byte(msg))
	tap.Finish()
}

// attackOwners: agent:a owns MINE, the person owns VICTIM, agent:b keeps PRIV private.
func attackOwners() *owners {
	o := &owners{}
	o.set("MINE", TabOwner{Owner: "agent:a"})
	o.set("VICTIM", TabOwner{Owner: "human"})
	o.set("PRIV", TabOwner{Owner: "agent:b", Private: true})
	return o
}

// TestOwnerGatePageConnectionAttach drives another owner's tab from a
// connection to the agent's own page: a session attached there is that
// target's, not the connection's page.
func TestOwnerGatePageConnectionAttach(t *testing.T) {
	o := attackOwners()
	g := newOwnerGate("s", "agent:a", "MINE", o.load).withLinks(pagesOf("MINE", "VICTIM", "PRIV"))
	ctx := t.Context()
	if g.tap() == nil {
		t.Fatal("a page connection must map the sessions it attaches")
	}
	step := func(name, msg, want string) {
		t.Helper()
		if got := code(t, g.refuse(ctx, []byte(msg))); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	step("own page input", `{"id":1,"method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, "")
	step("attach to the person's tab", `{"id":2,"method":"Target.attachToTarget","params":{"targetId":"VICTIM","flatten":true}}`, "")
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S","targetInfo":{"targetId":"VICTIM","type":"page"},"waitingForDebugger":false}}`)
	feed(g, `{"id":2,"result":{"sessionId":"S"}}`)
	step("input on the attached session", `{"id":3,"sessionId":"S","method":"Input.dispatchKeyEvent","params":{"type":"keyDown","key":"a","text":"a"}}`, "tab_owned_by_other")
	step("evaluate on the attached session", `{"id":4,"sessionId":"S","method":"Runtime.evaluate","params":{"expression":"1"}}`, "tab_owned_by_other")
	step("navigate on the attached session", `{"id":5,"sessionId":"S","method":"Page.navigate","params":{"url":"https://example.com/"}}`, "tab_owned_by_other")
	step("read on the attached session", `{"id":6,"sessionId":"S","method":"DOM.getDocument"}`, "")

	// The reply alone, with no event (dropped or not yet seen).
	step("attach again", `{"id":7,"method":"Target.attachToTarget","params":{"targetId":"VICTIM","flatten":true}}`, "")
	feed(g, `{"id":7,"result":{"sessionId":"R"}}`)
	step("input through a reply-only attach", `{"id":8,"sessionId":"R","method":"Input.insertText","params":{"text":"x"}}`, "tab_owned_by_other")

	// The browser target, attached from a page connection.
	step("attach to the browser", `{"id":9,"method":"Target.attachToBrowserTarget"}`, "")
	feed(g, `{"id":9,"result":{"sessionId":"B"}}`)
	step("close the person's tab from the browser session", `{"id":10,"sessionId":"B","method":"Target.closeTarget","params":{"targetId":"VICTIM"}}`, "tab_owned_by_other")
	step("clear cookies from the browser session", `{"id":11,"sessionId":"B","method":"Storage.clearCookies"}`, "tab_owned_by_other")

	// A session nobody saw attach.
	step("input on a forged session", `{"id":12,"sessionId":"forged","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, "tab_owner_unknown_target")
	step("private tab attach", `{"id":13,"method":"Target.attachToTarget","params":{"targetId":"PRIV","flatten":true}}`, "tab_private")

	// Frames of the connection's own page stay its own; frames of the
	// person's tab are the person's.
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"F1","targetInfo":{"targetId":"IFR1","type":"iframe"}}}`)
	step("input in an own frame", `{"id":14,"sessionId":"F1","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, "")
	feed(g, `{"sessionId":"S","method":"Target.attachedToTarget","params":{"sessionId":"F2","targetInfo":{"targetId":"IFR2","type":"iframe"}}}`)
	step("input in the person's frame", `{"id":15,"sessionId":"F2","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, "tab_owned_by_other")
}

// TestOwnerGateExactKeys sends messages that encoding/json reads one way
// and Chromium another: the gate must read them as Chromium does, and refuse
// what it cannot read exactly while tabs are owned. An ill-typed targetId or
// sessionId param, which Chromium ignores, is refused rather than guessed.
func TestOwnerGateExactKeys(t *testing.T) {
	for _, page := range []string{"", "MINE"} {
		o := attackOwners()
		g := newOwnerGate("s", "agent:a", page, o.load)
		feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SV","targetInfo":{"targetId":"VICTIM","type":"page"}}}`)
		feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SP","targetInfo":{"targetId":"PRIV","type":"page"}}}`)
		feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
		for _, c := range []struct{ name, msg, want string }{
			{"control: input to the victim", `{"id":1,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"type":"keyDown","key":"b","text":"b"}}`, "tab_owned_by_other"},
			{"ill-typed targetId param", `{"id":2,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"type":"keyDown","key":"b","text":"b","targetId":0}}`, "tab_owner_malformed"},
			{"ill-typed sessionId param", `{"id":3,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"type":"keyDown","key":"c","text":"c","sessionId":0}}`, "tab_owner_malformed"},
			{"ill-typed param on a private read", `{"id":4,"sessionId":"SP","method":"DOM.getDocument","params":{"targetId":0}}`, "tab_owner_malformed"},
			{"ill-typed param on clearCookies", `{"id":5,"method":"Storage.clearCookies","params":{"targetId":0}}`, "tab_owner_malformed"},
			{"ill-typed param on browser cookies", `{"id":6,"method":"Network.clearBrowserCookies","params":{"sessionId":false}}`, "tab_owner_malformed"},
			{"case variant on closeTarget", `{"id":7,"method":"Target.closeTarget","params":{"targetId":"VICTIM","TargetID":"MINE"}}`, "tab_owned_by_other"},
			{"case variant on activateTarget", `{"id":8,"method":"Target.activateTarget","params":{"targetId":"VICTIM","targetID":"MINE"}}`, "tab_owned_by_other"},
			{"case variant on attach to private", `{"id":9,"method":"Target.attachToTarget","params":{"targetId":"PRIV","TARGETID":"MINE","flatten":true}}`, "tab_private"},
			{"case variant only", `{"id":10,"method":"Target.closeTarget","params":{"TargetId":"VICTIM"}}`, ""},
			{"top-level case variant", `{"id":11,"SessionID":"SV","sessionId":"SM","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, ""},
			{"duplicate sessionId", `{"id":12,"sessionId":"SM","sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`, "tab_owner_malformed"},
			{"duplicate targetId", `{"id":13,"method":"Target.closeTarget","params":{"targetId":"VICTIM","targetId":"MINE"}}`, "tab_owner_malformed"},
			{"params not an object", `{"id":14,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":["x"]}`, "tab_owner_malformed"},
			{"method not a string", `{"id":15,"sessionId":"SV","method":7}`, "tab_owner_malformed"},
			{"sessionId not a string", `{"id":16,"sessionId":7,"method":"Input.dispatchKeyEvent"}`, "tab_owner_malformed"},
			{"not json", `{"id":17,"method":`, "tab_owner_malformed"},
			{"trailing data", `{"id":18,"method":"Input.dispatchKeyEvent","sessionId":"SM"} {}`, "tab_owner_malformed"},
			{"invalid utf-8", "{\"id\":19,\"sessionId\":\"SV\",\"method\":\"Input.insertText\",\"params\":{\"text\":\"\xff\"}}", "tab_owner_malformed"},
			{"null params", `{"id":20,"sessionId":"SM","method":"Input.dispatchKeyEvent","params":null}`, ""},
		} {
			if c.name == "top-level case variant" && page != "" {
				continue // a page connection maps sessionless traffic to its page
			}
			if got := code(t, g.refuse(t.Context(), []byte(c.msg))); got != c.want {
				t.Errorf("page %q, %s: got %q, want %q", page, c.name, got, c.want)
			}
		}
	}
	// With no owned tabs the gate stays out of the way: the navigation
	// filter refuses malformed messages as before.
	o := &owners{}
	g := newOwnerGate("s", "agent:a", "", o.load)
	if r := g.refuse(t.Context(), []byte(`{"id":1,"method":"Target.closeTarget","params":{"targetId":"X","targetId":"Y"}}`)); r != nil {
		t.Errorf("no owned tabs, malformed message: %s", r)
	}
}

// TestOwnerGatePendingAttachPerSession reuses one command id on two
// sessions: each reply maps the session its own attach named.
func TestOwnerGatePendingAttachPerSession(t *testing.T) {
	o := attackOwners()
	g := newOwnerGate("s", "agent:a", "", o.load).withLinks(pagesOf("MINE", "VICTIM", "PRIV"))
	ctx := t.Context()
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"B","targetInfo":{"targetId":"BROWSER","type":"browser"}}}`)
	for _, m := range []string{
		`{"id":7,"method":"Target.attachToTarget","params":{"targetId":"VICTIM","flatten":true}}`,
		`{"id":7,"sessionId":"B","method":"Target.attachToTarget","params":{"targetId":"MINE","flatten":true}}`,
	} {
		if c := code(t, g.refuse(ctx, []byte(m))); c != "" {
			t.Fatalf("attach %s: %q", m, c)
		}
	}
	feed(g, `{"id":7,"result":{"sessionId":"R1"}}`)
	feed(g, `{"id":7,"sessionId":"B","result":{"sessionId":"R2"}}`)
	if c := code(t, g.refuse(ctx, []byte(`{"id":8,"sessionId":"R1","method":"Input.dispatchKeyEvent"}`))); c != "tab_owned_by_other" {
		t.Errorf("input on the session attached to the person's tab: %q", c)
	}
	if c := code(t, g.refuse(ctx, []byte(`{"id":9,"sessionId":"R2","method":"Input.dispatchKeyEvent"}`))); c != "" {
		t.Errorf("input on the session attached to the agent's own tab: %q", c)
	}
}

// TestOwnerGateSlowRead: a read slower than OwnerReadMax may predate a
// transfer that has already returned, so it is not used.
func TestOwnerGateSlowRead(t *testing.T) {
	var slow atomic.Bool
	o := &owners{}
	o.set("P1", TabOwner{Owner: "agent:a"})
	load := func(ctx context.Context, s string) (map[string]TabOwner, error) {
		m, err := o.load(ctx, s)
		if slow.Load() {
			select {
			case <-time.After(OwnerReadMax + 100*time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return m, err
	}
	g := newOwnerGate("s", "agent:a", "P1", load).withLinks(pagesOf("P1"))
	if c := code(t, g.refuse(t.Context(), cdp(1, "Input.dispatchKeyEvent", "", nil))); c != "" {
		t.Fatalf("own tab: %q", c)
	}
	slow.Store(true)
	time.Sleep(OwnerCacheFor)
	if c := code(t, g.refuse(t.Context(), cdp(2, "Input.dispatchKeyEvent", "", nil))); c != "tab_owner_unknown" {
		t.Fatalf("input decided on a read slower than the cache: %q", c)
	}
}

// TestOwnerGateSessionWideWhileUnknown: after a good read, a failed one
// must not let a session-wide command through on the old owners.
func TestOwnerGateSessionWideWhileUnknown(t *testing.T) {
	o := &owners{}
	o.set("P1", TabOwner{Owner: "agent:a"})
	g := newOwnerGate("s", "agent:a", "", o.load)
	if c := code(t, g.refuse(t.Context(), cdp(1, "Storage.clearCookies", "", nil))); c != "" {
		t.Fatalf("clear cookies with only own tabs: %q", c)
	}
	o.mu.Lock()
	o.err = errors.New("db down")
	o.mu.Unlock()
	time.Sleep(OwnerCacheFor)
	for i, m := range []string{"Storage.clearCookies", "Browser.close", "Network.clearBrowserCookies"} {
		if c := code(t, g.refuse(t.Context(), cdp(i+2, m, "", nil))); c != "tab_owner_unknown" {
			t.Errorf("%s with owners unknown: %q", m, c)
		}
	}
}
