// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Charge raw JSON from the first captured byte through delivery to the sink.
// The queue limits both bytes and record count, including unanswered commands.
const captureBudget = 160 << 20

type logQueue struct {
	sink    contract.LogSink
	bytes   atomic.Int64
	dropped atomic.Uint64
	mu      sync.Mutex
	entries []contract.CDPLogEntry
	running bool
}

func (q *logQueue) release(e contract.CDPLogEntry) {
	q.bytes.Add(-int64(len(e.RequestRaw) + len(e.ResponseRaw)))
}

func (q *logQueue) push(e contract.CDPLogEntry) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.entries) >= 128 {
		q.dropped.Add(1)
		q.release(e)
		return
	}
	q.entries = append(q.entries, e)
	if !q.running {
		q.running = true
		go q.drain()
	}
}

func (q *logQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.entries) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		entry := q.entries[0]
		q.entries[0] = contract.CDPLogEntry{}
		q.entries = q.entries[1:]
		q.mu.Unlock()
		q.sink.AppendCDP(entry)
		q.release(entry)
	}
}

type commandID struct {
	session string
	id      int64
}

type journal struct {
	session, target string
	queue           *logQueue
	in              chan *capture
	done            chan struct{}
	secrets         [][]byte
	cookies         *cookieValues
}

// One worker owns correlation for a connection. The sink drains independently.
// cookies holds the cookie values seen on the session's connections; nil keeps
// them for this connection only.
func newJournal(session, path string, queue *logQueue, secrets []string, cookies *cookieValues) *journal {
	target, _ := strings.CutPrefix(path, contract.AgentPathPageCDP)
	if path == contract.AgentPathBrowserCDP {
		target = ""
	}
	if cookies == nil {
		cookies = &cookieValues{}
	}
	j := &journal{session: session, target: target, queue: queue, in: make(chan *capture, 64), done: make(chan struct{}), cookies: cookies}
	for _, s := range secrets {
		if s != "" {
			j.secrets = append(j.secrets, []byte(s))
		}
	}
	go j.run()
	return j
}

type capture struct {
	j               *journal
	client, dropped bool
	at              time.Time
	data            []byte
}

func (j *journal) tap(client bool) func() wsrelay.Tap {
	return func() wsrelay.Tap { return &capture{j: j, client: client, at: time.Now().UTC()} }
}

func (m *capture) Write(p []byte) (int, error) {
	if !m.dropped {
		if m.j.queue.bytes.Add(int64(len(p))) > captureBudget {
			m.j.queue.bytes.Add(-int64(len(p)))
			m.Abort()
			m.j.queue.dropped.Add(1)
		} else {
			m.data = append(m.data, p...)
		}
	}
	return len(p), nil
}

func (m *capture) Abort() {
	m.j.queue.bytes.Add(-int64(len(m.data)))
	m.data = nil
	m.dropped = true
}

func (m *capture) Finish() {
	if m.dropped {
		return
	}
	select {
	case m.j.in <- m:
	default:
		m.Abort()
		m.j.queue.dropped.Add(1)
	}
}

func (j *journal) flush() { close(j.in); <-j.done }

// A field borrows its backing array from capture.data; the log entry owns it.
type field []byte

func (f *field) UnmarshalJSON(b []byte) error { *f = b; return nil }

type envelope struct {
	ID      *int64 `json:"id"`
	Session string `json:"sessionId"`
	Method  string `json:"method"`
	Params  field  `json:"params"`
	Result  field  `json:"result"`
}

func identifiers(e *contract.CDPLogEntry, b []byte) {
	var ids struct {
		Frame  string `json:"frameId"`
		Loader string `json:"loaderId"`
	}
	if json.Unmarshal(b, &ids) == nil {
		if ids.Frame != "" {
			e.FrameID = ids.Frame
		}
		if ids.Loader != "" {
			e.LoaderID = ids.Loader
		}
	}
}

// cookieMethods carry cookie values in their parameters or results. The CDP
// log keeps the method and timing of these commands but never the values.
var cookieMethods = map[string]bool{
	"Network.setCookie": true, "Network.setCookies": true, "Storage.setCookies": true,
	"Network.getCookies": true, "Network.getAllCookies": true, "Storage.getCookies": true,
}

