// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package exit is the home exit: a machine the project's user runs (a laptop,
// a desktop, a box at home) that carries the web traffic of the sessions that
// choose it, so the sites they visit see that machine's address instead of
// the server's.
//
// The machine runs openbase exit (Run). It pairs once with a single-use code
// from the dashboard or CLI, which binds it to one project and gives it its
// own credential, and from then on holds an outbound control WebSocket to the
// control plane over TLS pinned to the keys seen at pairing. No inbound port
// is opened anywhere. When a session created with egress.exit makes a
// connection, its agent's egress proxy opens a WebSocket to the Registry's
// internal listener naming only the destination host and port; the Registry
// checks that the session's project owns the exit and that the session chose
// it, asks the exit over its control channel to open the connection, and the
// exit, after its own destination checks (no private, LAN, link-local,
// metadata or local addresses, resolved and checked at connect time), dials
// it and opens a data WebSocket that the Registry relays to the agent. Each
// browser connection is one pair of WebSockets, as with developer tunnels.
//
// The exit fails closed: when it is offline, paused, revoked or refuses a
// destination, the session's connection fails with a clear error and never
// falls back to the server's own address.
//
// Live exits, their streams and the usage counters are in memory, so home
// exits work with a single control-plane replica, as tunnels do; the exits
// themselves (name, caps, pause, credential digest) are stored in Postgres.
package exit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/store"
	"github.com/coder/websocket"
)

// Limits.
const (
	pairTimeout  = 10 * time.Second
	pairingLife  = 10 * time.Minute
	maxStreams   = 1024
	maxExits     = 32
	pingInterval = 20 * time.Second
	pingTimeout  = 15 * time.Second
	// pingMisses pongs in a row may be late before a side gives up on the
	// control channel: a laptop exit under memory pressure, or a slow link,
	// answers a ping late now and then. A closed connection ends it at once.
	pingMisses = 3
	// reconnectGrace is how long a connection through an exit that dropped
	// in the last recentDrop waits for it to come back before failing.
	reconnectGrace = 10 * time.Second
	recentDrop     = 2 * time.Minute
	writeTimeout   = 10 * time.Second
	dataReadLimit  = 1 << 20
	maxUsageRows   = 200
	maxTargetLen   = 270
	pairFailures   = 20   // failed attempts with one pairing code per minute
	maxFailEntries = 4096 // pairing codes whose failures are counted at once
	defaultConns   = 64
	defaultBytesPS = 4 << 20

	// CredentialPrefix starts every exit credential, so a leaked one is
	// recognisable.
	CredentialPrefix = "obx_"
)

// Control-channel close codes that tell the exit to stop instead of
// reconnecting.
const (
	closedRevoked  websocket.StatusCode = 4000 // deleted, or paired again elsewhere
	closedReplaced websocket.StatusCode = 4001 // another process connected with the credential
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidName reports whether s can name an exit: lowercase letters, digits
// and dashes, at most 63, starting with a letter or digit.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Store is what the registry keeps in the database (*store.Store).
type Store interface {
	CreateExit(ctx context.Context, projectID, name string, maxConnections int, maxBytesPerSec int64, pairingDigest []byte, expires time.Time) (store.Exit, error)
	Exits(ctx context.Context, projectID string) ([]store.Exit, error)
	ExitByID(ctx context.Context, projectID, id string) (store.Exit, error)
	ExitByName(ctx context.Context, projectID, name string) (store.Exit, error)
	ExitByCredential(ctx context.Context, digest []byte) (store.Exit, error)
	SetExitPairing(ctx context.Context, projectID, id string, digest []byte, expires time.Time) (store.Exit, error)
	RedeemExitPairing(ctx context.Context, codeDigest, credentialDigest []byte, now time.Time) (store.Exit, error)
	UpdateExit(ctx context.Context, projectID, id string, c store.ExitChange) (store.Exit, error)
	DeleteExit(ctx context.Context, projectID, id string) error
}

// Sessions is the control plane's view of sessions the registry needs.
type Sessions interface {
	// AgentProject authenticates an agent bearer token for sessionID and
	// returns the session's project.
	AgentProject(ctx context.Context, sessionID, token string) (projectID string, err error)
	// SessionExit returns the home exit the session was created with, "" for none.
	SessionExit(ctx context.Context, sessionID string) (string, error)
}

// Options configure a Registry.
type Options struct {
	Store    Store
	Sessions Sessions
	// Authenticate does API-key auth for the management routes and returns
	// the project; it returns contract.ErrUnauthorized.
	Authenticate func(r *http.Request) (projectID string, err error)
	Logger       *slog.Logger
	// TrustedProxies are the reverse proxies in front of the control plane
	// (OPENBASE_TRUSTED_PROXIES). A request from one of them is taken to come
	// from the address it names in ClientIPHeader; from anywhere else that
	// header is ignored.
	TrustedProxies []netip.Prefix
	// ClientIPHeader is the header the trusted proxies set
	// (OPENBASE_TRUSTED_PROXY_HEADER), X-Forwarded-For when empty.
	ClientIPHeader string
}

// Info describes one exit.
type Info struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Paired bool   `json:"paired"`
	Online bool   `json:"online"`
	// Paused: from the dashboard or API. PausedOnMachine: with openbase
	// exit pause on the machine itself. Either refuses every connection.
	Paused            bool         `json:"paused"`
	PausedOnMachine   bool         `json:"pausedOnMachine"`
	MaxConnections    int          `json:"maxConnections"`
	MaxBytesPerSec    int64        `json:"maxBytesPerSec"`
	ActiveConnections int          `json:"activeConnections"`
	Address           string       `json:"address,omitempty"` // where the online exit connects from
	ConnectedAt       *time.Time   `json:"connectedAt,omitempty"`
	CreatedAt         time.Time    `json:"createdAt"`
	PairedAt          *time.Time   `json:"pairedAt,omitempty"`
	PairingExpiresAt  *time.Time   `json:"pairingExpiresAt,omitempty"`
	Usage             []UsageEntry `json:"usage"`
}

