// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A home exit session's egress settings must be understood in full: a field
// an agent does not know could be a setting it would silently drop.
func TestEgressStrictForExitSessions(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{`{"exit":"home"}`, true},
		{`{"exit":"home","allow":["10.0.0.0/8"],"navigation":{"layers":[]}}`, true},
		{`{"exit":"home","viaExit":true}`, false},
		{`{"exit":"home","navigation":{"newRule":1}}`, false},
		{`{"allow":["10.0.0.0/8"],"future":1}`, true}, // no exit: unchanged
	} {
		var c ClaimRequest
		err := json.Unmarshal([]byte(`{"sessionId":"s","config":{"egress":`+tc.in+`}}`), &c)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.in, err)
		}
		if err == nil && tc.in == `{"exit":"home"}` && (c.Config.Egress == nil || c.Config.Egress.Exit != "home") {
			t.Errorf("decoded %+v", c.Config.Egress)
		}
	}
}

func TestHasCapability(t *testing.T) {
	h := http.Header{}
	if HasCapability(h, "exit") {
		t.Fatal("empty")
	}
	h.Set(AgentCapabilitiesHeader, "seal, exit")
	if !HasCapability(h, "exit") || HasCapability(h, "exi") {
		t.Fatal(h)
	}
}