// The CDP log keeps every command's method, target and timing. Its parameters
// and result are kept only for the commands listed below, which carry no page
// content; every other command's parameters and result are replaced with
// their size and the protocol ids they hold (see notLogged). A command that
// is not listed, a new or rarely used one among them, is therefore never
// logged with its content.

// loggedParams are the commands whose parameters are kept, after the member
// rules below: header values that are credentials, the members in
// textMembers, and the query, fragment and user info of URLs are removed.
var loggedParams = setOf(
	"Browser.getVersion", "Browser.close", "Browser.getWindowForTarget", "Browser.getWindowBounds", "Browser.setWindowBounds",
	"Browser.setDownloadBehavior", "Browser.cancelDownload",
	"Target.setAutoAttach", "Target.autoAttachRelated", "Target.setDiscoverTargets", "Target.createTarget", "Target.attachToTarget",
	"Target.attachToBrowserTarget", "Target.detachFromTarget", "Target.closeTarget", "Target.activateTarget", "Target.getTargets",
	"Target.getTargetInfo", "Target.createBrowserContext", "Target.disposeBrowserContext", "Target.getBrowserContexts",
	"Page.enable", "Page.disable", "Page.navigate", "Page.reload", "Page.stopLoading", "Page.bringToFront", "Page.close",
	"Page.getFrameTree", "Page.getResourceTree", "Page.getNavigationHistory", "Page.resetNavigationHistory", "Page.getLayoutMetrics",
	"Page.setLifecycleEventsEnabled", "Page.createIsolatedWorld", "Page.setBypassCSP", "Page.setInterceptFileChooserDialog",
	"Page.setDownloadBehavior", "Page.startScreencast", "Page.stopScreencast", "Page.screencastFrameAck", "Page.captureScreenshot",
	"Page.captureSnapshot", "Page.printToPDF", "Page.getResourceContent", "Page.handleJavaScriptDialog", "Page.setWebLifecycleState",
	"Runtime.enable", "Runtime.disable", "Runtime.runIfWaitingForDebugger", "Runtime.evaluate", "Runtime.callFunctionOn",
	"Runtime.awaitPromise", "Runtime.getProperties", "Runtime.releaseObject", "Runtime.releaseObjectGroup", "Runtime.addBinding",
	"Runtime.removeBinding", "Runtime.discardConsoleEntries", "Runtime.setAsyncCallStackDepth", "Runtime.getIsolateId", "Runtime.getHeapUsage",
	"DOM.enable", "DOM.disable", "DOM.getDocument", "DOM.getFlattenedDocument", "DOM.querySelector", "DOM.querySelectorAll",
	"DOM.describeNode", "DOM.resolveNode", "DOM.requestNode", "DOM.getBoxModel", "DOM.getContentQuads", "DOM.scrollIntoViewIfNeeded",
	"DOM.focus", "DOM.getFrameOwner", "DOM.pushNodesByBackendIdsToFrontend", "DOM.getNodeForLocation", "DOM.getOuterHTML", "DOM.getAttributes",
	"DOMSnapshot.captureSnapshot",
	"Input.dispatchMouseEvent", "Input.dispatchTouchEvent", "Input.dispatchKeyEvent", "Input.insertText", "Input.imeSetComposition",
	"Input.dispatchDragEvent", "Input.setIgnoreInputEvents", "Input.setInterceptDrags", "Input.synthesizeScrollGesture", "Input.synthesizeTapGesture",
	"Network.enable", "Network.disable", "Network.setCacheDisabled", "Network.setBypassServiceWorker", "Network.emulateNetworkConditions",
	"Network.setUserAgentOverride", "Network.clearBrowserCache", "Network.clearBrowserCookies", "Network.setExtraHTTPHeaders",
	"Network.getResponseBody", "Network.getRequestPostData", "Network.getResponseBodyForInterception", "Network.setBlockedURLs",
	"Network.setRequestInterception", "Network.continueInterceptedRequest", "Network.setAttachDebugStack",
	"Fetch.enable", "Fetch.disable", "Fetch.continueRequest", "Fetch.fulfillRequest", "Fetch.failRequest", "Fetch.continueResponse",
	"Fetch.continueWithAuth", "Fetch.getResponseBody", "Fetch.takeResponseBodyAsStream", "IO.read", "IO.close",
	"Emulation.setDeviceMetricsOverride", "Emulation.clearDeviceMetricsOverride", "Emulation.setTouchEmulationEnabled",
	"Emulation.setEmitTouchEventsForMouse", "Emulation.setUserAgentOverride", "Emulation.setLocaleOverride", "Emulation.setTimezoneOverride",
	"Emulation.setEmulatedMedia", "Emulation.setScriptExecutionDisabled", "Emulation.setFocusEmulationEnabled",
	"Emulation.setDefaultBackgroundColorOverride", "Emulation.setCPUThrottlingRate", "Emulation.setEmulatedVisionDeficiency",
	"Emulation.setHardwareConcurrencyOverride", "Emulation.setAutoDarkModeOverride",
	"Accessibility.enable", "Accessibility.disable", "Accessibility.getFullAXTree", "Accessibility.getPartialAXTree",
	"Log.enable", "Log.disable", "Performance.enable", "Performance.disable", "Performance.getMetrics",
	"Security.enable", "Security.disable", "Security.setIgnoreCertificateErrors", "ServiceWorker.enable", "ServiceWorker.disable",
	"Inspector.enable", "Inspector.disable", "CSS.enable", "CSS.disable", "Overlay.enable", "Overlay.disable", "Animation.enable",
	"Debugger.enable", "Debugger.disable", "Debugger.setAsyncCallStackDepth", "Debugger.setSkipAllPauses", "Debugger.setPauseOnExceptions",
	"Debugger.pause", "Debugger.resume", "Tracing.start", "Tracing.end", "Storage.getUsageAndQuota", "Storage.clearDataForOrigin",
	"SystemInfo.getInfo", "Schema.getDomains", "HeadlessExperimental.enable", "HeadlessExperimental.disable",
)

