// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/privacy"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Safe-action limits of the CDP side.
const (
	safeTicketTTL     = 30 * time.Second // how long an approval waits for its browser-stage pause
	safeDetailWait    = 600 * time.Millisecond
	safeShotWait      = 2 * time.Second
	safeShotMaxBytes  = 1 << 20
	safeReportQueue   = 512
	safeSealWait      = 5 * time.Second  // how long a checkpoint seal waits for approved requests to reach the browser and records to be stored
	safeReleaseWait   = 10 * time.Second // how long a Fetch continue or fail may take before the request counts as gone
	safeSeenTTL       = 5 * time.Second  // how recent a click or submit must be to name a held request's element
	safeResponseTTL   = 2 * time.Minute  // how long an approved request's response is awaited
	safeResponseMax   = 4 << 20          // the most response body read for a receipt
	safeCompressedMax = 32 << 10         // the most gzip or deflate bytes read for one (decoded, at most about 33 MB)
	safeBinding       = "__openbaseSafeSeen"
	safeFieldsBinding = "__openbaseSafeFields"
	safeWorld         = "openbase-safe"
)

// safeHold is safe-action mode at the CDP Fetch interceptor
// (docs/safe-actions.md). The hold state machine is safeaction.Book; this
// side classifies paused requests, releases them with Fetch commands,
// adds page details, reports records and serves the agent endpoints.
type safeHold struct {
	// policy is the compiled policy: the session's at the start, a fork's
	// from its rebind (adopt).
	policy  atomic.Pointer[safeaction.Policy]
	book    *safeaction.Book
	st      *state
	n       *navigator
	ctx     context.Context
	now     func() time.Time
	mu      sync.Mutex // guards n, tickets, awaiting and seen
	tickets map[string][]ticket
	// awaiting maps an approved request's paused session and request ID
	// to its action, until its response arrives (docs/receipts.md).
	awaiting map[string]awaited
	// payments holds an x402 approval's payment until its release reads
	// it, and paid the payment for each retried request (x402.go).
	payments map[string]string
	paid     map[string]paidTicket
	// passed marks a 402 an x402 hold let through (rejected, timed out
	// or refused at once), for the other interception stage's pause of
	// the same response (x402.go).
	passed map[string]time.Time
	seen   map[string]seenEvent // the last click or submit per CDP session
	// watcher is the click watcher's own CDP connection (nil when it could
	// not connect or was lost) and watched maps its sessions to the
	// interceptor's. A page can flood a connection that enables Runtime
	// (a huge console message); losing this one loses element labels only.
	watcher *cdpMux
	watched map[string]string
	// fields keeps each watched page's field reports, which mask its hold
	// screenshots.
	fields  map[string]*pageFields
	reports chan queuedReport
	// overflow keeps the newest report per action while reports is full,
	// so a burst never loses a record (overflowOrder is oldest first), and
	// gen is bumped by reset so a forked sandbox sends none of its parent's.
	overflow      map[string]queuedReport
	overflowOrder []string
	gen           uint64
	// unsent counts this generation's reports not yet stored or refused:
	// queued, overflowed or being sent. A checkpoint waits for it to reach
	// zero, since the snapshot ends the source sandbox and what it had not
	// sent would be lost. seq numbers reports; newest is each action's
	// latest, so a retried older report never lands after a newer one.
	unsent int
	seq    uint64
	newest map[string]uint64
	kick   chan struct{}
	shots  chan struct{}
	// strict is the strict privacy setting: no screenshots are taken.
	strict bool
	// report sends one record to the control plane as the session it
	// belongs to; tests replace it.
	report func(context.Context, identity, contract.ActionReport) error
}

func newSafeHold(ctx context.Context, st *state, cfg *contract.SafeActions) (*safeHold, error) {
	p, err := safeaction.Compile(cfg)
	if err != nil || p == nil {
		return nil, err
	}
	h := &safeHold{st: st, ctx: ctx, now: time.Now, tickets: map[string][]ticket{}, awaiting: map[string]awaited{}, payments: map[string]string{}, paid: map[string]paidTicket{}, passed: map[string]time.Time{}, seen: map[string]seenEvent{}, watched: map[string]string{}, fields: map[string]*pageFields{},
		reports: make(chan queuedReport, safeReportQueue), overflow: map[string]queuedReport{}, newest: map[string]uint64{}, kick: make(chan struct{}, 1), shots: make(chan struct{}, 2)}
	h.policy.Store(p)
	h.book = safeaction.NewBook(p, func() time.Time { return h.now() }, h.enqueue)
	h.report = h.post
	return h, nil
}

// errForkPolicy marks a fork's policy that the restored browser cannot
// enforce: the rebind is refused (409) and the fork does not start.
var errForkPolicy = errors.New("the restored browser cannot enforce the fork's safe-action policy")

