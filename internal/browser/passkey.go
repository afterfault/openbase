// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/passkey"
)

// The passkey relay (docs/passkeys.md). A session with
// browserSettings.passkeys runs the relay extension, which holds each
// WebAuthn request the browser's pages make. This connection attaches to
// the extension's service worker, hears of each request through a CDP
// binding and claims it: while a person holds control it is announced with
// passkey.requested for them to answer with their own authenticator;
// otherwise it is refused at once. The first connection to claim a request
// owns it and reports how it ended (passkey.ended).

// Passkey event types.
const (
	EventPasskeyRequested = "passkey.requested"
	EventPasskeyEnded     = "passkey.ended"
)

// PasskeyGate reports whether a person holds control of a session: the
// relay hands requests only to a person, never to the agent alone.
type PasskeyGate func(ctx context.Context, session string) (bool, error)

// passkeyWait is how long a claimed request waits for the person; the
// extension caps it at two minutes.
const passkeyWait = 2 * time.Minute

// relayWait bounds waiting for a new connection to attach to the relay.
const relayWait = 5 * time.Second

// ErrNoRelay is a session whose browser runs no passkey relay.
var ErrNoRelay = errors.New("this session has no passkey relay; create it with browserSettings.passkeys")

// ErrPasskeyGone is a request that has ended or was never claimed.
var ErrPasskeyGone = errors.New("the passkey request has ended")

// ErrPasskeyElsewhere is a request another connection to the browser
// claimed (another server replica's): only that one serves and answers it.
var ErrPasskeyElsewhere = errors.New("the passkey request is held by another connection")

// OnPasskey sets how the driver's connections decide who may answer
// passkey requests. Without it, they leave requests to other connections.
func (d *Driver) OnPasskey(gate PasskeyGate) { d.passkeyGate = gate }

// relayTarget reports whether t is the relay extension's service worker.
func (b *Browser) relayTarget(t targetInfo) bool {
	return b.browserContext == "" && t.Type == "service_worker" && strings.HasPrefix(t.URL, "chrome-extension://"+passkey.ExtensionID+"/")
}

// attachRelay attaches to the relay's service worker, adds the binding it
// calls, and takes up the requests that came before this connection.
func (b *Browser) attachRelay(t targetInfo) {
	b.mu.Lock()
	if b.attached[t.TargetID] {
		b.mu.Unlock()
		return
	}
	b.attached[t.TargetID] = true
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	var a struct {
		SessionID string `json:"sessionId"`
	}
	err := b.c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &a)
	if err == nil {
		err = b.c.call(ctx, a.SessionID, "Runtime.enable", nil, nil)
	}
	if err == nil {
		err = b.c.call(ctx, a.SessionID, "Runtime.addBinding", map[string]any{"name": passkey.Binding}, nil)
	}
	if err != nil {
		b.mu.Lock()
		delete(b.attached, t.TargetID)
		b.mu.Unlock()
		b.logger.Debug("attach passkey relay", "err", err)
		return
	}
	b.mu.Lock()
	b.relay, b.relayID = a.SessionID, t.TargetID
	if b.relayUp != nil {
		close(b.relayUp)
		b.relayUp = nil
	}
	b.mu.Unlock()
	var list []relayView
	if err := b.relayEval(ctx, "self.__obPasskey.list()", &list); err != nil {
		return
	}
	for _, v := range list {
		if !v.Claimed {
			b.work.Go(func() { b.passkeyRequest(v.RequestID) })
		}
	}
}

// relayGone forgets the relay's service worker when its target goes; a
// restarted worker is attached again when it is created.
func (b *Browser) relayGone(target string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.relayID == target {
		b.relay, b.relayID = "", ""
		delete(b.attached, target)
	}
}

// relayView is a request as the extension reports it.
type relayView struct {
	RequestID int64  `json:"requestId"`
	Type      string `json:"type"`
	Claimed   bool   `json:"claimed"`
	Options   string `json:"options"`
	Meta      *struct {
		PageID string `json:"pageId"`
		Tab    string `json:"tab"`
	} `json:"meta"`
	Deadline float64 `json:"deadline"`
}

func (v relayView) request() (passkey.Request, error) {
	r, err := passkey.ParseOptions(v.Type, []byte(v.Options))
	r.ID = v.RequestID
	if v.Meta != nil {
		r.PageID, r.Tab = v.Meta.PageID, v.Meta.Tab
	}
	if v.Deadline > 0 {
		r.ExpiresAt = time.UnixMilli(int64(v.Deadline)).UTC()
	}
	return r, err
}

