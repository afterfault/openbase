// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exitdial"
	"github.com/afterfault/openbase/internal/store"
)

// memStore is an in-memory Store with the same rules as the SQL one.
type memStore struct {
	mu    sync.Mutex
	next  int
	exits map[string]store.Exit
}

func newMemStore() *memStore { return &memStore{exits: map[string]store.Exit{}} }

func (m *memStore) CreateExit(_ context.Context, project, name string, conns int, bps int64, digest []byte, expires time.Time) (store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.exits {
		if e.ProjectID == project && e.Name == name {
			return store.Exit{}, store.ErrExitExists
		}
	}
	m.next++
	exp := expires
	e := store.Exit{ID: "exit-" + strconv.Itoa(m.next), ProjectID: project, Name: name, PairingDigest: digest, PairingExpiresAt: &exp,
		MaxConnections: conns, MaxBytesPerSec: bps, CreatedAt: time.Now()}
	m.exits[e.ID] = e
	return e, nil
}

func (m *memStore) Exits(_ context.Context, project string) ([]store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Exit
	for _, e := range m.exits {
		if e.ProjectID == project {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *memStore) find(fn func(store.Exit) bool) (store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.exits {
		if fn(e) {
			return e, nil
		}
	}
	return store.Exit{}, contract.ErrNotFound
}

func (m *memStore) ExitByID(_ context.Context, project, id string) (store.Exit, error) {
	return m.find(func(e store.Exit) bool { return e.ProjectID == project && e.ID == id })
}

func (m *memStore) ExitByName(_ context.Context, project, name string) (store.Exit, error) {
	return m.find(func(e store.Exit) bool { return e.ProjectID == project && e.Name == name })
}

func (m *memStore) ExitByCredential(_ context.Context, digest []byte) (store.Exit, error) {
	return m.find(func(e store.Exit) bool {
		return len(e.CredentialDigest) > 0 && string(e.CredentialDigest) == string(digest)
	})
}

func (m *memStore) SetExitPairing(_ context.Context, project, id string, digest []byte, expires time.Time) (store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.exits[id]
	if !ok || e.ProjectID != project {
		return store.Exit{}, contract.ErrNotFound
	}
	exp := expires
	e.PairingDigest, e.PairingExpiresAt = digest, &exp
	m.exits[id] = e
	return e, nil
}

func (m *memStore) RedeemExitPairing(_ context.Context, code, cred []byte, now time.Time) (store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, e := range m.exits {
		if e.PairingDigest != nil && string(e.PairingDigest) == string(code) && e.PairingExpiresAt.After(now) {
			at := now
			e.CredentialDigest, e.PairingDigest, e.PairingExpiresAt, e.PairedAt = cred, nil, nil, &at
			m.exits[id] = e
			return e, nil
		}
	}
	return store.Exit{}, contract.ErrNotFound
}

func (m *memStore) UpdateExit(_ context.Context, project, id string, c store.ExitChange) (store.Exit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.exits[id]
	if !ok || e.ProjectID != project {
		return store.Exit{}, contract.ErrNotFound
	}
	if c.Paused != nil {
		e.Paused = *c.Paused
	}
	if c.MaxConnections != nil {
		e.MaxConnections = *c.MaxConnections
	}
	if c.MaxBytesPerSec != nil {
		e.MaxBytesPerSec = *c.MaxBytesPerSec
	}
	m.exits[id] = e
	return e, nil
}

func (m *memStore) DeleteExit(_ context.Context, project, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.exits[id]
	if !ok || e.ProjectID != project {
		return contract.ErrNotFound
	}
	delete(m.exits, id)
	return nil
}

// testSession is a session as the control plane knows it.
type testSession struct{ project, token, exit string }

type memSessions struct {
	mu sync.Mutex
	s  map[string]testSession
}

func (m *memSessions) AgentProject(_ context.Context, id, token string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.s[id]
	if !ok || s.token != token {
		return "", contract.ErrUnauthorized
	}
	return s.project, nil
}

func (m *memSessions) SessionExit(_ context.Context, id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.s[id]
	if !ok {
		return "", contract.ErrNotFound
	}
	return s.exit, nil
}

// harness is a control plane serving exits, a destination on 127.0.0.3
// that answers with the address it saw, and helpers to run an exit.
type harness struct {
	t        testing.TB
	db       *memStore
	sessions *memSessions
	reg      *Registry
	srv      *httptest.Server
	internal *url.URL
	fixture  string // host:port
	hits     atomic.Int64
}

func newHarness(t testing.TB) *harness {
	t.Helper()
	h := &harness{t: t, db: newMemStore(), sessions: &memSessions{s: map[string]testSession{
		"s1":    {project: "p1", token: "tok1", exit: "home"},
		"plain": {project: "p1", token: "tok2"},
		"other": {project: "p2", token: "tok3", exit: "home"},
	}}}
	h.reg = NewRegistry(Options{Store: h.db, Sessions: h.sessions, Authenticate: func(r *http.Request) (string, error) {
		if p := r.Header.Get("X-Test-Project"); p != "" {
			return p, nil
		}
		return "", contract.ErrUnauthorized
	}})
	h.reg.pingInterval = time.Second
	h.reg.reconnectGrace = 300 * time.Millisecond
	mux := http.NewServeMux()
	mux.Handle("/v1/x/exits", h.reg.Public())
	mux.Handle("/v1/x/exits/", h.reg.Public())
	mux.Handle("/internal/v1/sessions/{sessionId}/exit", h.reg.Internal())
	h.srv = httptest.NewServer(mux)
	h.internal, _ = url.Parse(h.srv.URL)
	t.Cleanup(func() {
		h.srv.CloseClientConnections()
		h.srv.Close()
		h.reg.Close()
	})

	ln, err := net.Listen("tcp", "127.0.0.3:0")
	if err != nil {
		t.Skipf("no 127.0.0.3 on this machine: %v", err)
	}
	fixture := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		if n, _ := strconv.Atoi(r.URL.Query().Get("bytes")); n > 0 {
			_, _ = w.Write([]byte(strings.Repeat("x", n)))
			return
		}
		if r.URL.Query().Get("hold") != "" {
			<-r.Context().Done()
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		_, _ = io.WriteString(w, host)
	})}
	go fixture.Serve(ln) //nolint:errcheck // closed below
	t.Cleanup(func() { _ = fixture.Close() })
	h.fixture = ln.Addr().String()
	return h
}

