// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

// The app tools for local mode (see apps.go): the in-conversation view of
// this machine's browser. A person there holds control the way a person in
// the server's live view does: while they do, the agent's driving tools
// return human_in_control, and wait_for_human waits for them to give it
// back.

// liveForward passes a view's call for a server session on to the server:
// one that names a session other than the local one, or names none while
// the connection's current session is on the server.
func (l *localSide) liveForward(ctx context.Context, req *sdk.CallToolRequest) *sdk.CallToolResult {
	name := req.Params.Name
	if l.remote == nil || name == "live_sessions" || name == "live_wall" {
		return nil
	}
	var in struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(req.Params.Arguments, &in)
	l.mu.Lock()
	onRemote := l.onRemote
	l.mu.Unlock()
	if in.SessionID == localSessionID || (in.SessionID == "" && !onRemote) {
		return nil
	}
	args := req.Params.Arguments
	if steers[name] {
		var err error
		if args, err = l.remoteArgs(ctx, req, args); err != nil {
			return stamp(toolText(true, err.Error()), ModeRemote, l.remoteLine())
		}
	}
	return l.forward(ctx, req, name, args)
}

// steers are the app tools that act as the person and need the grant.
var steers = map[string]bool{"live_input": true, "live_control": true, "live_annotate": true}

// grantOK checks a steering call's grant against this connection's.
func (l *localSide) grantOK(g string) bool {
	return g != "" && subtle.ConstantTimeCompare([]byte(g), []byte(l.grant)) == 1
}

// remoteArgs swaps this connection's grant in a steering call relayed to
// the server for the server's own (from the server's results, or asked
// for with live_sessions). A server grant the view already has passes.
func (l *localSide) remoteArgs(ctx context.Context, req *sdk.CallToolRequest, args json.RawMessage) (json.RawMessage, error) {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return args, nil
	}
	g, _ := m["grant"].(string)
	if !l.grantOK(g) {
		return args, nil
	}
	l.mu.Lock()
	remote := l.remoteGrant
	l.mu.Unlock()
	if remote == "" {
		if _, err := l.callRemote(ctx, req, "live_sessions", json.RawMessage("{}")); err != nil {
			return nil, err
		}
		l.mu.Lock()
		remote = l.remoteGrant
		l.mu.Unlock()
	}
	if remote == "" {
		return nil, errNoGrant
	}
	m["grant"] = remote
	return json.Marshal(m)
}

// localSession refuses a session that is not this connection's local one.
func localSession(id string) error {
	if id != "" && id != localSessionID {
		return fmt.Errorf("session %s is not on this machine: local mode has one session, %q", id, localSessionID)
	}
	return nil
}

// control is who holds the local browser.
func (l *localSide) control() (store.Control, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctl, l.ctlChanged
}

// setControl gives the browser to holder; by names the person.
func (l *localSide) setControl(holder, by string) store.Control {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctl.Holder == holder {
		return l.ctl
	}
	c := store.Control{Holder: holder}
	if holder == store.HolderHuman {
		now := time.Now()
		c.By, c.Since = by, &now
	}
	l.ctl = c
	close(l.ctlChanged)
	l.ctlChanged = make(chan struct{})
	return c
}

// noteStep keeps the agent's latest page calls for the view.
func (l *localSide) noteStep(name string, ok *bool, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ms := at.UnixMilli()
	for i := range l.steps {
		if l.steps[i].Tool == name && l.steps[i].At == ms {
			l.steps[i].OK = ok
			return
		}
	}
	l.steps = append(l.steps, liveStep{Tool: name, At: ms, OK: ok})
	if len(l.steps) > 5 {
		l.steps = slices.Delete(l.steps, 0, len(l.steps)-5)
	}
}

// liveState is the local session as the view draws it, on tab page (""
// the active tab).
func (l *localSide) liveState(page string) (liveState, *browser.Browser) {
	l.mu.Lock()
	b, c, steps := l.b, l.ctl, slices.Clone(l.steps)
	l.mu.Unlock()
	st := liveState{SessionID: localSessionID, Where: "local", Status: "running", Holder: c.Holder, By: c.By, Tabs: []liveTab{}, Steps: steps}
	if b == nil || !b.Alive() {
		st.Status = "idle"
		st.Note = "no browser is open yet: it opens with the agent's next page call"
		return st, nil
	}
	list, active := b.Tabs()
	for _, t := range list {
		st.Tabs = append(st.Tabs, liveTab{ID: t.ID, URL: t.URL, Title: t.Title, Active: t.ID == active})
	}
	st.PageID = active
	if page != "" && hasTab(list, page) {
		st.PageID = page
	}
	return st, b
}