// adopt makes cfg the policy of a forked agent (a memory-snapshot restore of
// another session's sandbox), at its rebind: the source's own policy with
// the project's current minimum, which may hold more than the source did.
// It is refused (errForkPolicy) when the browser cannot enforce it: a
// sandbox checkpointed without holds has no interceptor to hold with (h is
// nil), and one whose interceptor pauses only PausedTypes cannot hold a GET.
// A policy that holds nothing is refused too: the source held, and the
// fork does not silently drop that. Screenshots stay as the start set them,
// since the page watchers that mask them were set up then.
func (h *safeHold) adopt(cfg *contract.SafeActions) error {
	p, err := safeaction.Compile(cfg)
	if err != nil {
		return err
	}
	switch {
	case h == nil && p == nil:
		return nil
	case h == nil:
		return fmt.Errorf("%w: it was checkpointed without safe-action holds, so a fork of it cannot hold requests", errForkPolicy)
	case p == nil:
		return fmt.Errorf("%w: it was checkpointed with safe-action holds, and a fork keeps them", errForkPolicy)
	}
	old := h.policy.Load()
	if p.HoldsSafeMethods() && !old.HoldsSafeMethods() && !h.pausesAll() {
		return fmt.Errorf("%w: the policy holds GET, HEAD or OPTIONS requests, which its interceptor, set up at the start, does not pause", errForkPolicy)
	}
	p.Screenshots = old.Screenshots
	h.policy.Store(p)
	h.book.SetPolicy(p)
	return nil
}

// pausesAll reports whether the interceptor pauses every request, whatever
// the hold policy (a navigation policy with URL rules, or a resource map).
func (h *safeHold) pausesAll() bool {
	n := h.nav()
	return n != nil && (n.policy.URLRules() || n.pin.serving())
}

// bind connects the hold to the interceptor that pauses its requests.
func (h *safeHold) bind(n *navigator) {
	if h != nil {
		h.mu.Lock()
		h.n = n
		h.mu.Unlock()
	}
}

// connectWatcher opens the click watcher's connection. Failing, or losing
// it later, costs only element labels.
func (h *safeHold) connectWatcher(ctx context.Context, cdpEndpoint string) {
	if h == nil {
		return
	}
	conn, err := wsrelay.Dial(ctx, cdpEndpoint, "", nil)
	if err != nil {
		h.st.log.Warn("safe-action click watcher could not connect; held requests get no element label")
		return
	}
	conn.SetReadLimit(64 << 20)
	m := &cdpMux{conn: conn, pending: map[int]chan cdpReply{}}
	m.events = func(session, method string, params json.RawMessage) {
		var v struct{ Name, Payload string }
		if method != "Runtime.bindingCalled" || json.Unmarshal(params, &v) != nil {
			return
		}
		h.mu.Lock()
		target := h.watched[session]
		h.mu.Unlock()
		if target == "" {
			return
		}
		switch v.Name {
		case safeBinding:
			h.saw(target, v.Payload)
		case safeFieldsBinding:
			if p, f, ok := h.fieldReport(target, v.Payload); ok {
				scanReporter(m, session, safeWorld, &p.scan, f)
			}
		}
	}
	h.mu.Lock()
	h.watcher = m
	h.mu.Unlock()
	go func() {
		err := m.read(ctx)
		_ = conn.CloseNow()
		h.mu.Lock()
		h.watcher = nil
		h.mu.Unlock()
		if ctx.Err() == nil {
			h.st.log.Warn("safe-action click watcher connection lost; held requests get no element label", "error_type", fmt.Sprintf("%T", err))
		}
	}()
}

