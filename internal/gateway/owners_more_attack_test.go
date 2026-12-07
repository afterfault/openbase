// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

// gateWith is a gate for agent:a over the attack owners, with SV, SM and SP
// attached to the person's tab, agent:a's own tab and agent:b's private tab.
func gateWith(t *testing.T, page string, links func(context.Context) (map[string]string, error)) *ownerGate {
	t.Helper()
	g := newOwnerGate("s", "agent:a", page, attackOwners().load).withLinks(links)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SV","targetInfo":{"targetId":"VICTIM","type":"page"}}}`)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SP","targetInfo":{"targetId":"PRIV","type":"page"}}}`)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
	return g
}

func inner(msg string) string {
	b, _ := json.Marshal(msg)
	return string(b)
}

// TestOwnerGateActingIsAnAllowlist sends commands that change a page but are
// on no list of acting commands: everything the control gate does not list
// as only watching drives the tab, so all are refused on another owner's
// tab, and reads still pass.
func TestOwnerGateActingIsAnAllowlist(t *testing.T) {
	g := gateWith(t, "", nil)
	ctx := t.Context()
	for _, c := range []struct{ name, msg, want string }{
		{"callFunctionOn", `{"id":1,"sessionId":"SV","method":"Runtime.callFunctionOn","params":{"functionDeclaration":"function(){this.click()}","objectId":"1"}}`, "tab_owned_by_other"},
		{"compileScript", `{"id":2,"sessionId":"SV","method":"Runtime.compileScript","params":{"expression":"1","sourceURL":"x","persistScript":true}}`, "tab_owned_by_other"},
		{"runScript", `{"id":3,"sessionId":"SV","method":"Runtime.runScript","params":{"scriptId":"1"}}`, "tab_owned_by_other"},
		{"setOuterHTML", `{"id":4,"sessionId":"SV","method":"DOM.setOuterHTML","params":{"nodeId":1,"outerHTML":"<p>x</p>"}}`, "tab_owned_by_other"},
		{"setDocumentContent", `{"id":5,"sessionId":"SV","method":"Page.setDocumentContent","params":{"frameId":"F","html":"x"}}`, "tab_owned_by_other"},
		{"setFileInputFiles", `{"id":6,"sessionId":"SV","method":"DOM.setFileInputFiles","params":{"files":["/etc/passwd"],"nodeId":1}}`, "tab_owned_by_other"},
		{"Page.close", `{"id":7,"sessionId":"SV","method":"Page.close"}`, "tab_owned_by_other"},
		{"bringToFront", `{"id":8,"sessionId":"SV","method":"Page.bringToFront"}`, "tab_owned_by_other"},
		{"addBinding", `{"id":9,"sessionId":"SV","method":"Runtime.addBinding","params":{"name":"leak"}}`, "tab_owned_by_other"},
		{"script on new document", `{"id":10,"sessionId":"SV","method":"Page.addScriptToEvaluateOnNewDocument","params":{"source":""}}`, "tab_owned_by_other"},
		{"a command Chromium adds later", `{"id":11,"sessionId":"SV","method":"Page.someFutureAction","params":{}}`, "tab_owned_by_other"},
		{"setAttributeValue", `{"id":12,"sessionId":"SV","method":"DOM.setAttributeValue","params":{"nodeId":1,"name":"value","value":"x"}}`, "tab_owned_by_other"},
		{"focus", `{"id":13,"sessionId":"SV","method":"DOM.focus","params":{"nodeId":1}}`, "tab_owned_by_other"},
		{"read: getDocument", `{"id":20,"sessionId":"SV","method":"DOM.getDocument"}`, ""},
		{"read: screenshot", `{"id":21,"sessionId":"SV","method":"Page.captureScreenshot"}`, ""},
		{"read: screencast", `{"id":22,"sessionId":"SV","method":"Page.startScreencast"}`, ""},
		{"read: AX tree", `{"id":23,"sessionId":"SV","method":"Accessibility.getFullAXTree"}`, ""},
		{"read: properties", `{"id":24,"sessionId":"SV","method":"Runtime.getProperties","params":{"objectId":"1"}}`, ""},
		{"own tab: callFunctionOn", `{"id":30,"sessionId":"SM","method":"Runtime.callFunctionOn","params":{"functionDeclaration":"function(){}","objectId":"1"}}`, ""},
		{"private: screenshot", `{"id":40,"sessionId":"SP","method":"Page.captureScreenshot"}`, "tab_private"},
		{"private: screencast", `{"id":41,"sessionId":"SP","method":"Page.startScreencast","params":{"format":"jpeg"}}`, "tab_private"},
		{"private: screencast ack", `{"id":42,"sessionId":"SP","method":"Page.screencastFrameAck","params":{"sessionId":1}}`, "tab_private"},
	} {
		if got := code(t, g.refuse(ctx, []byte(c.msg))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestOwnerGateSharedStorage writes and clears what every tab shares, from
// the agent's own tab, while the person owns another: refused.
func TestOwnerGateSharedStorage(t *testing.T) {
	g := gateWith(t, "", nil)
	for i, c := range []struct{ session, method string }{
		{"SM", "Network.setCookie"}, {"SM", "Network.setCookies"}, {"SM", "Network.deleteCookies"}, {"", "Storage.setCookies"},
		{"SM", "DOMStorage.clear"}, {"SM", "DOMStorage.setDOMStorageItem"}, {"SM", "IndexedDB.deleteDatabase"}, {"SM", "IndexedDB.clearObjectStore"},
		{"SM", "CacheStorage.deleteCache"}, {"SM", "ServiceWorker.unregister"}, {"", "Browser.grantPermissions"}, {"", "Browser.resetPermissions"},
		{"", "Storage.clearDataForOrigin"}, {"SM", "Storage.clearDataForOrigin"},
	} {
		if got := code(t, g.refuse(t.Context(), cdp(i+1, c.method, c.session, nil))); got != "tab_owned_by_other" {
			t.Errorf("%s on %q: got %q", c.method, c.session, got)
		}
	}
	// Only the agent's own tabs owned: its own storage is its own.
	o := &owners{}
	o.set("MINE", TabOwner{Owner: "agent:a"})
	solo := newOwnerGate("s", "agent:a", "", o.load)
	if got := code(t, solo.refuse(t.Context(), cdp(1, "Network.setCookie", "", nil))); got != "" {
		t.Errorf("setCookie with only own tabs owned: %q", got)
	}
}

// TestOwnerGateSendMessageToTarget hides commands inside
// Target.sendMessageToTarget: each is judged at the target it reaches.
func TestOwnerGateSendMessageToTarget(t *testing.T) {
	for _, page := range []string{"", "MINE"} {
		g := gateWith(t, page, nil)
		nest := func(session, msg string) string {
			return `{"id":1,"method":"Target.sendMessageToTarget","params":{"sessionId":"` + session + `","message":` + inner(msg) + `}}`
		}
		deep := `{"id":9,"method":"Input.insertText","params":{"text":"x"}}`
		for range 5 {
			deep = `{"id":9,"method":"Target.sendMessageToTarget","params":{"sessionId":"SM","message":` + inner(deep) + `}}`
		}
		for _, c := range []struct{ name, msg, want string }{
			{"input to the person's tab", nest("SV", `{"id":2,"method":"Input.insertText","params":{"text":"x"}}`), "tab_owned_by_other"},
			{"read of the person's tab", nest("SV", `{"id":3,"method":"DOM.getDocument"}`), ""},
			{"input to own tab", nest("SM", `{"id":4,"method":"Input.insertText","params":{"text":"x"}}`), ""},
			{"own tab carrying input for the person's session", nest("SM", `{"id":5,"sessionId":"SV","method":"Input.insertText","params":{"text":"x"}}`), "tab_owned_by_other"},
			{"own tab carrying a message to the person's session", nest("SM", nest("SV", `{"id":6,"method":"Runtime.evaluate","params":{"expression":"1"}}`)), "tab_owned_by_other"},
			{"own tab carrying closeTarget", nest("SM", `{"id":7,"method":"Target.closeTarget","params":{"targetId":"VICTIM"}}`), "tab_owned_by_other"},
			{"read of the private tab", nest("SP", `{"id":8,"method":"Page.captureScreenshot"}`), "tab_private"},
			{"unknown session", nest("nope", `{"id":10,"method":"Input.insertText","params":{"text":"x"}}`), "tab_owner_unknown_target"},
			{"inner not JSON", nest("SM", `{"id":11,"method":`), "tab_owner_malformed"},
			{"inner duplicate key", nest("SM", `{"id":12,"sessionId":"SM","sessionId":"SV","method":"Input.insertText"}`), "tab_owner_malformed"},
			{"message not a string", `{"id":13,"method":"Target.sendMessageToTarget","params":{"sessionId":"SM","message":{"method":"Input.insertText"}}}`, "tab_owner_malformed"},
			{"too deep", deep, "tab_owner_malformed"},
			{"by targetId", `{"id":14,"method":"Target.sendMessageToTarget","params":{"targetId":"VICTIM","message":` + inner(`{"id":1,"method":"Page.navigate","params":{"url":"https://example.com/"}}`) + `}}`, "tab_owned_by_other"},
		} {
			if got := code(t, g.refuse(t.Context(), []byte(c.msg))); got != c.want {
				t.Errorf("page %q, %s: got %q, want %q", page, c.name, got, c.want)
			}
		}
	}
}

// links is a session's page openers for tests, counting reads.
type links struct {
	m     map[string]string
	err   error
	reads atomic.Int64
}

func (l *links) read(context.Context) (map[string]string, error) {
	l.reads.Add(1)
	if l.err != nil {
		return nil, l.err
	}
	return l.m, nil
}

// TestOwnerGateOpenedTabs drives tabs linked by window.opener: a page
// another owner's page opened can reach back into it, so it is driven only
// by that owner; and a tab whose page opened another owner's tab is not
// driven while that owner has it.
func TestOwnerGateOpenedTabs(t *testing.T) {
	l := &links{m: map[string]string{"VICTIM": "", "MINE": "", "PRIV": "", "POP": "VICTIM", "POP2": "POP", "PPOP": "PRIV", "FREE": "", "POPX": "VICTIM"}}
	g := gateWith(t, "", l.read)
	ctx := t.Context()
	step := func(name, msg, want string) {
		t.Helper()
		if got := code(t, g.refuse(ctx, []byte(msg))); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S1","targetInfo":{"targetId":"POP","type":"page","openerId":"VICTIM","canAccessOpener":true}}}`)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S2","targetInfo":{"targetId":"POP2","type":"page","openerId":"POP","canAccessOpener":true}}}`)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S3","targetInfo":{"targetId":"PPOP","type":"page","openerId":"PRIV","canAccessOpener":true}}}`)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"S4","targetInfo":{"targetId":"FREE","type":"page"}}}`)
	step("input in the person's popup", `{"id":1,"sessionId":"S1","method":"Input.insertText","params":{"text":"x"}}`, "tab_owned_by_other")
	step("script in the person's popup", `{"id":2,"sessionId":"S1","method":"Runtime.evaluate","params":{"expression":"opener.document.body.click()"}}`, "tab_owned_by_other")
	step("script in the popup's popup", `{"id":3,"sessionId":"S2","method":"Runtime.evaluate","params":{"expression":"opener.opener.location='https://example.com/'"}}`, "tab_owned_by_other")
	step("close the person's popup", `{"id":4,"method":"Target.closeTarget","params":{"targetId":"POP"}}`, "tab_owned_by_other")
	step("read the person's popup", `{"id":5,"sessionId":"S1","method":"DOM.getDocument"}`, "")
	step("read a private tab's popup", `{"id":6,"sessionId":"S3","method":"Page.captureScreenshot"}`, "tab_private")
	step("close a popup this connection never attached to", `{"id":8,"method":"Target.closeTarget","params":{"targetId":"POPX"}}`, "tab_owned_by_other")
	step("activate it", `{"id":9,"method":"Target.activateTarget","params":{"targetId":"POPX"}}`, "tab_owned_by_other")
	step("input in an unowned tab nobody opened", `{"id":7,"sessionId":"S4","method":"Input.insertText","params":{"text":"x"}}`, "")
	if n := l.reads.Load(); n != 1 {
		t.Errorf("openers read %d times; a target's opener never changes, so the openers are read once here", n)
	}

	// A popup Chromium says cannot reach its opener (noopener) is free.
	g2 := gateWith(t, "", nil)
	feed(g2, `{"method":"Target.attachedToTarget","params":{"sessionId":"N","targetInfo":{"targetId":"NOOP","type":"page","openerId":"VICTIM","canAccessOpener":false}}}`)
	feed(g2, `{"method":"Target.attachedToTarget","params":{"sessionId":"Y","targetInfo":{"targetId":"YESOP","type":"page","openerId":"VICTIM","canAccessOpener":true}}}`)
	feed(g2, `{"method":"Target.attachedToTarget","params":{"sessionId":"U","targetInfo":{"targetId":"OLDOP","type":"page","openerId":"VICTIM"}}}`)
	for _, c := range []struct{ session, want string }{{"N", ""}, {"Y", "tab_owned_by_other"}, {"U", "tab_owned_by_other"}} {
		if got := code(t, g2.refuse(ctx, cdp(1, "Input.insertText", c.session, map[string]any{"text": "x"}))); got != c.want {
			t.Errorf("popup on session %s: got %q, want %q", c.session, got, c.want)
		}
	}

	// Openers that cannot be read: acting on an unowned tab waits.
	bad := &links{err: errors.New("agent down")}
	g3 := gateWith(t, "", bad.read)
	feed(g3, `{"method":"Target.attachedToTarget","params":{"sessionId":"S9","targetInfo":{"targetId":"NEW","type":"other"}}}`)
	if got := code(t, g3.refuse(ctx, []byte(`{"id":1,"method":"Target.closeTarget","params":{"targetId":"NEW"}}`))); got != "tab_owner_unknown" {
		t.Errorf("closing an unowned tab whose opener is unknown: %q", got)
	}
	if got := code(t, g3.refuse(ctx, []byte(`{"id":2,"sessionId":"SM","method":"DOM.getDocument"}`))); got != "" {
		t.Errorf("a read on an own tab needs no opener: %q", got)
	}
}

