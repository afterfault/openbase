// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Out-of-process iframes. With site isolation a cross-site iframe runs in a
// renderer of its own: the page's CDP session cannot read its accessibility
// tree or act on its elements. With frames on, each tab auto-attaches its
// iframe targets (and theirs, for nested ones), snapshots walk each frame's
// tree on the frame's own session, and the frame's elements get refs that
// name the frame: f2e42 is element 42 of the tab's second attached frame.
// Commands on such a ref go to the frame's session; element boxes come back
// in the page's viewport coordinates, so mouse input still goes to the page.
//
// Frames are on for the local MCP tools (WithFrames) and off elsewhere;
// OPENBASE_OOPIF decides for both when it is set.

// oopifEnv turns out-of-process iframe support on or off for new connections.
const oopifEnv = "OPENBASE_OOPIF"

// oopifFromEnv is the environment's choice, or def when it makes none.
func oopifFromEnv(def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(oopifEnv))) {
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	}
	return def
}

// WithFrames makes a connection read and act on out-of-process iframes
// unless OPENBASE_OOPIF turns them off. Its caller must take frame refs
// (f2e42) as they are.
func WithFrames(b *Browser) { b.oopif = oopifFromEnv(true) }

// A frame-qualified ref packs the frame's sequence number above the
// backend node ID, whose values Chromium keeps within 32 bits.
const (
	frameShift  = 32
	backendMask = 1<<frameShift - 1
	maxFrameSeq = 1<<31 - 1
	// maxOOPFrames bounds the frames one tab keeps attached.
	maxOOPFrames = 64
	// maxObjects bounds the remembered owners of remote objects.
	maxObjects = 4096
)

// qualify makes a frame's backend node ID a ref ID; seq 0 is the page.
func qualify(seq, backend int64) int64 {
	if seq == 0 || backend <= 0 {
		return backend
	}
	return seq<<frameShift | backend
}

// splitRef is qualify's inverse.
func splitRef(id int64) (seq, backend int64) { return id >> frameShift, id & backendMask }

// oopFrame is one attached out-of-process iframe. It is never changed once
// it is in oopState.frames; a new document or a crash replaces it.
type oopFrame struct {
	seq     int64
	frameID string // the frame's ID, which is also its target's
	session string
	parent  string // the session it was attached through: the tab's or another frame's
	// gone is closed when the frame detaches or its renderer crashes, so
	// calls waiting on its session end: Chromium answers neither.
	gone    chan struct{}
	crashed bool
}

// oopState is a tab's attached frames. b.mu guards it.
type oopState struct {
	frames  map[string]*oopFrame // by session
	next    int64
	objects map[string]string // remote object ID to the frame session that made it
	// unattached holds iframes a snapshot waited for in vain, so later
	// snapshots do not wait for them again.
	unattached map[string]bool
}

// maxUnattached bounds oopState.unattached.
const maxUnattached = 256

func newOOPState() *oopState {
	return &oopState{frames: map[string]*oopFrame{}, objects: map[string]string{}, unattached: map[string]bool{}}
}

func (s *oopState) bySeq(seq int64) *oopFrame {
	for _, f := range s.frames {
		if f.seq == seq {
			return f
		}
	}
	return nil
}

func (s *oopState) byFrameID(id string) *oopFrame {
	for _, f := range s.frames {
		if f.frameID == id {
			return f
		}
	}
	return nil
}

// frameSession finds the tab and frame a session belongs to. b.mu is held.
func (b *Browser) frameSession(session string) (*Tab, *oopFrame) {
	for _, t := range b.tabs {
		if t.oop != nil {
			if f := t.oop.frames[session]; f != nil {
				return t, f
			}
		}
	}
	return nil, nil
}

// autoAttach is the command that makes a session attach its iframe targets.
var autoAttach = map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}

