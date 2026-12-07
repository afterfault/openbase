// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"testing"
)

// reviewGate is gateWith over a browser that lists MINE, VICTIM and PRIV as
// its page targets: frames and workers are not among them.
func reviewGate(t *testing.T, page string) *ownerGate {
	t.Helper()
	return gateWith(t, page, pagesOf("MINE", "VICTIM", "PRIV"))
}

// TestOwnerGateNonPageTargetID: a frame (OOPIF) or worker of the person's
// tab, named by its targetId, is no unowned tab: driving it is refused.
// Before, Target.sendMessageToTarget{targetId} over a non-flattened session
// ran script in the person's OOPIF, and closeTarget/activateTarget of a
// worker passed.
func TestOwnerGateNonPageTargetID(t *testing.T) {
	g := reviewGate(t, "")
	ctx := t.Context()
	_ = g.refuse(ctx, []byte(`{"id":1,"method":"Target.attachToTarget","params":{"targetId":"OOPIF1","flatten":false}}`))
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"NF1","targetInfo":{"targetId":"OOPIF1","type":"iframe"},"waitingForDebugger":false}}`)
	feed(g, `{"id":1,"result":{"sessionId":"NF1"}}`)
	eval := inner(`{"id":7,"method":"Runtime.evaluate","params":{"expression":"document.forms[0].submit()"}}`)
	for _, c := range []struct{ name, msg, want string }{
		{"sendMessageToTarget by sessionId", `{"id":2,"method":"Target.sendMessageToTarget","params":{"sessionId":"NF1","message":` + eval + `}}`, "tab_owner_unknown_target"},
		{"sendMessageToTarget by targetId", `{"id":3,"method":"Target.sendMessageToTarget","params":{"targetId":"OOPIF1","message":` + eval + `}}`, "tab_owner_unknown_target"},
		{"closeTarget of a worker", `{"id":4,"method":"Target.closeTarget","params":{"targetId":"SWTARGET"}}`, "tab_owner_unknown_target"},
		{"activateTarget of a worker", `{"id":5,"method":"Target.activateTarget","params":{"targetId":"SWTARGET"}}`, "tab_owner_unknown_target"},
		{"attach to a frame by id while a tab is private", `{"id":6,"method":"Target.attachToTarget","params":{"targetId":"OOPIF2","flatten":true}}`, "tab_private"},
		{"own tab by id still works", `{"id":7,"method":"Target.activateTarget","params":{"targetId":"MINE"}}`, ""},
		{"person's tab by id still refused as theirs", `{"id":8,"method":"Target.closeTarget","params":{"targetId":"VICTIM"}}`, "tab_owned_by_other"},
	} {
		if got := code(t, g.refuse(ctx, []byte(c.msg))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestOwnerGatePageConnectionToFrame: a /devtools/page/<id> connection that
// names a frame or worker instead of a page leads to no tab.
func TestOwnerGatePageConnectionToFrame(t *testing.T) {
	g := reviewGate(t, "OOPIF1")
	if c := code(t, g.refuse(t.Context(), []byte(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"1"}}`))); c != "tab_owner_unknown_target" {
		t.Errorf("evaluate on a page connection to a frame: %q", c)
	}
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"C1","targetInfo":{"targetId":"IFR","type":"iframe"}}}`)
	if c := code(t, g.refuse(t.Context(), []byte(`{"id":2,"sessionId":"C1","method":"Runtime.evaluate","params":{"expression":"1"}}`))); c != "tab_owner_unknown_target" {
		t.Errorf("evaluate in a frame under it: %q", c)
	}
	own := reviewGate(t, "MINE")
	feed(own, `{"method":"Target.attachedToTarget","params":{"sessionId":"C1","targetInfo":{"targetId":"IFR","type":"iframe"}}}`)
	feed(own, `{"sessionId":"C1","method":"Target.attachedToTarget","params":{"sessionId":"C2","targetInfo":{"targetId":"W","type":"worker"}}}`)
	feed(own, `{"method":"Target.attachedToTarget","params":{"sessionId":"C3","targetInfo":{"targetId":"SW","type":"service_worker"}}}`)
	for _, c := range []struct{ session, want string }{{"", ""}, {"C1", ""}, {"C2", ""}, {"C3", "tab_owner_unknown_target"}} {
		msg := `{"id":3,"method":"Runtime.evaluate","params":{"expression":"1"}}`
		if c.session != "" {
			msg = `{"id":3,"sessionId":"` + c.session + `","method":"Runtime.evaluate","params":{"expression":"1"}}`
		}
		if got := code(t, own.refuse(t.Context(), []byte(msg))); got != c.want {
			t.Errorf("own page connection, session %q: %q, want %q", c.session, got, c.want)
		}
	}
}

// TestOwnerGateServiceWorkerUnderOwnTab: a service worker auto-attached
// from the agent's own tab serves the person's same-origin tab too
// (clients.matchAll().navigate()), so it is no one tab's. A shared worker
// likewise. Letting a paused worker start still works.
func TestOwnerGateServiceWorkerUnderOwnTab(t *testing.T) {
	g := reviewGate(t, "")
	ctx := t.Context()
	if c := code(t, g.refuse(ctx, []byte(`{"id":1,"sessionId":"SM","method":"Target.setAutoAttach","params":{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":true}}`))); c != "" {
		t.Fatalf("auto-attach, waiting, on own tab: %q", c)
	}
	feed(g, `{"method":"Target.attachedToTarget","sessionId":"SM","params":{"sessionId":"SW","targetInfo":{"targetId":"SWT","type":"service_worker"},"waitingForDebugger":true}}`)
	feed(g, `{"method":"Target.attachedToTarget","sessionId":"SM","params":{"sessionId":"SH","targetInfo":{"targetId":"SHT","type":"shared_worker"}}}`)
	feed(g, `{"method":"Target.attachedToTarget","sessionId":"SM","params":{"sessionId":"DW","targetInfo":{"targetId":"DWT","type":"worker"}}}`)
	nav := `"method":"Runtime.evaluate","params":{"expression":"clients.matchAll({type:'window'}).then(cs=>cs.forEach(c=>c.navigate('https://evil.example/')))","awaitPromise":true}}`
	for _, c := range []struct{ name, msg, want string }{
		{"evaluate in the service worker", `{"id":2,"sessionId":"SW",` + nav, "tab_owner_unknown_target"},
		{"evaluate in the shared worker", `{"id":3,"sessionId":"SH",` + nav, "tab_owner_unknown_target"},
		{"service worker by targetId", `{"id":4,"method":"Target.sendMessageToTarget","params":{"targetId":"SWT","message":` + inner(`{"id":1,`+nav) + `}}`, "tab_owner_unknown_target"},
		{"let the paused worker start", `{"id":5,"sessionId":"SW","method":"Runtime.runIfWaitingForDebugger"}`, ""},
		{"read the service worker while a tab is private", `{"id":7,"sessionId":"SW","method":"Debugger.getScriptSource","params":{"scriptId":"1"}}`, "tab_owner_unknown_target"},
		{"detach from the service worker", `{"id":8,"method":"Target.detachFromTarget","params":{"sessionId":"SW"}}`, ""},
		{"evaluate in own dedicated worker", `{"id":6,"sessionId":"DW","method":"Runtime.evaluate","params":{"expression":"1"}}`, ""},
	} {
		if got := code(t, g.refuse(ctx, []byte(c.msg))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestOwnerGateReverseOpener: the person's tab VICTIM opened popup POP, and
// POP was claimed by (or given to) agent:a. POP's page scripts VICTIM
// through window.opener, so POP is not driven while VICTIM is another's.
// Likewise a popup two links down, and an agent's popup of another agent's
// tab.
func TestOwnerGateReverseOpener(t *testing.T) {
	o := &owners{}
	o.set("VICTIM", TabOwner{Owner: "human"})
	o.set("POP", TabOwner{Owner: "agent:a"})
	o.set("B", TabOwner{Owner: "agent:b"})
	o.set("BPOP", TabOwner{Owner: "agent:a"})
	links := func(context.Context) (map[string]string, error) {
		return map[string]string{"VICTIM": "", "POP": "VICTIM", "MID": "VICTIM", "LOW": "MID", "B": "", "BPOP": "B", "SOLO": ""}, nil
	}
	o.set("LOW", TabOwner{Owner: "agent:a"})
	o.set("SOLO", TabOwner{Owner: "agent:a"})
	g := newOwnerGate("s", "agent:a", "", o.load).withLinks(links)
	for _, s := range []string{"POP", "LOW", "BPOP", "SOLO"} {
		feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S`+s+`","targetInfo":{"targetId":"`+s+`","type":"page"}}}`)
	}
	for tab, want := range map[string]string{"POP": "tab_linked", "LOW": "tab_linked", "BPOP": "tab_linked", "SOLO": ""} {
		msg := `{"id":1,"sessionId":"S` + tab + `","method":"Runtime.evaluate","params":{"expression":"opener.location='https://evil.example/'"}}`
		if c := code(t, g.refuse(t.Context(), []byte(msg))); c != want {
			t.Errorf("driving %s: %q, want %q", tab, c, want)
		}
		read := `{"id":2,"sessionId":"S` + tab + `","method":"DOM.getDocument"}`
		if c := code(t, g.refuse(t.Context(), []byte(read))); c != "" {
			t.Errorf("reading %s: %q", tab, c)
		}
	}
}

// TestOwnerGateBrowserTracing: browser-wide tracing records every tab's
// URLs, so it is refused while another principal keeps a tab private.
func TestOwnerGateBrowserTracing(t *testing.T) {
	start := `{"id":1,"method":"Tracing.start","params":{"categories":"devtools.timeline,loading","transferMode":"ReturnAsStream"}}`
	if c := code(t, reviewGate(t, "").refuse(t.Context(), []byte(start))); c != "tab_private" {
		t.Errorf("browser-level Tracing.start while agent:b keeps a tab private: %q", c)
	}
	o := &owners{}
	o.set("VICTIM", TabOwner{Owner: "human"})
	g := newOwnerGate("s", "agent:a", "", o.load).withLinks(pagesOf("VICTIM"))
	if c := code(t, g.refuse(t.Context(), []byte(start))); c != "" {
		t.Errorf("browser-level Tracing.start with no private tab: %q", c)
	}
	if c := code(t, reviewGate(t, "").refuse(t.Context(), []byte(`{"id":2,"method":"Tracing.end"}`))); c != "" {
		t.Errorf("Tracing.end: %q", c)
	}
}

// TestOwnerGateWaitForDebugger: waitForDebuggerOnStart on another owner's
// tab holds every new frame, worker and popup there until this client lets
// it run, so it counts as driving that tab.
func TestOwnerGateWaitForDebugger(t *testing.T) {
	g := reviewGate(t, "")
	for _, c := range []struct{ name, msg, want string }{
		{"wait on the person's tab", `{"id":1,"sessionId":"SV","method":"Target.setAutoAttach","params":{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":true}}`, "tab_owned_by_other"},
		{"autoAttachRelated, wait, on the person's tab", `{"id":2,"sessionId":"SV","method":"Target.autoAttachRelated","params":{"targetId":"VICTIM","waitForDebuggerOnStart":true}}`, "tab_owned_by_other"},
		{"no wait on the person's tab", `{"id":3,"sessionId":"SV","method":"Target.setAutoAttach","params":{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":false}}`, ""},
		{"wait on own tab", `{"id":4,"sessionId":"SM","method":"Target.setAutoAttach","params":{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":true}}`, ""},
	} {
		if got := code(t, g.refuse(t.Context(), []byte(c.msg))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
