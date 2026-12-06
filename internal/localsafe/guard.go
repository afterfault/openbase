// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package localsafe is safe-action mode in local mode (docs/safe-actions.md,
// docs/local-mode.md): the local browser daemon pauses the state-changing
// requests of every browser context of its browser with a CDP Fetch
// interceptor and holds them for a person's decision. What is held, and how
// a decision ends it, is internal/safeaction's, as in a session sandbox. The
// person's policy file sets the least that is held (LoadPolicy); a session
// can only make it stricter (Tighten). The daemon keeps the holds, so the
// MCP tools and openbase b see the same records, and only a person on the
// screen approves (Registry.Decide).
package localsafe

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Limits of the interceptor.
const (
	attachWait  = 10 * time.Second // how long a start waits for the browser's open targets
	releaseWait = 10 * time.Second // how long a Fetch continue or fail may take
	detailWait  = 600 * time.Millisecond
	lookupWait  = 2 * time.Second // how long finding a request's browser context may take
)

// interceptTypes are the targets whose requests are paused. Workers and
// service workers fetch on their own, outside any page.
var interceptTypes = map[string]bool{"page": true, "iframe": true, "worker": true, "shared_worker": true, "service_worker": true, "webview": true}

// unclaimed is the owner of a browser context no session claimed.
const unclaimed = "a browser context no MCP session claimed (openbase b, or another client of the local browser)"

// Guard is safe-action mode for one local browser: every request of every
// browser context passes its interceptor, which holds what the person's
// policy, or a stricter session's, does not allow.
type Guard struct {
	Profile string

	raw    *browser.Raw
	kill   func()
	ctx    context.Context
	cancel context.CancelFunc
	attach sync.WaitGroup
	// fetchMu orders the Fetch.enable calls, so the last one a target
	// gets has the patterns in force.
	fetchMu sync.Mutex

	mu      sync.Mutex
	floor   *contract.SafeActions // the person's policy; nil holds nothing
	floorP  *safeaction.Policy
	targets map[string]*target // CDP session -> what it is attached to
	scopes  map[string]*Scope  // browser context -> its holds; "" for requests of no known context
	browser string             // the browser session's Fetch patterns, as JSON ("" none)
	ended   bool
	// released are the requests (by Chromium's networkId) a decision let
	// through, with when: their pause at the other session continues.
	released map[string]time.Time
}

type target struct {
	kind, id, parent, context string
	fetch                     string // the Fetch patterns it has, as JSON ("" none)
}

// Scope is the holds of one browser context: the records, and the
// session that claimed it, if any.
type Scope struct {
	ID      string
	Context string
	g       *Guard
	book    *safeaction.Book
	created time.Time

	// guarded by g.mu:
	session, owner string
	conn           int                   // the daemon connection that claimed it; 0: none
	req            *contract.SafeActions // the claiming session's settings, as asked
	sessP          *safeaction.Policy
	eff            *contract.SafeActions
}

// startGuard starts the interceptor on conn, a CDP connection to the
// browser, holding as floor (the person's policy) says. It returns once
// the browser's open targets are paused by it.
func startGuard(ctx context.Context, profile string, conn net.Conn, floor *contract.SafeActions, kill func()) (*Guard, error) {
	g := &Guard{Profile: profile, kill: kill, targets: map[string]*target{}, scopes: map[string]*Scope{}, released: map[string]time.Time{}}
	if err := g.setFloor(floor); err != nil {
		_ = conn.Close()
		return nil, err
	}
	g.ctx, g.cancel = context.WithCancel(context.Background())
	g.raw = browser.RawConn(conn, g.event)
	go func() {
		select {
		case <-g.raw.Done():
			g.end("the safe-action interceptor stopped, so the browser was closed before anything held was sent")
		case <-g.ctx.Done():
		}
	}()
	fail := func(err error) (*Guard, error) {
		g.raw.Close()
		g.end("the safe-action interceptor did not start")
		return nil, fmt.Errorf("start the safe-action interceptor: %w", err)
	}
	// The browser session's own interception covers what a target
	// requests before auto-attach reaches it: the first document of
	// Target.createTarget({url}) is fetched as the target is created.
	// Chromium pauses a request at each session that intercepts it, so a
	// request the person approved at one is let through at the other
	// (Guard.released).
	if err := g.refresh(ctx); err != nil {
		return fail(err)
	}
	// Every target, existing ones included, is attached paused and gets
	// the interceptor before it runs on.
	if err := g.raw.Call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		return fail(err)
	}
	done := make(chan struct{})
	go func() { g.attach.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(attachWait):
		return fail(errors.New("the browser's tabs did not answer"))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	return g, nil
}