// TestOwnerGateLinkedTab: the person owns a tab the agent's tab opened; the
// agent's tab could script it, so it is not driven until the person gives
// the tab back.
func TestOwnerGateLinkedTab(t *testing.T) {
	o := attackOwners()
	o.set("POPUP", TabOwner{Owner: "human"})
	l := &links{m: map[string]string{"MINE": "", "VICTIM": "", "PRIV": "", "POPUP": "MINE"}}
	g := newOwnerGate("s", "agent:a", "", o.load).withLinks(l.read)
	feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
	for _, c := range []struct{ name, method, want string }{
		{"script", "Runtime.evaluate", "tab_linked"}, {"input", "Input.dispatchKeyEvent", "tab_linked"}, {"navigate", "Page.navigate", "tab_linked"},
		{"read", "DOM.getDocument", ""},
	} {
		if got := code(t, g.refuse(t.Context(), cdp(1, c.method, "SM", nil))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	// Given back to the agent: its tab is driven again.
	o.set("POPUP", TabOwner{Owner: "agent:a"})
	g2 := newOwnerGate("s", "agent:a", "", o.load).withLinks(l.read)
	feed(g2, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
	if got := code(t, g2.refuse(t.Context(), cdp(1, "Runtime.evaluate", "SM", nil))); got != "" {
		t.Errorf("own popup given back: %q", got)
	}
	// Openers that cannot be read: driving waits.
	bad := &links{err: errors.New("agent down")}
	o.set("POPUP", TabOwner{Owner: "human"})
	g3 := newOwnerGate("s", "agent:a", "", o.load).withLinks(bad.read)
	feed(g3, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
	if got := code(t, g3.refuse(t.Context(), cdp(1, "Runtime.evaluate", "SM", nil))); got != "tab_owner_unknown" {
		t.Errorf("linked check with openers unreadable: %q", got)
	}
}

// TestOwnerGateNoOwnersPassesEverything sends every attack of this file to
// a session with no owned tabs: all pass to the navigation filter as
// before, and no openers are read.
func TestOwnerGateNoOwnersPassesEverything(t *testing.T) {
	l := &links{m: map[string]string{"POP": "VICTIM"}}
	g := newOwnerGate("s", "agent:a", "", (&owners{}).load).withLinks(l.read)
	msgs := []string{
		`{"id":1,"sessionId":"SV","method":"Runtime.callFunctionOn","params":{"functionDeclaration":"function(){}"}}`,
		`{"id":2,"method":"Network.setCookie","params":{"name":"a","value":"b"}}`,
		`{"id":3,"method":"Target.sendMessageToTarget","params":{"sessionId":"SV","message":` + inner(`{"id":1,"method":"Input.insertText"}`) + `}}`,
		`{"id":4,"method":"Target.closeTarget","params":{"targetId":"POP"}}`,
		`{"id":5,"sessionId":"forged","method":"Input.insertText","params":{"text":"x"}}`,
		`{"id":6,"method":"Browser.close"}`,
		`{"id":7,"method":"Target.sendMessageToTarget","params":{"sessionId":"SV","message":"{"}}`,
	}
	for _, m := range msgs {
		if r := g.refuse(t.Context(), []byte(m)); r != nil {
			t.Errorf("no owned tabs: %s refused: %s", m, r)
		}
	}
	if n := l.reads.Load(); n != 0 {
		t.Errorf("openers read %d times in a session with no owned tabs", n)
	}
	if !strings.Contains(LinkedOpener("X", nil), "X") || LinkedOpener("X", new(bool)) != "" {
		t.Error("LinkedOpener")
	}
}
