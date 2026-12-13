// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The app tools for server sessions (see apps.go). The view reaches a
// session's pages the way the live viewer does: through each page's own CDP
// socket on the session agent (api.PageSocket), so watching never counts as
// a client of the session and keeps working while a person holds control.
// A person's private tabs stay out of the view: it runs over the agent's
// connection, so it sees what the agent may see.

const (
	// liveHubsMax caps the pages this process streams to views at once.
	liveHubsMax = 64
	// liveInfoFor is how long a session's tabs, hidden tabs and held
	// actions are reused between polls.
	liveInfoFor = 2 * time.Second
)

// serverLive is the server's live-view state: a frame hub per page being
// watched, each session's tabs read lately, and the agent's latest calls.
type serverLive struct {
	mu    sync.Mutex
	hubs  map[string]*pageHub
	info  map[string]*sessionInfo
	steps map[string][]stepEntry
}

type stepEntry struct {
	id string
	liveStep
}

// sessionInfo is a session's tabs as the view may see them, read at most
// every liveInfoFor.
type sessionInfo struct {
	at     time.Time
	tabs   []liveTab
	active string
	held   int
}

// pageHub streams one page to every view polling it, and closes liveIdle
// after the last poll.
type pageHub struct {
	key     string
	mu      sync.Mutex
	frame   []byte
	info    browser.FrameInfo
	seq     int64
	changed chan struct{}
	polled  time.Time
	p       *browser.LivePage
}

func (h *pageHub) put(jpeg []byte, info browser.FrameInfo) {
	h.mu.Lock()
	h.frame, h.info = jpeg, info
	h.seq++
	close(h.changed)
	h.changed = make(chan struct{})
	h.mu.Unlock()
}

// hub returns the page's hub, connecting to the page if no view watches it.
func (s *Server) hub(ctx context.Context, rec store.Session, page string) (*pageHub, error) {
	key := rec.ID + "/" + page
	s.live.mu.Lock()
	if h := s.live.hubs[key]; h != nil {
		s.live.mu.Unlock()
		return h, nil
	}
	if len(s.live.hubs) >= liveHubsMax {
		s.live.mu.Unlock()
		return nil, errors.New("this server streams too many live views right now; try again shortly")
	}
	s.live.mu.Unlock()
	endpoint, token, err := s.d.API.PageSocket(rec, page)
	if err != nil {
		return nil, err
	}
	h := &pageHub{key: key, changed: make(chan struct{}), polled: time.Now()}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	p, err := browser.DialLivePage(dctx, endpoint, token, liveMaxWidth, h.put)
	if err != nil {
		return nil, fmt.Errorf("the page is not available: %w", err)
	}
	h.p = p
	s.live.mu.Lock()
	if other := s.live.hubs[key]; other != nil {
		s.live.mu.Unlock()
		p.Close()
		return other, nil
	}
	if s.live.hubs == nil {
		s.live.hubs = map[string]*pageHub{}
	}
	s.live.hubs[key] = h
	s.live.mu.Unlock()
	go s.reap(h)
	return h, nil
}

// reap closes a hub once no view polled it for liveIdle, or its page went.
func (s *Server) reap(h *pageHub) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	defer func() {
		h.p.Close()
		s.live.mu.Lock()
		if s.live.hubs[h.key] == h {
			delete(s.live.hubs, h.key)
		}
		s.live.mu.Unlock()
	}()
	for {
		select {
		case <-h.p.Done():
			return
		case <-tick.C:
			h.mu.Lock()
			idle := time.Since(h.polled) > liveIdle
			h.mu.Unlock()
			if idle {
				return
			}
		}
	}
}