// UsageEntry is what one session sent and received through an exit since the
// control plane started.
type UsageEntry struct {
	SessionID         string    `json:"sessionId"`
	BytesSent         int64     `json:"bytesSent"`
	BytesReceived     int64     `json:"bytesReceived"`
	Connections       int64     `json:"connections"`
	Refused           int64     `json:"refused"`
	ActiveConnections int64     `json:"activeConnections"`
	LastUsedAt        time.Time `json:"lastUsedAt"`
}

// Registry serves home exits.
type Registry struct {
	db           Store
	sessions     Sessions
	authenticate func(*http.Request) (string, error)
	log          *slog.Logger
	trusted      []netip.Prefix
	ipHeader     string

	// Tunable in tests.
	pairTimeout    time.Duration
	pingInterval   time.Duration
	reconnectGrace time.Duration
	now            func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	live   map[string]*live // by exit id
	// dropped is when each exit last went offline, for reconnectGrace.
	dropped map[string]time.Time
	usage   map[string]map[string]*usageEntry // exit id -> session id

	failMu sync.Mutex
	fails  map[[sha256.Size]byte]*failures // pairing failures by code digest
}

// live is one connected exit. Fields after ctrl are guarded by Registry.mu.
type live struct {
	id, project, name string
	cred              [sha256.Size]byte
	addr              string
	connected         time.Time
	ctx               context.Context
	cancel            context.CancelFunc
	ctrl              *websocket.Conn
	bucket            *bucket

	pausedLocal bool
	// cut ends the relays of the streams opened before a pause; it is
	// replaced once used.
	cut       context.Context
	cutCancel context.CancelFunc
	maxConns  int
	streams   map[uint64]*stream // waiting for the exit's data WebSocket
	active    int
	next      uint64
}

type stream struct {
	id   uint64
	hash [sha256.Size]byte
	res  chan result // buffered; exactly one send, by whoever removes the stream
	done chan struct{}
}

// result is the exit's answer to an open: its data WebSocket, or a refusal.
type result struct {
	conn            *websocket.Conn
	reason, message string
}

type usageEntry struct {
	sent, received, conns, refused, active atomic.Int64
	last                                   atomic.Int64 // unix nanoseconds
}

type failures struct {
	n     int
	reset time.Time
}

