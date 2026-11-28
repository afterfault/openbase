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
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Safe-action limits of the CDP side.
const (
	safeTicketTTL    = 30 * time.Second // how long an approval waits for its browser-stage pause
	safeDetailWait   = 600 * time.Millisecond
	safeShotWait     = 2 * time.Second
	safeShotMaxBytes = 1 << 20
	safeReportQueue  = 512
	safeSeenTTL      = 5 * time.Second // how recent a click or submit must be to name a held request's element
	safeBinding      = "__openbaseSafeSeen"
	safeWorld        = "openbase-safe"
)

// safeHold is safe-action mode at the CDP Fetch interceptor
// (docs/safe-actions.md). The hold state machine is safeaction.Book; this
// side classifies paused requests, releases them with Fetch commands,
// adds page details, reports records and serves the agent endpoints.
type safeHold struct {
	policy  *safeaction.Policy
	book    *safeaction.Book
	st      *state
	n       *navigator
	ctx     context.Context
	now     func() time.Time
	mu      sync.Mutex // guards n, tickets and seen
	tickets map[string][]time.Time
	seen    map[string]seenEvent // the last click or submit per CDP session
	reports chan contract.ActionReport
	shots   chan struct{}
	// report sends one record to the control plane; tests replace it.
	report func(context.Context, contract.ActionReport) error
}

func newSafeHold(ctx context.Context, st *state, cfg *contract.SafeActions) (*safeHold, error) {
	p, err := safeaction.Compile(cfg)
	if err != nil || p == nil {
		return nil, err
	}
	h := &safeHold{policy: p, st: st, ctx: ctx, now: time.Now, tickets: map[string][]time.Time{}, seen: map[string]seenEvent{},
		reports: make(chan contract.ActionReport, safeReportQueue), shots: make(chan struct{}, 2)}
	h.book = safeaction.NewBook(p, func() time.Time { return h.now() }, h.enqueue)
	h.report = h.post
	return h, nil
}

// bind connects the hold to the interceptor that pauses its requests.
func (h *safeHold) bind(n *navigator) {
	if h != nil {
		h.mu.Lock()
		h.n = n
		h.mu.Unlock()
	}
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
}

func (r cdpRelease) Continue() error {
	if r.session != "" {
		// The browser session pauses the same request once more; the
		// ticket lets it through there.
		r.h.addTicket(r.key)
	}
	return r.h.nav().proceed(r.session, r.v)
}

func (r cdpRelease) Fail() error {
	n := r.h.nav()
	return n.mux.call(n.ctx, r.session, "Fetch.failRequest", map[string]any{"requestId": r.v.RequestID, "errorReason": "BlockedByClient"}, nil)
}

// ticketKey identifies one request across its target-stage and
// browser-stage pauses, which carry different interception IDs.
func ticketKey(v pausedRequest) string {
	sum := sha256.Sum256(requestBody(v))
	return v.FrameID + "\x00" + strings.ToUpper(v.Request.Method) + "\x00" + v.Request.URL + "\x00" + hex.EncodeToString(sum[:8])
}

// useTicket consumes one approval of key made at a target's own stage.
func (h *safeHold) useTicket(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	list := h.tickets[key]
	for len(list) > 0 && now.Sub(list[0]) > safeTicketTTL {
		list = list[1:]
	}
	if len(list) == 0 {
		delete(h.tickets, key)
		return false
	}
	if list = list[1:]; len(list) == 0 {
		delete(h.tickets, key)
	} else {
		h.tickets[key] = list
	}
	return true
}

func (h *safeHold) addTicket(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.tickets) > safeaction.RecordLimit {
		now := h.now()
		for k, list := range h.tickets {
			if now.Sub(list[len(list)-1]) > safeTicketTTL {
				delete(h.tickets, k)
			}
		}
	}
	h.tickets[key] = append(h.tickets[key], h.now())
}

