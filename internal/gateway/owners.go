// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exactjson"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/tabref"
)

// TabOwner is who may drive one tab (CDP page target) of a session: Owner
// is "human" or "agent:<client label>". A private tab is also hidden from
// every client but its owner.
type TabOwner = tabref.Owner

// OwnerCacheFor is how long a connection reuses a session's tab owners
// before it reads them again. A transfer that waits this long after it is
// stored is enforced on every gateway connection.
const OwnerCacheFor = 300 * time.Millisecond

// OwnerReadMax is the longest a read of the owners may take and still be
// used: a slower read may predate a transfer that has already returned, so
// it counts as failed. A transfer waits longer than this and OwnerCacheFor
// before it returns.
const OwnerReadMax = time.Second

// ClientHeader and ClientParam name a CDP client: a connection that sends
// one acts as "agent:<name>" and may drive the tabs that name owns.
const (
	ClientHeader = "X-OpenBase-Client"
	ClientParam  = "client"
)

// Principal is the owner name of a CDP client called name: "agent:" and the
// name cut to printable characters and at most 80 of them, or "" for a
// client with no name (it owns nothing).
func Principal(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name))
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		return ""
	}
	return "agent:" + name
}

// sessionWide are commands that change every tab of the session at once:
// refused while another principal owns a tab.
var sessionWide = map[string]bool{
	"Browser.close": true, "Browser.crash": true, "Browser.crashGpuProcess": true, "Target.disposeBrowserContext": true,
	// The tabs share one cookie jar and one store per origin: clearing or
	// writing them changes another owner's tab too (signs it out, say).
	"Storage.clearCookies": true, "Storage.setCookies": true, "Storage.clearDataForOrigin": true, "Storage.clearDataForStorageKey": true,
	"Storage.clearSharedStorageEntries": true, "Storage.deleteSharedStorageEntry": true, "Storage.setSharedStorageEntry": true,
	"Storage.clearTrustTokens": true, "Storage.deleteStorageBucket": true,
	"Network.clearBrowserCookies": true, "Network.clearBrowserCache": true, "Network.deleteCookies": true,
	"Network.setCookie": true, "Network.setCookies": true,
	"DOMStorage.clear": true, "DOMStorage.removeDOMStorageItem": true, "DOMStorage.setDOMStorageItem": true,
	"IndexedDB.clearObjectStore": true, "IndexedDB.deleteDatabase": true, "IndexedDB.deleteObjectStoreEntries": true,
	"CacheStorage.deleteCache": true, "CacheStorage.deleteEntry": true,
	"ServiceWorker.unregister": true, "ServiceWorker.stopAllWorkers": true, "ServiceWorker.stopWorker": true,
	"ServiceWorker.skipWaiting": true, "ServiceWorker.updateRegistration": true, "ServiceWorker.deliverPushMessage": true,
	"ServiceWorker.dispatchSyncEvent": true, "ServiceWorker.dispatchPeriodicSyncEvent": true,
	// Permissions are the browser's, per origin, for every tab.
	"Browser.grantPermissions": true, "Browser.setPermission": true, "Browser.resetPermissions": true,
}

// ownerActing are commands that change another client's tab besides the
// ones acting lists: refused on a tab owned by someone else.
var ownerActing = map[string]bool{
	"Target.exposeDevToolsProtocol": true, "Page.addScriptToEvaluateOnNewDocument": true, "Page.setBypassCSP": true,
	"Page.setInterceptFileChooserDialog": true, "Network.setRequestInterception": true, "Network.emulateNetworkConditions": true,
	"Network.setExtraHTTPHeaders": true, "Network.setBlockedURLs": true, "Network.setUserAgentOverride": true,
}