// loggedResults are the commands whose results are kept: they hold protocol
// ids, numbers and status, never page content, titles or URLs. An empty
// result ({}) is kept for every command.
var loggedResults = setOf(
	"Browser.getVersion", "Browser.getWindowForTarget", "Browser.getWindowBounds",
	"Target.createTarget", "Target.attachToTarget", "Target.attachToBrowserTarget", "Target.createBrowserContext",
	"Target.getBrowserContexts", "Target.closeTarget",
	"Page.navigate", "Page.reload", "Page.createIsolatedWorld", "Page.addScriptToEvaluateOnNewDocument", "Page.getLayoutMetrics",
	"DOM.querySelector", "DOM.querySelectorAll", "DOM.requestNode", "DOM.pushNodesByBackendIdsToFrontend", "DOM.getBoxModel",
	"DOM.getContentQuads", "DOM.getNodeForLocation", "DOM.getFrameOwner",
	"Runtime.getIsolateId", "Runtime.getHeapUsage", "Performance.getMetrics", "Debugger.enable",
	"Fetch.takeResponseBodyAsStream", "Storage.getUsageAndQuota", "Schema.getDomains",
)

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// headerMethods carry HTTP headers, among them Cookie and Set-Cookie, in their
// parameters; those header values are not logged.
var headerMethods = setOf("Network.setExtraHTTPHeaders", "Fetch.continueRequest", "Fetch.fulfillRequest",
	"Fetch.continueResponse", "Network.continueInterceptedRequest")

// textMembers are the parameters of logged commands that carry what a client
// types, sends as a body or credential, or runs as script, by method. The CDP
// log replaces their values.
var textMembers = map[string][]string{
	"Input.insertText":                   {"text"},
	"Input.imeSetComposition":            {"text"},
	"Input.dispatchKeyEvent":             {"text", "unmodifiedText", "key", "code", "keyIdentifier", "windowsVirtualKeyCode", "nativeVirtualKeyCode"},
	"Input.dispatchDragEvent":            {"data"},
	"Runtime.evaluate":                   {"expression"},
	"Runtime.callFunctionOn":             {"functionDeclaration", "arguments"},
	"Page.handleJavaScriptDialog":        {"promptText"},
	"Fetch.fulfillRequest":               {"body"},
	"Fetch.continueRequest":              {"postData"},
	"Fetch.continueWithAuth":             {"authChallengeResponse"},
	"Network.continueInterceptedRequest": {"rawResponse", "postData", "authChallengeResponse"},
}

