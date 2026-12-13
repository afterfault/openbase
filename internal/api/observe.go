// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/store"
)

//go:embed live/viewer.html
var viewerHTML []byte

func (a *API) observeRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/sessions/{id}/recording": a.recording,
		"GET /v1/x/sessions/{id}/console": a.observeEntries("console"),
		"GET /v1/x/sessions/{id}/network": a.observeEntries("network"),
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	a.observeExtraRoutes(m)
	a.actionRoutes(m)
	a.receiptRoutes(m)
	a.mandateRoutes(m)
	m.HandleFunc("GET /live/{id}", a.liveViewer)
	m.HandleFunc("GET /live/{id}/pages", a.livePages)
	m.HandleFunc("GET /live/{id}/ws", a.liveSocket)
}

// observeKinds are the streams an agent may upload.
var observeKinds = map[string]bool{"recording": true, "console": true, "network": true, "frames": true,
	"mapevents": true, "mapcapture": true, "stats": true, "cdptiming": true}

// storeObserve keeps one uploaded NDJSON chunk of a session's recording,
// console or network stream, within the per-session byte cap.
func (a *API) storeObserve(w http.ResponseWriter, r *http.Request) {
	id, kind := r.PathValue("sessionId"), r.PathValue("kind")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	if !observeKinds[kind] {
		fail(w, contract.ErrNotFound)
		return
	}
	// A chunk for a project being deleted is refused before it is stored.
	record, err := a.db.LookupUndeleted(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() && (record.EndedAt == nil || time.Since(*record.EndedAt) > downloadWindow) {
		fail(w, contract.ErrNotRunning)
		return
	}
	dropped, _ := strconv.ParseInt(r.URL.Query().Get("dropped"), 10, 64)
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20+1))
	if err != nil || len(body) > 64<<20 {
		fail(w, problem{http.StatusRequestEntityTooLarge, "chunk too large"})
		return
	}
	blobID := uuid.NewString()
	if err := a.blobs.Put(keys.ForProject(r.Context(), record.ProjectID), blobID, strings.NewReader(string(body))); err != nil {
		fail(w, err)
		return
	}
	ok, err := a.db.AddObserveChunk(r.Context(), id, kind, blobID, int64(len(body)), max(dropped, 0), a.cfg.ObserveMaxBytes)
	if err != nil || !ok {
		_ = a.blobs.Remove(context.WithoutCancel(r.Context()), blobID)
		if err != nil {
			fail(w, err)
			return
		}
		fail(w, problem{http.StatusRequestEntityTooLarge, "the session reached OPENBASE_OBSERVE_MAX_BYTES"})
		return
	}
	write(w, 200, map[string]string{"status": "stored"})
}

// eachLine calls fn for every line of a session stream, oldest first.
func (a *API) eachLine(ctx context.Context, session, kind string, fn func([]byte) error) error {
	chunks, err := a.db.ObserveChunks(ctx, session, kind)
	if err != nil {
		return err
	}
	for _, c := range chunks {
		f, err := a.blobs.Open(ctx, c)
		if errors.Is(err, fs.ErrNotExist) {
			continue // Removed by retention while reading.
		}
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
		for sc.Scan() {
			if err := fn(sc.Bytes()); err != nil {
				_ = f.Close()
				return err
			}
		}
		_ = f.Close()
		if err := sc.Err(); err != nil {
			return err
		}
	}
	return nil
}