func (h *harness) api(method, path, project string, body any, dst any) int {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	}
	req, _ := http.NewRequestWithContext(h.t.Context(), method, h.srv.URL+path, r)
	if project != "" {
		req.Header.Set("X-Test-Project", project)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // test
	if dst != nil {
		_ = json.NewDecoder(res.Body).Decode(dst)
	}
	return res.StatusCode
}

// pair creates exit name in project and pairs a machine with it.
func (h *harness) pair(project, name string, extra map[string]any) Config {
	h.t.Helper()
	body := map[string]any{"name": name}
	for k, v := range extra {
		body[k] = v
	}
	var c Created
	if code := h.api(http.MethodPost, "/v1/x/exits", project, body, &c); code != http.StatusCreated {
		h.t.Fatalf("create exit: HTTP %d", code)
	}
	cfg, err := Pair(h.t.Context(), h.srv.URL, c.PairingCode, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return cfg
}

// running is an exit process.
type running struct {
	cancel context.CancelFunc
	done   chan error
	out    *syncBuffer
}

func (r *running) stop() error {
	r.cancel()
	return <-r.done
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (h *harness) options(cfg Config) ClientOptions {
	_, port, _ := net.SplitHostPort(h.fixture)
	p, _ := strconv.Atoi(port)
	return ClientOptions{Config: cfg, Ports: []int{80, 443, p},
		Allow:     []netip.Prefix{netip.MustParsePrefix("127.0.0.3/32")},
		LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "fixture.test":
				return []netip.Addr{netip.MustParseAddr("127.0.0.3")}, nil
			case "rebind.test":
				return []netip.Addr{netip.MustParseAddr("127.0.0.3"), netip.MustParseAddr("10.0.0.5")}, nil
			case "localhost":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, nil
			case "metadata.test":
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			}
			return nil, errors.New("no such host")
		}}
}