func (h *safeHold) nav() *navigator {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// cdpRelease ends one request paused at a Fetch request stage.
type cdpRelease struct {
	h       *safeHold
	session string
	v       pausedRequest
	key     string
	id      string // the action's, set by Bind before the book stores it
}

// Bind is called by the book with the action's ID before it is stored.
func (r *cdpRelease) Bind(id string) { r.id = id }

func (r *cdpRelease) Continue() error {
	if r.session != "" {
		// The browser session pauses the same request once more; the
		// ticket lets it through there.
		r.h.addTicket(r.key, r.id)
	}
	n := r.h.nav()
	ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
	defer cancel()
	r.h.await(r.session, r.v.RequestID, r.id)
	return n.proceed(ctx, r.session, r.v, true)
}

func (r *cdpRelease) Fail() error {
	n := r.h.nav()
	ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
	defer cancel()
	if r.v.ResourceType == "Document" {
		// A failed page load shows Chromium's error page, which says
		// nothing of why; this page does, and nothing reaches the site.
		return n.mux.call(ctx, r.session, "Fetch.fulfillRequest", blockedPage(r.v), nil)
	}
	return n.mux.call(ctx, r.session, "Fetch.failRequest", map[string]any{"requestId": r.v.RequestID, "errorReason": "BlockedByClient"}, nil)
}

// blockedPage answers a refused page or frame load (safeaction.BlockedPage).
func blockedPage(v pausedRequest) map[string]any {
	return safeaction.BlockedPage(v.RequestID, v.Request.Method, v.Request.URL)
}

// ticketKey identifies one request across its target-stage and
// browser-stage pauses, which carry different interception IDs.
func ticketKey(v pausedRequest) string {
	sum := sha256.Sum256(requestBody(v))
	return v.FrameID + "\x00" + strings.ToUpper(v.Request.Method) + "\x00" + v.Request.URL + "\x00" + hex.EncodeToString(sum[:8])
}

// ticket is one approval made at a target's own stage, for the browser
// stage's pause of the same request.
type ticket struct {
	at     time.Time
	action string
}

// useTicket consumes one approval of key made at a target's own stage and
// returns the action it approved.
func (h *safeHold) useTicket(key string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	list := h.tickets[key]
	for len(list) > 0 && now.Sub(list[0].at) > safeTicketTTL {
		list = list[1:]
	}
	if len(list) == 0 {
		delete(h.tickets, key)
		return "", false
	}
	t := list[0]
	if list = list[1:]; len(list) == 0 {
		delete(h.tickets, key)
	} else {
		h.tickets[key] = list
	}
	return t.action, true
}

func (h *safeHold) addTicket(key, action string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.tickets) > safeaction.RecordLimit {
		now := h.now()
		for k, list := range h.tickets {
			if now.Sub(list[len(list)-1].at) > safeTicketTTL {
				delete(h.tickets, k)
			}
		}
	}
	h.tickets[key] = append(h.tickets[key], ticket{at: h.now(), action: action})
}

// awaited is an approved request whose response a receipt needs.
type awaited struct {
	action string
	at     time.Time
	x402   bool // a paid x402 retry: its response carries the settlement
}

// await asks for the response of a request released at session (each
// stage that continues an approved request asks for it; the first
// response counts).
func (h *safeHold) await(session, requestID, action string) {
	h.awaitAs(session, requestID, action, false)
}

func (h *safeHold) awaitAs(session, requestID, action string, x402 bool) {
	if action == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if len(h.awaiting) > safeaction.RecordLimit {
		for k, a := range h.awaiting {
			if now.Sub(a.at) > safeResponseTTL {
				delete(h.awaiting, k)
			}
		}
	}
	h.awaiting[session+"\x00"+requestID] = awaited{action: action, at: now, x402: x402}
}

// responded reads the response of an approved request at its
// response-stage pause, before it continues: the status, the Location, the
// body (when readable says it is small enough; not for redirects) and the order ID in it,
// and adds them to the action (safeaction.Book.Complete). Any other
// response is left alone. It reports whether the response was awaited.
func (h *safeHold) responded(session string, v pausedRequest) bool {
	key := session + "\x00" + v.RequestID
	h.mu.Lock()
	a, ok := h.awaiting[key]
	delete(h.awaiting, key)
	h.mu.Unlock()
	if !ok {
		return false
	}
	if v.ResponseErrorReason != "" || v.ResponseStatusCode < 100 || v.ResponseStatusCode > 599 {
		return true
	}
	var location, ctype, encoding, settlement string
	size := -1
	for _, x := range v.ResponseHeaders {
		switch strings.ToLower(x.Name) {
		case "location":
			location = x.Value
		case "content-type":
			ctype = x.Value
		case "content-encoding":
			encoding = strings.ToLower(strings.TrimSpace(x.Value))
		case "content-length":
			if n, err := strconv.Atoi(strings.TrimSpace(x.Value)); err == nil {
				size = n
			}
		case "payment-response", "x-payment-response":
			settlement = x.Value
		}
	}
	var body []byte
	read := false
	redirect := v.ResponseStatusCode >= 300 && v.ResponseStatusCode < 400
	if !redirect && readable(size, encoding) {
		n := h.nav()
		ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
		var out struct {
			Body          string
			Base64Encoded bool
		}
		if n.mux.call(ctx, session, "Fetch.getResponseBody", map[string]any{"requestId": v.RequestID}, &out) == nil && len(out.Body) <= safeResponseMax*2 {
			b := []byte(out.Body)
			var err error
			if out.Base64Encoded {
				b, err = base64.StdEncoding.DecodeString(out.Body)
			}
			if err == nil && len(b) <= safeResponseMax {
				body, read = b, true
			}
		}
		cancel()
	}
	c := contract.ActionCompletion{At: h.now(), Status: v.ResponseStatusCode, ResponseDigest: receipt.ResponseDigest(v.ResponseStatusCode, location, body), BodyRead: read}
	if redirect || read {
		c.OrderID, c.OrderIDSource = receipt.OrderID(ctype, location, body)
		c.OrderID = receipt.Text(c.OrderID, 64)
	}
	if a.x402 {
		c.Settlement = safeaction.X402Settlement(settlement)
	}
	h.book.Complete(a.action, c)
	return true
}