// intercept classifies one request-stage pause. It reports whether it took
// the request (held or failed it); false sends it on.
func (h *safeHold) intercept(session string, v pausedRequest) bool {
	verdict, rule := h.policy.Classify(v.Request.Method, v.Request.URL)
	if verdict == safeaction.Allow {
		return false
	}
	key := ticketKey(v)
	if session == "" && h.useTicket(key) {
		// Approved at the target's own stage; this is the same request
		// reaching the browser session's backstop.
		return false
	}
	rec := h.book.Hold(contract.Action{SessionID: h.st.who().ID, Method: strings.ToUpper(v.Request.Method),
		URL: safeaction.URL(v.Request.URL), Host: safeaction.Host(v.Request.URL), ResourceType: v.ResourceType,
		Headers: safeaction.Headers(v.Request.Headers), Body: safeaction.Body(v.Request.Headers, v.Request.HasPostData, requestBody(v)),
		Rule: rule}, verdict, session, cdpRelease{h: h, session: session, v: v, key: key})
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
	if page != "" {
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

// watch installs the click and submit watcher on a page or frame session,
// before the target runs.
func (h *safeHold) watch(n *navigator, session string) {
	ctx, cancel := context.WithTimeout(n.ctx, 5*time.Second)
	defer cancel()
	// Bindings reach this connection only while Page and Runtime are
	// enabled on it; the recorder enables Runtime on every page already.
	_ = n.mux.call(ctx, session, "Page.enable", map[string]any{}, nil)
	_ = n.mux.call(ctx, session, "Runtime.enable", map[string]any{}, nil)
	_ = n.mux.call(ctx, session, "Runtime.addBinding", map[string]any{"name": safeBinding, "executionContextName": safeWorld}, nil)
	_ = n.mux.call(ctx, session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": watchSource, "worldName": safeWorld, "runImmediately": true}, nil)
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
	var out struct{ Data string }
	if err := n.mux.call(ctx, page, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 60}, &out); err != nil {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil || len(b) > safeShotMaxBytes {
		return nil
	}
	return b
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
		h.mu.Unlock()
	}
}

// reset fails every pending request without a report and forgets all
// records: a forked sandbox's records belong to the session it was forked from.
func (h *safeHold) reset() {
	if h == nil {
		return
	}
	h.book.Reset()
	h.mu.Lock()
	h.tickets = map[string][]time.Time{}
	h.mu.Unlock()
	for len(h.reports) > 0 {
		<-h.reports
	}
}

// list returns the records, oldest first, optionally only one status.
func (h *safeHold) list(status string) []contract.Action { return h.book.List(status) }

func (h *safeHold) enqueue(r contract.ActionReport) {
	select {
	case h.reports <- r:
	default:
		h.st.log.Warn("safe-action report queue full; record kept in the agent only", "action", r.Action.ID)
	}
}

// run sends queued records to the control plane in order, retrying each a
// few times; the agent's own list stays authoritative while it runs.
func (h *safeHold) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-h.reports:
			wait := 250 * time.Millisecond
			for attempt := 0; ; attempt++ {
				err := h.report(ctx, r)
				if err == nil || ctx.Err() != nil {
					break
				}
				if attempt == 4 {
					h.st.log.Warn("safe-action record could not be reported", "action", r.Action.ID, "error", err)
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
}

// flush sends what is queued now, for shutdown.
func (h *safeHold) flush(ctx context.Context) error {
	if h == nil {
		return nil
	}
	var errs []error
	for {
		select {
		case r := <-h.reports:
			if err := h.report(ctx, r); err != nil {
				errs = append(errs, err)
			}
		default:
			return errors.Join(errs...)
		}
	}
}

func (h *safeHold) post(ctx context.Context, r contract.ActionReport) error {
	target, err := h.st.controlURL("/internal/v1/sessions/" + url.PathEscape(h.st.who().ID) + "/actions")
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
	req.Header.Set("Authorization", "Bearer "+h.st.who().Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("safe-action report failed")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("safe-action report returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// serve answers the agent's action endpoints:
//
//	GET  /v1/actions[?status=pending&wait=30]  ActionList
//	POST /v1/actions/{id}                      ActionDecision -> Action
func (h *safeHold) serve(w http.ResponseWriter, r *http.Request, path string) {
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
	rec, err := h.book.Decide(id, d)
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