func holderText(c string) string {
	if c == store.HolderHuman {
		return "a person has control"
	}
	return "the agent has control"
}

// liveWait is a poll's wait.
func liveWait(ms int) time.Duration {
	switch {
	case ms <= 0:
		return 5 * time.Second
	case ms > 10000:
		return 10 * time.Second
	}
	return time.Duration(ms) * time.Millisecond
}

func (l *localSide) livePoll(ctx context.Context, _ *sdk.CallToolRequest, in livePollIn) (liveState, string, error) {
	if err := localSession(in.SessionID); err != nil {
		return liveState{}, "", err
	}
	wait := liveWait(in.WaitMs)
	if _, b := l.liveState(in.PageID); b == nil {
		// Nothing to show until the agent opens a page: come back later.
		select {
		case <-ctx.Done():
		case <-time.After(min(wait, 2*time.Second)):
		}
		st, _ := l.liveState(in.PageID)
		return st, "no browser yet", nil
	}
	f, page := l.liveHub().poll(ctx, in.PageID, in.After, wait, in.Width)
	st, _ := l.liveState(page)
	st.Frame = f
	return st, fmt.Sprintf("live view of session %s; %s", localSessionID, holderText(st.Holder)), nil
}

// liveMaxEvents bounds one live_input call.
const liveMaxEvents = 200