// recording returns the session's rrweb events in the SDK's legacy shape.
func (a *API) recording(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	// The response starts with the first event, so a chunk that cannot be
	// opened (its project's key refused, say) is reported as an error.
	started := false
	start := func() {
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, "[")
		}
	}
	first := true
	err = a.eachLine(r.Context(), record.ID, "recording", func(line []byte) error {
		var batch struct {
			Events []struct {
				Type      int             `json:"type"`
				Timestamp int64           `json:"timestamp"`
				Data      json.RawMessage `json:"data"`
			}
		}
		if json.Unmarshal(line, &batch) != nil {
			return nil
		}
		for _, e := range batch.Events {
			if len(e.Data) == 0 {
				e.Data = json.RawMessage("{}")
			}
			b, _ := json.Marshal(map[string]any{"data": e.Data, "sessionId": record.ID, "timestamp": e.Timestamp, "type": e.Type})
			start()
			if !first {
				_, _ = io.WriteString(w, ",")
			}
			first = false
			if _, err := w.Write(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !started {
		return err
	}
	start()
	_, _ = io.WriteString(w, "]")
	return err
}

// observeEntries serves the OpenBase console and network extras.
func (a *API) observeEntries(kind string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, p store.Project) error {
		record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return err
		}
		entries := []json.RawMessage{}
		err = a.eachLine(r.Context(), record.ID, kind, func(line []byte) error {
			if len(entries) < 50000 && json.Valid(line) {
				entries = append(entries, json.RawMessage(append([]byte(nil), line...)))
			}
			return nil
		})
		if err != nil {
			return err
		}
		dropped, err := a.db.ObserveDropped(r.Context(), record.ID)
		if err != nil {
			return err
		}
		write(w, 200, map[string]any{"entries": entries, "dropped": dropped})
		return nil
	}
}

// liveAccess is what a live-view request's credential allows.
type liveAccess struct {
	// input: the viewer may send input and decide held actions.
	input bool
	// person: the credential was minted for a person, so it may act as
	// the person in control: take control as a person, answer passkey
	// requests and approve held actions. A control link (an embed token,
	// the API's debug links) or a handoff link that allows input is one.
	// The agent's credentials never are: a link minted with the MCP
	// live_view tool (auth.LiveAgent) sends input only, and the signing
	// key has its own rules.
	person bool
	// hand is the handoff of a handoff link; it bounds how long the view
	// may stay open.
	hand *store.Handoff
	// link: a signed live link, valid while the session's link epoch is
	// epoch; the view closes when the links are revoked. until is the
	// latest the link can be renewed to (Unix seconds); views it opened
	// close then.
	link  bool
	epoch int64
	until int64
	// key: the session's signing key, the credential of its CDP client
	// (the agent), not a link a person opened.
	key bool
}

// live resolves a live-view request's session from a signed live link, a
// handoff link or the session's signing key (whose holder can drive the
// browser over CDP anyway). Links never carry the signing key.
func (a *API) live(r *http.Request) (store.Session, liveAccess, error) {
	id := r.PathValue("id")
	q := r.URL.Query()
	var access liveAccess
	switch {
	case q.Has("handoff"):
		h, err := a.openHandoff(r.Context(), q.Get("handoff"), q.Get("token"))
		if err != nil || h.SessionID != id || h.DoneAt != nil {
			return store.Session{}, access, contract.ErrUnauthorized
		}
		access = liveAccess{input: h.AllowInput, person: h.AllowInput, hand: &h}
	case linkToken(r, "live") != "":
		// The epoch lives in the session row, so look it up first; an
		// unknown session is as unauthorized as a bad token.
		record, err := a.db.Lookup(r.Context(), id)
		if errors.Is(err, contract.ErrNotFound) {
			return record, access, contract.ErrUnauthorized
		} else if err != nil {
			return record, access, err
		}
		grant, ok := a.signer.VerifyLiveGrant(id, linkToken(r, "live"), record.LinkEpoch, time.Now())
		if !ok {
			return store.Session{}, access, contract.ErrUnauthorized
		}
		access = liveAccess{input: grant.Control, person: grant.Person, link: true, epoch: record.LinkEpoch, until: grant.Until}
	default:
		if got, err := a.signer.VerifySigningKey(q.Get("signingKey")); err != nil || got != id {
			return store.Session{}, access, contract.ErrUnauthorized
		}
		access.input, access.key = true, true
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		return record, access, err
	}
	if record.Status != store.Running {
		return record, access, contract.ErrNotRunning
	}
	if access.link && record.LinkEpoch != access.epoch {
		return store.Session{}, access, contract.ErrUnauthorized
	}
	return record, access, nil
}

// humanControl reports whether a person holds control of a session.
func (a *API) humanControl(ctx context.Context, session string) (bool, error) {
	c, err := a.db.Control(ctx, session)
	return c.Holder == store.HolderHuman, err
}

// agentLink reports whether the credential is a link minted for the agent
// (auth.LiveAgent): it sends input but may not act as the person.
func (l liveAccess) agentLink() bool { return l.link && l.input && !l.person }

// agentSide reports whether the credential is the agent's own: a link
// minted for the agent or the session's signing key. For tab ownership it
// is an agent with no name: it never acts as the person, never drives an
// owned tab and never sees a private one.
func (l liveAccess) agentSide() bool { return l.key || l.agentLink() }

// scope is the scope a renewal of a live link keeps.
func (l liveAccess) scope() auth.LiveScope {
	switch {
	case l.input && l.person:
		return auth.LivePerson
	case l.input:
		return auth.LiveAgent
	}
	return auth.LiveView
}

// endLink closes a live-link viewer's socket once the session's links are
// revoked or the link can no longer be renewed (its minted lifetime), so a
// revoked or expired link leaves no view open. It returns when ctx ends.
func (a *API) endLink(ctx context.Context, id string, access liveAccess, client *websocket.Conn) {
	epoch := access.epoch
	tick := time.NewTicker(handoffPoll)
	defer tick.Stop()
	expiry := time.NewTimer(time.Until(time.Unix(access.until+1, 0)))
	defer expiry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-expiry.C:
			_ = client.Close(handoffEnded, "link expired")
			return
		case <-tick.C:
			cur, err := a.db.LinkEpoch(ctx, id)
			if err != nil && !errors.Is(err, contract.ErrNotFound) {
				continue
			}
			if err == nil && cur == epoch {
				continue
			}
		}
		_ = client.Close(handoffEnded, "link revoked")
		return
	}
}