// drivesTab reports whether a command changes the tab it goes to. It is
// the control gate's allowlist (watching): any command not listed there as
// only watching, including any Chromium adds later, drives the tab. Attach
// and create commands are judged by the target they lead to, and a message
// sent to a target by the one it carries (decide).
func drivesTab(method string, params exactjson.Members) bool {
	switch method {
	case "Target.attachToTarget", "Target.attachToBrowserTarget", "Target.createTarget", "Target.sendMessageToTarget":
		return false
	case "Target.setAutoAttach", "Target.autoAttachRelated":
		// Waiting for the debugger holds every new frame, worker and popup
		// of the tab until this client lets it run.
		if wait, err := params.Bool("waitForDebuggerOnStart"); err == nil && wait {
			return true
		}
	}
	if ownerActing[method] {
		return true
	}
	for _, p := range []string{"Emulation.", "Fetch.", "Debugger."} {
		if strings.HasPrefix(method, p) {
			return true
		}
	}
	return !watching(method, params)
}

// nestLimit bounds Target.sendMessageToTarget inside one another.
const ownerNestLimit = 4

// sessionTo is where a CDP session leads. underPage marks a session
// auto-attached under a page connection's own session (or under such a
// session): it is a child of the connection's page, if that is a page, and
// of type typ.
type sessionTo struct {
	ref       tabref.Ref
	underPage bool
	typ       string
}

// ownerGate enforces tab ownership on one CDP connection. It learns which
// CDP session leads to which target from the browser's replies and
// Target.attachedToTarget events (tap), and decides each client message
// (refuse). A session with no owned tabs is not restricted at all. On a
// page connection, messages without a sessionId go to its page; sessions
// it attaches (to other targets, or to the browser) are mapped like on a
// browser connection. Every target is a tabref.Ref: a tab only when the
// browser listed it as a page, or it was attached under one as a frame or
// dedicated worker; anything else is tabref.Unknown, which no one owns.
type ownerGate struct {
	session   string
	principal string
	page      string // the page of a /devtools/page/<id> connection, as the client named it; "" on a browser connection
	load      func(ctx context.Context, session string) (map[string]TabOwner, error)
	// links reads every page target and its opener ("" for none): the page
	// targets the browser lists. Nil knows only the pages attach events
	// name.
	links func(ctx context.Context) (map[string]string, error)

	mu        sync.Mutex
	read      time.Time
	owners    map[string]TabOwner
	loaded    bool                 // owners came from a successful read
	unknown   bool                 // the last read failed
	sessions  map[string]sessionTo // CDP session id: where it leads
	children  map[string]sessionTo // target id of a frame or worker attached under a session: where it leads
	attaching map[string]string    // session id from an attach reply that came before its event: the target id it attached to
	pending   map[string]string    // pendingKey of an attach command: the target it attaches to (browserLevel for attachToBrowserTarget)
	openers   map[string]string    // page target id: the page that opened it and can script it ("" for none); an opener never changes
	notPages  map[string]bool      // ids the browser did not list as page targets
}

// browserLevel marks a pending attach to the browser target.
const browserLevel = "\x00browser"

func newOwnerGate(session, principal, page string, load func(ctx context.Context, session string) (map[string]TabOwner, error)) *ownerGate {
	if load == nil {
		return nil
	}
	return &ownerGate{session: session, principal: principal, page: page, load: load, sessions: map[string]sessionTo{}, children: map[string]sessionTo{},
		attaching: map[string]string{}, pending: map[string]string{}, openers: map[string]string{}, notPages: map[string]bool{}}
}

// withLinks sets how the gate reads the session's page openers.
func (g *ownerGate) withLinks(links func(ctx context.Context) (map[string]string, error)) *ownerGate {
	if g != nil {
		g.links = links
	}
	return g
}

// cdpMessage is what the gate reads of a client message.
type cdpMessage struct {
	ID        json.RawMessage
	Method    string
	SessionID string
	Params    struct {
		TargetID  string
		SessionID string
	}
	// params is the params object by exact key (nil when there is none).
	params exactjson.Members
}

