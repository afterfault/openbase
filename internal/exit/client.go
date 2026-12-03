// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/coder/websocket"
)

// Config is what a paired exit keeps on its machine, readable by its user
// only: the control plane, its identity and credential, and the keys of the
// control plane's certificate chain seen at pairing.
type Config struct {
	URL        string   `json:"url"`
	ExitID     string   `json:"exitId"`
	Name       string   `json:"name"`
	Credential string   `json:"credential"`
	Pins       []string `json:"pins,omitempty"`
	CAFile     string   `json:"caFile,omitempty"`
	// IPv6HomePrefix is the length of the IPv6 block around the machine's
	// own global addresses refused as its home network; 0 means
	// DefaultIPv6HomePrefix.
	IPv6HomePrefix int `json:"ipv6HomePrefix,omitempty"`
}

// Dir is where the exit keeps its configuration, pause flag and status:
// the exit folder of OPENBASE_HOME (~/.openbase by default).
func Dir() (string, error) {
	h, err := config.Home()
	return filepath.Join(h, "exit"), err
}

// Paths of the exit's files in Dir.
func Paths() (cfg, paused, status string, err error) {
	d, err := Dir()
	return filepath.Join(d, "exit.json"), filepath.Join(d, "paused"), filepath.Join(d, "status.json"), err
}

// LoadConfig reads the paired exit's configuration.
func LoadConfig() (Config, error) {
	p, _, _, err := Paths()
	if err != nil {
		return Config{}, err
	}
	b, err := os.ReadFile(p) //nolint:gosec // the user's own configuration file
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, errors.New("this machine is not paired as a home exit; run openbase exit pair CODE --url URL")
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if json.Unmarshal(b, &c) != nil || c.Credential == "" || c.ExitID == "" || c.URL == "" {
		return Config{}, fmt.Errorf("%s is not valid; pair the exit again", p)
	}
	return c, nil
}

// SaveConfig writes the configuration readable by the user only.
func SaveConfig(c Config) error {
	p, _, _, err := Paths()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	// The folder first, so the file is never readable by others, even for
	// the moment before its own permissions are set.
	if err := ownerOnly(filepath.Dir(p), true); err != nil {
		return fmt.Errorf("exit: cannot make %s private: %w", filepath.Dir(p), err)
	}
	b, err := json.MarshalIndent(c, "", "  ") // #nosec G117 -- this is the user's 0600 credential file
	if err != nil {
		return err
	}
	if err := safefile.WriteSecret(p, append(b, '\n')); err != nil {
		return err
	}
	if err := ownerOnly(p, false); err != nil {
		return fmt.Errorf("exit: cannot make %s private: %w", p, err)
	}
	return nil
}