// poll waits up to wait for a frame newer than after. A page that does not
// change sends no screencast frames: the first poll gets a still.
func (h *pageHub) poll(ctx context.Context, after int64, wait time.Duration) *liveFrame {
	start := time.Now()
	deadline := start.Add(wait)
	stilled := false
	for {
		h.mu.Lock()
		h.polled = time.Now()
		f, info, seq, changed := h.frame, h.info, h.seq, h.changed
		h.mu.Unlock()
		if f != nil && seq > after {
			return &liveFrame{Seq: seq, JPEG: f, DeviceWidth: info.DeviceWidth, DeviceHeight: info.DeviceHeight}
		}
		if f == nil && !stilled && time.Since(start) >= liveStillAfter {
			stilled = true
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			jpeg, info, err := h.p.Still(sctx, liveMaxWidth)
			cancel()
			if err == nil {
				h.put(jpeg, info)
				continue
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil
		}
		select {
		case <-changed:
		case <-time.After(min(left, 250*time.Millisecond)):
		case <-ctx.Done():
			return nil
		case <-h.p.Done():
			return nil
		}
	}
}

// noteStep keeps the agent's latest calls on a session for the view: ok
// is nil when the call starts.
func (s *Server) noteStep(session, id, tool string, ok *bool) {
	if session == "" || id == "" {
		return
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if s.live.steps == nil {
		s.live.steps = map[string][]stepEntry{}
	}
	list := s.live.steps[session]
	for i := range list {
		if list[i].id == id {
			list[i].OK = ok
			return
		}
	}
	list = append(list, stepEntry{id: id, liveStep: liveStep{Tool: tool, At: time.Now().UnixMilli(), OK: ok}})
	if len(list) > 5 {
		list = list[len(list)-5:]
	}
	s.live.steps[session] = list
}

func (s *Server) stepsOf(session string) []liveStep {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	var out []liveStep
	for _, e := range s.live.steps[session] {
		out = append(out, e.liveStep)
	}
	return out
}

// mcpID is the id of a call's MCP connection ("" outside one).
func mcpID(req *sdk.CallToolRequest) string {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return ""
	}
	m, _ := req.Extra.TokenInfo.Extra["mcp"].(*store.MCPSession)
	if m == nil {
		return ""
	}
	return m.ID
}

// mintGrant is a view grant for the call's MCP connection.
func (s *Server) mintGrant(req *sdk.CallToolRequest) string {
	id := mcpID(req)
	if id == "" || s.d.API == nil {
		return ""
	}
	return s.d.API.ViewGrant(id)
}

// grantOK checks a steering call's view grant.
func (s *Server) grantOK(req *sdk.CallToolRequest, grant string) bool {
	id := mcpID(req)
	return id != "" && s.d.API != nil && s.d.API.VerifyViewGrant(id, grant)
}

// appSession is the session an app call is about: the one it names or the
// connection's current one, of the connection's project. It never starts
// one. A nil session with no error means the connection has none yet.
func (s *Server) appSession(ctx context.Context, req *sdk.CallToolRequest, id string) (*conn, *store.Session, error) {
	c, err := s.conn(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	c.mu.Lock()
	if id == "" {
		id = c.session
	}
	project := c.project.ID
	c.mu.Unlock()
	if id == "" {
		return c, nil, nil
	}
	r, err := s.d.DB.Get(ctx, project, id)
	if err != nil {
		return c, nil, err
	}
	return c, &r, nil
}

// sessionInfo reads a running session's tabs (titles and addresses of
// those the agent may not see removed) and held actions.
func (s *Server) sessionInfo(ctx context.Context, rec store.Session) (*sessionInfo, error) {
	s.live.mu.Lock()
	if in := s.live.info[rec.ID]; in != nil && time.Since(in.at) < liveInfoFor {
		s.live.mu.Unlock()
		return in, nil
	}
	s.live.mu.Unlock()
	ai, err := s.d.Sessions.Info(ctx, rec)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ai.Pages))
	for _, p := range ai.Pages {
		ids = append(ids, p.ID)
	}
	hidden, err := s.d.API.AgentHiddenTabs(ctx, rec, ids)
	if err != nil {
		return nil, err
	}
	in := &sessionInfo{at: time.Now()}
	if b := s.driver.Peek(rec.ID); b != nil {
		_, in.active = b.Tabs()
	}
	for _, p := range ai.Pages {
		if hidden[p.ID] {
			continue
		}
		in.tabs = append(in.tabs, liveTab{ID: p.ID, URL: p.URL, Title: p.Title})
	}
	if !slices.ContainsFunc(in.tabs, func(t liveTab) bool { return t.ID == in.active }) {
		in.active = ""
		if len(in.tabs) > 0 {
			in.active = in.tabs[0].ID
		}
	}
	for i := range in.tabs {
		in.tabs[i].Active = in.tabs[i].ID == in.active
	}
	if rec.Observe.SafeActions != nil {
		pending, err := s.d.Sessions.Actions(ctx, rec, contract.ActionPending, 0)
		if err == nil {
			in.held = len(pending)
		}
	}
	s.live.mu.Lock()
	if s.live.info == nil {
		s.live.info = map[string]*sessionInfo{}
	}
	for id, old := range s.live.info {
		if time.Since(old.at) > time.Minute {
			delete(s.live.info, id)
		}
	}
	s.live.info[rec.ID] = in
	s.live.mu.Unlock()
	return in, nil
}

