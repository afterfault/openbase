// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestControlGateRefusesActingCommandsWhileAPersonHoldsControl(t *testing.T) {
	human := true
	var fail error
	reads := 0
	g := &controlGate{session: "S", human: func(context.Context, string) (bool, error) {
		reads++
		return human, fail
	}}
	ctx := t.Context()
	for _, m := range []string{"Input.dispatchMouseEvent", "Input.insertText", "Page.navigate", "Page.reload", "Runtime.evaluate",
		"Runtime.callFunctionOn", "DOM.setAttributeValue", "DOM.setFileInputFiles", "Target.createTarget", "Target.closeTarget"} {
		reply := g.refuse(ctx, []byte(`{"id":7,"sessionId":"T","method":"`+m+`","params":{}}`))
		var r struct {
			ID        int
			SessionID string
			Error     struct {
				Code    int
				Message string
			}
		}
		if json.Unmarshal(reply, &r) != nil || r.ID != 7 || r.SessionID != "T" || r.Error.Code != -32000 || !strings.HasPrefix(r.Error.Message, "human_in_control") {
			t.Fatalf("%s: reply %s", m, reply)
		}
	}
	for _, m := range []string{"DOM.getDocument", "Page.captureScreenshot", "Runtime.getProperties", "Target.getTargets", "Page.getFrameTree", "Network.enable"} {
		if reply := g.refuse(ctx, []byte(`{"id":1,"method":"`+m+`"}`)); reply != nil {
			t.Fatalf("read-only %s refused: %s", m, reply)
		}
	}
	if reads != 1 {
		t.Fatalf("holder read %d times within the cache window", reads)
	}
	// Given back: acting commands go through once the cache expires.
	human = false
	g.read = time.Now().Add(-time.Second)
	if reply := g.refuse(ctx, []byte(`{"id":2,"method":"Input.dispatchKeyEvent"}`)); reply != nil {
		t.Fatalf("refused with the agent in control: %s", reply)
	}
	// A holder that cannot be read refuses acting commands with a retryable
	// error, and still lets reading commands through.
	human, fail = false, errors.New("db down")
	g.read = time.Now().Add(-time.Second)
	reply := g.refuse(ctx, []byte(`{"id":3,"sessionId":"T","method":"Page.navigate"}`))
	var r struct {
		ID        int
		SessionID string
		Error     struct {
			Code    int
			Data    string
			Message string
		}
	}
	if json.Unmarshal(reply, &r) != nil || r.ID != 3 || r.SessionID != "T" || r.Error.Data != "retryable" ||
		!strings.HasPrefix(r.Error.Message, "human_in_control_unknown:") {
		t.Fatalf("failed read: reply %s", reply)
	}
	if reply := g.refuse(ctx, []byte(`{"id":5,"method":"DOM.getDocument"}`)); reply != nil {
		t.Fatalf("read-only refused on a failed read: %s", reply)
	}
	// Once the store answers again, the command goes through.
	fail = nil
	g.read = time.Now().Add(-time.Second)
	if reply := g.refuse(ctx, []byte(`{"id":6,"method":"Page.navigate"}`)); reply != nil {
		t.Fatalf("refused after the store recovered: %s", reply)
	}
	// No HumanControl: never refused.
	if (&controlGate{}).refuse(ctx, []byte(`{"id":4,"method":"Page.navigate"}`)) != nil {
		t.Fatal("refused without a control source")
	}
}