// Pair redeems a pairing code with the control plane at base and returns the
// exit's configuration, pinned to the certificate chain it presented.
func Pair(ctx context.Context, base, code, caFile string) (Config, error) {
	u, err := baseURL(base)
	if err != nil {
		return Config{}, err
	}
	roots, err := rootPool(caFile)
	if err != nil {
		return Config{}, err
	}
	var seen chainKeys
	client := pinnedClient(roots, nil, seen.add)
	body, _ := json.Marshal(map[string]string{"code": code})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String()+"/v1/x/exits/pair", strings.NewReader(string(body)))
	if err != nil {
		return Config{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req) //nolint:gosec // G704: the URL the user gave
	if err != nil {
		return Config{}, fmt.Errorf("exit: cannot reach the control plane: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read below
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return Config{}, fmt.Errorf("exit: pairing failed: %s", errorMessage(resp.StatusCode, b))
	}
	var p PairResponse
	if json.Unmarshal(b, &p) != nil || !strings.HasPrefix(p.Credential, CredentialPrefix) || p.ExitID == "" {
		return Config{}, errors.New("exit: the control plane sent an invalid pairing answer")
	}
	c := Config{URL: u.String(), ExitID: p.ExitID, Name: p.Name, Credential: p.Credential, CAFile: caFile}
	if u.Scheme == "https" {
		if c.Pins = seen.list(); len(c.Pins) == 0 {
			return Config{}, errors.New("exit: the control plane presented no verifiable certificate")
		}
	}
	return c, nil
}

// errorMessage reads the message of an error envelope.
func errorMessage(code int, b []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil && e.Message != "" {
		return e.Message
	}
	return "HTTP " + strconv.Itoa(code)
}

// ClientOptions configure a running exit.
type ClientOptions struct {
	Config Config
	Out    io.Writer // status lines; never the credential
	// Local caps, applied on top of the ones set in the dashboard; 0 keeps
	// the dashboard's.
	MaxConnections int
	MaxBytesPerSec int64
	// Ports the exit carries; DefaultPorts when empty.
	Ports []int
	// IPv6HomePrefix overrides Config.IPv6HomePrefix when not 0.
	IPv6HomePrefix int
	// PauseFile pauses the exit while it exists; StatusFile receives the
	// exit's state and per-session usage every few seconds. Empty: unused.
	PauseFile, StatusFile string

	// Tests only: name resolution, ranges reachable despite the rules and
	// the source address of outgoing connections.
	Lookup    func(ctx context.Context, host string) ([]netip.Addr, error)
	Allow     []netip.Prefix
	LocalAddr net.Addr
	// Tests only: what the control plane answers to whoami over network
	// ("tcp4" or "tcp6").
	Whoami func(ctx context.Context, network string) (string, error)
}

// Reconnect backoff; tunable in tests.
var (
	minBackoff = 500 * time.Millisecond
	maxBackoff = 30 * time.Second
)

const (
	dialTimeout = 15 * time.Second
	stableAfter = 30 * time.Second
	// The exit asks for its public addresses when it connects and then every
	// publicRefresh; a stream waits at most learnWait for the first answer.
	whoamiTimeout = 5 * time.Second
	learnWait     = 7 * time.Second
	publicRefresh = 5 * time.Minute
)

type errFatal struct{ err error }

func (e errFatal) Error() string { return e.err.Error() }
func (e errFatal) Unwrap() error { return e.err }

// Status is what a running exit writes to its status file.
type Status struct {
	ExitID      string       `json:"exitId"`
	Name        string       `json:"name"`
	Online      bool         `json:"online"`
	Paused      bool         `json:"paused"`
	Address     string       `json:"address,omitempty"`
	ConnectedAt *time.Time   `json:"connectedAt,omitempty"`
	Active      int64        `json:"activeConnections"`
	Sessions    []UsageEntry `json:"sessions"`
	UpdatedAt   time.Time    `json:"updatedAt"`
	PID         int          `json:"pid"`
}

type client struct {
	opts    ClientOptions
	base    *url.URL
	http    *http.Client
	whoHTTP map[string]*http.Client // by network, for whoami
	guard   *guard
	bucket  *bucket
	outMu   sync.Mutex

	active  atomic.Int64
	paused  atomic.Bool // locally, by PauseFile
	v4Known atomic.Bool

	cutMu     sync.Mutex
	cut       context.Context // ends the streams opened before a pause
	cutCancel context.CancelFunc

	mu          sync.Mutex
	online      bool
	address     string
	connectedAt time.Time
	serverConns int
	serverBPS   int64
	usage       map[string]*usageEntry
}

// Run serves the exit until ctx ends, reconnecting with capped backoff. It
// returns nil when ctx ends and an error only for what reconnecting cannot
// fix: invalid options, a revoked credential, another process serving the
// same exit.
func Run(ctx context.Context, opts ClientOptions) error {
	c, err := newClient(opts)
	if err != nil {
		return err
	}
	if opts.PauseFile != "" {
		go c.watchPause(ctx)
	}
	if opts.StatusFile != "" {
		go c.writeStatus(ctx)
	}
	backoff := minBackoff
	for {
		started := time.Now()
		err := c.session(ctx)
		c.setOnline(false, "")
		if ctx.Err() != nil {
			return nil
		}
		var fatal errFatal
		if errors.As(err, &fatal) {
			return fatal.err
		}
		if time.Since(started) > stableAfter {
			backoff = minBackoff
		}
		c.printf("Home exit connection lost (%v); reconnecting in %s", err, backoff.Round(time.Millisecond))
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func newClient(opts ClientOptions) (*client, error) {
	cfg := opts.Config
	base, err := baseURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(cfg.Credential, CredentialPrefix) || strings.ContainsAny(cfg.Credential, "\r\n\x00 ") || cfg.ExitID == "" {
		return nil, errors.New("exit: the saved credential is not valid; pair the exit again")
	}
	if base.Scheme == "https" && len(cfg.Pins) == 0 {
		return nil, errors.New("exit: no pinned control plane keys; pair the exit again")
	}
	if opts.MaxConnections < 0 || opts.MaxBytesPerSec < 0 {
		return nil, errors.New("exit: caps cannot be negative")
	}
	roots, err := rootPool(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	g, err := newGuard(opts.Ports, opts.Allow, opts.Lookup, opts.LocalAddr)
	if err != nil {
		return nil, err
	}
	v6 := cfg.IPv6HomePrefix
	if opts.IPv6HomePrefix != 0 {
		v6 = opts.IPv6HomePrefix
	}
	if v6 != 0 {
		if v6 < 32 || v6 > 64 {
			return nil, errors.New("exit: the IPv6 home prefix must be from 32 to 64")
		}
		g.v6Home = v6
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	c := &client{opts: opts, base: base, http: pinnedClient(roots, cfg.Pins, nil), guard: g, bucket: newBucket(opts.MaxBytesPerSec),
		whoHTTP: map[string]*http.Client{"tcp4": pinnedClientOver(roots, cfg.Pins, nil, "tcp4"), "tcp6": pinnedClientOver(roots, cfg.Pins, nil, "tcp6")},
		usage:   map[string]*usageEntry{}}
	c.cut, c.cutCancel = context.WithCancel(context.Background())
	return c, nil
}

// carrying is the context of the streams opened now: cutStreams ends it.
func (c *client) carrying() context.Context {
	c.cutMu.Lock()
	defer c.cutMu.Unlock()
	return c.cut
}

// cutStreams closes every open stream: a pause stops the traffic already
// flowing, not only new connections.
func (c *client) cutStreams() {
	c.cutMu.Lock()
	defer c.cutMu.Unlock()
	c.cutCancel()
	c.cut, c.cutCancel = context.WithCancel(context.Background())
}

// whoami asks the control plane which address a request over network
// ("tcp4" or "tcp6") comes from.
func (c *client) whoami(ctx context.Context, network string) (string, error) {
	if c.opts.Whoami != nil {
		return c.opts.Whoami(ctx, network)
	}
	ctx, cancel := context.WithTimeout(ctx, whoamiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+"/v1/x/exits/whoami", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.opts.Config.Credential)
	resp, err := c.whoHTTP[network].Do(req) //nolint:gosec // G704: the paired control plane
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // read below
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(errorMessage(resp.StatusCode, b))
	}
	var w Whoami
	if json.Unmarshal(b, &w) != nil {
		return "", errors.New("invalid answer")
	}
	if _, err := netip.ParseAddr(w.Address); err != nil {
		return "", errors.New("invalid answer")
	}
	return w.Address, nil
}

// learnPublic asks the control plane for the home's public address over
// IPv4 and over IPv6, so the guard refuses both whichever one the control
// channel uses (a dual-stack home), and whatever a proxy in front of the
// control plane does to the channel's own address.
func (c *client) learnPublic(ctx context.Context) {
	var wg sync.WaitGroup
	for _, network := range []string{"tcp4", "tcp6"} {
		wg.Go(func() {
			addr, err := c.whoami(ctx, network)
			if err != nil {
				if network == "tcp4" && !c.v4Known.Load() && ctx.Err() == nil {
					c.printf("Warning: could not learn this machine's public IPv4 address from the control plane (%v). "+
						"The exit refuses the addresses it knows, but your router's own IPv4 address may stay reachable through it; "+
						"check that the control plane is reachable over IPv4", err)
				}
				return
			}
			if network == "tcp4" {
				c.v4Known.Store(true)
			}
			c.guard.learned(network, addr)
		})
	}
	wg.Wait()
}

func (c *client) printf(format string, args ...any) {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	_, _ = fmt.Fprintf(c.opts.Out, format+"\n", args...)
}

func (c *client) dial(ctx context.Context, path string, query url.Values) (*websocket.Conn, int, error) {
	u := *c.base
	u.Path += path
	u.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.opts.Config.Credential)
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: h}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return nil, code, err
	}
	return conn, 0, nil
}

func (c *client) setOnline(on bool, addr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.online = on
	if on {
		c.address, c.connectedAt = addr, time.Now().UTC()
	}
}

// caps returns the effective connection cap: the lower of the local and
// the dashboard's.
func (c *client) connCap() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.serverConns
	if l := c.opts.MaxConnections; l > 0 && (n == 0 || l < n) {
		n = l
	}
	if n == 0 {
		n = defaultConns
	}
	return n
}

