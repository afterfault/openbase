// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/exactjson"
)

// While a person holds control of a session, a CDP client may only watch:
// read the page and the browser, and keep its own connection going. The
// gate is an allowlist, so a command not listed here, including any
// Chromium adds later, is refused until someone reviews it. Running code in
// the page (Runtime.evaluate, Page.addScriptToEvaluateOnNewDocument,
// Debugger.setScriptSource or evaluateOnCallFrame), rewriting what the
// network returns (Fetch.fulfillRequest), attaching to a target, input,
// navigation, and writing cookies, storage or the DOM are all refused.

// readVerbs start the names of CDP commands that only read: get, query,
// describe, capture, take, request (DOM.requestChildNodes), resolve
// (DOM.resolveNode) and search.
var readVerbs = []string{"get", "query", "describe", "capture", "take", "request", "resolve", "search"}

// watchDomains are the domains whose enable and disable only turn events
// on and off. Fetch (interception), WebAuthn (a virtual authenticator) and
// FedCm (account choosers) are not among them: enabling those changes what
// the page gets.
var watchDomains = map[string]bool{
	"Accessibility": true, "Animation": true, "Audits": true, "CSS": true, "Console": true, "DOM": true,
	"DOMSnapshot": true, "DOMStorage": true, "Database": true, "Debugger": true, "HeapProfiler": true,
	"IndexedDB": true, "Inspector": true, "LayerTree": true, "Log": true, "Media": true, "Network": true,
	"Overlay": true, "Page": true, "Performance": true, "PerformanceTimeline": true, "Preload": true,
	"Profiler": true, "Runtime": true, "Security": true, "ServiceWorker": true,
}

// watchMethods are the other commands a watching client sends: attaching
// to tabs as they open and letting them start, screencasts, releasing its
// own objects, reading streams, and the setup clients such as Playwright
// do on each new tab.
var watchMethods = map[string]bool{
	"Target.setDiscoverTargets": true, "Target.setAutoAttach": true, "Target.autoAttachRelated": true,
	"Target.detachFromTarget":         true,
	"Runtime.runIfWaitingForDebugger": true, "Runtime.releaseObject": true, "Runtime.releaseObjectGroup": true,
	"Runtime.discardConsoleEntries":  true,
	"Page.setLifecycleEventsEnabled": true, "Page.startScreencast": true, "Page.stopScreencast": true,
	"Page.screencastFrameAck": true, "Page.createIsolatedWorld": true, "Page.removeScriptToEvaluateOnNewDocument": true,
	"Emulation.setFocusEmulationEnabled": true, "Emulation.setEmulatedMedia": true,
	"DOM.discardSearchResults": true, "DOM.performSearch": true, "DOM.pushNodesByBackendIdsToFrontend": true,
	"DOM.pushNodeByPathToFrontend": true, "DOM.collectClassNamesFromSubtree": true,
	"IO.read": true, "IO.close": true,
	"Tracing.start": true, "Tracing.end": true,
	"Profiler.start": true, "Profiler.stop": true, "Profiler.startPreciseCoverage": true, "Profiler.stopPreciseCoverage": true,
	"CSS.startRuleUsageTracking": true, "CSS.stopRuleUsageTracking": true,
	"Fetch.disable": true, "Fetch.failRequest": true, "WebAuthn.disable": true,
}