// state is what the view draws of a session, without a frame. page is the
// tab asked for ("" follows the agent); the state's PageID is the tab shown.
func (s *Server) state(ctx context.Context, rec *store.Session, page string) (liveState, error) {
	if rec == nil {
		return liveState{Where: "server", Status: "idle", Holder: store.HolderAgent, Tabs: []liveTab{},
			Note: "No session yet: it starts with the agent's first page tool or session_create."}, nil
	}
	st := liveState{SessionID: rec.ID, Where: "server", Status: "running", Holder: store.HolderAgent, Tabs: []liveTab{}}
	if rec.Status != store.Running {
		st.Status = "ended"
		st.Note = "The session ended."
		return st, nil
	}
	ctl, err := s.d.DB.Control(ctx, rec.ID)
	if err != nil {
		return st, err
	}
	st.Holder, st.By = ctl.Holder, ctl.By
	if st.Holder == "" {
		st.Holder = store.HolderAgent
	}
	in, err := s.sessionInfo(ctx, *rec)
	if err != nil {
		return st, err
	}
	st.Tabs = slices.Clone(in.tabs)
	st.PageID = in.active
	if page != "" && slices.ContainsFunc(in.tabs, func(t liveTab) bool { return t.ID == page }) {
		st.PageID = page
	}
	st.Steps = s.stepsOf(rec.ID)
	if in.held > 0 {
		st.Held = in.held
		st.DecideURL = s.d.API.DashboardURL(rec.ProjectID, rec.ID)
	}
	if st.PageID == "" {
		st.Note = "The session has no tab open."
	}
	return st, nil
}

func (s *Server) livePoll(ctx context.Context, req *sdk.CallToolRequest, in livePollIn) (liveState, string, error) {
	_, rec, err := s.appSession(ctx, req, in.SessionID)
	if err != nil {
		return liveState{}, "", err
	}
	st, err := s.state(ctx, rec, in.PageID)
	if err != nil || st.Status != "running" || st.PageID == "" {
		return st, st.Note, err
	}
	h, err := s.hub(ctx, *rec, st.PageID)
	if err != nil {
		st.Note = describe(err)
		return st, st.Note, nil
	}
	wait := 5 * time.Second
	if in.WaitMs > 0 {
		wait = time.Duration(min(in.WaitMs, 10000)) * time.Millisecond
	} else if in.WaitMs < 0 {
		wait = 0
	}
	st.Frame = h.poll(ctx, in.After, wait)
	if st.Frame != nil {
		return st, fmt.Sprintf("frame %d of %s", st.Frame.Seq, st.PageID), nil
	}
	return st, "no new frame", nil
}

func (s *Server) liveInput(ctx context.Context, req *sdk.CallToolRequest, in liveInputIn) (liveState, string, error) {
	if !s.grantOK(req, in.Grant) {
		return liveState{}, "", errNoGrant
	}
	_, rec, err := s.appSession(ctx, req, in.SessionID)
	if err != nil {
		return liveState{}, "", err
	}
	if rec == nil || rec.Status != store.Running {
		return liveState{}, "", contract.ErrNotRunning
	}
	if len(in.Events) > 200 {
		return liveState{}, "", errors.New("at most 200 events per call")
	}
	for _, e := range in.Events {
		if !liveInputMethods[e.Method] {
			return liveState{}, "", fmt.Errorf("%s is not live-view input", e.Method)
		}
	}
	st, err := s.state(ctx, rec, in.PageID)
	if err != nil {
		return st, "", err
	}
	if st.Holder != store.HolderHuman {
		return st, "", errors.New("the agent has the browser: take control first (live_control holder=human)")
	}
	if in.PageID == "" || st.PageID != in.PageID {
		return st, "", errors.New("that tab is not open, or not shown in this view")
	}
	if why := s.d.API.PersonInput(ctx, *rec, in.PageID); why != "" {
		return st, "", errors.New(why)
	}
	h, err := s.hub(ctx, *rec, in.PageID)
	if err != nil {
		return st, "", err
	}
	for _, e := range in.Events {
		if _, err := h.p.Input(ctx, e.Method, e.Params); err != nil {
			return st, "", fmt.Errorf("%s: %w", e.Method, err)
		}
	}
	return st, fmt.Sprintf("%d event(s) sent", len(in.Events)), nil
}