// parseCDP reads a client message the way Chromium does: exact, unique keys
// (navpolicy.Object), and method, sessionId, params.targetId and
// params.sessionId only as strings. encoding/json would match keys without
// regard to case, keep the last duplicate, and stop at an ill-typed field
// that Chromium ignores. ok is false for a message it cannot read that way.
func parseCDP(msg []byte) (m cdpMessage, ok bool) {
	if !utf8.Valid(msg) {
		return m, false
	}
	top, err := navpolicy.Object(msg)
	if err != nil {
		return m, false
	}
	m.ID = top["id"]
	if !stringField(top, "method", &m.Method) || !stringField(top, "sessionId", &m.SessionID) {
		return m, false
	}
	raw, has := top["params"]
	if !has || string(raw) == "null" {
		return m, true
	}
	params, err := navpolicy.Object(raw)
	if err != nil {
		return m, false
	}
	m.params = exactjson.Members(params)
	if m.Method == "Page.screencastFrameAck" {
		// Its sessionId is the screencast frame's number, not a CDP session.
		return m, stringField(params, "targetId", &m.Params.TargetID)
	}
	return m, stringField(params, "targetId", &m.Params.TargetID) && stringField(params, "sessionId", &m.Params.SessionID)
}

// stringField sets *dst to the string at key; false when key holds anything
// but a string.
func stringField(m map[string]json.RawMessage, key string, dst *string) bool {
	raw, ok := m[key]
	if !ok {
		return true
	}
	if len(raw) == 0 || raw[0] != '"' {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

// pendingKey names an attach command by the session it was sent on and its
// id: replies carry both, and ids repeat across sessions.
func pendingKey(session string, id json.RawMessage) string {
	return session + "\x00" + string(id)
}

// current returns the session's tab owners, read at most every
// OwnerCacheFor. The read time is taken before the read, so an owner change
// stored before a read began is never served for longer than OwnerCacheFor.
func (g *ownerGate) current(ctx context.Context) (map[string]TabOwner, bool, bool) {
	if time.Since(g.read) >= OwnerCacheFor {
		at := time.Now()
		rctx, cancel := context.WithTimeout(ctx, OwnerReadMax)
		owners, err := g.load(rctx, g.session)
		cancel()
		g.read = at
		if err == nil && time.Since(at) >= OwnerReadMax {
			err = context.DeadlineExceeded
		}
		if err != nil {
			g.unknown = true
		} else {
			g.owners, g.loaded, g.unknown = owners, true, false
		}
	}
	return g.owners, g.loaded, g.unknown
}

// refuse returns the CDP error reply for a client message that ownership
// does not allow, else nil.
func (g *ownerGate) refuse(ctx context.Context, msg []byte) []byte {
	if g == nil {
		return nil
	}
	m, ok := parseCDP(msg)
	g.mu.Lock()
	defer g.mu.Unlock()
	// Attach commands are remembered whatever the owners are: ownership can
	// start while the connection is open.
	if ok && len(m.ID) > 0 {
		switch m.Method {
		case "Target.attachToTarget":
			g.pending[pendingKey(m.SessionID, m.ID)] = m.Params.TargetID
		case "Target.attachToBrowserTarget":
			g.pending[pendingKey(m.SessionID, m.ID)] = browserLevel
		}
	}
	owners, loaded, unknown := g.current(ctx)
	if !ok {
		// Read differently by Chromium than by this gate, or not at all:
		// refused unless the session surely has no owned tabs (then the
		// navigation filter refuses what Chromium would not read).
		if loaded && !unknown && len(owners) == 0 {
			return nil
		}
		return ownerError(m, malformed, false)
	}
	if why, retry := g.decide(ctx, m, owners, loaded, unknown, nil, 0); why != "" {
		return ownerError(m, why, retry)
	}
	return nil
}

const malformed = "tab_owner_malformed: tabs of this session are owned, and this message is not a JSON object with unique, exact keys " +
	"whose method, sessionId, params.targetId and params.sessionId are strings"

// decide returns why m may not be sent ("" when it may), and whether a
// retry can succeed. base is where m goes when it names no session or
// target: the connection's page, or for a message carried by
// Target.sendMessageToTarget the target that carries it (nil for none).
func (g *ownerGate) decide(ctx context.Context, m cdpMessage, owners map[string]TabOwner, loaded, unknown bool, base *tabref.Ref, depth int) (string, bool) {
	if m.Method == "Target.sendMessageToTarget" && (len(owners) > 0 || unknown) {
		// Judged by the message it carries, at the target it goes to.
		if depth >= ownerNestLimit {
			return malformed, false
		}
		raw, err := m.params.String("message")
		inner, ok := parseCDP([]byte(raw))
		if err != nil || !ok {
			return malformed, false
		}
		// It goes to the session or target its params name, wherever it
		// is sent from.
		to, err := g.targetOf(ctx, cdpMessage{Params: m.Params}, nil)
		if err != nil {
			return "tab_owner_unknown: could not read the tabs of this session; retry " + m.Method + " shortly", true
		}
		return g.decide(ctx, inner, owners, loaded, unknown, &to, depth+1)
	}
	driving := drivesTab(m.Method, m.params)
	retry := "could not check who owns the tabs of this session; retry " + m.Method + " shortly"
	if unknown && !loaded {
		// Nothing is known yet: acting commands wait for a good read.
		if driving || sessionWide[m.Method] {
			return "tab_owner_unknown: " + retry, true
		}
		return "", false
	}
	if len(owners) == 0 {
		if unknown && (driving || sessionWide[m.Method]) {
			return "tab_owner_unknown: " + retry, true
		}
		return "", false
	}
	if sessionWide[m.Method] {
		if unknown {
			return "tab_owner_unknown: " + retry, true
		}
		for page, o := range owners {
			if o.Owner != g.principal {
				return "tab_owned_by_other: " + m.Method + " changes every tab, and tab " + page + " is owned by " + o.Owner, false
			}
		}
	}
	if base == nil && g.page != "" {
		// A page connection's own traffic goes to its page, if it is one.
		p, err := g.lookup(ctx, g.page)
		if err != nil {
			return g.unread(m, driving, owners)
		}
		base = &p
	}
	target, err := g.targetOf(ctx, m, base)
	if err != nil {
		return g.unread(m, driving, owners)
	}
	switch target.Kind() {
	case tabref.Browser:
		// Tracing on the browser target records every tab's URLs.
		if m.Method == "Tracing.start" && anyPrivate(owners, g.principal) {
			return "tab_private: a tab is private to another principal, and Tracing.start on the browser records every tab; trace a tab of your own", false
		}
		return "", false
	case tabref.Unknown:
		if driving {
			return "tab_owner_unknown_target: tabs of this session are owned, and " + m.Method + " goes to a target that is not a tab this gateway knows " +
				"(a service or shared worker, or a frame named by its id); attach to the page target", false
		}
		if !lettingGo[m.Method] {
			for page, o := range owners {
				if o.Private && o.Owner != g.principal {
					return "tab_private: tab " + page + " is private to " + o.Owner + ", and " + m.Method + " goes to a target this gateway cannot tell apart from it", false
				}
			}
		}
		return "", false
	}
	tab := target.Tab()
	if err := g.loadChains(ctx, owners, tab); err != nil {
		return g.unread(m, driving, owners)
	}
	pages := tabref.Listed(g.openers)
	o, via, owned := pages.OwnerOf(owners, target)
	if !owned || o.Owner == g.principal {
		if unknown && driving {
			return "tab_owner_unknown: could not check who owns tab " + tab + "; retry " + m.Method + " shortly", true
		}
		if driving {
			// A tab's page can script the page that opened it
			// (window.opener) and the pages it opened (window.open
			// handles): while another owner has one, this tab is not driven.
			if page, x, linked := pages.Linked(owners, target, g.principal); linked {
				return "tab_linked: tab " + tab + " and tab " + page + ", which " + x.Owner + " owns, are linked by window.opener, so its pages can script that tab; " +
					m.Method + " is refused until " + page + " is given back or closed", false
			}
		}
		return "", false
	}
	if via != "" {
		via = " (it was opened from a tab " + o.Owner + " owns)"
	}
	if o.Private && !lettingGo[m.Method] {
		return "tab_private: tab " + tab + " is private to " + o.Owner + via + "; " + m.Method + " is refused", false
	}
	if driving {
		return "tab_owned_by_other: tab " + tab + " is owned by " + o.Owner + via + "; " + m.Method + " is refused (reading commands still work)", false
	}
	return "", false
}

// unread is the reply when the tabs could not be read: acting commands, and
// all while another principal keeps a tab private, wait for a good read.
func (g *ownerGate) unread(m cdpMessage, driving bool, owners map[string]TabOwner) (string, bool) {
	if driving || anyPrivate(owners, g.principal) {
		return "tab_owner_unknown: could not read the tabs of this session; retry " + m.Method + " shortly", true
	}
	return "", false
}

// lettingGo are commands that only let a target go its own way: detaching
// from it, and letting a target this client's auto-attach paused start
// (refusing that would leave another owner's new popup, frame or worker
// waiting forever). They reveal nothing, so they pass even on a private tab.
var lettingGo = map[string]bool{"Target.detachFromTarget": true, "Runtime.runIfWaitingForDebugger": true}

func anyPrivate(owners map[string]TabOwner, principal string) bool {
	for _, o := range owners {
		if o.Private && o.Owner != principal {
			return true
		}
	}
	return false
}

// loadChains reads the openers of tab and of every owned tab, up their
// chains, so the owners and links of tab can be decided.
func (g *ownerGate) loadChains(ctx context.Context, owners map[string]TabOwner, tab string) error {
	walk := func(p string) error {
		for range 16 {
			op, page, err := g.openerOf(ctx, p)
			if err != nil || !page || op == "" {
				return err
			}
			p = op
		}
		return nil
	}
	if err := walk(tab); err != nil {
		return err
	}
	for page := range owners {
		if err := walk(page); err != nil {
			return err
		}
	}
	return nil
}

// openerOf is the page that opened target and can script it, and whether
// the browser lists target as a page at all. A page's opener never changes,
// and an id that is not a page now never becomes one, so each is read once.
func (g *ownerGate) openerOf(ctx context.Context, target string) (opener string, page bool, err error) {
	if op, ok := g.openers[target]; ok {
		return op, true, nil
	}
	if target == "" || g.notPages[target] || g.links == nil {
		return "", false, nil
	}
	rctx, cancel := context.WithTimeout(ctx, OwnerReadMax)
	all, err := g.links(rctx)
	cancel()
	if err != nil {
		return "", false, err
	}
	for t, op := range all {
		g.openers[t] = op
	}
	if _, ok := g.openers[target]; !ok {
		g.notPages[target] = true // a frame, a worker, a closed page or a made-up id
		return "", false, nil
	}
	return g.openers[target], true, nil
}

// lookup is what target id names: a tab when the browser lists it as a page
// target, else tabref.Unknown.
func (g *ownerGate) lookup(ctx context.Context, id string) (tabref.Ref, error) {
	if _, _, err := g.openerOf(ctx, id); err != nil {
		return tabref.Ref{}, err
	}
	return tabref.Listed(g.openers).Lookup(id), nil
}

// sessionRef is where a CDP session leads.
func (g *ownerGate) sessionRef(ctx context.Context, s sessionTo) (tabref.Ref, error) {
	if !s.underPage {
		return s.ref, nil
	}
	p, err := g.lookup(ctx, g.page)
	if err != nil {
		return tabref.Ref{}, err
	}
	return tabref.ChildOf(p, s.typ), nil
}

// targetOf is the target a message acts on. base is where a message goes
// that names no session or target (nil for the browser target).
func (g *ownerGate) targetOf(ctx context.Context, m cdpMessage, base *tabref.Ref) (tabref.Ref, error) {
	if base != nil && m.SessionID == "" && m.Params.TargetID == "" && m.Params.SessionID == "" {
		return *base, nil
	}
	if m.SessionID != "" {
		if s, ok := g.sessions[m.SessionID]; ok {
			r, err := g.sessionRef(ctx, s)
			if err != nil || r.Kind() != tabref.Browser {
				return r, err
			}
		} else if id, ok := g.attaching[m.SessionID]; ok {
			// Attached with no attachedToTarget event yet: a tab only if
			// the browser lists it as a page.
			return g.lookup(ctx, id)
		} else {
			return tabref.Ref{}, nil
		}
	}
	// The browser target: commands that name a target or session act on it.
	if m.Params.TargetID != "" {
		if s, ok := g.children[m.Params.TargetID]; ok {
			return g.sessionRef(ctx, s)
		}
		return g.lookup(ctx, m.Params.TargetID)
	}
	if m.Params.SessionID != "" {
		if s, ok := g.sessions[m.Params.SessionID]; ok {
			r, err := g.sessionRef(ctx, s)
			if err != nil || r.Kind() != tabref.Browser {
				return r, err
			}
		}
		return tabref.Ref{}, nil
	}
	return tabref.BrowserTarget, nil
}

// tap returns the observer of browser-to-client messages that maps CDP
// sessions to pages.
func (g *ownerGate) tap() func() *ownerTap {
	if g == nil {
		return nil
	}
	return func() *ownerTap { return &ownerTap{g: g} }
}

// ownerTapLimit is the largest message the tap reads: attach replies and
// events are small, screenshots and bodies are skipped unread.
const ownerTapLimit = 64 << 10

type ownerTap struct {
	g    *ownerGate
	data []byte
	skip bool
}

func (t *ownerTap) Write(p []byte) (int, error) {
	if !t.skip {
		if len(t.data)+len(p) > ownerTapLimit {
			t.skip, t.data = true, nil
		} else {
			t.data = append(t.data, p...)
		}
	}
	return len(p), nil
}

func (t *ownerTap) Abort() { t.data, t.skip = nil, true }

var (
	attachedEvent = []byte(`"Target.attachedToTarget"`)
	detachedEvent = []byte(`"Target.detachedFromTarget"`)
	sessionField  = []byte(`"sessionId"`)
)

// Finish runs before the message reaches the client, so a session is mapped
// before the client can use it.
func (t *ownerTap) Finish() {
	if t.skip || len(t.data) == 0 {
		return
	}
	t.g.observe(t.data)
}

func (g *ownerGate) observe(data []byte) {
	attached, detached := bytes.Contains(data, attachedEvent), bytes.Contains(data, detachedEvent)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !attached && !detached && (len(g.pending) == 0 || !bytes.Contains(data, sessionField)) {
		return
	}
	var m struct {
		ID        json.RawMessage `json:"id"`
		Method    string          `json:"method"`
		SessionID string          `json:"sessionId"`
		Result    struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
		Params struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				TargetID        string `json:"targetId"`
				Type            string `json:"type"`
				OpenerID        string `json:"openerId"`
				CanAccessOpener *bool  `json:"canAccessOpener"`
			} `json:"targetInfo"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.Method {
	case "Target.attachedToTarget":
		info := m.Params.TargetInfo
		if info.Type == "page" && info.TargetID != "" {
			g.openers[info.TargetID] = LinkedOpener(info.OpenerID, info.CanAccessOpener)
			delete(g.notPages, info.TargetID)
		}
		var to sessionTo // tabref.Unknown
		parent, hasParent := g.sessions[m.SessionID]
		if m.SessionID == "" {
			hasParent = false
			if g.page != "" {
				// Auto-attached from a page connection's own session.
				parent, hasParent = sessionTo{underPage: true, typ: "iframe"}, true
			}
		}
		switch {
		case info.Type == "page":
			to.ref = tabref.Listed(g.openers).Lookup(info.TargetID)
		case info.Type == "browser":
			to.ref = tabref.BrowserTarget
		case !hasParent:
		case parent.underPage:
			// A child of the page connection's page, if it is one.
			if tabref.ChildType(parent.typ) && tabref.ChildType(info.Type) {
				to = sessionTo{underPage: true, typ: info.Type}
			}
		default:
			// A frame or dedicated worker of a tab is that tab's; a service
			// or shared worker is no one tab's.
			to.ref = tabref.ChildOf(parent.ref, info.Type)
		}
		if m.Params.SessionID != "" {
			g.sessions[m.Params.SessionID] = to
			delete(g.attaching, m.Params.SessionID)
		}
		if info.TargetID != "" && info.Type != "page" && (to.underPage || to.ref.Kind() == tabref.Child) {
			g.children[info.TargetID] = to
		}
		return
	case "Target.detachedFromTarget":
		delete(g.sessions, m.Params.SessionID)
		delete(g.attaching, m.Params.SessionID)
		return
	}
	if len(m.ID) == 0 || m.Result.SessionID == "" {
		return
	}
	key := pendingKey(m.SessionID, m.ID)
	target, ok := g.pending[key]
	if !ok {
		return
	}
	delete(g.pending, key)
	if _, known := g.sessions[m.Result.SessionID]; known {
		return // the attachedToTarget event came first and knows the target type
	}
	if target == browserLevel {
		g.sessions[m.Result.SessionID] = sessionTo{ref: tabref.BrowserTarget}
	} else {
		// Without the event the target's type is unknown: only a target the
		// browser lists as a page counts as a tab (targetOf).
		g.attaching[m.Result.SessionID] = target
	}
}

// bothTaps feeds one message to two taps.
type bothTaps [2]wsrelay.Tap

func (t bothTaps) Write(p []byte) (int, error) {
	_, _ = t[0].Write(p)
	return t[1].Write(p)
}
func (t bothTaps) Finish() { t[0].Finish(); t[1].Finish() }
func (t bothTaps) Abort()  { t[0].Abort(); t[1].Abort() }

func ownerError(m cdpMessage, text string, retryable bool) []byte {
	e := map[string]any{"code": -32000, "message": text}
	if retryable {
		e["data"] = "retryable"
	}
	r := map[string]any{"id": m.ID, "error": e}
	if m.SessionID != "" {
		r["sessionId"] = m.SessionID
	}
	b, _ := json.Marshal(r)
	return b
}

// LinkedOpener is the opener a page can script: openerId, unless Chromium
// says the page cannot reach it (noopener). A browser that does not say is
// taken to allow it.
func LinkedOpener(openerID string, canAccess *bool) string {
	if canAccess != nil && !*canAccess {
		return ""
	}
	return openerID
}

// PageOpeners reads every page target of a session's browser and the page
// that opened it, when it can still script that page (LinkedOpener): one
// Target.getTargets on the agent's browser endpoint. agentURL is the
// session agent's base URL.
func PageOpeners(ctx context.Context, agentURL, token string) (map[string]string, error) {
	u, err := url.Parse(agentURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid session agent endpoint")
	}
	u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "http")
	u.Path, u.RawPath, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/")+contract.AgentPathBrowserCDP, "", "", ""
	c, err := wsrelay.Dial(ctx, u.String(), token, nil)
	if err != nil {
		return nil, err
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	c.SetReadLimit(wsrelay.ReadLimit)
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Target.getTargets"}`)); err != nil {
		return nil, err
	}
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return nil, err
		}
		var reply struct {
			ID    int64 `json:"id"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Result struct {
				TargetInfos []struct {
					TargetID        string `json:"targetId"`
					Type            string `json:"type"`
					OpenerID        string `json:"openerId"`
					CanAccessOpener *bool  `json:"canAccessOpener"`
				} `json:"targetInfos"`
			} `json:"result"`
		}
		if json.Unmarshal(data, &reply) != nil || reply.ID != 1 {
			continue // an event
		}
		if reply.Error != nil {
			return nil, errors.New("Target.getTargets: " + reply.Error.Message)
		}
		out := map[string]string{}
		for _, t := range reply.Result.TargetInfos {
			if t.Type == "page" {
				out[t.TargetID] = LinkedOpener(t.OpenerID, t.CanAccessOpener)
			}
		}
		return out, nil
	}
}
