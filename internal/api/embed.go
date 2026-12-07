// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Embed token lifetimes, in seconds.
const (
	embedTTLDefault = 900
	embedTTLMin     = 30
	embedTTLMax     = 86400
)

// expiringLead is how long before a session's expiry its stream says so.
const expiringLead = time.Minute

// embedHeader carries an embed token instead of the token query parameter.
const embedHeader = "X-OpenBase-Embed-Token"

// eventPoll is how often an open activity stream checks its session: new
// events published on another replica, its expiry and end, and revoked
// links. Events published on this replica arrive at once.
var eventPoll = 500 * time.Millisecond

// eventPing is how often an idle stream sends a keep-alive.
var eventPing = 15 * time.Second

// Activity event types.
const (
	EventStepStarted    = "step.started"
	EventStepFinished   = "step.finished"
	EventPointer        = "pointer"
	EventNavigation     = "navigation"
	EventTabOpened      = "tab.opened"
	EventTabClosed      = "tab.closed"
	EventTabActivated   = "tab.activated"
	EventDialogOpened   = "dialog.opened"
	EventDialogClosed   = "dialog.closed"
	EventHoldPending    = "hold.pending"
	EventHoldResolved   = "hold.resolved"
	EventControlChanged = "control.changed"
	EventExpiring       = "session.expiring"
	EventEnded          = "session.ended"
	EventAccountDone    = "account.connected"
	EventAccountFailed  = "account.failed"
	EventAccountCancel  = "account.cancelled"
)

// EventTypes are every activity event type, as spec/events documents them.
var EventTypes = []string{EventStepStarted, EventStepFinished, EventPointer, EventNavigation, EventTabOpened, EventTabClosed,
	EventTabActivated, EventDialogOpened, EventDialogClosed, EventHoldPending, EventHoldResolved, EventControlChanged,
	EventExpiring, EventEnded, EventAccountDone, EventAccountFailed, EventAccountCancel, EventPasskeyRequested, EventPasskeyEnded, EventTabOwner, EventAnnotation}

// eventHub orders and stores published events and wakes the streams of
// their session on this replica.
type eventHub struct {
	once  sync.Once
	queue chan published
	mu    sync.Mutex
	sig   map[string]chan struct{}
}

type published struct {
	session, typ string
	data         json.RawMessage
}

// eventQueue bounds the events waiting to be stored. A full queue drops
// new events rather than slow the browser connection that produced them.
const eventQueue = 4096

// signal returns a channel closed by the session's next event.
func (h *eventHub) signal(id string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sig == nil {
		h.sig = map[string]chan struct{}{}
	}
	ch := h.sig[id]
	if ch == nil {
		ch = make(chan struct{})
		h.sig[id] = ch
	}
	return ch
}

func (h *eventHub) wake(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ch := h.sig[id]; ch != nil {
		close(ch)
		delete(h.sig, id)
	}
}

// Publish adds an event to a session's activity stream. It never blocks:
// events are stored in the order they are published, by one worker.
func (a *API) Publish(session, typ string, data any) {
	if session == "" {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) == 0 || raw[0] != '{' {
		raw = []byte("{}")
	}
	h := &a.events
	h.once.Do(func() {
		h.queue = make(chan published, eventQueue)
		go a.storeEvents()
	})
	select {
	case h.queue <- published{session, typ, raw}:
	default:
		a.logger().Warn("activity event dropped: queue full", "type", typ)
	}
}

func (a *API) storeEvents() {
	for p := range a.events.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := a.db.AppendEvent(ctx, p.session, p.typ, p.data)
		cancel()
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			a.logger().Warn("activity event not stored", "type", p.typ, "error", err.Error())
		}
		a.events.wake(p.session)
		if p.typ == EventTabClosed {
			a.releaseClosed(p.session, p.data)
		}
	}
}

func (a *API) logger() *slog.Logger {
	if a.log != nil {
		return a.log
	}
	return slog.Default()
}

// SetWatcher sets what an opened activity stream calls so the session's
// browser is watched for navigation, tab and dialog events even when no
// tool is driving it.
func (a *API) SetWatcher(fn func(ctx context.Context, session string)) { a.watch = fn }

// EmbedLinks are what an embedded viewer needs: a scoped token and the
// links it opens. None carries the API key or the CDP URL.
type EmbedLinks struct {
	SessionID   string    `json:"sessionId"`
	Scope       string    `json:"scope"`
	Token       string    `json:"token"`
	ExpiresAt   time.Time `json:"expiresAt"`
	ViewerURL   string    `json:"viewerUrl"`
	EventsURL   string    `json:"eventsUrl"`
	EventsWSURL string    `json:"eventsWsUrl"`
}

