// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/navpolicy"
)

// chromiumReading reads a message with exact keys, as Chromium does: a Go
// map keeps keys as written (a struct would match them without regard to
// case). Duplicate keys are left to the navigation filter, which refuses
// them before this reading matters.
func chromiumReading(msg []byte) (method, session, target string, ok bool) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(msg))
	if dec.Decode(&m) != nil {
		return "", "", "", false
	}
	method, _ = m["method"].(string)
	session, _ = m["sessionId"].(string)
	if p, isObj := m["params"].(map[string]any); isObj {
		target, _ = p["targetId"].(string)
	}
	return method, session, target, true
}

// FuzzOwnerGateReadsLikeChromium checks the gate and the navigation filter
// together, in the gateway's order, against the exact-key reading: nothing
// they forward may, as Chromium reads it, drive the person's tab or touch
// agent:b's private one.
func FuzzOwnerGateReadsLikeChromium(f *testing.F) {
	for _, s := range []string{
		`{"id":1,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"type":"keyDown","targetId":0}}`,
		`{"id":2,"sessionId":"SV","method":"Input.dispatchKeyEvent","params":{"sessionId":0}}`,
		`{"id":3,"method":"Target.closeTarget","params":{"targetId":"VICTIM","TargetID":"MINE"}}`,
		`{"id":4,"method":"Target.activateTarget","params":{"TargetId":"MINE","targetId":"VICTIM"}}`,
		`{"id":5,"sessionId":"SP","method":"DOM.getDocument","params":{"targetId":0}}`,
		`{"id":6,"SessionID":"SV","sessionId":"SM","method":"Input.dispatchKeyEvent"}`,
		`{"id":7,"sessionId":"SM","method":"Input.dispatchKeyEvent","params":{"type":"keyDown"}}`,
		`{"id":8,"sessionId":"S\u0056","method":"Input.insertText","params":{"text":"x"}}`,
		`{"id":9,"method":"Target.attachToTarget","params":{"targetId":"PRIV","flatten":true}}`,
	} {
		f.Add([]byte(s))
	}
	nav, err := navpolicy.NewCDPFilter(nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, msg []byte) {
		for _, page := range []string{"", "MINE"} {
			g := newOwnerGate("s", "agent:a", page, attackOwners().load)
			feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SV","targetInfo":{"targetId":"VICTIM","type":"page"}}}`)
			feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SP","targetInfo":{"targetId":"PRIV","type":"page"}}}`)
			feed(g, `{"method":"Target.attachedToTarget","params":{"sessionId":"SM","targetInfo":{"targetId":"MINE","type":"page"}}}`)
			if g.refuse(t.Context(), msg) != nil {
				continue
			}
			if fwd, _, _ := nav.Message(msg); fwd == nil {
				continue
			}
			method, session, target, ok := chromiumReading(msg)
			if !ok {
				continue
			}
			switch {
			case session == "SV" && (strings.HasPrefix(method, "Input.") || method == "Runtime.evaluate" || method == "Page.navigate"):
				t.Fatalf("page %q forwarded %s on the person's tab: %s", page, method, msg)
			case session == "SP":
				t.Fatalf("page %q forwarded %s on a private tab: %s", page, method, msg)
			case (method == "Target.closeTarget" || method == "Target.activateTarget") && target == "VICTIM":
				t.Fatalf("page %q forwarded %s of the person's tab: %s", page, method, msg)
			case method == "Target.attachToTarget" && target == "PRIV":
				t.Fatalf("page %q forwarded an attach to a private tab: %s", page, msg)
			}
		}
	})
}