func (c *client) applySettings(m control) {
	c.mu.Lock()
	if m.MaxConnections > 0 {
		c.serverConns = m.MaxConnections
	}
	if m.MaxBytesPerSec != nil {
		c.serverBPS = *m.MaxBytesPerSec
	}
	bps := c.serverBPS
	c.mu.Unlock()
	if l := c.opts.MaxBytesPerSec; l > 0 && (bps == 0 || l < bps) {
		bps = l
	}
	c.bucket.set(bps)
}

func (c *client) session(ctx context.Context) error {
	conn, code, err := c.dial(ctx, "/v1/x/exits/connect", nil)
	if err != nil {
		switch code {
		case 0:
			if errors.Is(err, errPinMismatch) || strings.Contains(err.Error(), errPinMismatch.Error()) {
				return errPinMismatch
			}
			return errors.New("control plane unreachable")
		case http.StatusUnauthorized, http.StatusForbidden:
			return errFatal{errors.New("exit: the control plane no longer accepts this exit's credential (it was deleted or paired again); run openbase exit pair again")}
		case http.StatusNotFound:
			return errFatal{errors.New("exit: this control plane does not serve home exits")}
		}
		return fmt.Errorf("control plane answered HTTP %d", code)
	}
	conn.SetReadLimit(64 << 10)
	defer conn.CloseNow() //nolint:errcheck // teardown
	var streams sync.WaitGroup
	defer streams.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	streams.Go(func() { c.ping(ctx, conn, cancel) })
	streams.Go(func() { c.reportPause(ctx, conn) })
	// Streams wait for the first answer: until then the router's own
	// address may not be known.
	learned := make(chan struct{})
	streams.Go(func() {
		c.learnPublic(ctx)
		close(learned)
		t := time.NewTicker(publicRefresh)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.learnPublic(ctx)
			}
		}
	})
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			switch websocket.CloseStatus(err) {
			case closedRevoked:
				return errFatal{errors.New("exit: this exit was deleted or paired on another machine; it stopped")}
			case closedReplaced:
				return errFatal{errors.New("exit: another openbase exit process connected with this exit's credential; this one stopped")}
			}
			return errors.New("control channel closed")
		}
		var m control
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "ready":
			c.guard.setPublic(m.Address)
			c.applySettings(m)
			c.setOnline(true, m.Address)
			c.printf("Home exit %q online: sessions that choose it browse from this machine (the control plane sees it as %s)", m.Name, m.Address)
			if m.Paused != nil && *m.Paused {
				c.cutStreams()
				c.printf("It is paused in the dashboard: it carries nothing until resumed there")
			}
		case "settings":
			c.applySettings(m)
			if m.Paused != nil && *m.Paused {
				c.cutStreams()
			}
			if m.Paused != nil {
				c.printf("Dashboard settings changed: paused %v, at most %d connections", *m.Paused, c.connCap())
			}
		case "open":
			if m.Stream != 0 {
				streams.Go(func() { c.stream(ctx, conn, m, learned) })
			}
		}
	}
}