// relayEvent handles a call of the relay's binding; it reports whether e
// was one.
func (b *Browser) relayEvent(e event) bool {
	b.mu.Lock()
	relay := b.relay
	b.mu.Unlock()
	if relay == "" || e.session != relay {
		return false
	}
	var p struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
	}
	if json.Unmarshal(e.params, &p) != nil || p.Name != passkey.Binding {
		return true
	}
	var m struct {
		Kind      string `json:"kind"`
		RequestID int64  `json:"requestId"`
		Outcome   string `json:"outcome"`
	}
	if json.Unmarshal([]byte(p.Payload), &m) != nil {
		return true
	}
	switch m.Kind {
	case "request":
		b.work.Go(func() { b.passkeyRequest(m.RequestID) })
	case "ended":
		b.mu.Lock()
		c, mine := b.claims[m.RequestID]
		delete(b.claims, m.RequestID)
		b.mu.Unlock()
		if mine {
			r := c.req
			b.note(EventPasskeyEnded, map[string]any{"requestId": requestID(r.ID), "kind": r.Kind, "rpId": r.RPID, "origin": r.Origin, "outcome": m.Outcome})
		}
	}
	return true
}

func requestID(id int64) string { return fmt.Sprint(id) }

// passkeyClaim is a request this connection claimed, as it read it then:
// the person is shown that request, and only that request is served to
// them and answered. The extension's memory can change afterwards (code
// running in its worker), so every later read is compared with it.
type passkeyClaim struct {
	req  passkey.Request
	kind string
	raw  string
	// shown: the request passed the checks and was offered to the person.
	shown bool
}