// urlMembers are parameters that hold a URL. Their query, fragment and user
// info are not logged.
var urlMembers = []string{"url", "referrer"}

// idMembers are protocol ids: they name a request, frame, node or object and
// never carry content, so the log keeps them when it leaves out the rest of a
// command's parameters or result.
var idMembers = []string{"requestId", "interceptionId", "frameId", "loaderId", "nodeId", "backendNodeId", "objectId",
	"executionContextId", "targetId", "sessionId", "browserContextId", "scriptId", "callFrameId", "handle", "streamId", "identifier"}

// notLogged stands in for parameters or a result that the log leaves out: it
// keeps their size and the protocol ids among their top-level members.
func notLogged(b []byte) []byte {
	out := map[string]json.RawMessage{"redacted": json.RawMessage(`"not logged"`)}
	out["bytes"], _ = json.Marshal(len(b))
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) == nil {
		for _, k := range idMembers {
			v, ok := m[k]
			if !ok {
				continue
			}
			var n json.Number
			var s string
			if json.Unmarshal(v, &n) == nil || (json.Unmarshal(v, &s) == nil && len(s) <= 128 && !strings.ContainsAny(s, " \t\n")) {
				out[k] = v
			}
		}
	}
	r, err := json.Marshal(out)
	if err != nil {
		return redactedContent
	}
	return r
}

// scrubURL removes a URL's query, fragment and user info; the log keeps the
// rest. A URL whose content is its body (data:, javascript:) is not logged.
func scrubURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "[redacted]"
	}
	if u.Opaque != "" {
		if strings.EqualFold(u.Scheme, "about") {
			return s
		}
		return u.Scheme + ":[redacted]"
	}
	cut := u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#")
	if !cut && u.User == nil {
		return s
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	if cut {
		return u.String() + "?[redacted]"
	}
	return u.String()
}

// scrubURLs applies scrubURL to the URL members of params, an object, and
// reports whether any changed.
func scrubURLs(params []byte) ([]byte, bool) {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		return nil, false
	}
	changed := false
	for _, k := range urlMembers {
		var s string
		if raw, ok := p[k]; ok && json.Unmarshal(raw, &s) == nil {
			if c := scrubURL(s); c != s {
				p[k], _ = json.Marshal(c)
				changed = true
			}
		}
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(p)
	if err != nil {
		return redactedContent, true
	}
	return out, true
}

// loggableParams returns the parameters of a logged command as the log keeps
// them, and whether they differ from params.
func loggableParams(method string, params []byte) ([]byte, bool) {
	out, changed := params, false
	if headerMethods[method] {
		if p, ok := redactHeaders(out); ok {
			out, changed = p, true
		}
	}
	if members := textMembers[method]; members != nil {
		if p, ok := redactMembers(out, members); ok {
			out, changed = p, true
		}
	}
	if p, ok := scrubURLs(out); ok {
		out, changed = p, true
	}
	return out, changed
}

// wrappedMethods carry another CDP command, of any method, as a string; their
// parameters are never logged.
var wrappedMethods = map[string]bool{"Target.sendMessageToTarget": true}

var (
	redactedCookies = []byte(`{"redacted":"cookie values are not logged"}`)
	redactedContent = []byte(`{"redacted":"page content is not logged"}`)
	redactedValue   = []byte(`"[redacted]"`)
)

// cookieValues are the cookie values a session's clients wrote with, or read
// from, the cookie methods. A later command or reply that contains one has its
// parameters or result left out of the log. Values shorter than
// minCookieValue are not tracked: they would match unrelated text.
type cookieValues struct {
	mu   sync.Mutex
	vals [][]byte
}

const (
	minCookieValue  = 6
	maxCookieValues = 2048
)