func (h *harness) start(opts ClientOptions) *running {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out := &syncBuffer{}
	opts.Out = out
	r := &running{cancel: cancel, done: make(chan error, 1), out: out}
	go func() { r.done <- Run(ctx, opts) }()
	h.t.Cleanup(func() {
		cancel()
		if err := <-r.done; err != nil {
			h.t.Logf("exit stopped: %v", err)
		}
	})
	h.waitOnline(opts.Config.ExitID, true)
	return r
}

func (h *harness) waitOnline(id string, want bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.reg.mu.Lock()
		l := h.reg.live[id]
		h.reg.mu.Unlock()
		if (l != nil) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("exit %s online=%v not reached", id, want)
}

// dial opens a connection through the session's exit as its agent would.
func (h *harness) dial(session, token, target string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(h.t.Context(), 20*time.Second)
	defer cancel()
	return exitdial.Dial(ctx, h.t.Context(), h.internal, session, token, target)
}

// get sends one HTTP request over c and returns the body.
func get(t testing.TB, c net.Conn, path string) string {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: fixture.test\r\n\r\n", path); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // test
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantDialError(t *testing.T, err error, status int, text string) {
	t.Helper()
	var d *exitdial.DialError
	if !errors.As(err, &d) {
		t.Fatalf("want a refusal with HTTP %d %q, got %v", status, text, err)
	}
	if d.Status != status || !strings.Contains(d.Message, text) {
		t.Fatalf("want HTTP %d %q, got HTTP %d %q", status, text, d.Status, d.Message)
	}
}

// The destination sees the exit machine's address, not the control
// plane's: the control plane is on 127.0.0.1 and the exit dials from
// 127.0.0.2.
func TestExitCarriesSessionTraffic(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	h.start(h.options(cfg))
	for _, target := range []string{h.fixture, "fixture.test:" + strings.Split(h.fixture, ":")[1]} {
		c, err := h.dial("s1", "tok1", target)
		if err != nil {
			t.Fatal(err)
		}
		if got := get(t, c, "/"); got != "127.0.0.2" {
			t.Fatalf("%s: the destination saw %q, want the exit's 127.0.0.2", target, got)
		}
		// A second request on the same connection.
		if got := get(t, c, "/"); got != "127.0.0.2" {
			t.Fatalf("second request saw %q", got)
		}
		_ = c.Close()
	}
	var list []Info
	h.api(http.MethodGet, "/v1/x/exits", "p1", nil, &list)
	if len(list) != 1 || !list[0].Online || list[0].Address != "127.0.0.1" || len(list[0].Usage) != 1 {
		t.Fatalf("exit info %+v", list)
	}
	u := list[0].Usage[0]
	if u.SessionID != "s1" || u.Connections != 2 || u.BytesSent == 0 || u.BytesReceived == 0 {
		t.Fatalf("usage %+v", u)
	}
	// The other project sees nothing.
	var none []Info
	h.api(http.MethodGet, "/v1/x/exits", "p2", nil, &none)
	if len(none) != 0 {
		t.Fatalf("p2 sees %+v", none)
	}
}

func TestExitRefusesPrivateDestinations(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	h.start(h.options(cfg))
	for _, target := range []string{
		"10.0.0.1:80", "192.168.1.1:80", "172.16.0.1:443", "169.254.169.254:80", "100.64.0.1:80",
		"127.0.0.1:80", "[::1]:80", "[fe80::1]:80", "[fc00::1]:80", "0.0.0.0:80", "[::ffff:10.0.0.1]:80",
		"localhost:80", "metadata.test:80", "rebind.test:" + strings.Split(h.fixture, ":")[1],
		// the control plane's own address and the exit's interfaces
		"127.0.0.2:80",
	} {
		_, err := h.dial("s1", "tok1", target)
		wantDialError(t, err, http.StatusBadGateway, "private, local and reserved addresses")
	}
	_, err := h.dial("s1", "tok1", "127.0.0.3:22")
	wantDialError(t, err, http.StatusBadGateway, "carries only ports")
	_, err = h.dial("s1", "tok1", "nowhere.test:80")
	wantDialError(t, err, http.StatusBadGateway, "did not resolve")
	if n := h.hits.Load(); n != 0 {
		t.Fatalf("the destination got %d requests", n)
	}
}

func TestExitRefusesOtherSessionsAndProjects(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	h.start(h.options(cfg))
	// A session of p1 that did not choose the exit.
	_, err := h.dial("plain", "tok2", h.fixture)
	wantDialError(t, err, http.StatusForbidden, "does not use a home exit")
	// A session of p2 naming an exit called home: p1's is not its own.
	_, err = h.dial("other", "tok3", h.fixture)
	wantDialError(t, err, http.StatusNotFound, "no longer exists")
	// Someone else's agent token.
	_, err = h.dial("s1", "tok3", h.fixture)
	wantDialError(t, err, http.StatusUnauthorized, "Unauthorized")
	// The management API is per project.
	if code := h.api(http.MethodDelete, "/v1/x/exits/"+cfg.ExitID, "p2", nil, nil); code != http.StatusNotFound {
		t.Fatalf("p2 deleting p1's exit: HTTP %d", code)
	}
	if code := h.api(http.MethodGet, "/v1/x/exits", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no API key: HTTP %d", code)
	}
	if n := h.hits.Load(); n != 0 {
		t.Fatalf("the destination got %d requests", n)
	}
}

func TestExitRevokedCredential(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	r := h.start(h.options(cfg))
	c, err := h.dial("s1", "tok1", h.fixture+"")
	if err != nil {
		t.Fatal(err)
	}
	if code := h.api(http.MethodDelete, "/v1/x/exits/"+cfg.ExitID, "p1", nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: HTTP %d", code)
	}
	select {
	case err := <-r.done:
		if err == nil || !strings.Contains(err.Error(), "deleted") {
			t.Fatalf("the exit stopped with %v", err)
		}
		r.done <- err
	case <-time.After(10 * time.Second):
		t.Fatal("the exit kept running after it was deleted")
	}
	// The open connection was cut.
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err == nil {
		if res, err := http.ReadResponse(bufio.NewReader(c), nil); err == nil {
			_ = res.Body.Close()
			t.Fatal("a connection survived the exit's deletion")
		}
	}
	// The credential no longer connects, and a fresh run stops at once.
	err = Run(t.Context(), h.options(cfg))
	if err == nil || !strings.Contains(err.Error(), "no longer accepts") {
		t.Fatalf("run with a revoked credential: %v", err)
	}
	_, err = h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusNotFound, "no longer exists")
}