// passkeyRequest claims a new request: for the person when one holds
// control, else to refuse it.
func (b *Browser) passkeyRequest(id int64) {
	if b.gate == nil {
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	human, err := b.gate(ctx, b.SessionID)
	if err != nil {
		// Another connection may decide; else the extension refuses the
		// request when no one claims it.
		b.logger.Warn("passkey request: control unreadable", "session_id", b.SessionID, "error", err.Error())
		return
	}
	b.mu.Lock()
	var page *Tab
	if b.active != nil {
		page = b.active
	}
	tabs := append([]*Tab(nil), b.tabs...)
	b.mu.Unlock()
	var v *relayView
	if err := b.relayEval(ctx, fmt.Sprintf("self.__obPasskey.claim(%d, %d, null)", id, passkeyWait.Milliseconds()), &v); err != nil || v == nil {
		return // gone, or claimed by another connection
	}
	r, perr := v.request()
	r.ID = id
	r.PageID, r.Tab = "", ""
	// What was claimed is pinned now: the person is shown this request and
	// only this one is served and answered (Passkeys).
	b.mu.Lock()
	if b.claims == nil {
		b.claims = map[int64]*passkeyClaim{}
	}
	b.claims[id] = &passkeyClaim{req: r, kind: v.Type, raw: v.Options}
	b.mu.Unlock()
	// The origin in the request is what the browser reported to the
	// extension; it is checked against the pages this connection sees, which
	// code in the extension cannot change, so a request made up there is
	// refused.
	if perr == nil {
		match, shown := b.originShown(ctx, page, tabs, r.Origin, r.CrossOrigin)
		if !shown {
			perr = errors.New("no page in this browser shows " + r.Origin)
			b.logger.Warn("passkey request refused: origin not shown", "session_id", b.SessionID, "origin", r.Origin)
		} else if match != nil {
			r.PageID, r.Tab = match.TargetID, match.ID
			meta, _ := json.Marshal(map[string]string{"pageId": r.PageID, "tab": r.Tab})
			_ = b.relayEval(ctx, fmt.Sprintf("self.__obPasskey.meta(%d, %s)", id, meta), nil)
		}
	}
	if perr == nil && human {
		// Control may have gone back to the agent between the first read
		// and the claim; the give-back refused only the requests claimed by
		// then. From here on a give-back finds this one claimed.
		if human, err = b.gate(ctx, b.SessionID); err != nil {
			human = false
		}
	}
	if perr != nil || !human {
		msg := "Passkeys work only while a person controls this browser."
		if perr != nil {
			msg = "The passkey request could not be read."
		}
		b.refuse(ctx, id, msg)
		return
	}
	b.mu.Lock()
	c := b.claims[id]
	if c != nil {
		c.req.PageID, c.req.Tab = r.PageID, r.Tab
		c.shown = true
	}
	b.mu.Unlock()
	if c == nil {
		return // ended meanwhile
	}
	// The account name stays out of the activity stream, which watch-only
	// links read and the store keeps: the person reads it with the request
	// (GET /live/{id}/passkeys/{req}).
	data := map[string]any{"requestId": requestID(id), "kind": r.Kind, "rpId": r.RPID, "origin": r.Origin, "crossOrigin": r.CrossOrigin, "expiresAt": r.ExpiresAt.Format(time.RFC3339)}
	if r.PageID != "" {
		data["pageId"], data["tab"] = r.PageID, r.Tab
	}
	b.note(EventPasskeyRequested, data)
}

// refuse fails a claimed request: the page gets NotAllowedError.
func (b *Browser) refuse(ctx context.Context, id int64, msg string) {
	_ = b.relayEval(ctx, fmt.Sprintf("self.__obPasskey.fail(%d, \"NotAllowedError\", %q, \"refused\")", id, msg), nil)
}

// originShown reports whether a page of this browser shows origin, and
// returns its tab: in its main frame, or for a cross-origin request in one
// of its frames. Only a focused page can make a WebAuthn request, so the
// active tab is tried first. A frame found only as a cross-site frame
// target is shown with no tab: its tab is not known.
func (b *Browser) originShown(ctx context.Context, active *Tab, tabs []*Tab, origin string, cross bool) (*Tab, bool) {
	order := tabs
	if active != nil {
		order = append([]*Tab{active}, tabs...)
	}
	if !cross {
		for _, t := range order {
			if sameOrigin(t.URL, origin) {
				return t, true
			}
		}
		return nil, false
	}
	for _, t := range order {
		if b.frameOrigin(ctx, t, origin) {
			return t, true
		}
	}
	// A cross-site frame runs in its own process, as its own target.
	var all struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	if b.c.call(ctx, "", "Target.getTargets", nil, &all) == nil {
		for _, t := range all.TargetInfos {
			if t.Type == "iframe" && b.mine(t) && sameOrigin(t.URL, origin) {
				return nil, true
			}
		}
	}
	return nil, false
}

// frameOrigin reports whether a frame of t's page is of origin.
func (b *Browser) frameOrigin(ctx context.Context, t *Tab, origin string) bool {
	type frame struct {
		Frame struct {
			SecurityOrigin string `json:"securityOrigin"`
		} `json:"frame"`
		ChildFrames []json.RawMessage `json:"childFrames"`
	}
	var tree struct {
		FrameTree json.RawMessage `json:"frameTree"`
	}
	if b.c.call(ctx, t.session, "Page.getFrameTree", nil, &tree) != nil {
		return false
	}
	todo := []json.RawMessage{tree.FrameTree}
	for len(todo) > 0 && len(todo) < 1000 {
		var f frame
		if json.Unmarshal(todo[0], &f) != nil {
			return false
		}
		todo = append(todo[1:], f.ChildFrames...)
		if f.Frame.SecurityOrigin == origin {
			return true
		}
	}
	return false
}

// sameOrigin reports whether page is a URL of origin.
func sameOrigin(page, origin string) bool {
	u, err := url.Parse(page)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme+"://"+u.Host == origin
}

// relayEval evaluates expr in the relay's service worker and reads its
// value into out.
func (b *Browser) relayEval(ctx context.Context, expr string, out any) error {
	b.mu.Lock()
	s := b.relay
	b.mu.Unlock()
	if s == "" {
		return ErrNoRelay
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := b.c.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if x := r.ExceptionDetails; x != nil {
		if x.Exception != nil && x.Exception.Description != "" {
			return errors.New(clipText(x.Exception.Description, 300))
		}
		return errors.New(clipText(x.Text, 300))
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// waitRelay waits for this connection to attach to the relay, for one that
// has just connected.
func (b *Browser) waitRelay(ctx context.Context) error {
	b.mu.Lock()
	if b.relay != "" {
		b.mu.Unlock()
		return nil
	}
	if b.relayUp == nil {
		b.relayUp = make(chan struct{})
	}
	up := b.relayUp
	b.mu.Unlock()
	t := time.NewTimer(relayWait)
	defer t.Stop()
	select {
	case <-up:
		return nil
	case <-t.C:
		return ErrNoRelay
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Passkeys returns the requests waiting for the person, with their options,
// as this connection claimed and showed them. A request that no longer
// matches its claim was changed in the extension after the person was shown
// it, and is refused; one this connection did not claim is not served.
func (b *Browser) Passkeys(ctx context.Context) ([]passkey.Request, error) {
	list, err := b.relayList(ctx)
	if err != nil {
		return nil, err
	}
	out := []passkey.Request{}
	for _, v := range list {
		if !v.Claimed {
			continue
		}
		b.mu.Lock()
		c := b.claims[v.RequestID]
		var r passkey.Request
		shown, same := c != nil && c.shown, false
		if shown {
			r, same = c.req, v.Type == c.kind && v.Options == c.raw
		}
		b.mu.Unlock()
		if !shown {
			continue
		}
		if !same {
			b.logger.Warn("passkey request refused: changed after it was shown", "session_id", b.SessionID, "request_id", v.RequestID)
			b.refuse(ctx, v.RequestID, "The passkey request changed after it was shown.")
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// relayList reads the requests the extension holds now.
func (b *Browser) relayList(ctx context.Context) ([]relayView, error) {
	if err := b.waitRelay(ctx); err != nil {
		return nil, err
	}
	var list []relayView
	if err := b.relayEval(ctx, "self.__obPasskey.list()", &list); err != nil {
		return nil, err
	}
	return list, nil
}

// Passkey returns one request waiting for the person.
func (b *Browser) Passkey(ctx context.Context, id int64) (passkey.Request, error) {
	list, err := b.Passkeys(ctx)
	if err != nil {
		return passkey.Request{}, err
	}
	for _, r := range list {
		if r.ID == id {
			return r, nil
		}
	}
	b.mu.Lock()
	_, mine := b.claims[id]
	b.mu.Unlock()
	if !mine {
		if raw, err := b.relayList(ctx); err == nil {
			for _, v := range raw {
				if v.RequestID == id && v.Claimed {
					return passkey.Request{}, ErrPasskeyElsewhere
				}
			}
		}
	}
	return passkey.Request{}, ErrPasskeyGone
}

// AnswerPasskey completes a request with the person's credential, checked
// against the request first (passkey.CheckResponse): made for the
// request's relying party, on its origin or one of appOrigins, the app
// pages a person may answer from.
func (b *Browser) AnswerPasskey(ctx context.Context, id int64, response []byte, appOrigins ...string) error {
	r, err := b.Passkey(ctx, id)
	if err != nil {
		return err
	}
	if err := passkey.CheckResponse(r, response, appOrigins...); err != nil {
		return &PasskeyResponseError{err}
	}
	arg, _ := json.Marshal(string(response))
	var ok bool
	if err := b.relayEval(ctx, fmt.Sprintf("self.__obPasskey.complete(%d, %s)", id, arg), &ok); err != nil {
		return err
	}
	if !ok {
		return ErrPasskeyGone
	}
	return nil
}

// DeclinePasskey refuses a request for the person: the page gets
// NotAllowedError, as when a person cancels a passkey prompt.
func (b *Browser) DeclinePasskey(ctx context.Context, id int64) error {
	if err := b.waitRelay(ctx); err != nil {
		return err
	}
	var ok bool
	if err := b.relayEval(ctx, fmt.Sprintf("self.__obPasskey.fail(%d, \"NotAllowedError\", \"The person declined the passkey request.\", \"declined\")", id), &ok); err != nil {
		return err
	}
	if !ok {
		return ErrPasskeyGone
	}
	return nil
}

// RefusePasskeys refuses every request waiting for the person, when they
// give control back: requests are answered only while a person holds it.
// Every claimed request is refused, whichever connection claimed it; one
// not yet claimed is refused by its claimer, which reads control again
// after claiming.
func (b *Browser) RefusePasskeys(ctx context.Context) error {
	list, err := b.relayList(ctx)
	if err != nil {
		return err
	}
	for _, v := range list {
		if v.Claimed {
			b.refuse(ctx, v.RequestID, "Passkeys work only while a person controls this browser.")
		}
	}
	return nil
}

// PasskeyResponseError is a response that does not answer its request.
type PasskeyResponseError struct{ Err error }

func (e *PasskeyResponseError) Error() string { return e.Err.Error() }