// watching reports whether a command only watches; params is its params
// object, read by exact key (nil when it has none).
func watching(method string, params exactjson.Members) bool {
	if watchMethods[method] {
		return true
	}
	domain, name, ok := strings.Cut(method, ".")
	if !ok || domain == "" || name == "" {
		return false
	}
	if (name == "enable" || name == "disable") && watchDomains[domain] {
		return true
	}
	for _, v := range readVerbs {
		if strings.HasPrefix(name, v) && len(name) > len(v) && name[len(v)] >= 'A' && name[len(v)] <= 'Z' {
			return true
		}
	}
	only := func(keys ...string) bool {
		for k, v := range params {
			if string(v) != "null" && !slices.Contains(keys, k) {
				return false
			}
		}
		return true
	}
	switch method {
	case "Page.addScriptToEvaluateOnNewDocument":
		// Playwright names an isolated world on each new tab with an empty
		// script; any code is refused.
		src, err := params.String("source")
		return err == nil && src == "" && only("source", "worldName", "includeCommandLineAPI", "runImmediately")
	case "Fetch.continueRequest":
		// A request paused by interception the client set up earlier goes
		// on unchanged, so the person's page does not hang; a changed URL,
		// method, body or headers is refused.
		intercept, err := params.Bool("interceptResponse")
		return err == nil && !intercept && only("requestId", "interceptResponse")
	case "Fetch.continueResponse":
		return only("requestId")
	case "Fetch.continueWithAuth":
		auth, err := params.Object("authChallengeResponse")
		if err != nil || auth == nil {
			return false
		}
		resp, err := auth.String("response")
		return err == nil && (resp == "Default" || resp == "CancelAuth") && only("requestId", "authChallengeResponse")
	}
	return false
}

// controlCacheFor is how long a session's control holder is reused before
// it is read again.
const controlCacheFor = 300 * time.Millisecond

// ControlGate refuses CDP commands for a session while a person holds its
// control, reading the holder at most every controlCacheFor. The gateway
// uses it for CDP clients, and the live viewer for links minted for the
// agent.
type ControlGate struct {
	session string
	human   func(ctx context.Context, session string) (bool, error)
	mu      sync.Mutex
	read    time.Time
	held    bool
	unknown bool // the last read failed
}

// NewControlGate returns the gate of session; human reports whether a
// person holds its control. A nil human never refuses.
func NewControlGate(session string, human func(ctx context.Context, session string) (bool, error)) *ControlGate {
	return &ControlGate{session: session, human: human}
}

// Refuse returns the CDP error reply for msg if it does more than watch
// (see watching) while a person holds control, else nil. A holder that
// cannot be read refuses such commands too, with a retryable
// human_in_control_unknown error: letting them through could act on a page
// a person is using. The message is read by exact key, as Chromium reads
// it, so a second "Method" key cannot make it look like another command.
func (c *ControlGate) Refuse(ctx context.Context, msg []byte) []byte {
	if c == nil || c.human == nil {
		return nil
	}
	m, err := exactjson.Object(msg)
	var id json.RawMessage
	var method, session string
	var params exactjson.Members
	if err == nil {
		id, _, _ = m.Get("id")
		method, err = m.String("method")
	}
	if err == nil {
		session, err = m.String("sessionId")
	}
	if err == nil {
		params, err = m.Object("params")
	}
	if err == nil && watching(method, params) {
		return nil
	}
	if id == nil {
		// Unreadable by exact key: reply to the id a lenient reader finds,
		// so the client is not left waiting.
		var loose struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(msg, &loose)
		id = loose.ID
	}
	return c.refuse(ctx, id, session, method)
}

// RefuseCommand returns the CDP error reply for a command, whatever it is,
// while a person holds control (or the holder cannot be read), else nil.
func (c *ControlGate) RefuseCommand(ctx context.Context, id json.RawMessage, session, method string) []byte {
	if c == nil || c.human == nil {
		return nil
	}
	return c.refuse(ctx, id, session, method)
}

func (c *ControlGate) refuse(ctx context.Context, id json.RawMessage, session, method string) []byte {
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
			"message": "human_in_control_unknown: could not check who controls this session; retry " + method + " shortly"}
	case held:
		e = map[string]any{"code": -32000,
			"message": "human_in_control: a person has control of this session; " + method + " is refused until they give it back"}
	default:
		return nil
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	r := map[string]any{"id": id, "error": e}
	if session != "" {
		r["sessionId"] = session
	}
	b, _ := json.Marshal(r)
	return b
}