// Alive reports whether the interceptor still runs. When it stops, the
// browser is closed first: nothing it held is sent.
func (g *Guard) Alive() bool { return g.ctx.Err() == nil }

// end stops the guard once: the browser is killed (if the daemon has not
// already) and every pending record is closed as gone, failed, since
// nothing can release it now.
func (g *Guard) end(reason string) {
	g.mu.Lock()
	if g.ended {
		g.mu.Unlock()
		return
	}
	g.ended = true
	scopes := make([]*Scope, 0, len(g.scopes))
	for _, s := range g.scopes {
		scopes = append(scopes, s)
	}
	g.mu.Unlock()
	g.cancel()
	if g.kill != nil {
		g.kill()
	}
	for _, s := range scopes {
		s.book.Drop("openbase", reason)
	}
}

// stop ends the guard of a browser that closed.
func (g *Guard) stop(reason string) {
	g.end(reason)
	g.raw.Close()
}

// setFloor puts the person's policy in force for every browser context;
// the caller refreshes the patterns.
func (g *Guard) setFloor(floor *contract.SafeActions) error {
	p, err := safeaction.Compile(floor)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.floor, g.floorP = floor, p
	for _, s := range g.scopes {
		eff, sess, _, err := Tighten(floor, s.req)
		if err != nil {
			// The session's settings were valid when it claimed.
			eff, sess = floor, nil
		}
		g.setScope(s, eff, sess)
	}
	return nil
}

// setScope puts eff and the session's own policy in force for s. g.mu is held.
func (g *Guard) setScope(s *Scope, eff, sess *contract.SafeActions) {
	s.eff = eff
	s.sessP, _ = safeaction.Compile(sess)
	s.book.SetPolicy(bookPolicy(eff))
}

// bookPolicy is the policy a scope's book times its holds with.
func bookPolicy(eff *contract.SafeActions) *safeaction.Policy {
	c := contract.SafeActions{Mode: contract.SafeHold}
	if eff != nil {
		c.TimeoutMS, c.OnTimeout = eff.TimeoutMS, eff.OnTimeout
	}
	p, err := safeaction.Compile(&c)
	if err != nil || p == nil {
		p, _ = safeaction.Compile(&contract.SafeActions{Mode: contract.SafeHold})
	}
	return p
}