// frameAttached registers an iframe target a tab or frame session
// auto-attached; it lets go of other targets (workers) that came with it.
// It runs on the reader goroutine.
func (b *Browser) frameAttached(e event) {
	var p struct {
		SessionID  string     `json:"sessionId"`
		TargetInfo targetInfo `json:"targetInfo"`
		Waiting    bool       `json:"waitingForDebugger"`
	}
	if e.session == "" || json.Unmarshal(e.params, &p) != nil || p.SessionID == "" {
		return
	}
	b.mu.Lock()
	tab := b.tabBySession(e.session)
	if tab == nil {
		tab, _ = b.frameSession(e.session)
	}
	keep := tab != nil && p.TargetInfo.Type == "iframe"
	if keep {
		if tab.oop == nil {
			tab.oop = newOOPState()
		}
		keep = len(tab.oop.frames) < maxOOPFrames && tab.oop.next < maxFrameSeq
	}
	if keep {
		// A new seq on every attach: a frame that navigated to another
		// site has a new renderer, whose node IDs mean other elements.
		tab.oop.next++
		tab.oop.frames[p.SessionID] = &oopFrame{seq: tab.oop.next, frameID: p.TargetInfo.TargetID, session: p.SessionID, parent: e.session, gone: make(chan struct{})}
		delete(tab.oop.unattached, p.TargetInfo.TargetID)
	}
	b.mu.Unlock()
	if !keep {
		if p.Waiting {
			b.c.send(p.SessionID, "Runtime.runIfWaitingForDebugger", nil)
		}
		// Sent on the root session, this leaves an auto-attached target attached.
		b.c.send(e.session, "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID})
		return
	}
	// Frames nested in this one attach through its session. A frame that
	// navigates keeps its target and session, even to another site, so
	// Page.frameNavigated is what says its document changed;
	// Inspector.targetCrashed says its renderer died.
	b.c.send(p.SessionID, "Target.setAutoAttach", autoAttach)
	b.c.send(p.SessionID, "Page.enable", nil)
	b.c.send(p.SessionID, "Inspector.enable", nil)
	if p.Waiting {
		b.c.send(p.SessionID, "Runtime.runIfWaitingForDebugger", nil)
	}
}

// frameDetached forgets a frame whose target went away: its refs move to
// the tab's earlier ones, so using them says the frame changed.
func (b *Browser) frameDetached(params json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	tab, f := b.frameSession(p.SessionID)
	if f == nil {
		return
	}
	delete(tab.oop.frames, f.session)
	f.end()
	retireFrame(tab, f)
}

// end closes gone, unless a crash already did.
func (f *oopFrame) end() {
	if f.gone != nil && !f.crashed {
		close(f.gone)
	}
}

// frameEvent handles an event of an attached frame's own session. b.mu is
// held.
func (b *Browser) frameEvent(e event) {
	tab, f := b.frameSession(e.session)
	if f == nil {
		return
	}
	switch e.method {
	case "Page.frameStartedNavigating":
		// Sent when a navigation starts, before the new document exists.
		// Retiring the old document's refs here, and not only on
		// Page.frameNavigated, closes the window in which a snapshot can
		// read the new document before frameNavigated arrives.
		var p struct {
			FrameID        string `json:"frameId"`
			NavigationType string `json:"navigationType"`
		}
		if json.Unmarshal(e.params, &p) == nil && p.FrameID == f.frameID && !strings.HasSuffix(strings.ToLower(p.NavigationType), "samedocument") {
			b.frameNewDocument(tab, f)
		}
	case "Page.frameNavigated":
		var p struct {
			Frame struct{ ID string }
		}
		if json.Unmarshal(e.params, &p) == nil && p.Frame.ID == f.frameID {
			b.frameNewDocument(tab, f)
		}
	case "Inspector.targetCrashed":
		frameCrashed(tab, f)
	}
}

// frameNewDocument gives a frame that navigated a new seq: refs into its
// old document then answer that their frame changed, and cannot alias
// elements of the new one. b.mu is held.
func (b *Browser) frameNewDocument(tab *Tab, f *oopFrame) {
	retireFrame(tab, f)
	if tab.oop.next >= maxFrameSeq {
		delete(tab.oop.frames, f.session)
		f.end()
		b.c.send(f.parent, "Target.detachFromTarget", map[string]any{"sessionId": f.session})
		return
	}
	tab.oop.next++
	n := *f
	n.seq = tab.oop.next
	if n.crashed {
		// The frame loaded again after a crash, in a new renderer.
		n.crashed, n.gone = false, make(chan struct{})
	}
	tab.oop.frames[f.session] = &n
}

// frameCrashed marks a frame whose renderer died. It stays attached, so a
// later document in it gets a new seq; until then calls on it fail at once.
// b.mu is held.
func frameCrashed(tab *Tab, f *oopFrame) {
	if f.crashed {
		return
	}
	f.end()
	n := *f
	n.crashed = true
	tab.oop.frames[f.session] = &n
}

// retireFrame moves the refs of a frame's current seq to the tab's earlier
// ones and forgets the remote objects its session made. b.mu is held.
func retireFrame(tab *Tab, f *oopFrame) {
	for id, s := range tab.oop.objects {
		if s == f.session {
			delete(tab.oop.objects, id)
		}
	}
	for id := range tab.refs {
		if seq, _ := splitRef(id); seq == f.seq {
			if tab.old == nil {
				tab.old = map[int64]bool{}
			}
			tab.old[id] = true
			delete(tab.refs, id)
		}
	}
}

// errFrameGone is a frame-qualified ref whose frame is no longer attached.
func errFrameGone(id int64) error {
	return &StaleError{Target: Target{Ref: Ref(id)}, Gone: fmt.Sprintf("element %s was in a frame that is no longer on the page (it closed or navigated); take a new snapshot", Ref(id))}
}

// errFrameCrashed is a frame-qualified ref whose frame's renderer died.
func errFrameCrashed(id int64) error {
	return &StaleError{Target: Target{Ref: Ref(id)}, Gone: fmt.Sprintf("element %s is in a frame whose page crashed; reload the page or take a new snapshot", Ref(id))}
}

// ErrFrameLost is a command on an out-of-process frame's session that
// ended because the frame detached or its renderer crashed.
var ErrFrameLost = errors.New("the frame this command went to closed or crashed; take a new snapshot")

// route picks the session a command goes to: a frame-qualified
// backendNodeId, or a remote object a frame made, sends it to that frame
// with the frame's own node ID. f is nil for the tab's own session.
func (b *Browser) route(t *Tab, params any) (session string, out any, f *oopFrame, err error) {
	m, ok := params.(map[string]any)
	if !ok {
		return t.session, params, nil, nil
	}
	if v, ok := m["backendNodeId"].(int64); ok {
		seq, backend := splitRef(v)
		if seq == 0 {
			return t.session, params, nil, nil
		}
		b.mu.Lock()
		if t.oop != nil {
			f = t.oop.bySeq(seq)
		}
		b.mu.Unlock()
		if f == nil {
			return "", nil, nil, errFrameGone(v)
		}
		if f.crashed {
			return "", nil, nil, errFrameCrashed(v)
		}
		c := make(map[string]any, len(m))
		for k, v := range m {
			c[k] = v
		}
		c["backendNodeId"] = backend
		return f.session, c, f, nil
	}
	if id, ok := m["objectId"].(string); ok && id != "" {
		b.mu.Lock()
		if t.oop != nil {
			if s := t.oop.objects[id]; s != "" {
				f = t.oop.frames[s]
			}
		}
		b.mu.Unlock()
		if f != nil {
			return f.session, params, f, nil
		}
	}
	return t.session, params, nil, nil
}

var (
	backendIDs = regexp.MustCompile(`"backendNodeId":(\d+)`)
	objectIDs  = regexp.MustCompile(`"objectId":"((?:[^"\\]|\\.)*)"`)
)

// fromFrame makes a frame's answer read like the page's: node IDs become
// frame-qualified refs, remote objects are remembered as the frame's, and
// element boxes move to the page's viewport coordinates.
func (b *Browser) fromFrame(ctx context.Context, t *Tab, f *oopFrame, method string, raw json.RawMessage) (json.RawMessage, error) {
	raw = backendIDs.ReplaceAllFunc(raw, func(m []byte) []byte {
		n, err := strconv.ParseInt(string(m[len(`"backendNodeId":`):]), 10, 64)
		if err != nil || n <= 0 || n > backendMask {
			return m
		}
		return []byte(`"backendNodeId":` + strconv.FormatInt(qualify(f.seq, n), 10))
	})
	if ms := objectIDs.FindAllSubmatch(raw, -1); len(ms) > 0 {
		b.mu.Lock()
		if t.oop != nil {
			if len(t.oop.objects)+len(ms) > maxObjects {
				t.oop.objects = map[string]string{}
			}
			for _, m := range ms {
				var id string
				if json.Unmarshal(append(append([]byte{'"'}, m[1]...), '"'), &id) == nil {
					t.oop.objects[id] = f.session
				}
			}
		}
		b.mu.Unlock()
	}
	if method != "DOM.getContentQuads" && method != "DOM.getBoxModel" {
		return raw, nil
	}
	dx, dy, err := b.frameOffset(ctx, t, f)
	if err != nil {
		return nil, err
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	shift := func(q any) {
		if a, ok := q.([]any); ok {
			for i := range a {
				if x, ok := a[i].(float64); ok {
					if i%2 == 0 {
						a[i] = x + dx
					} else {
						a[i] = x + dy
					}
				}
			}
		}
	}
	if quads, ok := v["quads"].([]any); ok {
		for _, q := range quads {
			shift(q)
		}
	}
	if model, ok := v["model"].(map[string]any); ok {
		for _, k := range []string{"content", "padding", "border", "margin"} {
			shift(model[k])
		}
	}
	return json.Marshal(v)
}

// frameOffset is where a frame's viewport starts in the page's: the top
// left of its iframe element's content box, through every frame around it.
// Transforms on the iframe element are not followed.
func (b *Browser) frameOffset(ctx context.Context, t *Tab, f *oopFrame) (float64, float64, error) {
	var dx, dy float64
	for depth := 0; f != nil; depth++ {
		if depth >= maxOOPFrames {
			return 0, 0, errors.New("frames nest too deep to place")
		}
		var owner struct {
			BackendNodeID int64 `json:"backendNodeId"`
		}
		if err := b.callSession(ctx, t, f.parent, "DOM.getFrameOwner", map[string]any{"frameId": f.frameID}, &owner); err != nil {
			return 0, 0, err
		}
		var box struct {
			Model struct {
				Content []float64 `json:"content"`
			} `json:"model"`
		}
		if err := b.callSession(ctx, t, f.parent, "DOM.getBoxModel", map[string]any{"backendNodeId": owner.BackendNodeID}, &box); err != nil {
			return 0, 0, err
		}
		q := box.Model.Content
		if len(q) != 8 {
			return 0, 0, errors.New("the frame's iframe element has no box")
		}
		dx += min(q[0], q[2], q[4], q[6])
		dy += min(q[1], q[3], q[5], q[7])
		b.mu.Lock()
		parent := f.parent
		f = nil
		if t.oop != nil {
			f = t.oop.frames[parent]
		}
		b.mu.Unlock()
	}
	return dx, dy, nil
}

// framePainted waits, for an element of an out-of-process frame, until the
// documents around the frame have drawn since its element was scrolled into
// view. Chromium sends mouse input to a frame's renderer by where the page
// last drew the frame: input sent before the page draws again after a scroll
// goes where the frame used to be and is lost. A hidden document draws
// nothing and is not waited for; the whole wait ends after paintWait.
func (b *Browser) framePainted(ctx context.Context, t *Tab, id int64) {
	seq, _ := splitRef(id)
	if seq == 0 {
		return
	}
	b.mu.Lock()
	var f *oopFrame
	if t.oop != nil {
		f = t.oop.bySeq(seq)
	}
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, paintWait)
	defer cancel()
	for depth := 0; f != nil && depth < maxOOPFrames; depth++ {
		_ = b.callSession(ctx, t, f.parent, "Runtime.evaluate", map[string]any{"expression": paintedJS, "awaitPromise": true}, nil)
		b.mu.Lock()
		parent := f.parent
		f = nil
		if t.oop != nil {
			f = t.oop.frames[parent]
		}
		b.mu.Unlock()
	}
}

// paintedJS resolves once the document has drawn a frame: the second
// animation frame callback runs after the first one's frame was drawn.
const paintedJS = `document.hidden || new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`

// paintWait bounds framePainted.
const paintWait = 2 * time.Second

// releaseObject frees a remote object in the session that made it.
func (b *Browser) releaseObject(t *Tab, id string) {
	session := t.session
	b.mu.Lock()
	if t.oop != nil {
		if s := t.oop.objects[id]; s != "" {
			session = s
			delete(t.oop.objects, id)
		}
	}
	b.mu.Unlock()
	b.c.send(session, "Runtime.releaseObject", map[string]any{"objectId": id})
}

func (b *Browser) frameBySeq(t *Tab, seq int64) *oopFrame {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.oop == nil {
		return nil
	}
	return t.oop.bySeq(seq)
}

func (b *Browser) frameByID(t *Tab, id string) *oopFrame {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.oop == nil || id == "" {
		return nil
	}
	return t.oop.byFrameID(id)
}

// frameTree is the accessibility tree of an attached frame (or of frame,
// a same-process frame inside it), its refs qualified with the frame's.
func (b *Browser) frameTree(ctx context.Context, t *Tab, f *oopFrame, frame string) (*axTree, error) {
	return b.axTreeIn(ctx, t, f.session, f.seq, frame)
}

// refTree is the tree a ref's element is in: the page's or its frame's.
func (b *Browser) refTree(ctx context.Context, t *Tab, id int64) (*axTree, error) {
	seq, _ := splitRef(id)
	if seq == 0 {
		return b.pageTree(ctx, t)
	}
	f := b.frameBySeq(t, seq)
	if f == nil {
		return nil, errFrameGone(id)
	}
	if f.crashed {
		return nil, errFrameCrashed(id)
	}
	return b.frameTree(ctx, t, f, "")
}

// frameSignal is what abort a call on session must also stop on: nil for
// the tab's own session, the frame's gone channel for a frame's. ok is
// false when the session is no frame's any more, or its frame crashed.
// b.mu is held.
func frameSignal(t *Tab, session string) (gone <-chan struct{}, ok bool) {
	if session == t.session {
		return nil, true
	}
	if t.oop == nil {
		return nil, false
	}
	f := t.oop.frames[session]
	if f == nil || f.crashed {
		return nil, false
	}
	return f.gone, true
}

// frameUnattached reports whether a snapshot already waited in vain for
// frame to attach, and with mark records that it did.
func (b *Browser) frameUnattached(t *Tab, frame string, mark bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.oop == nil {
		if !mark {
			return false
		}
		t.oop = newOOPState()
	}
	if mark {
		if len(t.oop.unattached) >= maxUnattached {
			t.oop.unattached = map[string]bool{}
		}
		t.oop.unattached[frame] = true
	}
	return t.oop.unattached[frame]
}

// frameAttachWait is how long a snapshot waits for an iframe it found to be
// attached when its tree cannot be read from the page (frames on only).
const frameAttachWait = time.Second

// subTree is the tree of the frame an iframe element of parent shows: an
// attached out-of-process frame on its own session, else a frame in the
// same process as parent, read through parent's session.
func (b *Browser) subTree(ctx context.Context, t *Tab, parent *axTree, frame string) (*axTree, error) {
	if f := b.frameByID(t, frame); f != nil {
		if f.crashed {
			return nil, errors.New("the frame's page crashed")
		}
		return b.frameTree(ctx, t, f, "")
	}
	var sub *axTree
	var err error
	if parent.seq == 0 {
		sub, err = b.axTree(ctx, t, frame)
	} else if f := b.frameBySeq(t, parent.seq); f != nil {
		sub, err = b.frameTree(ctx, t, f, frame)
	} else {
		err = errors.New("the frame is no longer attached")
	}
	if err == nil || !b.oopif || b.frameUnattached(t, frame, false) {
		return sub, err
	}
	// Out of process and not attached yet: the page may have just made it.
	// One that never attaches (past the frame cap, or a browser that does
	// not auto-attach) is waited for once.
	for wait := time.Now().Add(frameAttachWait); time.Now().Before(wait) && ctx.Err() == nil; {
		time.Sleep(100 * time.Millisecond)
		if f := b.frameByID(t, frame); f != nil && !f.crashed {
			return b.frameTree(ctx, t, f, "")
		}
	}
	if ctx.Err() == nil {
		b.frameUnattached(t, frame, true)
	}
	return nil, err
}