func (l *localSide) liveInput(ctx context.Context, _ *sdk.CallToolRequest, in liveInputIn) (liveState, string, error) {
	if err := localSession(in.SessionID); err != nil {
		return liveState{}, "", err
	}
	if !l.grantOK(in.Grant) {
		return liveState{}, "", errNoGrant
	}
	if c, _ := l.control(); c.Holder != store.HolderHuman {
		return liveState{}, "", errors.New("the agent holds the browser: take control first (live_control holder=human)")
	}
	if len(in.Events) > liveMaxEvents {
		return liveState{}, "", fmt.Errorf("at most %d events per call", liveMaxEvents)
	}
	st, b := l.liveState(in.PageID)
	if b == nil {
		return st, "", errors.New("no browser is open")
	}
	for _, e := range in.Events {
		if !liveInputMethods[e.Method] {
			return st, "", fmt.Errorf("%s is not live-view input", e.Method)
		}
		if u, _ := e.Params["url"].(string); u != "" {
			// The agent reads the page once it has control again.
			if err := l.fileRefused(u); err != nil {
				return st, "", err
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := b.LiveInput(cctx, st.PageID, e.Method, e.Params)
		cancel()
		if err != nil {
			return st, "", fmt.Errorf("%s: %w", e.Method, err)
		}
	}
	return st, fmt.Sprintf("%d input events sent", len(in.Events)), nil
}

// viewPerson names the person in the in-conversation view, by the client
// they use.
func viewPerson(req *sdk.CallToolRequest) string {
	// Over HTTP (stateless) the connection's stored owner label names the
	// client; over stdio its initialize parameters do.
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		if m, ok := req.Extra.TokenInfo.Extra["mcp"].(*store.MCPSession); ok && m != nil && m.Label != "" {
			return "person (live view in " + m.Label + ")"
		}
	}
	if req != nil && req.Session != nil {
		if ip := req.Session.InitializeParams(); ip != nil && ip.ClientInfo != nil {
			if name := clientLabel(ip.ClientInfo.Name); name != "" {
				return "person (live view in " + name + ")"
			}
		}
	}
	return "person (live view)"
}

func (l *localSide) liveControl(_ context.Context, req *sdk.CallToolRequest, in liveControlIn) (liveState, string, error) {
	if err := localSession(in.SessionID); err != nil {
		return liveState{}, "", err
	}
	if !l.grantOK(in.Grant) {
		return liveState{}, "", errNoGrant
	}
	switch in.Holder {
	case store.HolderHuman, store.HolderAgent:
	default:
		return liveState{}, "", errors.New("holder must be human or agent")
	}
	c := l.setControl(in.Holder, viewPerson(req))
	st, _ := l.liveState("")
	return st, holderText(c.Holder), nil
}

func (l *localSide) liveAnnotate(ctx context.Context, _ *sdk.CallToolRequest, in liveAnnotateIn) (liveAnnotation, string, error) {
	if err := localSession(in.SessionID); err != nil {
		return liveAnnotation{}, "", err
	}
	if !l.grantOK(in.Grant) {
		return liveAnnotation{}, "", errNoGrant
	}
	if (in.Width > 0) != (in.Height > 0) {
		return liveAnnotation{}, "", errors.New("a box needs both width and height")
	}
	st, b := l.liveState(in.PageID)
	if b == nil {
		return liveAnnotation{}, "", errors.New("no browser is open")
	}
	ictx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	insp, png, err := b.InspectTab(ictx, st.PageID, browser.InspectRequest{X: in.X, Y: in.Y, W: in.Width, H: in.Height})
	if err != nil {
		return liveAnnotation{}, "", fmt.Errorf("could not inspect that point: %w", err)
	}
	note := browser.CleanText(in.Note, 2000, true)
	data, _ := json.Marshal(map[string]any{"note": note, "element": insp})
	l.mu.Lock()
	l.annSeq++
	ann := store.Annotation{ID: l.annSeq, PageID: st.PageID, By: "live view", Data: data, CreatedAt: time.Now()}
	l.anns = append(l.anns, ann)
	if l.crops == nil {
		l.crops = map[int64][]byte{}
	}
	if png != nil {
		l.crops[ann.ID] = png
	}
	if n := len(l.anns) - store.AnnotationsKept; n > 0 {
		for _, old := range l.anns[:n] {
			delete(l.crops, old.ID)
		}
		l.anns = slices.Delete(l.anns, 0, n)
	}
	l.mu.Unlock()
	text, _ := annotationText(ann)
	return liveAnnotation{ID: ann.ID, Text: text}, "pointed at " + strings.TrimSpace(insp.Role+" "+insp.Name), nil
}

// annotationsAfter are the local annotations after id, at most n.
func (l *localSide) annotationsAfter(id int64, n int) ([]store.Annotation, map[int64][]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []store.Annotation
	crops := map[int64][]byte{}
	for _, a := range l.anns {
		if a.ID > id && len(out) < n {
			out = append(out, a)
			if c := l.crops[a.ID]; c != nil {
				crops[a.ID] = c
			}
		}
	}
	return out, crops
}

// annotations serves the agent's annotations tool locally.
func (l *localSide) annotations(ctx context.Context, args json.RawMessage) *sdk.CallToolResult {
	var in annotationsIn
	_ = json.Unmarshal(args, &in)
	if err := localSession(in.SessionID); err != nil {
		return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
	}
	after := max(l.conn.annotationSeen(localSessionID, -1), 0)
	if in.After != nil {
		after = *in.After
	}
	deadline := time.Now().Add(time.Duration(min(max(in.WaitSeconds, 0), 120)) * time.Second)
	for {
		list, crops := l.annotationsAfter(after, 20)
		if len(list) > 0 {
			l.conn.annotationSeen(localSessionID, list[len(list)-1].ID)
			l.conn.annotationNoted(localSessionID, list[len(list)-1].ID)
			var texts []string
			for _, a := range list {
				t, _ := annotationText(a)
				texts = append(texts, t)
			}
			out := l.localResult(strings.Join(texts, "\n\n"))
			for _, a := range list {
				if c := crops[a.ID]; c != nil {
					out.Content = append(out.Content, &sdk.ImageContent{Data: c, MIMEType: "image/png"})
				}
			}
			return out
		}
		if !time.Now().Before(deadline) {
			return l.localResult("no new annotations; a person adds one by pointing at an element in the live view")
		}
		select {
		case <-ctx.Done():
			return stamp(toolText(true, ctx.Err().Error()), ModeLocal, localModeLine)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// annotationNote tells the agent, once, that a person pointed at something.
func (l *localSide) annotationNote() string {
	l.mu.Lock()
	var latest int64
	if n := len(l.anns); n > 0 {
		latest = l.anns[n-1].ID
	}
	l.mu.Unlock()
	if latest == 0 || latest <= l.conn.annotationSeen(localSessionID, -1) || !l.conn.annotationNoted(localSessionID, latest) {
		return ""
	}
	return "A person pointed at an element in the live view: call annotations to see it."
}

// waitForHuman serves wait_for_human for the local session: it waits until
// a person who took control in the view gives it back.
func (l *localSide) waitForHuman(ctx context.Context, req *sdk.CallToolRequest, args json.RawMessage) *sdk.CallToolResult {
	var in waitHumanIn
	_ = json.Unmarshal(args, &in)
	if in.HandoffID != "" {
		return stamp(toolText(true, "handoffId names a server handoff; on this machine handoff returns when the person presses Done"), ModeLocal, localModeLine)
	}
	if err := localSession(in.SessionID); err != nil {
		return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
	}
	timeout := 10 * time.Minute
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(min(in.TimeoutSeconds, 3600)) * time.Second
	}
	start := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	waited := false
	for {
		c, changed := l.control()
		if c.Holder != store.HolderHuman {
			if !waited {
				return l.localResult("the agent has control; no person is holding the browser")
			}
			return l.localResult(fmt.Sprintf("the person gave control back after %s; continue with snapshot to see the page", time.Since(start).Round(time.Second)))
		}
		waited = true
		select {
		case <-changed:
		case <-timer.C:
			return stamp(toolText(true, fmt.Sprintf("the person still holds control after %s; call wait_for_human again to keep waiting", timeout)), ModeLocal, localModeLine)
		case <-ctx.Done():
			return stamp(toolText(true, ctx.Err().Error()), ModeLocal, localModeLine)
		case now := <-tick.C:
			if tok := req.Params.GetProgressToken(); tok != nil {
				_ = req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: tok, Progress: now.Sub(start).Seconds(), Total: timeout.Seconds(), Message: "waiting for the person to give control back"})
			}
		}
	}
}

// localSessions is the local session for the wall, when a browser runs.
func (l *localSide) localSessions() []liveSession {
	st, b := l.liveState("")
	s := liveSession{ID: localSessionID, Where: "local", Status: st.Status, Holder: st.Holder}
	l.mu.Lock()
	s.Current = !l.onRemote
	l.mu.Unlock()
	if b != nil {
		for _, t := range st.Tabs {
			if t.Active {
				s.URL, s.Title = t.URL, t.Title
			}
		}
	}
	return []liveSession{s}
}

func (l *localSide) liveSessions(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	out := liveSessions{Sessions: l.localSessions(), All: in.All}
	note := ""
	if l.remote != nil {
		raw, _ := json.Marshal(in)
		res, err := l.callRemote(ctx, req, "live_sessions", raw)
		switch {
		case err != nil:
			note = "the OpenBase server did not answer, so only this machine's session is listed"
		case res.IsError:
			note = "the OpenBase server's sessions are not listed: " + resultText(res)
		default:
			var remote liveSessions
			if b, err := json.Marshal(res.StructuredContent); err == nil && json.Unmarshal(b, &remote) == nil {
				out.Sessions = append(out.Sessions, remote.Sessions...)
			}
		}
	}
	return out, joinLines(fmt.Sprintf("%d sessions", len(out.Sessions)), note), nil
}

func (l *localSide) liveWall(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error) {
	out, note, err := l.liveSessions(ctx, req, in)
	if err != nil {
		return out, "", err
	}
	return out, wallText(out, note), nil
}

// wallText is live_wall's text for the agent: one line per session.
func wallText(s liveSessions, note string) string {
	var b strings.Builder
	b.WriteString("The live wall shows the person these sessions; they can focus one to watch it, take control, point at elements or write to you.\n")
	for _, x := range s.Sessions {
		line := fmt.Sprintf("- %s (%s, %s", x.ID, x.Where, x.Status)
		if x.Holder == store.HolderHuman {
			line += ", a person has control"
		}
		if x.Current {
			line += ", current"
		}
		if x.StartedBy != "" {
			line += ", started by " + x.StartedBy
		}
		line += ")"
		if x.URL != "" {
			line += fmt.Sprintf(": %q %s", x.Title, x.URL)
		}
		b.WriteString(line + "\n")
	}
	if len(s.Sessions) == 0 {
		b.WriteString("no sessions are running\n")
	}
	if note != "" {
		b.WriteString(note + "\n")
	}
	return strings.TrimSpace(b.String())
}

// resultText is a tool result's text.
func resultText(res *sdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}