// readable reports whether a response body is small enough to read for
// its receipt before it is read: the browser hands over the decoded body
// in one message, and one past the connection's read limit would end the
// session. The size must be declared (Content-Length) and at most
// safeResponseMax; a compressed body only as gzip or deflate, whose
// decoded size is at most about 1,032 times the encoded one, with at most
// safeCompressedMax encoded bytes. Any other body is not read: its
// receipt has no order ID from the page text and says bodyRead false.
func readable(size int, encoding string) bool {
	switch encoding {
	case "", "identity":
		return size >= 0 && size <= safeResponseMax
	case "gzip", "x-gzip", "deflate":
		return size >= 0 && size <= safeCompressedMax
	}
	return false
}

// intercept classifies one request-stage pause. It reports whether it took
// the request (held or failed it); false sends it on.
func (h *safeHold) intercept(session string, v pausedRequest) bool {
	if h.payRetry(session, v) {
		return true
	}
	p := h.policy.Load()
	verdict, rule, warnings := p.ClassifyRequest(v.Request.Method, v.Request.URL, v.Request.Headers)
	if verdict == safeaction.Allow {
		return false
	}
	key := ticketKey(v)
	if session == "" {
		if action, ok := h.useTicket(key); ok {
			// Approved at the target's own stage; this is the same request
			// reaching the browser session's backstop.
			n := h.nav()
			h.await(session, v.RequestID, action)
			_ = n.proceed(n.ctx, session, v, true)
			return true
		}
	}
	raw := requestBody(v)
	var txn *contract.ActionTransaction
	if p.Mandates && verdict == safeaction.Hold {
		// Only a payment read from structured data can be approved by a
		// mandate (docs/mandates.md); a payment-like request without one
		// says so and waits for a person.
		var warn string
		if txn, warn = safeaction.Transaction(v.Request.Method, v.Request.URL, v.Request.Headers, raw); warn != "" {
			warnings = append(warnings, warn)
		}
	}
	act := safeaction.Record(safeaction.Request{SessionID: h.st.who().ID, Method: v.Request.Method, URL: v.Request.URL, ResourceType: v.ResourceType,
		Headers: v.Request.Headers, HasPostData: v.Request.HasPostData, Body: raw}, rule, warnings)
	act.Transaction, act.Describing = txn, true
	rec := h.book.Hold(act,
		verdict, session, &cdpRelease{h: h, session: session, v: v, key: key})
	if rec.Status == contract.ActionPending {
		go h.details(rec.ID, session, v.FrameID)
	}
	return true
}

// details adds what the page can tell about a held request: the focused
// element, frame and page URLs and a screenshot, each bounded in time.
func (h *safeHold) details(id, session, frame string) {
	n := h.nav()
	page := n.pageSession(session)
	var element, frameURL, pageURL string
	var shot []byte
	var wg sync.WaitGroup
	if session != "" && page != "" {
		// A held navigation suspends every command Chromium routes to the
		// frame's renderer until it ends, so the click or submit the
		// watcher saw just before is the only description of a form post;
		// the page URL comes from the browser process.
		seen, recent := h.lastSeen(session)
		wg.Add(2)
		go func() {
			defer wg.Done()
			if recent {
				element = seen.Element
			} else {
				element = h.element(n, session, frame)
			}
		}()
		go func() {
			defer wg.Done()
			frameURL, pageURL = h.frames(n, session, page, frame)
			switch {
			case frameURL != "":
			case recent:
				frameURL = seen.URL
			case frame != "" && frame == n.targetOf(session):
				// The frame is the session's own target (a page or an
				// out-of-process iframe): the browser knows its URL.
				frameURL = h.targetURL(n, session)
			}
			if pageURL == "" {
				pageURL = h.targetURL(n, page)
			}
		}()
	}
	if page != "" && h.policy.Load().Screenshots {
		wg.Add(1)
		go func() { defer wg.Done(); shot = h.screenshot(n, page) }()
	}
	wg.Wait()
	h.book.Describe(id, element, frameURL, pageURL, shot)
}

// elementSource describes the focused element without reading any input's
// value (only button labels), from an isolated world the page cannot see.
const safeDescribe = `(e) => { if (!e || !e.tagName) return '';
const tag = e.tagName.toLowerCase(); const type = tag === 'input' ? (e.type || 'text') : '';
const label = e.getAttribute('aria-label') || (tag === 'input' ? (/^(submit|button|reset)$/.test(type) ? e.value : (e.labels && e.labels[0] ? e.labels[0].innerText : e.name)) : (e.innerText || e.getAttribute('title') || e.name || ''));
const t = String(label || '').trim().replace(/\s+/g, ' ').slice(0, 60);
const kind = tag === 'input' ? 'input[type=' + type + ']' : tag; return kind + (t ? ' "' + t.replace(/"/g, "'") + '"' : ''); }`

const elementSource = `(() => { const e = document.activeElement; if (!e || e === document.body || e === document.documentElement) return ''; return (` + safeDescribe + `)(e); })()`