// handoffEnded is the close code a handoff viewer's socket gets when someone
// presses Done or the link expires.
const handoffEnded websocket.StatusCode = 4001

// handoffPoll is how often an open handoff viewer checks for Done.
var handoffPoll = time.Second

// endHandoff closes a handoff viewer's socket once the handoff expires or is
// marked done, so an open view never outlives its link. It returns when ctx
// ends. A failed check is retried on the next tick; the expiry timer bounds
// the view either way.
func (a *API) endHandoff(ctx context.Context, h store.Handoff, client *websocket.Conn) {
	expiry := time.NewTimer(time.Until(h.ExpiresAt))
	defer expiry.Stop()
	tick := time.NewTicker(handoffPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-expiry.C:
		case <-tick.C:
			cur, err := a.db.Handoff(ctx, h.ProjectID, h.ID)
			if err != nil && !errors.Is(err, contract.ErrNotFound) {
				continue
			}
			if err == nil && cur.DoneAt == nil && time.Now().Before(cur.ExpiresAt) {
				continue
			}
		}
		a.handBack(context.WithoutCancel(ctx), h.SessionID)
		_ = client.Close(handoffEnded, "handoff ended")
		return
	}
}

func (a *API) liveViewer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: 'self'; connect-src 'self'")
	_, _ = w.Write(viewerHTML)
}

func (a *API) livePages(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed for the live view; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	record, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	// An open view renews its link as it polls, so the link a person was
	// given stops opening views after liveLinkTTL while the view stays up.
	// A renewal never goes past the lifetime the link was minted with, and
	// revoking the session's links ends it.
	if access.link {
		w.Header().Set(liveRenewHeader, a.renewedLive(record.ID, access))
	}
	// A person watching is activity: wake a session idle sleep paused.
	if record, err = a.service.Awake(r.Context(), record); err != nil {
		fail(w, err)
		return
	}
	info, err := a.service.Info(r.Context(), record)
	if err != nil {
		fail(w, err)
		return
	}
	ids := make([]string, 0, len(info.Pages))
	for _, p := range info.Pages {
		ids = append(ids, p.ID)
	}
	hidden, err := a.hiddenTabs(r.Context(), record, access, ids)
	if err != nil {
		fail(w, err)
		return
	}
	pages := make([]map[string]string, 0, len(info.Pages))
	for _, p := range info.Pages {
		if hidden[p.ID] {
			p.Title, p.URL = "", ""
		}
		pages = append(pages, map[string]string{"id": p.ID, "title": p.Title, "url": p.URL})
	}
	write(w, 200, pages)
}