func (v *cookieValues) add(s string) {
	if len(s) < minCookieValue {
		return
	}
	forms := [][]byte{[]byte(s)}
	if q, err := json.Marshal(s); err == nil && string(q[1:len(q)-1]) != s {
		// The value as it appears inside a JSON string.
		forms = append(forms, q[1:len(q)-1])
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, f := range forms {
		known := false
		for _, have := range v.vals {
			if bytes.Equal(have, f) {
				known = true
				break
			}
		}
		if known {
			continue
		}
		if len(v.vals) >= maxCookieValues {
			v.vals = v.vals[1:]
		}
		v.vals = append(v.vals, f)
	}
}

func (v *cookieValues) in(b []byte) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, have := range v.vals {
		if bytes.Contains(b, have) {
			return true
		}
	}
	return false
}

// learn records the cookie values in a cookie method's parameters or result:
// {"value": ...} (Network.setCookie) or {"cookies": [{"value": ...}]}.
func (v *cookieValues) learn(b []byte) {
	var one struct {
		Value   *string `json:"value"`
		Cookies []struct {
			Value string `json:"value"`
		} `json:"cookies"`
	}
	if json.Unmarshal(b, &one) != nil {
		return
	}
	if one.Value != nil {
		v.add(*one.Value)
	}
	for _, c := range one.Cookies {
		v.add(c.Value)
	}
}

// secretHeader reports whether a header's value is a credential: Cookie,
// Set-Cookie, Authorization and Proxy-Authorization are never logged.
func secretHeader(name string) bool {
	for _, h := range []string{"cookie", "set-cookie", "authorization", "proxy-authorization"} {
		if strings.EqualFold(name, h) {
			return true
		}
	}
	return false
}