func (h *safeHold) element(n *navigator, session, frame string) string {
	if frame == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(n.ctx, safeDetailWait)
	defer cancel()
	var world struct{ ExecutionContextID int }
	if err := n.mux.call(ctx, session, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": "openbase-safe", "grantUniveralAccess": false}, &world); err != nil {
		return ""
	}
	var out struct{ Result struct{ Value string } }
	if err := n.mux.call(ctx, session, "Runtime.evaluate", map[string]any{"contextId": world.ExecutionContextID, "expression": elementSource, "returnByValue": true, "silent": true}, &out); err != nil {
		return ""
	}
	return truncate(out.Result.Value, 160)
}

type frameTree struct {
	Frame       struct{ ID, URL string }
	ChildFrames []frameTree
}

func (t frameTree) find(id string) string {
	if t.Frame.ID == id {
		return t.Frame.URL
	}
	for _, c := range t.ChildFrames {
		if u := c.find(id); u != "" {
			return u
		}
	}
	return ""
}

func (h *safeHold) frames(n *navigator, session, page, frame string) (frameURL, pageURL string) {
	ctx, cancel := context.WithTimeout(n.ctx, safeDetailWait)
	defer cancel()
	var own struct{ FrameTree frameTree }
	if err := n.mux.call(ctx, session, "Page.getFrameTree", nil, &own); err == nil {
		frameURL = own.FrameTree.find(frame)
		pageURL = own.FrameTree.Frame.URL
	}
	if page != session {
		var top struct{ FrameTree frameTree }
		if err := n.mux.call(ctx, page, "Page.getFrameTree", nil, &top); err == nil {
			pageURL = top.FrameTree.Frame.URL
		}
	}
	return frameURL, pageURL
}

func (h *safeHold) targetURL(n *navigator, session string) string {
	target := n.targetOf(session)
	if target == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(n.ctx, safeDetailWait)
	defer cancel()
	var info struct{ TargetInfo struct{ URL string } }
	if n.mux.call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": target}, &info) != nil {
		return ""
	}
	return info.TargetInfo.URL
}

// seenEvent is the last click or submit the watcher reported in a session.
type seenEvent struct {
	Element string `json:"e"`
	URL     string `json:"u"`
	at      time.Time
}

// watchSource reports each click and submit from an isolated world the
// page cannot see, before any navigation it starts can suspend the frame.
// It reads button labels only, never input values.
var watchSource = `(() => { const d = ` + safeDescribe + `;
const send = (e) => { try { ` + safeBinding + `(JSON.stringify({e: d(e), u: location.href})); } catch (_) {} };
addEventListener('click', (ev) => { const t = ev.target; send(t && t.closest ? (t.closest('button,a,input,select,summary,label,[role=button],[onclick]') || t) : t); }, true);
addEventListener('submit', (ev) => send(ev.submitter || ev.target), true); })()`

