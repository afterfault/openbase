// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// actingMethods are the CDP commands that act on the page, refused while a
// person holds control of the session. Commands that only read (DOM.get*,
// Page.captureScreenshot, Runtime.getProperties, Network events, ...) keep
// working, so a client can still watch.
var actingMethods = map[string]bool{
	"Page.navigate": true, "Page.reload": true, "Page.navigateToHistoryEntry": true, "Page.close": true,
	"Page.setDocumentContent": true, "Page.handleJavaScriptDialog": true, "Page.bringToFront": true,
	"Page.resetNavigationHistory": true, "Page.stopLoading": true,
	"Runtime.evaluate": true, "Runtime.callFunctionOn": true, "Runtime.runScript": true, "Runtime.compileScript": true,
	"DOM.setAttributeValue": true, "DOM.setAttributesAsText": true, "DOM.setNodeValue": true, "DOM.setNodeName": true,
	"DOM.setOuterHTML": true, "DOM.removeNode": true, "DOM.removeAttribute": true, "DOM.moveTo": true, "DOM.copyTo": true,
	"DOM.undo": true, "DOM.redo": true, "DOM.focus": true, "DOM.setFileInputFiles": true,
	"Target.createTarget": true, "Target.closeTarget": true, "Target.activateTarget": true, "Target.sendMessageToTarget": true,
	"Browser.close": true,
}

// acting reports whether a CDP method acts on the page.
func acting(method string) bool {
	return actingMethods[method] || strings.HasPrefix(method, "Input.")
}

// controlCacheFor is how long a session's control holder is reused before
// it is read again.
const controlCacheFor = 300 * time.Millisecond

// controlGate refuses a session's acting commands while a person holds
// control, reading the holder at most every controlCacheFor.
type controlGate struct {
	session string
	human   func(ctx context.Context, session string) (bool, error)
	mu      sync.Mutex
	read    time.Time
	held    bool
	unknown bool // the last read failed
}

// refuse returns the CDP error reply for msg if it acts on the page while a
// person holds control, else nil. A holder that cannot be read refuses
// acting commands too, with a retryable human_in_control_unknown error:
// letting them through could act on a page a person is using. Reading
// commands always pass.
func (c *controlGate) refuse(ctx context.Context, msg []byte) []byte {
	if c == nil || c.human == nil {
		return nil
	}
	var m struct {
		ID        json.RawMessage `json:"id"`
		Method    string          `json:"method"`
		SessionID string          `json:"sessionId"`
	}
	if json.Unmarshal(msg, &m) != nil || !acting(m.Method) {
		return nil
	}
	c.mu.Lock()
	if time.Since(c.read) >= controlCacheFor {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		held, err := c.human(rctx, c.session)
		cancel()
		c.held, c.unknown = held, err != nil
		c.read = time.Now()
	}
	held, unknown := c.held, c.unknown
	c.mu.Unlock()
	var e map[string]any
	switch {
	case unknown:
		e = map[string]any{"code": -32000, "data": "retryable",
			"message": "human_in_control_unknown: could not check who controls this session; retry " + m.Method + " shortly"}
	case held:
		e = map[string]any{"code": -32000,
			"message": "human_in_control: a person has control of this session; " + m.Method + " is refused until they give it back"}
	default:
		return nil
	}
	r := map[string]any{"id": m.ID, "error": e}
	if m.SessionID != "" {
		r["sessionId"] = m.SessionID
	}
	b, _ := json.Marshal(r)
	return b
}