// scope returns the holds of browser context id, made when missing. g.mu is held.
func (g *Guard) scope(id string) *Scope {
	if s := g.scopes[id]; s != nil {
		return s
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	s := &Scope{ID: "hold_" + hex.EncodeToString(b), Context: id, g: g, created: time.Now().UTC(), owner: unclaimed}
	s.book = safeaction.NewBook(nil, time.Now, func(contract.ActionReport) {})
	g.setScope(s, g.unclaimedSettings(), nil)
	if id == "" {
		s.owner = "a request OpenBase could not place in a browser context"
	}
	g.scopes[id] = s
	return s
}

// unclaimedSettings are the floor's, as Tighten gives them. g.mu is held.
func (g *Guard) unclaimedSettings() *contract.SafeActions {
	eff, _, _, _ := Tighten(g.floor, nil)
	return eff
}

// claim gives browser context id's holds to session (of daemon connection
// conn): the person's policy made stricter by req. It returns the scope
// and what of req was not applied.
func (g *Guard) claim(ctx context.Context, conn int, id, session, owner string, req *contract.SafeActions) (*Scope, []string, error) {
	g.mu.Lock()
	eff, sess, notes, err := Tighten(g.floor, req)
	if err != nil {
		g.mu.Unlock()
		return nil, nil, err
	}
	s := g.scope(id)
	if s.conn != 0 && s.conn != conn {
		g.mu.Unlock()
		return nil, nil, errors.New("another session claimed this browser context's safe-action holds")
	}
	s.conn, s.session, s.owner, s.req = conn, session, owner, req
	g.setScope(s, eff, sess)
	g.mu.Unlock()
	if err := g.refresh(ctx); err != nil {
		return nil, nil, err
	}
	return s, notes, nil
}

// unclaim gives s back to the person's policy: what it holds now is
// rejected, as when a server session ends.
func (g *Guard) unclaim(ctx context.Context, s *Scope) {
	s.book.RejectAll("openbase", "the session ended")
	g.mu.Lock()
	s.conn, s.session, s.owner, s.req = 0, "", unclaimed, nil
	g.setScope(s, g.unclaimedSettings(), nil)
	g.mu.Unlock()
	_ = g.refresh(ctx)
}

// settings is what s is held with now (nil: nothing).
func (s *Scope) settings() *contract.SafeActions {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.eff == nil {
		return nil
	}
	c := *s.eff
	return &c
}

// patterns are the Fetch patterns that pause what any of ps may hold:
// every request when one holds GET, HEAD or OPTIONS. nil: nothing to pause.
func patterns(ps ...*safeaction.Policy) []map[string]string {
	var out []map[string]string
	for _, p := range ps {
		if p == nil {
			continue
		}
		if p.HoldsSafeMethods() {
			return p.FetchPatterns()
		}
		out = p.FetchPatterns()
	}
	return out
}

func patternKey(p []map[string]string) string {
	if p == nil {
		return ""
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// targetPatterns are the patterns of the target of session. g.mu is held.
func (g *Guard) targetPatterns(t *target) []map[string]string {
	var sess *safeaction.Policy
	if s := g.scopes[t.context]; s != nil {
		sess = s.sessP
	}
	return patterns(g.floorP, sess)
}

// browserPatterns pause what any browser context may hold. g.mu is held.
func (g *Guard) browserPatterns() []map[string]string {
	ps := []*safeaction.Policy{g.floorP}
	for _, s := range g.scopes {
		ps = append(ps, s.sessP)
	}
	return patterns(ps...)
}

// fetch sets the Fetch patterns of a session ("" the browser's) from was
// to p. fetchMu is held.
func (g *Guard) fetch(ctx context.Context, session string, p []map[string]string, was string) (string, error) {
	key := patternKey(p)
	switch {
	case key == was:
		return key, nil
	case p == nil:
		return "", g.raw.Call(ctx, session, "Fetch.disable", nil, nil)
	}
	if err := g.raw.Call(ctx, session, "Fetch.enable", map[string]any{"patterns": p}, nil); err != nil {
		return was, err
	}
	return key, nil
}

// refresh puts the patterns in force on the browser session and every
// target. A target that refuses is closed: it must not run unchecked.
func (g *Guard) refresh(ctx context.Context) error {
	g.fetchMu.Lock()
	defer g.fetchMu.Unlock()
	g.mu.Lock()
	bp, bwas := g.browserPatterns(), g.browser
	type change struct {
		session string
		t       *target
		p       []map[string]string
	}
	var list []change
	for session, t := range g.targets {
		if interceptTypes[t.kind] {
			list = append(list, change{session, t, g.targetPatterns(t)})
		}
	}
	g.mu.Unlock()
	key, err := g.fetch(ctx, "", bp, bwas)
	g.mu.Lock()
	g.browser = key
	g.mu.Unlock()
	if err != nil {
		return err
	}
	for _, c := range list {
		g.mu.Lock()
		was := c.t.fetch
		g.mu.Unlock()
		key, err := g.fetch(ctx, c.session, c.p, was)
		if err != nil && !workerWithoutFetch(c.t.kind, err) {
			_ = g.raw.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": c.t.id}, nil)
			continue
		}
		g.mu.Lock()
		c.t.fetch = key
		g.mu.Unlock()
	}
	return nil
}

// workerWithoutFetch: Chromium has no Fetch domain on dedicated workers;
// their requests pause at the parent page's session.
func workerWithoutFetch(kind string, err error) bool {
	return kind == "worker" && strings.Contains(err.Error(), "wasn't found")
}

// event runs on the read loop, so anything that calls the browser runs on
// its own goroutine.
func (g *Guard) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var v struct {
			SessionID  string
			TargetInfo struct {
				TargetID, Type   string
				BrowserContextID string
			}
			WaitingForDebugger bool
		}
		if json.Unmarshal(params, &v) != nil {
			return
		}
		g.attach.Add(1)
		t := &target{kind: v.TargetInfo.Type, id: v.TargetInfo.TargetID, parent: session, context: v.TargetInfo.BrowserContextID}
		g.mu.Lock()
		if p := g.targets[session]; t.context == "" && p != nil {
			t.context = p.context
		}
		g.targets[v.SessionID] = t
		g.mu.Unlock()
		go func() {
			defer g.attach.Done()
			g.watch(v.SessionID, t, v.WaitingForDebugger)
		}()
	case "Target.detachedFromTarget":
		var v struct{ SessionID string }
		if json.Unmarshal(params, &v) == nil {
			g.mu.Lock()
			t := g.targets[v.SessionID]
			delete(g.targets, v.SessionID)
			var s *Scope
			if t != nil {
				s = g.scopes[t.context]
			}
			g.mu.Unlock()
			if s != nil {
				// Chromium dropped the target's paused requests.
				go s.book.Detach(v.SessionID)
			}
		}
	case "Fetch.requestPaused":
		var v pausedRequest
		if json.Unmarshal(params, &v) == nil {
			go g.paused(session, v)
		}
	}
}

// watch pauses a target's requests, and its children's, before it runs on.
func (g *Guard) watch(session string, t *target, waiting bool) {
	ctx, cancel := context.WithTimeout(g.ctx, attachWait)
	defer cancel()
	if interceptTypes[t.kind] {
		g.fetchMu.Lock()
		g.mu.Lock()
		p := g.targetPatterns(t)
		g.mu.Unlock()
		key, err := g.fetch(ctx, session, p, "")
		if err == nil {
			g.mu.Lock()
			t.fetch = key
			g.mu.Unlock()
		}
		g.fetchMu.Unlock()
		if err != nil && !workerWithoutFetch(t.kind, err) {
			// A target that refused interception must not run unchecked.
			_ = g.raw.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.id}, nil)
			return
		}
		_ = g.raw.Call(ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	}
	if waiting {
		_ = g.raw.Call(ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
}

// pausedRequest is the part of Fetch.requestPaused the interceptor reads.
type pausedRequest struct {
	RequestID string
	NetworkID string
	FrameID   string
	Request   struct {
		URL, Method     string
		Headers         map[string]string
		HasPostData     bool
		PostDataEntries []struct{ Bytes string }
	}
	ResourceType        string
	ResponseStatusCode  int
	ResponseErrorReason string
}

// contextOf finds the browser context of a request paused at session: the
// target's, or for the browser session's own pauses the frame's target's.
func (g *Guard) contextOf(ctx context.Context, session, frameID string) (string, bool) {
	if session != "" {
		g.mu.Lock()
		t := g.targets[session]
		g.mu.Unlock()
		if t == nil || t.context == "" {
			return "", false
		}
		return t.context, true
	}
	if frameID == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, lookupWait)
	defer cancel()
	var info struct {
		TargetInfo struct{ BrowserContextID string }
	}
	if g.raw.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": frameID}, &info) != nil || info.TargetInfo.BrowserContextID == "" {
		return "", false
	}
	return info.TargetInfo.BrowserContextID, true
}