// Embed signs an embed token for the session: view scope watches and reads
// events; control scope can also send input and take or give back control.
func (a *API) Embed(r store.Session, control bool, ttl time.Duration) EmbedLinks {
	exp := time.Now().Add(ttl)
	// Renewing the token (an open view does, as it polls its pages) never
	// takes it past this expiry.
	// An embed token is for the person using the embedding app: its
	// control scope may act as the person in control.
	live, scope := auth.LiveView, "view"
	if control {
		live, scope = auth.LivePerson, "control"
	}
	tok := a.signer.LiveTokenUntil(r.ID, r.LinkEpoch, exp.Unix(), exp.Unix(), live)
	q := url.Values{"token": {tok}}.Encode()
	base := a.cfg.PublicURL + "/v1/x/sessions/" + r.ID + "/events"
	ws := "ws" + strings.TrimPrefix(base, "http") + "/ws?" + q
	return EmbedLinks{SessionID: r.ID, Scope: scope, Token: tok, ExpiresAt: exp.UTC().Truncate(time.Second),
		ViewerURL: a.cfg.PublicURL + "/live/" + r.ID + "?" + url.Values{"live": {tok}}.Encode(),
		EventsURL: base + "?" + q, EventsWSURL: ws}
}

func (a *API) embedRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"POST /v1/x/sessions/{id}/embed-tokens": a.embedToken,
		"GET /v1/x/sessions/{id}/control":       a.keyControl,
		"POST /v1/x/sessions/{id}/control":      a.keyControl,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("GET /v1/x/sessions/{id}/events", a.eventsSSE)
	m.HandleFunc("GET /v1/x/sessions/{id}/events/ws", a.eventsWS)
	m.HandleFunc("GET /live/{id}/control", a.liveControl)
	m.HandleFunc("POST /live/{id}/control", a.liveControl)
	m.HandleFunc("GET /live/{id}/passkeys", a.livePasskeys)
	m.HandleFunc("GET /live/{id}/passkeys/{req}", a.livePasskeys)
	m.HandleFunc("POST /live/{id}/passkeys/{req}", a.livePasskeys)
	for _, p := range []string{"/v1/x/sessions/{id}/events", "/v1/x/sessions/{id}/events/ws", "/live/{id}/control", "/live/{id}/pages", "/live/{id}/passkeys", "/live/{id}/passkeys/{req}"} {
		m.HandleFunc("OPTIONS "+p, a.preflight)
	}
}

// cors lets the allowed embedding origins (the public URL and
// OPENBASE_LIVE_ALLOWED_ORIGINS) read the embed endpoints. They are
// authorized by their token, never by cookies.
func (a *API) cors(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if !a.liveOrigin(origin) {
		return false
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", liveRenewHeader)
	return true
}

func (a *API) preflight(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "" || !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Last-Event-ID, "+embedHeader)
	w.Header().Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) embedToken(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	var v struct {
		Scope      string
		TTLSeconds *int
	}
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	control := false
	switch v.Scope {
	case "", "view":
	case "control":
		control = true
	default:
		return bad("scope must be view or control")
	}
	ttl := embedTTLDefault
	if v.TTLSeconds != nil {
		ttl = *v.TTLSeconds
		if ttl < embedTTLMin || ttl > embedTTLMax {
			return bad(fmt.Sprintf("ttlSeconds must be %d to %d", embedTTLMin, embedTTLMax))
		}
	}
	rec, err := a.db.Get(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	if rec.Status != store.Running {
		return contract.ErrNotRunning
	}
	write(w, http.StatusCreated, a.Embed(rec, control, time.Duration(ttl)*time.Second))
	return nil
}

// controlBody is a request to hand the browser to a holder.
type controlBody struct {
	Holder string `json:"holder"`
	By     string `json:"by"`
}

func readControl(r *http.Request) (controlBody, error) {
	var v controlBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return v, bad("could not read the request")
	}
	if len(strings.TrimSpace(string(raw))) == 0 || json.Unmarshal(raw, &v) != nil {
		return v, bad("expected a JSON object with holder: agent or human")
	}
	if v.Holder != store.HolderAgent && v.Holder != store.HolderHuman {
		return v, bad("holder must be agent or human")
	}
	v.By = strings.TrimSpace(v.By)
	if utf8.RuneCountInString(v.By) > 64 || strings.ContainsAny(v.By, "\x00\r\n") {
		return v, bad("by must be at most 64 characters on one line")
	}
	return v, nil
}

// SetControl hands a running session's browser to holder and announces a
// change with control.changed.
func (a *API) SetControl(ctx context.Context, rec store.Session, holder, by string) (store.Control, error) {
	if rec.Status != store.Running {
		return store.Control{}, contract.ErrNotRunning
	}
	prev, cur, changed, err := a.db.SetControl(ctx, rec.ID, holder, by)
	if err != nil {
		return cur, err
	}
	if changed {
		a.Publish(rec.ID, EventControlChanged, map[string]any{"holder": cur.Holder, "by": cur.By, "previous": prev.Holder})
	}
	if cur.Holder == store.HolderHuman && rec.Observe.Passkeys && a.watch != nil {
		// The person may need the passkey relay: keep the browser watched
		// so its requests reach them.
		go a.watch(context.WithoutCancel(ctx), rec.ID)
	}
	if changed && cur.Holder == store.HolderAgent && prev.Holder == store.HolderHuman && rec.Observe.Passkeys && a.passkeys != nil {
		// Requests are answered only while a person holds control.
		go func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = a.passkeys.RefusePasskeys(rctx, rec.ID)
		}()
	}
	return cur, nil
}