// liveMethods are the only CDP methods the viewer may send: watching the page
// and acting on it as a person would.
var liveMethods = map[string]bool{
	"Page.startScreencast": true, "Page.stopScreencast": true, "Page.screencastFrameAck": true,
	"Input.dispatchMouseEvent": true, "Input.dispatchKeyEvent": true, "Input.insertText": true, "Input.dispatchTouchEvent": true,
	"Page.navigate": true, "Page.reload": true, "Page.getNavigationHistory": true, "Page.navigateToHistoryEntry": true,
	"Emulation.setDeviceMetricsOverride": true, "Emulation.clearDeviceMetricsOverride": true,
}

// fitParams rebuilds a viewer's Emulation.setDeviceMetricsOverride from the
// fields a viewer may set: the page's size in CSS pixels, so the page fills
// the person's window and its frames are shown 1:1 rather than stretched,
// and a scale factor (0 keeps the browser's own). An emulated scale factor
// changes the page's devicePixelRatio but not the screencast, which copies
// the browser's surface at its own scale. Anything else the message carried
// (screen size, position, a display feature) is dropped; values out of range
// are refused.
func fitParams(raw json.RawMessage) (json.RawMessage, error) {
	var v struct {
		Width             int     `json:"width"`
		Height            int     `json:"height"`
		DeviceScaleFactor float64 `json:"deviceScaleFactor"`
		Mobile            bool    `json:"mobile"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, errors.New("width, height and deviceScaleFactor are required")
	}
	if v.Width < 200 || v.Width > 3840 || v.Height < 200 || v.Height > 2160 {
		return nil, errors.New("width must be 200-3840 and height 200-2160 CSS pixels")
	}
	if v.DeviceScaleFactor != 0 && (v.DeviceScaleFactor < 1 || v.DeviceScaleFactor > 2 || math.IsNaN(v.DeviceScaleFactor)) {
		return nil, errors.New("deviceScaleFactor must be 0 (the browser's own) or 1-2")
	}
	return json.Marshal(map[string]any{"width": v.Width, "height": v.Height, "deviceScaleFactor": v.DeviceScaleFactor, "mobile": v.Mobile})
}

// binaryFrame turns a CDP Page.screencastFrame message into the binary form
// a viewer that asked for it (frames=bin) reads: a 4-byte big-endian length,
// a JSON header with the frame's sessionId and metadata, then the JPEG
// itself, so the viewer decodes no base64 and parses no megabyte of JSON.
// ok is false for any other message.
func binaryFrame(data []byte) (out []byte, session int64, ok bool) {
	if !bytes.Contains(data, []byte(`"Page.screencastFrame"`)) {
		return nil, 0, false
	}
	var m struct {
		Method string `json:"method"`
		Params struct {
			Data      string          `json:"data"`
			Metadata  json.RawMessage `json:"metadata"`
			SessionID int64           `json:"sessionId"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &m) != nil || m.Method != "Page.screencastFrame" {
		return nil, 0, false
	}
	img, err := base64.StdEncoding.DecodeString(m.Params.Data)
	if err != nil {
		return nil, 0, false
	}
	head, _ := json.Marshal(map[string]any{"sessionId": m.Params.SessionID, "metadata": m.Params.Metadata})
	out = make([]byte, 4, 4+len(head)+len(img))
	binary.BigEndian.PutUint32(out, uint32(len(head))) //nolint:gosec // a header is a few hundred bytes
	out = append(append(out, head...), img...)
	return out, m.Params.SessionID, true
}

// serverAckID numbers the frame acks the server sends for a binary viewer,
// far above the ids a viewer counts from 1, so their replies match nothing
// of the viewer's. Chromium reads a message id as a 32-bit integer and
// refuses larger ones, so the numbers wrap below that.
const serverAckID, serverAckIDs = int64(1_500_000_000), int64(600_000_000)