func TestExitRepairedElsewhereStopsOldMachine(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	r := h.start(h.options(cfg))
	var c Created
	if code := h.api(http.MethodPost, "/v1/x/exits/"+cfg.ExitID+"/pairing-code", "p1", nil, &c); code != http.StatusOK {
		t.Fatalf("new pairing code: HTTP %d", code)
	}
	// Until the new code is used, the paired machine keeps working.
	if _, err := h.dial("s1", "tok1", h.fixture); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Pair(t.Context(), h.srv.URL, c.PairingCode, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := <-r.done; err == nil || !strings.Contains(err.Error(), "paired on another machine") {
		t.Fatalf("old machine: %v", err)
	}
	r.done <- nil
	if err := Run(t.Context(), h.options(cfg)); err == nil || !strings.Contains(err.Error(), "no longer accepts") {
		t.Fatalf("old credential: %v", err)
	}
	h.start(h.options(cfg2))
	if _, err := h.dial("s1", "tok1", h.fixture); err != nil {
		t.Fatal(err)
	}
}

// When the exit drops, connections fail with a clear error; nothing goes
// out another way.
func TestExitFailsClosedWhenOffline(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", nil)
	_, err := h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusServiceUnavailable, "is offline")
	r := h.start(h.options(cfg))
	c, err := h.dial("s1", "tok1", h.fixture)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() {
		_, _ = fmt.Fprintf(c, "GET /?hold=1 HTTP/1.1\r\nHost: x\r\n\r\n")
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, err := c.Read(make([]byte, 1))
		held <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	r.done <- nil
	if err := <-held; err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("open connection after the exit stopped: %v", err)
	}
	h.waitOnline(cfg.ExitID, false)
	_, err = h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusServiceUnavailable, "is offline")
}

