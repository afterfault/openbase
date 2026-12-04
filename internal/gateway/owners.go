// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/navpolicy"
)

// TabOwner is who may drive one tab (CDP page target) of a session: Owner
// is "human" or "agent:<client label>". A private tab is also hidden from
// every client but its owner.
type TabOwner struct {
	Owner   string
	Private bool
}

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
	"Browser.close": true, "Browser.crash": true, "Browser.crashGpuProcess": true,
	"Storage.clearCookies": true, "Storage.clearDataForOrigin": true, "Storage.clearDataForStorageKey": true,
	"Network.clearBrowserCookies": true, "Network.clearBrowserCache": true, "Target.disposeBrowserContext": true,
}

// ownerActing are commands that change another client's tab besides the
// ones acting lists: refused on a tab owned by someone else.
var ownerActing = map[string]bool{
	"Target.exposeDevToolsProtocol": true, "Page.addScriptToEvaluateOnNewDocument": true, "Page.setBypassCSP": true,
	"Page.setInterceptFileChooserDialog": true, "Network.setRequestInterception": true, "Network.emulateNetworkConditions": true,
	"Network.setExtraHTTPHeaders": true, "Network.setBlockedURLs": true, "Network.setUserAgentOverride": true,
}

// drivesTab reports whether a command changes the tab it goes to.
func drivesTab(method string) bool {
	if acting(method) || ownerActing[method] {
		return true
	}
	for _, p := range []string{"Emulation.", "Fetch.", "Debugger."} {
		if strings.HasPrefix(method, p) {
			return true
		}
	}
	return false
}

// Where a CDP session leads, besides a page target id.
const (
	browserLevel  = "\x00browser" // the browser target: commands on it name their target in params
	unknownTarget = "\x00unknown" // a target that is no tab: no one owns it, so acting on it is refused while tabs are owned
)

// ownerGate enforces tab ownership on one CDP connection. It learns which
// CDP session leads to which page from the browser's replies and
// Target.attachedToTarget events (tap), and decides each client message
// (refuse). A session with no owned tabs is not restricted at all. On a
// page connection, messages without a sessionId go to its page; sessions
// it attaches (to other targets, or to the browser) are mapped like on a
// browser connection.
type ownerGate struct {
	session   string
	principal string
	page      string // the page of a /devtools/page/<id> connection; "" on a browser connection
	load      func(ctx context.Context, session string) (map[string]TabOwner, error)

	mu       sync.Mutex
	read     time.Time
	owners   map[string]TabOwner
	loaded   bool              // owners came from a successful read
	unknown  bool              // the last read failed
	sessions map[string]string // CDP session id: page target id, browserLevel or unknownTarget
	pending  map[string]string // pendingKey of an attach command: the target it attaches to (browserLevel for attachToBrowserTarget)
}