func (a *API) keyControl(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	rec, err := a.db.Get(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	if r.Method == http.MethodPost {
		v, err := readControl(r)
		if err != nil {
			return err
		}
		if v.By == "" {
			v.By = "api"
		}
		c, err := a.SetControl(r.Context(), rec, v.Holder, v.By)
		if err != nil {
			return err
		}
		write(w, 200, c)
		return nil
	}
	c, err := a.db.Control(r.Context(), rec.ID)
	if err != nil {
		return err
	}
	write(w, 200, c)
	return nil
}

// liveControl reads or changes who holds the browser with a live or embed
// link; changing it needs a control link.
func (a *API) liveControl(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodPost {
		if !access.input {
			fail(w, problem{http.StatusForbidden, "this link can only watch; a control link can take control"})
			return
		}
		v, err := readControl(r)
		if err != nil {
			fail(w, err)
			return
		}
		if v.Holder == store.HolderHuman && access.agentLink() {
			// A link the agent minted (live_view) is the agent's: whoever
			// holds it cannot claim to be a person, who could then answer
			// passkey requests and decide what the agent may not.
			fail(w, problem{http.StatusForbidden, "this link was made for the agent (live_view): it can send input but not take control as a person; a person takes control from an embed control link or a handoff link"})
			return
		}
		if access.key && v.Holder == store.HolderHuman && rec.Observe.Passkeys {
			// Passkey requests go to a person in control: in a session with
			// the relay, the agent's credential cannot claim to be one.
			fail(w, problem{http.StatusForbidden, "in a session with passkeys, a person takes control from a control link, not with the session's signing key"})
			return
		}
		if v.By == "" {
			v.By = "viewer"
			if access.hand != nil {
				v.By = "handoff"
			}
		}
		c, err := a.SetControl(r.Context(), rec, v.Holder, v.By)
		if err != nil {
			fail(w, err)
			return
		}
		write(w, 200, c)
		return
	}
	c, err := a.db.Control(r.Context(), rec.ID)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, 200, c)
}

// eventAccess authorizes an activity stream: an embed or live token (the
// token query parameter, X-OpenBase-Embed-Token or the WebSocket
// subprotocol openbase.token.TOKEN), else the project's API key. A stream reads a session that has ended too, so its last events can
// be read.
func (a *API) eventAccess(r *http.Request) (store.Session, liveAccess, error) {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return store.Session{}, liveAccess{}, contract.ErrNotFound
	}
	if tok := linkToken(r, "token"); tok != "" {
		rec, err := a.db.Lookup(r.Context(), id)
		if errors.Is(err, contract.ErrNotFound) {
			return rec, liveAccess{}, contract.ErrUnauthorized
		} else if err != nil {
			return rec, liveAccess{}, err
		}
		grant, ok := a.signer.VerifyLiveGrant(id, tok, rec.LinkEpoch, time.Now())
		if !ok {
			return store.Session{}, liveAccess{}, contract.ErrUnauthorized
		}
		return rec, liveAccess{input: grant.Control, person: grant.Person, link: true, epoch: rec.LinkEpoch, until: grant.Until}, nil
	}
	p, err := a.Authenticate(r)
	if err != nil {
		return store.Session{}, liveAccess{}, err
	}
	rec, err := a.db.Get(r.Context(), p.ID, id)
	return rec, liveAccess{input: true}, err
}