func TestExitPauseAndCaps(t *testing.T) {
	h := newHarness(t)
	cfg := h.pair("p1", "home", map[string]any{"maxConnections": 1})
	opts := h.options(cfg)
	opts.PauseFile = filepath.Join(t.TempDir(), "paused")
	h.start(opts)

	held, err := h.dial("s1", "tok1", h.fixture)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusServiceUnavailable, "connection cap")
	_ = held.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := h.dial("s1", "tok1", h.fixture)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slot was not freed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	paused := true
	if code := h.api(http.MethodPatch, "/v1/x/exits/"+cfg.ExitID, "p1", map[string]any{"paused": paused}, nil); code != http.StatusOK {
		t.Fatalf("pause: HTTP %d", code)
	}
	_, err = h.dial("s1", "tok1", h.fixture)
	wantDialError(t, err, http.StatusServiceUnavailable, "is paused")
	h.api(http.MethodPatch, "/v1/x/exits/"+cfg.ExitID, "p1", map[string]any{"paused": false}, nil)

	if err := os.WriteFile(opts.PauseFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		c, err := h.dial("s1", "tok1", h.fixture)
		var d *exitdial.DialError
		if errors.As(err, &d) && strings.Contains(d.Message, "paused") {
			break
		}
		if err == nil {
			// Not seen yet: the pause file is checked every second.
			_ = c.Close()
		}
		if time.Now().After(deadline) {
			t.Fatalf("pause on the machine: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The machine reports its pause on its next tick.
	var info Info
	deadline = time.Now().Add(5 * time.Second)
	for h.api(http.MethodGet, "/v1/x/exits/"+cfg.ExitID, "p1", nil, &info); !info.PausedOnMachine; h.api(http.MethodGet, "/v1/x/exits/"+cfg.ExitID, "p1", nil, &info) {
		if time.Now().After(deadline) {
			t.Fatalf("info %+v", info)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestExitBandwidthCap(t *testing.T) {
	h := newHarness(t)
	const rate = 64 << 10
	cfg := h.pair("p1", "home", map[string]any{"maxBytesPerSec": rate})
	h.start(h.options(cfg))
	c, err := h.dial("s1", "tok1", h.fixture)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	body := get(t, c, "/?bytes="+strconv.Itoa(3*rate))
	took := time.Since(start)
	if len(body) != 3*rate {
		t.Fatalf("got %d bytes", len(body))
	}
	// One second's worth may pass at once; the rest at the rate.
	if took < 1500*time.Millisecond || took > 10*time.Second {
		t.Fatalf("3 s of data at the cap took %s", took)
	}
}

func TestPairingCodes(t *testing.T) {
	h := newHarness(t)
	var c Created
	if code := h.api(http.MethodPost, "/v1/x/exits", "p1", map[string]any{"name": "home"}, &c); code != http.StatusCreated {
		t.Fatalf("create: HTTP %d", code)
	}
	if len(c.PairingCode) != 14 || c.PairingCode[4] != '-' {
		t.Fatalf("pairing code %q", c.PairingCode)
	}
	if code := h.api(http.MethodPost, "/v1/x/exits", "p1", map[string]any{"name": "home"}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate name: HTTP %d", code)
	}
	if code := h.api(http.MethodPost, "/v1/x/exits", "p1", map[string]any{"name": "Home Exit"}, nil); code != http.StatusBadRequest {
		t.Fatalf("invalid name: HTTP %d", code)
	}
	// Typed loosely: lowercase, no dashes, O for 0.
	loose := strings.ToLower(strings.ReplaceAll(c.PairingCode, "-", " "))
	loose = strings.ReplaceAll(loose, "0", "o")
	if _, err := Pair(t.Context(), h.srv.URL, loose, ""); err != nil {
		t.Fatalf("pair: %v", err)
	}
	if _, err := Pair(t.Context(), h.srv.URL, c.PairingCode, ""); err == nil || !strings.Contains(err.Error(), "not valid or has expired") {
		t.Fatalf("second use of a code: %v", err)
	}
	var c2 Created
	h.api(http.MethodPost, "/v1/x/exits", "p1", map[string]any{"name": "later"}, &c2)
	h.reg.now = func() time.Time { return time.Now().Add(pairingLife + time.Minute) }
	if _, err := Pair(t.Context(), h.srv.URL, c2.PairingCode, ""); err == nil || !strings.Contains(err.Error(), "not valid or has expired") {
		t.Fatalf("expired code: %v", err)
	}
	h.reg.now = time.Now
	// Guessing is limited per address.
	limited := false
	for range pairFailures + 1 {
		_, err := Pair(t.Context(), h.srv.URL, "AAAA-AAAA-AAAA", "")
		if err != nil && strings.Contains(err.Error(), "too many") {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("pairing guesses were not limited")
	}
}

func TestPairingCodeShape(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, digest := newPairingCode()
		n := normalizeCode(code)
		if len(n) != 12 || seen[n] || sha256.Sum256([]byte(n)) != digest {
			t.Fatalf("code %q", code)
		}
		seen[n] = true
	}
}

// A page load that starts while the exit is reconnecting waits for it
// instead of failing: laptop exits drop their channel now and then.
func TestExitReconnectDoesNotFailConnections(t *testing.T) {
	h := newHarness(t)
	h.reg.reconnectGrace = 10 * time.Second
	cfg := h.pair("p1", "home", nil)
	r := h.start(h.options(cfg))
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	r.done <- nil
	h.waitOnline(cfg.ExitID, false)

	type dialed struct {
		c   net.Conn
		err error
	}
	got := make(chan dialed, 1)
	go func() {
		c, err := h.dial("s1", "tok1", h.fixture)
		got <- dialed{c, err}
	}()
	time.Sleep(500 * time.Millisecond)
	h.start(h.options(cfg))
	d := <-got
	if d.err != nil {
		t.Fatalf("connection while the exit reconnected: %v", d.err)
	}
	defer d.c.Close() //nolint:errcheck // test teardown
	if body := get(t, d.c, "/"); body == "" {
		t.Fatal("no answer through the reconnected exit")
	}
}

func TestPingMisses(t *testing.T) {
	n := 0
	late := context.DeadlineExceeded
	for i := 1; i < pingMisses; i++ {
		if missed(late, &n) {
			t.Fatalf("gave up after %d late pongs, want %d", i, pingMisses)
		}
	}
	if !missed(late, &n) {
		t.Fatalf("still up after %d late pongs", pingMisses)
	}
	n = 0
	if missed(late, &n); missed(nil, &n) || n != 0 {
		t.Fatal("a pong did not reset the count")
	}
	if !missed(net.ErrClosed, &n) {
		t.Fatal("a closed channel did not end it at once")
	}
}