func newOwnerGate(session, principal, page string, load func(ctx context.Context, session string) (map[string]TabOwner, error)) *ownerGate {
	if load == nil {
		return nil
	}
	return &ownerGate{session: session, principal: principal, page: page, load: load, sessions: map[string]string{}, pending: map[string]string{}}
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
		return ownerError(m, "tab_owner_malformed: tabs of this session are owned, and this message is not a JSON object with unique, exact keys "+
			"whose method, sessionId, params.targetId and params.sessionId are strings", false)
	}
	if unknown && !loaded {
		// Nothing is known yet: acting commands wait for a good read.
		if drivesTab(m.Method) || sessionWide[m.Method] {
			return ownerError(m, "tab_owner_unknown: could not check who owns the tabs of this session; retry "+m.Method+" shortly", true)
		}
		return nil
	}
	if len(owners) == 0 {
		if unknown && (drivesTab(m.Method) || sessionWide[m.Method]) {
			return ownerError(m, "tab_owner_unknown: could not check who owns the tabs of this session; retry "+m.Method+" shortly", true)
		}
		return nil
	}
	if sessionWide[m.Method] {
		if unknown {
			return ownerError(m, "tab_owner_unknown: could not check who owns the tabs of this session; retry "+m.Method+" shortly", true)
		}
		for page, o := range owners {
			if o.Owner != g.principal {
				return ownerError(m, "tab_owned_by_other: "+m.Method+" changes every tab, and tab "+page+" is owned by "+o.Owner, false)
			}
		}
	}
	target := g.targetOf(m, owners)
	if target == unknownTarget {
		if drivesTab(m.Method) {
			return ownerError(m, "tab_owner_unknown_target: tabs of this session are owned, and "+m.Method+" goes to a target that is not a tab this gateway knows; attach to the page target", false)
		}
		if m.Method != "Target.detachFromTarget" {
			for page, o := range owners {
				if o.Private && o.Owner != g.principal {
					return ownerError(m, "tab_private: tab "+page+" is private to "+o.Owner+", and "+m.Method+" goes to a target this gateway cannot tell apart from it", false)
				}
			}
		}
		return nil
	}
	if target == "" || target == browserLevel {
		return nil
	}
	o, ok := owners[target]
	if !ok || o.Owner == g.principal {
		if unknown && drivesTab(m.Method) {
			return ownerError(m, "tab_owner_unknown: could not check who owns tab "+target+"; retry "+m.Method+" shortly", true)
		}
		return nil
	}
	if o.Private && m.Method != "Target.detachFromTarget" {
		return ownerError(m, "tab_private: tab "+target+" is private to "+o.Owner+"; "+m.Method+" is refused", false)
	}
	if drivesTab(m.Method) {
		return ownerError(m, "tab_owned_by_other: tab "+target+" is owned by "+o.Owner+"; "+m.Method+" is refused (reading commands still work)", false)
	}
	return nil
}

// targetOf is the page target a message acts on: "" when it names none.
func (g *ownerGate) targetOf(m cdpMessage, owners map[string]TabOwner) string {
	if g.page != "" && m.SessionID == "" && m.Params.TargetID == "" && m.Params.SessionID == "" {
		// A page connection's own traffic goes to its page.
		return g.page
	}
	if m.SessionID != "" {
		t, ok := g.sessions[m.SessionID]
		if !ok {
			return unknownTarget
		}
		if id, ok := strings.CutPrefix(t, "attach:"); ok {
			// Attached with no attachedToTarget event yet: a page only if
			// it is one the owners list.
			if _, owned := owners[id]; owned {
				return id
			}
			return unknownTarget
		}
		if t != browserLevel {
			return t
		}
	}
	// The browser target: commands that name a target or session act on it.
	if m.Params.TargetID != "" {
		if t, ok := g.sessions["target:"+m.Params.TargetID]; ok {
			return t
		}
		return m.Params.TargetID
	}
	if m.Params.SessionID != "" {
		if t, ok := g.sessions[m.Params.SessionID]; ok && t != browserLevel && !strings.HasPrefix(t, "attach:") {
			return t
		}
		return unknownTarget
	}
	return browserLevel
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
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfo"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.Method {
	case "Target.attachedToTarget":
		info := m.Params.TargetInfo
		to := unknownTarget
		parent, hasParent := g.sessions[m.SessionID]
		if m.SessionID == "" && g.page != "" {
			// Auto-attached from a page connection's own session.
			parent, hasParent = g.page, true
		}
		switch {
		case info.Type == "page":
			to = info.TargetID
		case info.Type == "browser":
			to = browserLevel
		case hasParent && parent != browserLevel && parent != unknownTarget:
			// A frame, worker or other child of a page is that page's.
			to = parent
		}
		if m.Params.SessionID != "" {
			g.sessions[m.Params.SessionID] = to
		}
		if info.TargetID != "" && info.Type != "page" && to != unknownTarget && to != browserLevel {
			g.sessions["target:"+info.TargetID] = to
		}
		return
	case "Target.detachedFromTarget":
		delete(g.sessions, m.Params.SessionID)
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
		g.sessions[m.Result.SessionID] = browserLevel
	} else {
		// Without the event the target's type is unknown: only a target the
		// owners list as a tab counts as one.
		g.sessions[m.Result.SessionID] = "attach:" + target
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