// watchMethods are the live-view methods a watch-only handoff link may send.
var watchMethods = map[string]bool{"Page.startScreencast": true, "Page.stopScreencast": true, "Page.screencastFrameAck": true}

// liveOrigin reports whether a page on origin may open the live viewer's
// socket. The viewer page itself is served from the public URL, so an
// <iframe> embedding it anywhere still connects from that origin; other
// origins (custom viewers) must be listed in OPENBASE_LIVE_ALLOWED_ORIGINS.
// Requests without an Origin come from non-browser clients, which cannot be
// driven by a cross-site page, and are authenticated by the link alone.
func (a *API) liveOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	got, err := config.Origin(origin)
	if err != nil {
		return false
	}
	if u, err := url.Parse(a.cfg.PublicURL); err == nil {
		if own, err := config.Origin(u.Scheme + "://" + u.Host); err == nil && got == own {
			return true
		}
	}
	return slices.Contains(a.cfg.LiveOrigins, got)
}

// PageSocket is the session agent's CDP socket for one page of a running
// session and the token that opens it: what the live view relays to.
// Connecting to it bypasses the gateway, so it never counts as a client of
// the session, never keeps it alive, and still works while a person holds
// control (the gateway refuses the agent's own connections then).
func (a *API) PageSocket(rec store.Session, page string) (endpoint, token string, err error) {
	if !wsrelay.TargetID(page) {
		return "", "", bad("pageId is required")
	}
	u, err := url.Parse(rec.AgentURL)
	if err != nil || u.Host == "" || rec.Status != store.Running {
		return "", "", contract.ErrNotRunning
	}
	u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "http")
	u.Path = strings.TrimRight(u.Path, "/") + contract.AgentPathPageCDP + page
	return u.String(), a.signer.AgentToken(rec.ID), nil
}

// viewGrantFor is how long a view grant (ViewGrant) steers.
const viewGrantFor = 24 * time.Hour

// ViewGrant is a fresh grant for the MCP Apps views of MCP connection conn.
func (a *API) ViewGrant(conn string) string {
	return a.signer.ViewGrant(conn, time.Now().Add(viewGrantFor).Unix())
}

// VerifyViewGrant reports whether grant is a live view grant of conn.
func (a *API) VerifyViewGrant(conn, grant string) bool {
	return a.signer.VerifyViewGrant(conn, grant, time.Now())
}

// PersonInput says why a person's input may not reach page now ("" when
// it may): the tab-ownership rules a person's control link follows.
func (a *API) PersonInput(ctx context.Context, rec store.Session, page string) string {
	return (&humanInput{a: a, rec: rec, page: page}).refusal(ctx)
}

// AgentHiddenTabs is the tabs, of ids, that the agent's own credentials may
// not see (private to someone, or not an open page).
func (a *API) AgentHiddenTabs(ctx context.Context, rec store.Session, ids []string) (map[string]bool, error) {
	return a.hiddenTabs(ctx, rec, liveAccess{key: true}, ids)
}