func (c *client) ping(ctx context.Context, conn *websocket.Conn, fail context.CancelFunc) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	misses := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := conn.Ping(pctx)
		cancel()
		if missed(err, &misses) {
			fail()
			return
		}
	}
}

// watchPause follows the pause file.
func (c *client) watchPause(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		_, err := os.Stat(c.opts.PauseFile)
		now := err == nil
		if c.paused.Swap(now) != now {
			if now {
				c.cutStreams()
				c.printf("Paused on this machine: open connections are closed and new ones refused (openbase exit resume to carry traffic again)")
			} else {
				c.printf("Resumed on this machine")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reportPause tells the control plane the local pause state, so the
// dashboard shows it.
func (c *client) reportPause(ctx context.Context, conn *websocket.Conn) {
	sent := false
	var last bool
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		p := c.paused.Load()
		if !sent || p != last {
			b, _ := json.Marshal(control{Type: "state", Paused: &p})
			wctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				return
			}
			sent, last = true, p
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *client) usageFor(sessionID string) (*usageEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.usage[sessionID]
	first := u == nil
	if first {
		if len(c.usage) >= maxUsageRows {
			var oldest string
			var at int64
			for k, v := range c.usage {
				if v.active.Load() == 0 && (oldest == "" || v.last.Load() < at) {
					oldest, at = k, v.last.Load()
				}
			}
			delete(c.usage, oldest)
		}
		u = &usageEntry{}
		c.usage[sessionID] = u
	}
	u.last.Store(time.Now().UnixNano())
	return u, first
}

// stream carries one session connection: check and dial the destination,
// then open the data WebSocket and copy bytes both ways.
func (c *client) stream(ctx context.Context, ctrl *websocket.Conn, m control, learned <-chan struct{}) {
	cut := c.carrying()
	u, first := c.usageFor(m.SessionID)
	if first {
		c.printf("Session %s started using this exit", m.SessionID)
	}
	refuse := func(err error) {
		u.refused.Add(1)
		var r errRefused
		if !errors.As(err, &r) {
			r = errRefused{reason: reasonUnreachable}
		}
		if r.reason == reasonPrivate || r.reason == reasonPort {
			c.printf("Refused session %s: %s (%s)", m.SessionID, m.Target, r.reason)
		}
		b, _ := json.Marshal(control{Type: "refused", Stream: m.Stream, Reason: r.reason, Message: r.detail})
		wctx, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		_ = ctrl.Write(wctx, websocket.MessageText, b)
	}
	if c.paused.Load() {
		refuse(errRefused{reason: reasonPaused})
		return
	}
	select {
	case <-learned:
	default:
		t := time.NewTimer(learnWait)
		select {
		case <-learned:
			t.Stop()
		case <-t.C:
			refuse(errRefused{reason: reasonStarting})
			return
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
	if n := c.active.Add(1); n > int64(c.connCap()) {
		c.active.Add(-1)
		refuse(errRefused{reason: reasonCap})
		return
	}
	defer c.active.Add(-1)
	remote, err := c.guard.dial(ctx, m.Target)
	if err != nil {
		refuse(err)
		return
	}
	defer remote.Close() //nolint:errcheck // per stream
	path := "/v1/x/exits/" + url.PathEscape(c.opts.Config.ExitID) + "/streams/" + strconv.FormatUint(m.Stream, 10)
	ws, _, err := c.dial(ctx, path, url.Values{"token": {m.Token}})
	if err != nil {
		refuse(errRefused{reason: reasonUnreachable})
		return
	}
	defer ws.CloseNow() //nolint:errcheck // teardown
	u.conns.Add(1)
	u.active.Add(1)
	defer u.active.Add(-1)
	c.bridge(ctx, cut, remote, ws, u)
}

// meter waits on the bucket and counts what passes.
type meter struct {
	ctx context.Context
	r   io.Reader
	b   *bucket
	n   *atomic.Int64
	u   *usageEntry
}

func (m meter) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 {
		if werr := m.b.wait(m.ctx, n); werr != nil {
			return 0, werr
		}
		m.n.Add(int64(n))
		m.u.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// bridge copies bytes between the destination and the data WebSocket until
// either ends; EOF and a normal close map onto each other, so the last bytes
// always arrive.
func (c *client) bridge(ctx, cut context.Context, remote net.Conn, ws *websocket.Conn, u *usageEntry) {
	// A pause (cut) or the end of the control channel (ctx) closes both
	// sides at once.
	end := func() {
		_ = remote.Close()
		_ = ws.CloseNow()
	}
	defer context.AfterFunc(cut, end)()
	defer context.AfterFunc(ctx, end)()
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.CopyBuffer(nc, meter{ctx, remote, c.bucket, &u.received, u}, make([]byte, 32<<10))
		_ = ws.Close(websocket.StatusNormalClosure, "")
	})
	_, _ = io.CopyBuffer(struct{ io.Writer }{remote}, meter{ctx, nc, c.bucket, &u.sent, u}, make([]byte, 32<<10))
	_ = remote.Close()
	wg.Wait()
}

func (c *client) status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Status{ExitID: c.opts.Config.ExitID, Name: c.opts.Config.Name, Online: c.online, Paused: c.paused.Load(), Address: c.address,
		Active: c.active.Load(), Sessions: []UsageEntry{}, UpdatedAt: time.Now().UTC(), PID: os.Getpid()}
	if c.online {
		at := c.connectedAt
		s.ConnectedAt = &at
	}
	for sid, u := range c.usage {
		s.Sessions = append(s.Sessions, UsageEntry{SessionID: sid, BytesSent: u.sent.Load(), BytesReceived: u.received.Load(), Connections: u.conns.Load(),
			Refused: u.refused.Load(), ActiveConnections: u.active.Load(), LastUsedAt: time.Unix(0, u.last.Load()).UTC()})
	}
	slices.SortFunc(s.Sessions, func(a, b UsageEntry) int { return b.LastUsedAt.Compare(a.LastUsedAt) })
	return s
}

func (c *client) writeStatus(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		if b, err := json.MarshalIndent(c.status(), "", "  "); err == nil {
			_ = os.MkdirAll(filepath.Dir(c.opts.StatusFile), 0o700)
			_ = safefile.WriteSecret(c.opts.StatusFile, append(b, '\n'))
		}
		select {
		case <-ctx.Done():
			st := c.status()
			st.Online = false
			if b, err := json.MarshalIndent(st, "", "  "); err == nil {
				_ = safefile.WriteSecret(c.opts.StatusFile, append(b, '\n'))
			}
			return
		case <-t.C:
		}
	}
}

// ReadStatus reads a status file.
func ReadStatus(path string) (Status, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the user's own status file
	if err != nil {
		return Status{}, err
	}
	var s Status
	return s, json.Unmarshal(b, &s)
}