// resumeFrom is the sequence number a stream resumes after: Last-Event-ID,
// else the after query parameter, else 0 (every kept event).
func resumeFrom(r *http.Request) (int64, error) {
	s := r.Header.Get("Last-Event-ID")
	if s == "" {
		s = r.URL.Query().Get("after")
	}
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, bad("after and Last-Event-ID must be an event seq (a whole number)")
	}
	return n, nil
}

// Why a stream ended.
const (
	streamDone    = "done"    // the client left or the server is stopping
	streamEnded   = "ended"   // the session ended (or its sign-in finished)
	streamRevoked = "revoked" // the token's links were revoked
	streamExpired = "expired" // the token reached the end of its lifetime
)

// eventWriteTimeout bounds each write to an activity stream, so a client
// that stops reading cannot hold its stream (and its poller) open.
var eventWriteTimeout = 10 * time.Second

// streamCounts counts the activity streams open on this replica, per
// session and per token, against OPENBASE_EVENT_STREAMS_PER_SESSION and
// OPENBASE_EVENT_STREAMS_PER_TOKEN.
type streamCounts struct {
	mu      sync.Mutex
	session map[string]int
	token   map[string]int
}

// errTooManyStreams refuses a stream past either cap.
var errTooManyStreams = problem{http.StatusTooManyRequests,
	"too many open activity streams for this session or token; close one (limits: OPENBASE_EVENT_STREAMS_PER_SESSION, OPENBASE_EVENT_STREAMS_PER_TOKEN)"}

// openStream counts a new stream of session, opened with token ("" for the
// API key), and returns the function that uncounts it; ok is false past a
// cap (a cap of 0 is no cap).
func (a *API) openStream(session, token string) (release func(), ok bool) {
	c := &a.streams
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		c.session, c.token = map[string]int{}, map[string]int{}
	}
	if n := a.cfg.EventStreamsPerSession; n > 0 && c.session[session] >= n {
		return nil, false
	}
	if n := a.cfg.EventStreamsPerToken; token != "" && n > 0 && c.token[token] >= n {
		return nil, false
	}
	c.session[session]++
	if token != "" {
		c.token[token]++
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.session[session]--; c.session[session] <= 0 {
			delete(c.session, session)
		}
		if token != "" {
			if c.token[token]--; c.token[token] <= 0 {
				delete(c.token, token)
			}
		}
	}, true
}

// sseWrite writes one frame of an activity stream and flushes it, within
// eventWriteTimeout.
func sseWrite(w io.Writer, rc *http.ResponseController, frame string) error {
	_ = rc.SetWriteDeadline(time.Now().Add(eventWriteTimeout))
	if _, err := io.WriteString(w, frame); err != nil {
		return err
	}
	return rc.Flush()
}

// stream sends the session's events after seq until the session ends, the
// links are revoked or ctx ends.
func (a *API) stream(ctx context.Context, rec store.Session, access liveAccess, after int64, send func(store.Event) error, ping func() error) string {
	if a.watch != nil && rec.Status == store.Running {
		go a.watch(context.WithoutCancel(ctx), rec.ID)
	}
	var connect *store.AccountConnect
	if c, err := a.db.AccountConnectBySession(ctx, rec.ID); err == nil {
		connect = &c
	}
	tick := time.NewTicker(eventPoll)
	defer tick.Stop()
	keep := time.NewTicker(eventPing)
	defer keep.Stop()
	lastResolve := time.Time{}
	for {
		wake := a.events.signal(rec.ID)
		list, err := a.db.Events(ctx, rec.ID, after, 200)
		if err != nil {
			if ctx.Err() != nil {
				return streamDone
			}
			list = nil
		}
		for _, e := range list {
			if send(e) != nil {
				return streamDone
			}
			after = e.Seq
			if terminal(e.Type, connect != nil) {
				return streamEnded
			}
		}
		if len(list) == 200 {
			continue
		}
		select {
		case <-ctx.Done():
			return streamDone
		case <-wake:
		case <-keep.C:
			if ping() != nil {
				return streamDone
			}
		case <-tick.C:
			if connect != nil && time.Since(lastResolve) >= 2*time.Second {
				lastResolve = time.Now()
				if c, err := a.resolveConnect(ctx, *connect); err == nil {
					moved := c.Status != connect.Status
					connect = &c
					if moved {
						// Read the event the move published before
						// deciding the stream is over.
						continue
					}
				}
			}
			if access.link && access.until > 0 && time.Now().Unix() > access.until {
				return streamExpired
			}
			st, err := a.db.EventState(ctx, rec.ID)
			if err != nil {
				continue
			}
			if access.link && st.LinkEpoch != access.epoch {
				return streamRevoked
			}
			if done := a.lifecycle(ctx, rec.ID, st); done && after >= st.Seq && (connect == nil || connectFinal(connect.Status)) {
				return streamEnded
			}
		}
	}
}