// redactMembers replaces the values of the named members of params, an
// object, and reports whether any was present.
func redactMembers(params []byte, members []string) ([]byte, bool) {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		return nil, false
	}
	changed := false
	for _, k := range members {
		if _, ok := p[k]; ok {
			p[k] = redactedValue
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(p)
	if err != nil {
		return redactedContent, true
	}
	return out, true
}

// redactHeaders replaces the values of Cookie, Set-Cookie, Authorization and
// Proxy-Authorization headers in
// headers (an object) and responseHeaders (a list of name/value pairs), and
// binaryResponseHeaders, which cannot be inspected. It reports whether
// anything changed.
func redactHeaders(params []byte) ([]byte, bool) {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		return nil, false
	}
	changed := false
	for _, k := range []string{"headers", "responseHeaders"} {
		raw, ok := p[k]
		if !ok {
			continue
		}
		var obj map[string]json.RawMessage
		var list []map[string]json.RawMessage
		switch {
		case json.Unmarshal(raw, &obj) == nil:
			for name := range obj {
				if secretHeader(name) {
					obj[name] = redactedValue
					changed = true
				}
			}
			p[k], _ = json.Marshal(obj)
		case json.Unmarshal(raw, &list) == nil:
			for _, h := range list {
				var name string
				if json.Unmarshal(h["name"], &name) != nil || secretHeader(name) {
					h["value"] = redactedValue
					changed = true
				}
			}
			p[k], _ = json.Marshal(list)
		default:
			p[k] = redactedValue
			changed = true
		}
	}
	if _, ok := p["binaryResponseHeaders"]; ok {
		p["binaryResponseHeaders"] = redactedValue
		changed = true
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(p)
	if err != nil {
		return redactedCookies, true
	}
	return out, true
}

// redact replaces members of a raw CDP frame with the redaction marker and
// returns the new frame.
func (j *journal) redact(raw []byte, members ...string) []byte {
	return j.rewrite(raw, redactedCookies, members...)
}

// rewrite sets members of a raw CDP frame that are present to value and
// returns the new frame. It charges or refunds the size change to the queue's
// budget, which was charged for the original frame.
func (j *journal) rewrite(raw, value []byte, members ...string) []byte {
	var m map[string]json.RawMessage
	out := redactedCookies
	if json.Unmarshal(raw, &m) == nil {
		for _, member := range members {
			if _, ok := m[member]; ok {
				m[member] = value
			}
		}
		if b, err := json.Marshal(m); err == nil {
			out = b
		}
	}
	j.queue.bytes.Add(int64(len(out) - len(raw)))
	return out
}

// dropResult replaces a reply's result with notLogged; an empty result is
// kept. It returns the new frame and result.
func (j *journal) dropResult(raw, result []byte) ([]byte, []byte) {
	if result == nil || bytes.Equal(bytes.TrimSpace(result), []byte("{}")) {
		return raw, result
	}
	marker := notLogged(result)
	return j.rewrite(raw, marker, "result"), marker
}

// dropErrorData replaces the data of an error reply, which can echo what the
// command sent, with the redaction marker; the code and message are kept.
func (j *journal) dropErrorData(raw []byte) []byte {
	var m struct {
		Error *struct {
			Data json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Error == nil || m.Error.Data == nil {
		return raw
	}
	var em map[string]json.RawMessage
	var whole map[string]json.RawMessage
	if json.Unmarshal(raw, &whole) != nil || json.Unmarshal(whole["error"], &em) != nil {
		return j.rewrite(raw, redactedValue, "error")
	}
	em["data"] = redactedValue
	b, err := json.Marshal(em)
	if err != nil {
		return j.rewrite(raw, redactedValue, "error")
	}
	return j.rewrite(raw, b, "error")
}

func (j *journal) run() {
	defer close(j.done)
	pending := make(map[commandID]contract.CDPLogEntry)
	pages := make(map[string]int)
	for m := range j.in {
		var msg envelope
		secret := false
		for _, s := range j.secrets {
			if bytes.Contains(m.data, s) {
				secret = true
				break
			}
		}
		if secret || json.Unmarshal(m.data, &msg) != nil {
			m.Abort()
			continue
		}
		page := 0
		key := msg.Session
		if key == "" {
			key = j.target
		}
		if key != "" {
			page = pages[key]
			if page == 0 {
				if len(pages) >= 8192 {
					m.Abort()
					j.queue.dropped.Add(1)
					continue
				}
				page = len(pages) + 1
				pages[key] = page
			}
		}
		if msg.ID == nil {
			m.Abort()
			continue
		}
		id := commandID{msg.Session, *msg.ID}
		e, found := pending[id]
		if m.client && msg.Method != "" {
			if found {
				j.queue.push(e)
			} else if len(pending) >= 1024 {
				m.Abort()
				j.queue.dropped.Add(1)
				continue
			}
			e = contract.CDPLogEntry{SessionID: j.session, Method: msg.Method, PageID: page,
				RequestAt: m.at, RequestParams: msg.Params, RequestRaw: m.data}
			identifiers(&e, msg.Params)
			switch {
			case cookieMethods[msg.Method]:
				j.cookies.learn(msg.Params)
				e.RequestRaw, e.RequestParams = j.redact(m.data, "params"), redactedCookies
			case wrappedMethods[msg.Method]:
				e.RequestRaw, e.RequestParams = j.redact(m.data, "params"), redactedCookies
			case len(msg.Params) == 0:
			case !loggedParams[msg.Method]:
				p := notLogged(msg.Params)
				e.RequestRaw, e.RequestParams = j.rewrite(m.data, p, "params"), p
			default:
				if p, ok := loggableParams(msg.Method, msg.Params); ok {
					e.RequestRaw, e.RequestParams = j.rewrite(m.data, p, "params"), p
				}
			}
			if j.cookies.in(e.RequestRaw) {
				e.RequestRaw, e.RequestParams = j.redact(e.RequestRaw, "params"), redactedCookies
			}
			pending[id] = e
		} else if !m.client && found {
			delete(pending, id)
			e.ResponseAt, e.ResponseRaw, e.ResponseResult = m.at, m.data, msg.Result
			identifiers(&e, msg.Result)
			if cookieMethods[e.Method] {
				j.cookies.learn(msg.Result)
			}
			if cookieMethods[e.Method] || j.cookies.in(m.data) {
				e.ResponseRaw = j.redact(m.data, "result", "error")
				e.ResponseResult = redactedCookies
			} else {
				if !loggedResults[e.Method] {
					e.ResponseRaw, e.ResponseResult = j.dropResult(m.data, msg.Result)
				}
				e.ResponseRaw = j.dropErrorData(e.ResponseRaw)
			}
			j.queue.push(e)
		} else {
			m.Abort()
		}
	}
	for _, e := range pending {
		j.queue.push(e)
	}
}