// classify decides one request of browser context id (known false: of no
// context found): the strictest verdict of the person's policy and the
// session's, or of every session's when the context is unknown.
func (g *Guard) classify(id string, known bool, method, url string, h map[string]string) (safeaction.Verdict, string, []string) {
	g.mu.Lock()
	floor := g.floorP
	var ps []*safeaction.Policy
	if s := g.scopes[id]; known && s != nil {
		ps = append(ps, s.sessP)
	} else if !known {
		for _, s := range g.scopes {
			ps = append(ps, s.sessP)
		}
	}
	g.mu.Unlock()
	v, rule, warnings := floor.ClassifyRequest(method, url, h)
	if rule != "" {
		rule = PolicyFile + " " + rule
	}
	for _, p := range ps {
		pv, prule, pw := p.ClassifyRequest(method, url, h)
		if pv > v {
			v, rule = pv, prule
		}
		for _, w := range pw {
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
			}
		}
	}
	return v, rule, warnings
}

// paused decides one paused request: allowed ones continue, the others are
// held or blocked as the policy says.
func (g *Guard) paused(session string, v pausedRequest) {
	ctx, cancel := context.WithTimeout(g.ctx, releaseWait)
	defer cancel()
	if v.ResponseStatusCode != 0 || v.ResponseErrorReason != "" {
		_ = g.raw.Call(ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
		return
	}
	if g.wasReleased(v.NetworkID) {
		_ = g.raw.Call(ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
		return
	}
	id, known := g.contextOf(ctx, session, v.FrameID)
	verdict, rule, warnings := g.classify(id, known, v.Request.Method, v.Request.URL, v.Request.Headers)
	if verdict == safeaction.Allow {
		_ = g.raw.Call(ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
		return
	}
	g.mu.Lock()
	if !known {
		id = ""
	}
	s := g.scope(id)
	name := s.session
	g.mu.Unlock()
	rec := s.book.Hold(safeaction.Record(safeaction.Request{SessionID: name, Method: v.Request.Method, URL: v.Request.URL, ResourceType: v.ResourceType,
		Headers: v.Request.Headers, HasPostData: v.Request.HasPostData, Body: postData(v)}, rule, warnings),
		verdict, session, &release{g: g, session: session, v: v})
	if rec.Status == contract.ActionPending {
		go g.details(s, rec.ID, session, v.FrameID)
	}
}

// details adds the page and frame URLs of a held request.
func (g *Guard) details(s *Scope, id, session, frameID string) {
	ctx, cancel := context.WithTimeout(g.ctx, detailWait)
	defer cancel()
	g.mu.Lock()
	var own, page target
	if t := g.targets[session]; t != nil {
		own = *t
	} else if session == "" && frameID != "" {
		// Paused by the browser session as its target was made.
		own = target{kind: "page", id: frameID}
	}
	page = own
	for range 8 {
		if page.kind == "page" || page.parent == "" {
			break
		}
		p := g.targets[page.parent]
		if p == nil {
			break
		}
		page = *p
	}
	g.mu.Unlock()
	url := func(t target) string {
		if t.id == "" {
			return ""
		}
		var info struct{ TargetInfo struct{ URL string } }
		if g.raw.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": t.id}, &info) != nil {
			return ""
		}
		return info.TargetInfo.URL
	}
	var frameURL, pageURL string
	if page.kind == "page" {
		pageURL = url(page)
	}
	if own.kind == "iframe" {
		frameURL = url(own)
	}
	s.book.Describe(id, "", frameURL, pageURL, nil)
}

// postData is the request body Chromium handed over, nil when it did not.
func postData(v pausedRequest) []byte {
	if !v.Request.HasPostData || len(v.Request.PostDataEntries) == 0 {
		return nil
	}
	var out []byte
	for _, e := range v.Request.PostDataEntries {
		b, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return nil
		}
		out = append(out, b...)
	}
	if out == nil {
		out = []byte{}
	}
	return out
}

// releasedFor is how long a released request's other pause is let through.
const releasedFor = 2 * time.Minute

// release notes that a decision let request networkID through.
func (g *Guard) release(networkID string) {
	if networkID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for id, at := range g.released {
		if now.Sub(at) > releasedFor {
			delete(g.released, id)
		}
	}
	g.released[networkID] = now
}

// wasReleased reports whether a decision already let request networkID
// through at the other session that paused it.
func (g *Guard) wasReleased(networkID string) bool {
	if networkID == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.released[networkID]
	if ok {
		delete(g.released, networkID)
	}
	return ok && time.Since(at) <= releasedFor
}

// release ends one paused request (safeaction.Release).
type release struct {
	g       *Guard
	session string
	v       pausedRequest
}

func (r *release) Continue() error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	r.g.release(r.v.NetworkID)
	return r.g.raw.Call(ctx, r.session, "Fetch.continueRequest", map[string]any{"requestId": r.v.RequestID}, nil)
}

func (r *release) Fail() error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	if r.v.ResourceType == "Document" {
		return r.g.raw.Call(ctx, r.session, "Fetch.fulfillRequest", safeaction.BlockedPage(r.v.RequestID, r.v.Request.Method, r.v.Request.URL), nil)
	}
	return r.g.raw.Call(ctx, r.session, "Fetch.failRequest", map[string]any{"requestId": r.v.RequestID, "errorReason": "BlockedByClient"}, nil)
}