// terminal reports whether an event ends its stream: a session's end, or
// for a sign-in session the sign-in's outcome, which comes after the end.
func terminal(typ string, connect bool) bool {
	if connect {
		return typ == EventAccountDone || typ == EventAccountFailed || typ == EventAccountCancel
	}
	return typ == EventEnded
}

func connectFinal(status string) bool {
	return status == store.ConnectConnected || status == store.ConnectFailed || status == store.ConnectCancelled
}

// lifecycle publishes session.expiring once per expiry and session.ended
// once. It reports whether the session has ended and its end was already
// published.
func (a *API) lifecycle(ctx context.Context, id string, st store.EventState) bool {
	switch st.Status {
	case store.Running:
		left := time.Until(st.ExpiresAt)
		if left > 0 && left <= expiringLead {
			if first, err := a.db.MarkExpiring(ctx, id); err == nil && first {
				a.Publish(id, EventExpiring, map[string]any{"expiresInMs": left.Milliseconds(), "expiresAt": st.ExpiresAt.UTC()})
			}
		}
		return false
	case store.Pending:
		return false
	}
	first, err := a.db.MarkEnded(ctx, id)
	if err != nil {
		return false
	}
	if first {
		reason := strings.ToLower(st.Status)
		if st.FailureReason != "" {
			reason = st.FailureReason
		}
		a.Publish(id, EventEnded, map[string]any{"reason": reason, "status": st.Status})
		return false
	}
	return true
}

func (a *API) eventsSSE(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.eventAccess(r)
	if err != nil {
		fail(w, err)
		return
	}
	after, err := resumeFrom(r)
	if err != nil {
		fail(w, err)
		return
	}
	release, ok := a.openStream(rec.ID, linkToken(r, "token"))
	if !ok {
		fail(w, errTooManyStreams)
		return
	}
	defer release()
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// retry: how long EventSource waits before reconnecting.
	if sseWrite(w, rc, "retry: 2000\n\n") != nil {
		return
	}
	send := func(e store.Event) error {
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return sseWrite(w, rc, fmt.Sprintf("id: %d\ndata: %s\n\n", e.Seq, raw))
	}
	ping := func() error { return sseWrite(w, rc, ": ping\n\n") }
	switch a.stream(r.Context(), rec, access, after, send, ping) {
	case streamRevoked:
		_ = sseWrite(w, rc, "event: revoked\ndata: {}\n\n")
	case streamEnded:
		_ = sseWrite(w, rc, "event: end\ndata: {}\n\n")
	case streamExpired:
		_ = sseWrite(w, rc, "event: expired\ndata: {}\n\n")
	}
}

// Close codes of an activity WebSocket.
const (
	eventsEnded   websocket.StatusCode = 4000 // the session ended
	eventsRevoked websocket.StatusCode = 4001 // the links were revoked
	eventsExpired websocket.StatusCode = 4002 // the token reached the end of its lifetime
)

func (a *API) eventsWS(w http.ResponseWriter, r *http.Request) {
	if !a.liveOrigin(r.Header.Get("Origin")) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.eventAccess(r)
	if err != nil {
		fail(w, err)
		return
	}
	after, err := resumeFrom(r)
	if err != nil {
		fail(w, err)
		return
	}
	release, ok := a.openStream(rec.ID, linkToken(r, "token"))
	if !ok {
		fail(w, errTooManyStreams)
		return
	}
	defer release()
	// liveOrigin has checked the Origin, as for the live view.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{liveSubprotocol}})
	if err != nil {
		return
	}
	defer c.CloseNow() //nolint:errcheck // teardown
	ctx := c.CloseRead(r.Context())
	send := func(e store.Event) error {
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Write(wctx, websocket.MessageText, raw)
	}
	ping := func() error {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Ping(pctx)
	}
	switch a.stream(ctx, rec, access, after, send, ping) {
	case streamRevoked:
		_ = c.Close(eventsRevoked, "links revoked")
	case streamEnded:
		_ = c.Close(eventsEnded, "session ended")
	case streamExpired:
		_ = c.Close(eventsExpired, "token expired")
	default:
		_ = c.Close(websocket.StatusNormalClosure, "")
	}
}