// liveSocket relays the viewer to one page's CDP socket on the session agent.
// It bypasses the gateway, so a viewer never keeps a session alive or counts
// as one of its clients.
func (a *API) liveSocket(w http.ResponseWriter, r *http.Request) {
	if !a.liveOrigin(r.Header.Get("Origin")) {
		fail(w, problem{http.StatusForbidden, "origin not allowed for the live view; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	record, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	input := access.input
	target := r.URL.Query().Get("pageId")
	// A viewer that reads binary frames gets each one as soon as the page
	// sends it and the server acknowledges it once written to the viewer's
	// socket: the next frame is on its way while this one crosses the
	// network, instead of a round trip to the viewer per frame. A slow
	// viewer still slows the page's frames, since the write blocks.
	bin := r.URL.Query().Get("frames") == "bin"
	owned := &humanInput{a: a, rec: record, page: target, agent: access.agentSide()}
	if !wsrelay.TargetID(target) {
		fail(w, bad("pageId is required"))
		return
	}
	endpoint, token, err := a.PageSocket(record, target)
	if err != nil {
		fail(w, err)
		return
	}
	up, err := wsrelay.Dial(r.Context(), endpoint, token, nil)
	if err != nil {
		fail(w, problem{http.StatusBadGateway, "page unavailable"})
		return
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	// liveOrigin has checked the Origin against the public URL and the
	// allow list (not the Host header, which DNS rebinding controls), so the
	// library's own Host-based check is skipped.
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{liveSubprotocol}})
	if err != nil {
		return
	}
	defer client.CloseNow() //nolint:errcheck // teardown
	client.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var wg sync.WaitGroup
	if access.hand != nil {
		wg.Go(func() { a.endHandoff(ctx, *access.hand, client) })
	}
	if access.link {
		wg.Go(func() { a.endLink(ctx, record.ID, access, client) })
	}
	// A link minted for the agent (live_view) drives the page only during
	// the agent's turn: while a person holds control it may only watch, as
	// the agent's CDP clients on the gateway may (the same gate).
	var gate *gateway.ControlGate
	if access.agentLink() {
		gate = gateway.NewControlGate(record.ID, a.humanControl)
	}
	wg.Go(func() {
		defer cancel()
		var acks int64
		for {
			_, data, err := up.Read(ctx)
			if err != nil {
				return
			}
			if owned.agent && bytes.Contains(data, []byte("Page.screencastFrame")) && owned.hidden(ctx) != "" {
				continue // a tab made private while the agent watched
			}
			if bin {
				if frame, session, ok := binaryFrame(data); ok {
					if client.Write(ctx, websocket.MessageBinary, frame) != nil {
						return
					}
					acks = (acks + 1) % serverAckIDs
					ack, _ := json.Marshal(map[string]any{"id": serverAckID + acks, "method": "Page.screencastFrameAck", "params": map[string]any{"sessionId": session}})
					if up.Write(ctx, websocket.MessageText, ack) != nil {
						return
					}
					continue
				}
			}
			if client.Write(ctx, websocket.MessageText, data) != nil {
				return
			}
		}
	})
	for {
		_, data, err := client.Read(ctx)
		if err != nil {
			break
		}
		var msg struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(data, &msg) != nil {
			break
		}
		if !liveMethods[msg.Method] || (!input && !watchMethods[msg.Method]) {
			reply, _ := json.Marshal(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32601, "message": "not available in live view"}})
			if client.Write(ctx, websocket.MessageText, reply) != nil {
				break
			}
			continue
		}
		if !watchMethods[msg.Method] || owned.agent {
			// A link minted for the agent waits for the agent's turn, and
			// an agent's tab takes a person's input only once they take
			// the tab, or control of the whole session. The agent's own
			// credentials drive no owned tab and watch no private one.
			var reply []byte
			if !watchMethods[msg.Method] {
				reply = gate.RefuseCommand(ctx, json.RawMessage(strconv.FormatInt(msg.ID, 10)), "", msg.Method)
			}
			why := owned.hidden(ctx)
			if why == "" && !watchMethods[msg.Method] {
				why = owned.refusal(ctx)
			}
			if reply == nil && why != "" {
				reply, _ = json.Marshal(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32000, "message": why}})
			}
			if reply != nil {
				if client.Write(ctx, websocket.MessageText, reply) != nil {
					break
				}
				continue
			}
		}
		if bin && msg.Method == "Page.screencastFrameAck" {
			continue // the server acknowledges a binary viewer's frames itself
		}
		if msg.Method == "Emulation.setDeviceMetricsOverride" {
			p, err := fitParams(msg.Params)
			if err != nil {
				reply, _ := json.Marshal(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32602, "message": err.Error()}})
				if client.Write(ctx, websocket.MessageText, reply) != nil {
					break
				}
				continue
			}
			msg.Params = p
		}
		if len(msg.Params) == 0 {
			msg.Params = json.RawMessage("{}")
		}
		out, _ := json.Marshal(msg)
		if up.Write(ctx, websocket.MessageText, out) != nil {
			break
		}
	}
	cancel()
	wg.Wait()
}