// watch installs the click and submit watcher on a page or frame target,
// before it runs, over the watcher's own connection: bindings reach a
// connection only while Page and Runtime are enabled on it, and Runtime
// also brings every console message, which a page can make larger than a
// connection takes. The interceptor's connection never enables Runtime, so
// a page cannot drop it (and with it the session).
func (h *safeHold) watch(n *navigator, session, target string) {
	h.mu.Lock()
	m := h.watcher
	h.mu.Unlock()
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(n.ctx, 5*time.Second)
	defer cancel()
	var out struct{ SessionID string }
	if err := m.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &out); err != nil || out.SessionID == "" {
		return
	}
	h.mu.Lock()
	h.watched[out.SessionID] = session
	h.mu.Unlock()
	w := out.SessionID
	_ = m.call(ctx, w, "Page.enable", map[string]any{}, nil)
	_ = m.call(ctx, w, "Runtime.enable", map[string]any{}, nil)
	_ = m.call(ctx, w, "Runtime.addBinding", map[string]any{"name": safeBinding, "executionContextName": safeWorld}, nil)
	_ = m.call(ctx, w, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": watchSource, "worldName": safeWorld, "runImmediately": true}, nil)
	if h.policy.Load().Screenshots && !h.strict {
		_ = m.call(ctx, w, "Runtime.addBinding", map[string]any{"name": safeFieldsBinding, "executionContextName": safeWorld}, nil)
		_ = m.call(ctx, w, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": safeFieldsSource, "worldName": safeWorld, "runImmediately": true}, nil)
	}
}

// safeFieldsSource reports the top document's form fields, so a hold
// screenshot can be masked while its navigation suspends the commands
// Chromium routes to the renderer (its bindings still arrive).
var safeFieldsSource = "(()=>{if(window!==top)return;" + fieldsReporter(safeFieldsBinding) + "})()"

// fieldReport keeps a watched page's field report.
func (h *safeHold) fieldReport(session, payload string) (*pageFields, privacy.Fields, bool) {
	f, err := privacy.ParseFields(payload)
	if err != nil {
		return nil, f, false
	}
	h.mu.Lock()
	p := h.fields[session]
	if p == nil {
		p = &pageFields{}
		h.fields[session] = p
	}
	h.mu.Unlock()
	p.report(f)
	return p, f, true
}

// saw keeps the watcher's latest report for session.
func (h *safeHold) saw(session, payload string) {
	var e seenEvent
	if len(payload) > 4096 || json.Unmarshal([]byte(payload), &e) != nil {
		return
	}
	e.Element, e.URL, e.at = truncate(e.Element, 160), truncate(e.URL, 2048), h.now()
	h.mu.Lock()
	h.seen[session] = e
	h.mu.Unlock()
}

func (h *safeHold) lastSeen(session string) (seenEvent, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.seen[session]
	return e, ok && h.now().Sub(e.at) <= safeSeenTTL
}

func (h *safeHold) screenshot(n *navigator, page string) []byte {
	ctx, cancel := context.WithTimeout(n.ctx, safeShotWait)
	defer cancel()
	select {
	case h.shots <- struct{}{}:
		defer func() { <-h.shots }()
	case <-ctx.Done():
		return nil
	}
	if h.strict {
		return nil
	}
	// Form fields are painted over; a screenshot whose fields cannot be
	// measured is not kept.
	params := map[string]any{"format": "jpeg", "quality": 60}
	h.mu.Lock()
	p := h.fields[page]
	h.mu.Unlock()
	var b []byte
	var err error
	if p == nil {
		b, err = maskedScreenshot(ctx, n.mux, page, params)
	} else {
		b, err = reportMaskedScreenshot(ctx, n.mux, page, params, p)
	}
	if err != nil || len(b) > safeShotMaxBytes {
		return nil
	}
	return b
}

// reportMaskedScreenshot takes a viewport screenshot and paints over the
// form fields in the page's reports from just before and just after it,
// waiting for the one after; it returns an error, and no image, when either
// is missing. It sends no command to the renderer, so it works while a held
// navigation suspends them.
func reportMaskedScreenshot(ctx context.Context, m *cdpMux, session string, params map[string]any, p *pageFields) ([]byte, error) {
	ms := func(t time.Time) float64 { return float64(t.UnixNano()) / 1e6 }
	t0 := ms(time.Now())
	var out struct{ Data string }
	if err := m.call(ctx, session, "Page.captureScreenshot", params, &out); err != nil {
		return nil, err
	}
	t1 := ms(time.Now())
	img, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for waited := time.Now(); ; {
		before, next, after := p.around(t0, t1)
		if before == nil {
			return nil, errors.New("no field report before the screenshot")
		}
		if after == nil && time.Since(waited) > time.Second {
			after = next // no scan of the closed shadow roots came
		}
		if after != nil {
			return privacy.Mask(img, after.W, privacy.Between(*before, *after))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// decide makes the one decision a pending action gets (safeaction.Book.Decide).
func (h *safeHold) decide(id string, d contract.ActionDecision) (contract.Action, error) {
	return h.book.Decide(id, d)
}

// detached marks the pending actions of a closed target gone: Chromium
// dropped their interception. One that the browser session pauses again is
// held again as a new action.
func (h *safeHold) detached(session string) {
	if session != "" {
		h.book.Detach(session)
		h.mu.Lock()
		delete(h.seen, session)
		delete(h.fields, session)
		for w, s := range h.watched {
			if s == session {
				delete(h.watched, w)
			}
		}
		h.mu.Unlock()
	}
}

// reset fails every pending request without a report and forgets all
// records: a forked sandbox's records belong to the session it was forked
// from. A seal (the checkpoint's, copied into the fork) is lifted only after
// the rebind and the generation bump, so no hold in between is reported, or
// left pending, as the parent.
func (h *safeHold) reset() { h.resetAs(nil) }

// resetAs is reset that also runs rebind, which moves the agent to its new
// session, in the same step as the generation bump: a report enqueued
// before it goes to the old session (or is dropped as stale), one after it
// to the new one.
func (h *safeHold) resetAs(rebind func()) {
	if h == nil {
		if rebind != nil {
			rebind()
		}
		return
	}
	h.book.Reset()
	h.mu.Lock()
	if rebind != nil {
		rebind()
	}
	h.tickets = map[string][]ticket{}
	h.awaiting = map[string]awaited{}
	h.payments = map[string]string{}
	h.paid = map[string]paidTicket{}
	h.gen++
	h.overflow = map[string]queuedReport{}
	h.overflowOrder = nil
	h.unsent = 0
	h.newest = map[string]uint64{}
	h.mu.Unlock()
	for len(h.reports) > 0 {
		<-h.reports
	}
	h.book.Lift()
}

// queuedReport is a report, the book generation it belongs to and the
// session it is reported as, taken when it is queued: a fork rebound while
// it waits must not post its parent's record as its own.
type queuedReport struct {
	gen uint64
	seq uint64
	to  identity
	r   contract.ActionReport
}

// current reports whether q belongs to the book as it is now.
func (h *safeHold) current(q queuedReport) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return q.gen == h.gen
}

// popOverflow takes the oldest overflowed report.
func (h *safeHold) popOverflow() (queuedReport, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.overflowOrder) == 0 {
		return queuedReport{}, false
	}
	id := h.overflowOrder[0]
	h.overflowOrder = h.overflowOrder[1:]
	q := h.overflow[id]
	delete(h.overflow, id)
	return q, true
}

// next is the next report to send: the queue first, then the overflow.
func (h *safeHold) next(ctx context.Context) (queuedReport, bool) {
	select {
	case q := <-h.reports:
		return q, true
	default:
	}
	if q, ok := h.popOverflow(); ok {
		return q, true
	}
	select {
	case <-ctx.Done():
		return queuedReport{}, false
	case q := <-h.reports:
		return q, true
	case <-h.kick:
		return h.next(ctx)
	}
}

// list returns the records, oldest first, optionally only one status.
func (h *safeHold) list(status string) []contract.Action { return h.book.List(status) }

func (h *safeHold) enqueue(r contract.ActionReport) {
	id := r.Action.ID
	h.mu.Lock()
	h.seq++
	q := queuedReport{gen: h.gen, seq: h.seq, to: h.st.who(), r: r}
	h.newest[id] = q.seq
	h.unsent++
	if _, waiting := h.overflow[id]; !waiting {
		select {
		case h.reports <- q:
			h.mu.Unlock()
			return
		default:
		}
	}
	// Full, or an older report of this action is already waiting (sending
	// this one first would let the older one land last): keep the newest.
	if _, ok := h.overflow[id]; ok {
		h.unsent-- // the report it replaces is not sent
	} else {
		h.overflowOrder = append(h.overflowOrder, id)
	}
	h.overflow[id] = q
	h.capOverflow()
	h.mu.Unlock()
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// run sends queued records to the control plane in order, retrying each a
// few times; the agent's own list stays authoritative while it runs.
func (h *safeHold) run(ctx context.Context) {
	for {
		q, ok := h.next(ctx)
		if !ok {
			return
		}
		wait := 250 * time.Millisecond
		for attempt := 0; h.current(q); attempt++ {
			err := h.report(ctx, q.to, q.r)
			if err == nil {
				h.sent(q)
				break
			}
			if ctx.Err() != nil {
				break
			}
			if attempt == 4 {
				h.st.log.Warn("safe-action record could not be reported", "action", q.r.Action.ID, "error", err)
				// A record the control plane refused is dropped; any other
				// waits its turn again, so the stored record never stays
				// older than what the agent did (the control plane would
				// otherwise close a sent request as gone at session end).
				if errors.Is(err, errReportRefused) {
					h.sent(q)
				} else {
					h.requeue(q)
				}
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait *= 2
		}
	}
}

// flush sends what is queued now, for shutdown.
func (h *safeHold) flush(ctx context.Context) error {
	if h == nil {
		return nil
	}
	var errs []error
	for {
		var q queuedReport
		select {
		case q = <-h.reports:
		default:
			var ok bool
			if q, ok = h.popOverflow(); !ok {
				return errors.Join(errs...)
			}
		}
		if !h.current(q) {
			continue
		}
		if err := h.report(ctx, q.to, q.r); err != nil {
			errs = append(errs, err)
		}
		h.sent(q)
	}
}

// sent marks q stored, or given up on, so it no longer counts as unsent.
func (h *safeHold) sent(q queuedReport) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.forget(q)
}

// forget is sent with h.mu held.
func (h *safeHold) forget(q queuedReport) {
	if q.gen != h.gen {
		return
	}
	h.unsent--
	if h.newest[q.r.Action.ID] == q.seq {
		delete(h.newest, q.r.Action.ID)
	}
}

// capOverflow drops the oldest overflowed reports past RecordLimit, the
// most records a book keeps. h.mu is held.
func (h *safeHold) capOverflow() {
	for len(h.overflowOrder) > safeaction.RecordLimit {
		id := h.overflowOrder[0]
		h.overflowOrder = h.overflowOrder[1:]
		h.forget(h.overflow[id])
		delete(h.overflow, id)
		h.st.log.Warn("safe-action report queue full; an old record was dropped", "action", id)
	}
}

// requeue puts back a report that could not be sent, unless a newer report
// of the same action was queued since (in the queue or the overflow) or the
// book was reset since.
func (h *safeHold) requeue(q queuedReport) {
	h.mu.Lock()
	if q.gen != h.gen {
		h.mu.Unlock()
		return
	}
	if h.newest[q.r.Action.ID] != q.seq {
		h.forget(q)
		h.mu.Unlock()
		return
	}
	h.overflow[q.r.Action.ID] = q
	h.overflowOrder = append(h.overflowOrder, q.r.Action.ID)
	h.capOverflow()
	h.mu.Unlock()
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// errReportRefused is a report the control plane answered with a client
// error: sending it again would not help.
var errReportRefused = errors.New("safe-action report refused")

func (h *safeHold) post(ctx context.Context, to identity, r contract.ActionReport) error {
	target, err := h.st.controlURL("/internal/v1/sessions/" + url.PathEscape(to.ID) + "/actions")
	if err != nil {
		return err
	}
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+to.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("safe-action report failed")
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent:
		return nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests:
		return fmt.Errorf("%w: HTTP %d", errReportRefused, resp.StatusCode)
	}
	return fmt.Errorf("safe-action report returned HTTP %d", resp.StatusCode)
}

// serveSeal serves POST AgentPathSeal.
func (h *safeHold) serveSeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wsrelay.HTTPError(w, 405, "POST required")
		return
	}
	var req contract.SealRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || req.Sealed && req.By != "checkpoint" && req.By != "session_end" || req.IfIdle && (!req.Sealed || req.By != "checkpoint") {
		wsrelay.HTTPError(w, 400, "Invalid seal")
		return
	}
	if !req.Sealed {
		if !h.book.Unseal() {
			wsrelay.HTTPError(w, http.StatusConflict, "Sealed by the session end")
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	reason := "the session ended before a decision"
	if req.By == "checkpoint" {
		reason = "the session was checkpointed before a decision"
	}
	if req.IfIdle {
		if held := h.book.SealIfIdle(req.By, reason); len(held) > 0 {
			ids := make([]string, 0, len(held))
			for _, a := range held {
				ids = append(ids, a.ID)
			}
			wsrelay.HTTPError(w, http.StatusPreconditionFailed, fmt.Sprintf("%d held action(s) await a decision: %s", len(ids), strings.Join(ids, ", ")))
			return
		}
	} else {
		h.book.Seal(req.By, reason)
	}
	if req.By == "checkpoint" {
		ctx, cancel := context.WithTimeout(r.Context(), safeSealWait)
		defer cancel()
		if err := h.drained(ctx); err != nil {
			wsrelay.HTTPError(w, http.StatusConflict, "Approved requests are still on their way to the browser")
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

// drained waits until no decision is being released, every approval's
// ticket is used or expired and every record is stored, so a snapshot holds
// no request this book may still send and the source loses no record.
func (h *safeHold) drained(ctx context.Context) error {
	for {
		// Releasing first: a decision queues its report before it stops
		// counting, so the unsent count read after it includes that report.
		releasing := h.book.Releasing()
		h.mu.Lock()
		now, live, unsent := h.now(), 0, h.unsent
		for _, list := range h.tickets {
			for _, t := range list {
				if now.Sub(t.at) <= safeTicketTTL {
					live++
				}
			}
		}
		h.mu.Unlock()
		if live == 0 && unsent == 0 && releasing == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// serve answers the agent's action endpoints:
//
//	GET  /v1/actions[?status=pending&wait=30]  ActionList
//	POST /v1/actions/{id}                      ActionDecision -> Action
//	POST /v1/x/seal                            SealRequest
func (h *safeHold) serve(w http.ResponseWriter, r *http.Request, path string) {
	if path == contract.AgentPathSeal {
		h.serveSeal(w, r)
		return
	}
	if path == contract.AgentPathActions {
		if r.Method != http.MethodGet {
			wsrelay.HTTPError(w, 405, "GET required")
			return
		}
		h.serveList(w, r)
		return
	}
	id, ok := strings.CutPrefix(path, contract.AgentPathActions+"/")
	if !ok || id == "" || strings.Contains(id, "/") {
		wsrelay.HTTPError(w, 404, "Unknown agent endpoint")
		return
	}
	if r.Method != http.MethodPost {
		wsrelay.HTTPError(w, 405, "POST required")
		return
	}
	var d contract.ActionDecision
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&d); err != nil {
		wsrelay.HTTPError(w, 400, "Invalid decision")
		return
	}
	if msg := h.stashPayment(id, d); msg != "" {
		wsrelay.HTTPError(w, 400, msg)
		return
	}
	rec, err := h.book.Decide(id, d)
	h.dropPayment(id)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case errors.Is(err, safeaction.ErrUnknown):
		wsrelay.HTTPError(w, 404, "Unknown action")
		return
	case errors.Is(err, safeaction.ErrDecided):
		w.WriteHeader(http.StatusConflict)
	case err != nil:
		wsrelay.HTTPError(w, 400, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(rec)
}

func (h *safeHold) serveList(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if wait, err := time.ParseDuration(r.URL.Query().Get("wait") + "s"); err == nil && wait > 0 {
		wait = min(wait, 60*time.Second)
		ch := h.book.Changed()
		if len(h.list(status)) == 0 || status == "" {
			t := time.NewTimer(wait)
			select {
			case <-ch:
			case <-t.C:
			case <-r.Context().Done():
			}
			t.Stop()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(contract.ActionList{Actions: h.list(status)})
}