// control is one message on an exit's control channel. Server to exit:
// ready, open, settings. Exit to server: refused, state.
type control struct {
	Type           string `json:"type"`
	ExitID         string `json:"exitId,omitempty"`
	Name           string `json:"name,omitempty"`
	Address        string `json:"address,omitempty"`
	Stream         uint64 `json:"stream,omitempty"`
	Token          string `json:"token,omitempty"`
	Target         string `json:"target,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Message        string `json:"message,omitempty"`
	Paused         *bool  `json:"paused,omitempty"`
	MaxConnections int    `json:"maxConnections,omitempty"`
	MaxBytesPerSec *int64 `json:"maxBytesPerSec,omitempty"`
}

// NewRegistry returns a registry. Close it to disconnect every exit.
func NewRegistry(opts Options) *Registry {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	header := http.CanonicalHeaderKey(strings.TrimSpace(opts.ClientIPHeader))
	if header == "" {
		header = "X-Forwarded-For"
	}
	return &Registry{db: opts.Store, sessions: opts.Sessions, authenticate: opts.Authenticate, log: log,
		trusted: opts.TrustedProxies, ipHeader: header,
		pairTimeout: pairTimeout, pingInterval: pingInterval, reconnectGrace: reconnectGrace, now: time.Now, dropped: map[string]time.Time{},
		ctx: ctx, cancel: cancel, live: map[string]*live{}, usage: map[string]map[string]*usageEntry{}, fails: map[[sha256.Size]byte]*failures{}}
}

// Close disconnects every exit and waits for the goroutines it owns.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	r.wg.Wait()
}

// Public serves the management routes (API key), the pairing route (a
// pairing code) and the exit's own routes (its credential); mount it for
// /v1/x/exits and /v1/x/exits/... with the full path preserved.
func (r *Registry) Public() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/x/exits", r.secured(r.serveList))
	m.HandleFunc("POST /v1/x/exits", r.secured(r.serveCreate))
	m.HandleFunc("GET /v1/x/exits/{id}", r.secured(r.serveGet))
	m.HandleFunc("PATCH /v1/x/exits/{id}", r.secured(r.serveUpdate))
	m.HandleFunc("DELETE /v1/x/exits/{id}", r.secured(r.serveDelete))
	m.HandleFunc("POST /v1/x/exits/{id}/pairing-code", r.secured(r.servePairingCode))
	m.HandleFunc("POST /v1/x/exits/pair", r.servePair)
	m.HandleFunc("GET /v1/x/exits/connect", r.serveConnect)
	m.HandleFunc("GET /v1/x/exits/whoami", r.serveWhoami)
	m.HandleFunc("GET /v1/x/exits/{id}/streams/{stream}", r.serveStream)
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, http.StatusNotFound, "resource not found") })
	return m
}

// Internal serves the agent route; mount it for
// /internal/v1/sessions/{sessionId}/exit.
func (r *Registry) Internal() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/exit", r.serveAgent)
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, http.StatusNotFound, "resource not found") })
	return m
}

func (r *Registry) secured(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		project, err := r.authenticate(req)
		if err != nil || project == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		fn(w, req, project)
	}
}

// Connected reports whether the exit with this id is connected to this
// server now.
func (r *Registry) Connected(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[id] != nil
}

// info describes e with its live state.
func (r *Registry) info(e store.Exit) Info {
	i := Info{ID: e.ID, Name: e.Name, Paired: e.Paired(), Paused: e.Paused, MaxConnections: e.MaxConnections, MaxBytesPerSec: e.MaxBytesPerSec,
		CreatedAt: e.CreatedAt, PairedAt: e.PairedAt, PairingExpiresAt: e.PairingExpiresAt, Usage: []UsageEntry{}}
	if i.PairingExpiresAt != nil && !i.PairingExpiresAt.After(r.now()) {
		i.PairingExpiresAt = nil
	}
	r.mu.Lock()
	if l := r.live[e.ID]; l != nil {
		at := l.connected
		i.Online, i.PausedOnMachine, i.ActiveConnections, i.Address, i.ConnectedAt = true, l.pausedLocal, l.active, l.addr, &at
	}
	for sid, u := range r.usage[e.ID] {
		i.Usage = append(i.Usage, UsageEntry{SessionID: sid, BytesSent: u.sent.Load(), BytesReceived: u.received.Load(), Connections: u.conns.Load(),
			Refused: u.refused.Load(), ActiveConnections: u.active.Load(), LastUsedAt: time.Unix(0, u.last.Load()).UTC()})
	}
	r.mu.Unlock()
	slices.SortFunc(i.Usage, func(a, b UsageEntry) int { return b.LastUsedAt.Compare(a.LastUsedAt) })
	return i
}

func (r *Registry) serveList(w http.ResponseWriter, req *http.Request, project string) {
	exits, err := r.db.Exits(req.Context(), project)
	if err != nil {
		failErr(w, err)
		return
	}
	out := make([]Info, 0, len(exits))
	for _, e := range exits {
		out = append(out, r.info(e))
	}
	writeJSON(w, http.StatusOK, out)
}

func (r *Registry) serveGet(w http.ResponseWriter, req *http.Request, project string) {
	e, err := r.db.ExitByID(req.Context(), project, req.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, r.info(e))
}

// Created is the answer to creating an exit or a new pairing code: the code
// is shown once.
type Created struct {
	Info
	PairingCode string `json:"pairingCode"`
}

type createBody struct {
	Name           string `json:"name"`
	MaxConnections *int   `json:"maxConnections"`
	MaxBytesPerSec *int64 `json:"maxBytesPerSec"`
}

func checkCaps(conns *int, bps *int64) string {
	if conns != nil && (*conns < 1 || *conns > maxStreams) {
		return "maxConnections must be from 1 to " + strconv.Itoa(maxStreams)
	}
	if bps != nil && (*bps < 0 || (*bps > 0 && *bps < 16<<10)) {
		return "maxBytesPerSec must be 0 (no cap) or at least 16384"
	}
	return ""
}

func (r *Registry) serveCreate(w http.ResponseWriter, req *http.Request, project string) {
	var b createBody
	if !decode(w, req, &b) {
		return
	}
	if !ValidName(b.Name) {
		fail(w, http.StatusBadRequest, "name must be 1 to 63 lowercase letters, digits and dashes, starting with a letter or digit")
		return
	}
	if b.Name == "none" {
		fail(w, http.StatusBadRequest, "name none is reserved: egress.exit \"none\" asks for no home exit")
		return
	}
	if msg := checkCaps(b.MaxConnections, b.MaxBytesPerSec); msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	conns, bps := defaultConns, int64(defaultBytesPS)
	if b.MaxConnections != nil {
		conns = *b.MaxConnections
	}
	if b.MaxBytesPerSec != nil {
		bps = *b.MaxBytesPerSec
	}
	all, err := r.db.Exits(req.Context(), project)
	if err != nil {
		failErr(w, err)
		return
	}
	if len(all) >= maxExits {
		fail(w, http.StatusTooManyRequests, "the project already has the most home exits allowed; delete one first")
		return
	}
	code, digest := newPairingCode()
	e, err := r.db.CreateExit(req.Context(), project, b.Name, conns, bps, digest[:], r.now().Add(pairingLife))
	if err != nil {
		failErr(w, err)
		return
	}
	r.log.Info("home exit created", "exitId", e.ID, "projectId", project)
	writeJSON(w, http.StatusCreated, Created{Info: r.info(e), PairingCode: code})
}

func (r *Registry) servePairingCode(w http.ResponseWriter, req *http.Request, project string) {
	code, digest := newPairingCode()
	e, err := r.db.SetExitPairing(req.Context(), project, req.PathValue("id"), digest[:], r.now().Add(pairingLife))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, Created{Info: r.info(e), PairingCode: code})
}

type updateBody struct {
	Paused         *bool  `json:"paused"`
	MaxConnections *int   `json:"maxConnections"`
	MaxBytesPerSec *int64 `json:"maxBytesPerSec"`
}

func (r *Registry) serveUpdate(w http.ResponseWriter, req *http.Request, project string) {
	var b updateBody
	if !decode(w, req, &b) {
		return
	}
	if msg := checkCaps(b.MaxConnections, b.MaxBytesPerSec); msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	e, err := r.db.UpdateExit(req.Context(), project, req.PathValue("id"), store.ExitChange{Paused: b.Paused, MaxConnections: b.MaxConnections, MaxBytesPerSec: b.MaxBytesPerSec})
	if err != nil {
		failErr(w, err)
		return
	}
	r.mu.Lock()
	l := r.live[e.ID]
	if l != nil {
		l.maxConns = e.MaxConnections
		if e.Paused {
			// A pause stops the traffic already flowing too: an HTTP/2
			// connection or a WebSocket would otherwise carry new requests
			// for as long as it stays open.
			l.cutStreams()
		}
	}
	r.mu.Unlock()
	if l != nil {
		l.bucket.set(e.MaxBytesPerSec)
		bps := e.MaxBytesPerSec
		l.send(control{Type: "settings", Paused: &e.Paused, MaxConnections: e.MaxConnections, MaxBytesPerSec: &bps})
	}
	writeJSON(w, http.StatusOK, r.info(e))
}

func (r *Registry) serveDelete(w http.ResponseWriter, req *http.Request, project string) {
	id := req.PathValue("id")
	if err := r.db.DeleteExit(req.Context(), project, id); err != nil {
		failErr(w, err)
		return
	}
	r.kick(id, closedRevoked, "this exit was deleted; pair it again to use it")
	r.mu.Lock()
	delete(r.usage, id)
	r.mu.Unlock()
	r.log.Info("home exit deleted", "exitId", id, "projectId", project)
	w.WriteHeader(http.StatusNoContent)
}

// kick ends the exit's live connection, if any, telling it why.
func (r *Registry) kick(id string, code websocket.StatusCode, reason string) {
	r.mu.Lock()
	l := r.live[id]
	r.mu.Unlock()
	if l == nil {
		return
	}
	closeLive(l, code, reason)
	r.remove(l)
}

// closeLive sends the exit a close code, waiting at most a second for the
// close handshake, then ends its connection.
func closeLive(l *live, code websocket.StatusCode, reason string) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = l.ctrl.Close(code, reason)
	}()
	t := time.NewTimer(time.Second)
	select {
	case <-closed:
	case <-t.C:
	}
	t.Stop()
	l.cancel()
}

// remove takes a live exit out of the registry and ends its streams.
func (r *Registry) remove(l *live) {
	r.mu.Lock()
	if r.live[l.id] == l {
		delete(r.live, l.id)
	}
	r.mu.Unlock()
	l.cancel()
}

// cutStreams ends the relays of every stream opened so far. Call with
// Registry.mu held.
func (l *live) cutStreams() {
	l.cutCancel()
	l.cut, l.cutCancel = context.WithCancel(l.ctx)
}

// pairing codes: 12 characters from Crockford's base32 (60 bits), shown as
// XXXX-XXXX-XXXX. Only the digest is stored.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newPairingCode() (string, [sha256.Size]byte) {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	var b strings.Builder
	for i, c := range raw {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(codeAlphabet[c&31])
	}
	code := b.String()
	return code, sha256.Sum256([]byte(normalizeCode(code)))
}

// normalizeCode reads a code as typed: any case, dashes and spaces ignored,
// and O, I and L read as the digits they look like.
func normalizeCode(s string) string {
	var b strings.Builder
	for _, c := range strings.ToUpper(s) {
		switch c {
		case '-', ' ', '\t':
			continue
		case 'O':
			c = '0'
		case 'I', 'L':
			c = '1'
		}
		b.WriteRune(c)
	}
	return b.String()
}

// PairResponse gives a freshly paired exit its identity and credential.
type PairResponse struct {
	ExitID     string `json:"exitId"`
	Name       string `json:"name"`
	Credential string `json:"credential"`
}

// allowPairAttempt limits failed attempts per pairing code. Guessing a code
// is not practical (60 bits, 10 minutes, single use), so the limit is
// there to stop a client retrying one wrong code in a loop. It is not kept
// per source address: behind a reverse proxy every client shares one, and
// one client's guesses would lock out everyone's pairing. The table has a
// fixed size and its own lock, so a flood of codes neither grows it nor
// slows the exits' streams.
func (r *Registry) allowPairAttempt(code [sha256.Size]byte) bool {
	r.failMu.Lock()
	defer r.failMu.Unlock()
	f := r.fails[code]
	if f == nil || r.now().After(f.reset) {
		return true
	}
	return f.n < pairFailures
}

func (r *Registry) pairFailed(code [sha256.Size]byte) {
	r.failMu.Lock()
	defer r.failMu.Unlock()
	now := r.now()
	f := r.fails[code]
	if f == nil || now.After(f.reset) {
		if f == nil && len(r.fails) >= maxFailEntries {
			// Full: drop the expired entries, or else the one that expires
			// first (bounded work, at most maxFailEntries).
			var first [sha256.Size]byte
			var at time.Time
			for k, v := range r.fails {
				if now.After(v.reset) {
					delete(r.fails, k)
				} else if at.IsZero() || v.reset.Before(at) {
					first, at = k, v.reset
				}
			}
			if len(r.fails) >= maxFailEntries {
				delete(r.fails, first)
			}
		}
		f = &failures{reset: now.Add(time.Minute)}
		r.fails[code] = f
	}
	f.n++
}

func (r *Registry) servePair(w http.ResponseWriter, req *http.Request) {
	var b struct {
		Code string `json:"code"`
	}
	if !decode(w, req, &b) {
		return
	}
	code := normalizeCode(b.Code)
	digest := sha256.Sum256([]byte(code))
	if !r.allowPairAttempt(digest) {
		fail(w, http.StatusTooManyRequests, "too many attempts with this pairing code; wait a minute")
		return
	}
	if len(code) != 12 {
		r.pairFailed(digest)
		fail(w, http.StatusUnauthorized, "the pairing code is not valid or has expired")
		return
	}
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	cred := CredentialPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	credDigest := sha256.Sum256([]byte(cred))
	e, err := r.db.RedeemExitPairing(req.Context(), digest[:], credDigest[:], r.now())
	if errors.Is(err, contract.ErrNotFound) {
		r.pairFailed(digest)
		fail(w, http.StatusUnauthorized, "the pairing code is not valid or has expired")
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	// A machine paired before with this exit loses it now.
	r.kick(e.ID, closedRevoked, "this exit was paired again on another machine")
	r.log.Info("home exit paired", "exitId", e.ID, "projectId", e.ProjectID)
	writeJSON(w, http.StatusOK, PairResponse{ExitID: e.ID, Name: e.Name, Credential: cred})
}

// exitOf authenticates an exit credential.
func (r *Registry) exitOf(req *http.Request) (store.Exit, [sha256.Size]byte, bool) {
	cred := bearer(req)
	if !strings.HasPrefix(cred, CredentialPrefix) || len(cred) > 128 {
		return store.Exit{}, [sha256.Size]byte{}, false
	}
	digest := sha256.Sum256([]byte(cred))
	e, err := r.db.ExitByCredential(req.Context(), digest[:])
	if err != nil {
		return store.Exit{}, digest, false
	}
	return e, digest, true
}

func (r *Registry) serveConnect(w http.ResponseWriter, req *http.Request) {
	if !wsrelay.Upgrade(req) {
		fail(w, http.StatusBadRequest, "WebSocket upgrade required")
		return
	}
	e, digest, ok := r.exitOf(req)
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "the exit credential was not accepted; pair the exit again")
		return
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		fail(w, http.StatusServiceUnavailable, "the control plane is shutting down")
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)
	defer conn.CloseNow() //nolint:errcheck // teardown
	ctx, cancel := context.WithCancel(r.ctx)
	l := &live{id: e.ID, project: e.ProjectID, name: e.Name, cred: digest, addr: r.clientIP(req), connected: r.now().UTC(),
		ctx: ctx, cancel: cancel, ctrl: conn, bucket: newBucket(e.MaxBytesPerSec), maxConns: e.MaxConnections, streams: map[uint64]*stream{}}
	l.cut, l.cutCancel = context.WithCancel(ctx)
	r.mu.Lock()
	old := r.live[e.ID]
	r.live[e.ID] = l
	r.mu.Unlock()
	if old != nil {
		r.wg.Go(func() { closeLive(old, closedReplaced, "another openbase exit connected with this exit's credential") })
	}
	defer r.remove(l)
	r.log.Info("home exit online", "exitId", e.ID, "projectId", e.ProjectID)
	bps := e.MaxBytesPerSec
	l.send(control{Type: "ready", ExitID: e.ID, Name: e.Name, Address: l.addr, Paused: &e.Paused, MaxConnections: e.MaxConnections, MaxBytesPerSec: &bps})
	if !r.track(func() { r.readControl(l) }) || !r.track(func() { r.ping(l) }) {
		return
	}
	<-ctx.Done()
	r.mu.Lock()
	r.dropped[e.ID] = r.now()
	r.mu.Unlock()
	r.log.Info("home exit offline", "exitId", e.ID, "projectId", e.ProjectID)
}

// Whoami is the answer to GET /v1/x/exits/whoami: the address the control
// plane sees the exit's request come from.
type Whoami struct {
	Address string `json:"address"`
}

// serveWhoami tells an exit the address its request came from. The exit
// asks once over IPv4 and once over IPv6, so it learns both of its home's
// public addresses and refuses them, whichever one its control channel
// happens to use.
func (r *Registry) serveWhoami(w http.ResponseWriter, req *http.Request) {
	if _, _, ok := r.exitOf(req); !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "the exit credential was not accepted; pair the exit again")
		return
	}
	writeJSON(w, http.StatusOK, Whoami{Address: r.clientIP(req)})
}

func (r *Registry) track(fn func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.wg.Go(fn)
	return true
}

func (l *live) send(m control) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(l.ctx, writeTimeout)
	defer cancel()
	if err := l.ctrl.Write(ctx, websocket.MessageText, b); err != nil {
		l.cancel()
	}
}

func (r *Registry) readControl(l *live) {
	defer l.cancel()
	for {
		_, data, err := l.ctrl.Read(l.ctx)
		if err != nil {
			return
		}
		var m control
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "refused":
			r.mu.Lock()
			s := l.streams[m.Stream]
			delete(l.streams, m.Stream)
			r.mu.Unlock()
			if s != nil {
				s.res <- result{reason: m.Reason, message: m.Message}
			}
		case "state":
			if m.Paused != nil {
				r.mu.Lock()
				if *m.Paused && !l.pausedLocal {
					l.cutStreams()
				}
				l.pausedLocal = *m.Paused
				r.mu.Unlock()
			}
		}
	}
}

func (r *Registry) ping(l *live) {
	t := time.NewTicker(r.pingInterval)
	defer t.Stop()
	misses := 0
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(l.ctx, pingTimeout)
		err := l.ctrl.Ping(ctx)
		cancel()
		if missed(err, &misses) {
			l.cancel()
			return
		}
	}
}

// validTarget accepts host:port as the agent sends it: a host name or IP
// literal and a decimal port.
func validTarget(s string) bool {
	if len(s) > maxTargetLen {
		return false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" || strings.ContainsAny(host, "/\\@ \t\r\n\x00") {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// usageFor returns the session's usage counters on an exit.
func (r *Registry) usageFor(exitID, sessionID string) *usageEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.usage[exitID]
	if m == nil {
		m = map[string]*usageEntry{}
		r.usage[exitID] = m
	}
	u := m[sessionID]
	if u == nil {
		if len(m) >= maxUsageRows {
			var oldest string
			var at int64
			for k, v := range m {
				if v.active.Load() == 0 && (oldest == "" || v.last.Load() < at) {
					oldest, at = k, v.last.Load()
				}
			}
			delete(m, oldest)
		}
		u = &usageEntry{}
		m[sessionID] = u
	}
	u.last.Store(r.now().UnixNano())
	return u
}

// serveAgent carries one connection of a session through its home exit. Every
// check happens before the WebSocket upgrade, so the agent gets an HTTP
// status and a message it can show the session.
func (r *Registry) serveAgent(w http.ResponseWriter, req *http.Request) {
	sessionID := req.PathValue("sessionId")
	target := req.URL.Query().Get("target")
	if !wsrelay.Upgrade(req) {
		fail(w, http.StatusBadRequest, "WebSocket upgrade required")
		return
	}
	token := bearer(req)
	if token == "" || !wsrelay.TargetID(sessionID) {
		fail(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	project, err := r.sessions.AgentProject(req.Context(), sessionID, token)
	if err != nil {
		fail(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if !validTarget(target) {
		fail(w, http.StatusBadRequest, "invalid destination")
		return
	}
	name, err := r.sessions.SessionExit(req.Context(), sessionID)
	if err != nil || name == "" {
		// Only sessions created with egress.exit may use an exit, and only
		// the one they named, so a session cannot borrow another's exit.
		fail(w, http.StatusForbidden, "this session does not use a home exit")
		return
	}
	e, err := r.db.ExitByName(req.Context(), project, name)
	if errors.Is(err, contract.ErrNotFound) {
		fail(w, http.StatusNotFound, fmt.Sprintf("home exit %q no longer exists in this project", name))
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	if e.Paused {
		fail(w, http.StatusServiceUnavailable, fmt.Sprintf("home exit %q is paused", name))
		return
	}
	l, s, cut, secret, msg := r.openStreamWaiting(req.Context(), e)
	if msg != "" {
		fail(w, http.StatusServiceUnavailable, fmt.Sprintf("home exit %q %s", name, msg))
		return
	}
	defer r.endStream(l, s)
	u := r.usageFor(e.ID, sessionID)
	l.send(control{Type: "open", Stream: s.id, Token: secret, Target: target, SessionID: sessionID})
	timer := time.NewTimer(r.pairTimeout)
	defer timer.Stop()
	var res result
	answered := false
	select {
	case res = <-s.res:
		answered = true
	case <-timer.C:
	case <-l.ctx.Done():
	case <-req.Context().Done():
	}
	if !answered && !r.expire(l, s) {
		res = <-s.res
		answered = true
	}
	if res.conn == nil {
		u.refused.Add(1)
		switch {
		case !answered && l.ctx.Err() != nil:
			fail(w, http.StatusServiceUnavailable, fmt.Sprintf("home exit %q went offline", name))
		case !answered:
			fail(w, http.StatusGatewayTimeout, fmt.Sprintf("home exit %q did not answer in time", name))
		default:
			fail(w, http.StatusBadGateway, fmt.Sprintf("home exit %q refused %s: %s", name, target, refusalText(res)))
		}
		return
	}
	defer res.conn.CloseNow() //nolint:errcheck // teardown
	agent, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	agent.SetReadLimit(dataReadLimit)
	defer agent.CloseNow() //nolint:errcheck // teardown
	u.conns.Add(1)
	u.active.Add(1)
	defer u.active.Add(-1)
	relay(cut, l.bucket, agent, res.conn, &u.sent, &u.received, func() { u.last.Store(r.now().UnixNano()) })
}

// refusalText is the session-facing reason an exit gave.
func refusalText(res result) string {
	switch res.reason {
	case reasonPrivate:
		return "private, local and reserved addresses are never reached through a home exit"
	case reasonPort:
		if res.message != "" {
			return res.message
		}
		return "the exit does not carry this port"
	case reasonResolve:
		return "the name did not resolve on the exit's network"
	case reasonPaused:
		return "the exit is paused on its machine"
	case reasonCap:
		return "the exit's connection cap is reached"
	case reasonInvalid:
		return "invalid destination"
	case reasonStarting:
		return "the exit is still starting; try again in a few seconds"
	default:
		return "the destination did not accept the connection"
	}
}

func (r *Registry) openStream(e store.Exit) (*live, *stream, context.Context, string, string) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	secret := base64.RawURLEncoding.EncodeToString(raw[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.live[e.ID]
	if l == nil || l.ctx.Err() != nil {
		return nil, nil, nil, "", "is offline"
	}
	if subtle.ConstantTimeCompare(l.cred[:], e.CredentialDigest) != 1 {
		// Paired again since this machine connected; it is being cut off.
		return nil, nil, nil, "", "is offline"
	}
	if l.pausedLocal {
		return nil, nil, nil, "", "is paused on its machine"
	}
	if l.active >= min(e.MaxConnections, maxStreams) {
		return nil, nil, nil, "", "has reached its connection cap"
	}
	l.next++
	s := &stream{id: l.next, hash: sha256.Sum256([]byte(secret)), res: make(chan result, 1), done: make(chan struct{})}
	l.streams[s.id] = s
	l.active++
	return l, s, l.cut, secret, ""
}

func (r *Registry) expire(l *live, s *stream) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.streams[s.id] != s {
		return false
	}
	delete(l.streams, s.id)
	return true
}

func (r *Registry) endStream(l *live, s *stream) {
	r.mu.Lock()
	if l.streams[s.id] == s {
		delete(l.streams, s.id)
	}
	l.active--
	r.mu.Unlock()
	close(s.done)
}

// serveStream accepts the exit's data WebSocket for one waiting stream: the
// exit's credential and the stream's single-use secret both must match.
func (r *Registry) serveStream(w http.ResponseWriter, req *http.Request) {
	if !wsrelay.Upgrade(req) {
		fail(w, http.StatusBadRequest, "WebSocket upgrade required")
		return
	}
	n, err := strconv.ParseUint(req.PathValue("stream"), 10, 64)
	if err != nil {
		fail(w, http.StatusNotFound, "resource not found")
		return
	}
	cred := sha256.Sum256([]byte(bearer(req)))
	presented := sha256.Sum256([]byte(req.URL.Query().Get("token")))
	r.mu.Lock()
	l := r.live[req.PathValue("id")]
	var s *stream
	if l != nil && subtle.ConstantTimeCompare(cred[:], l.cred[:]) == 1 {
		s = l.streams[n]
	}
	if s == nil || subtle.ConstantTimeCompare(presented[:], s.hash[:]) != 1 {
		r.mu.Unlock()
		fail(w, http.StatusNotFound, "resource not found")
		return
	}
	delete(l.streams, n)
	r.mu.Unlock()
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		s.res <- result{reason: reasonUnreachable}
		return
	}
	conn.SetReadLimit(dataReadLimit)
	s.res <- result{conn: conn}
	<-s.done
}

// relay copies messages between the agent and the exit until either ends,
// counting bytes and keeping to the exit's bandwidth cap. A normal close
// stays normal, so the far end sees EOF after the last byte.
func relay(ctx context.Context, b *bucket, agent, exit *websocket.Conn, sent, received *atomic.Int64, touch func()) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	half := func(dst, src *websocket.Conn, n *atomic.Int64) {
		defer cancel()
		for {
			kind, data, err := src.Read(ctx)
			if err != nil {
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					_ = dst.Close(websocket.StatusNormalClosure, "")
					return
				}
				_ = dst.CloseNow()
				return
			}
			if b.wait(ctx, len(data)) != nil {
				_ = dst.CloseNow()
				return
			}
			if err := dst.Write(ctx, kind, data); err != nil {
				_ = src.CloseNow()
				return
			}
			n.Add(int64(len(data)))
			touch()
		}
	}
	wg.Go(func() { half(exit, agent, sent) })
	wg.Go(func() { half(agent, exit, received) })
	wg.Wait()
}

func bearer(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	return ""
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientIP is the address a request came from: its peer, or, when the peer
// is a trusted proxy, the last address in the proxy header that is not one
// of the trusted proxies (the one the nearest trusted proxy saw). Entries a
// client wrote itself sit to the left of that and are ignored.
func (r *Registry) clientIP(req *http.Request) string {
	peer := remoteIP(req)
	if !r.isTrusted(peer) {
		return peer
	}
	values := req.Header.Values(r.ipHeader)
	var hops []string
	for _, v := range values {
		hops = append(hops, strings.Split(v, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		ip, ok := parseHop(hops[i])
		if !ok {
			// Malformed: nothing to its left can be trusted either.
			break
		}
		client = ip.String()
		if !r.isTrusted(client) {
			break
		}
	}
	return client
}

func (r *Registry) isTrusted(s string) bool {
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, p := range r.trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// parseHop reads one proxy header entry: an address, optionally with a
// port, IPv6 optionally in brackets.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	wsrelay.HTTPError(w, status, message)
}

func failErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contract.ErrNotFound):
		fail(w, http.StatusNotFound, "resource not found")
	case errors.Is(err, store.ErrExitExists):
		fail(w, http.StatusConflict, store.ErrExitExists.Error())
	case errors.Is(err, contract.ErrUnauthorized):
		fail(w, http.StatusUnauthorized, "Unauthorized")
	default:
		fail(w, http.StatusInternalServerError, "internal error")
	}
}

// missed counts a ping that got no pong in time and reports whether the
// control channel is gone: closed, or pingMisses pongs late in a row.
func missed(err error, misses *int) bool {
	if err == nil {
		*misses = 0
		return false
	}
	*misses++
	return !errors.Is(err, context.DeadlineExceeded) || *misses >= pingMisses
}

// openStreamWaiting is openStream, except that an exit that went offline in
// the last recentDrop gets reconnectGrace to come back first. A laptop exit
// drops its control channel now and then (sleep, a late pong, a network
// switch) and is back in seconds: a page load in between should not fail.
func (r *Registry) openStreamWaiting(ctx context.Context, e store.Exit) (*live, *stream, context.Context, string, string) {
	deadline := r.now().Add(r.reconnectGrace)
	for {
		l, s, cut, secret, msg := r.openStream(e)
		if msg != "is offline" || !r.droppedRecently(e.ID) || !r.now().Before(deadline) {
			return l, s, cut, secret, msg
		}
		select {
		case <-ctx.Done():
			return l, s, cut, secret, msg
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (r *Registry) droppedRecently(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.dropped[id]
	return ok && r.now().Sub(t) < recentDrop
}