func (s *Server) liveControl(ctx context.Context, req *sdk.CallToolRequest, in liveControlIn) (liveState, string, error) {
	if in.Holder != store.HolderHuman && in.Holder != store.HolderAgent {
		return liveState{}, "", errors.New("holder is human or agent")
	}
	if !s.grantOK(req, in.Grant) {
		return liveState{}, "", errNoGrant
	}
	_, rec, err := s.appSession(ctx, req, in.SessionID)
	if err != nil {
		return liveState{}, "", err
	}
	if rec == nil {
		return liveState{}, "", contract.ErrNotRunning
	}
	if _, err := s.d.API.SetControl(ctx, *rec, in.Holder, viewPerson(req)); err != nil {
		return liveState{}, "", err
	}
	s.live.mu.Lock()
	delete(s.live.info, rec.ID)
	s.live.mu.Unlock()
	st, err := s.state(ctx, rec, "")
	return st, holderText(st.Holder), err
}

func (s *Server) liveAnnotate(ctx context.Context, req *sdk.CallToolRequest, in liveAnnotateIn) (liveAnnotation, string, error) {
	if !s.grantOK(req, in.Grant) {
		return liveAnnotation{}, "", errNoGrant
	}
	_, rec, err := s.appSession(ctx, req, in.SessionID)
	if err != nil {
		return liveAnnotation{}, "", err
	}
	if rec == nil || rec.Status != store.Running {
		return liveAnnotation{}, "", contract.ErrNotRunning
	}
	if (in.Width > 0) != (in.Height > 0) {
		return liveAnnotation{}, "", errors.New("a box needs both width and height")
	}
	st, err := s.state(ctx, rec, in.PageID)
	if err != nil {
		return liveAnnotation{}, "", err
	}
	if in.PageID == "" || st.PageID != in.PageID {
		return liveAnnotation{}, "", errors.New("that tab is not open, or not shown in this view")
	}
	ann, err := s.d.API.Annotate(ctx, *rec, in.PageID, browser.InspectRequest{X: in.X, Y: in.Y, W: in.Width, H: in.Height}, in.Note, "live view")
	if err != nil {
		return liveAnnotation{}, "", err
	}
	text, _ := annotationText(ann)
	return liveAnnotation{ID: ann.ID, Text: text}, "pointed at " + text, nil
}

func (s *Server) liveSessions(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	c, err := s.conn(ctx, req)
	if err != nil {
		return liveSessions{}, "", err
	}
	c.mu.Lock()
	project, key, label, current := c.project.ID, c.key, c.label, c.session
	used := maps.Clone(c.owned)
	c.mu.Unlock()
	list, err := s.d.DB.List(ctx, project, store.Running)
	if err != nil {
		return liveSessions{}, "", err
	}
	out := liveSessions{All: in.All, Sessions: []liveSession{}}
	for _, r := range list {
		mine := used[r.ID] || owns(r, key, label)
		if !mine && !in.All {
			continue
		}
		if len(out.Sessions) == 20 {
			break
		}
		ls := liveSession{ID: r.ID, Where: "server", Status: "running", Holder: store.HolderAgent, Current: r.ID == current}
		if !mine {
			ls.StartedBy = ownerName(r)
		}
		if ctl, err := s.d.DB.Control(ctx, r.ID); err == nil && ctl.Holder != "" {
			ls.Holder = ctl.Holder
		}
		if info, err := s.sessionInfo(ctx, r); err == nil {
			for _, t := range info.tabs {
				if t.Active {
					ls.URL, ls.Title = t.URL, t.Title
				}
			}
		}
		out.Sessions = append(out.Sessions, ls)
	}
	return out, wallText(out, ""), nil
}

func (s *Server) liveWall(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	return s.liveSessions(ctx, req, in)
}

// liveViewNote is what live_view adds for a client that draws the view.
const liveViewNote = "The session's screen is shown live in this conversation: the person can watch, take control (your driving tools then return human_in_control until they give it back), point at elements (annotations lists them) and write to you."

