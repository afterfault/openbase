// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/localdisplay"
	"github.com/afterfault/openbase/internal/version"
)

// The daemon owns the local browsers: one per profile, started on the first
// lease and closed a little after the last lease ends. Clients talk to it
// over a Unix socket in Dir, one JSON object per line each way. A lease lasts
// until the client releases it or its connection closes (the client exited
// or crashed). The daemon exits once no client has been connected for a
// while, or, after a client of a newer openbase asked it to retire, once its
// last lease ends (see hello.go).

// Request is a client's message to the daemon.
type Request struct {
	// Op is hello, lease, release, status, run, safe, retire, stop or cdp.
	// cdp turns the connection into a CDP connection to the profile's
	// running browser: after the reply, NUL-terminated CDP messages each
	// way.
	Op      string `json:"op"`
	Profile string `json:"profile,omitempty"`
	Headed  bool   `json:"headed,omitempty"`
	// Offscreen asks for a headed browser with its windows off the screen
	// (localdisplay.Offscreen). The on-screen browser (Window) ignores it.
	Offscreen bool `json:"offscreen,omitempty"`
	// Window asks for the profile's on-screen browser instead: a headed
	// one of its own (profile directory <profile>.window), which shows a
	// person a window to take over in (handoff) or to answer a consent page.
	Window bool `json:"window,omitempty"`
	// Consent leases the on-screen browser for a consent page: only when
	// no other on-screen window is open, and while it is, no other may
	// open or come to the front.
	Consent bool `json:"consent,omitempty"`
	// Token is what op cdp shows to reach the on-screen browser while a
	// consent page is open: the consent lease's own.
	Token string `json:"token,omitempty"`
	// Browser is the executable to start when the profile has no browser
	// running; the client finds it, so its settings (OPENBASE_CHROME) apply.
	Browser string `json:"browser,omitempty"`
	// Run is a browse command (openbase b) for op run.
	Run *RunRequest `json:"run,omitempty"`
	// Safe is a safe-action request for op safe.
	Safe *SafeRequest `json:"safe,omitempty"`
	// Hello is the client's, for op hello.
	Hello *Hello `json:"hello,omitempty"`
}

// SafeRequest is about the safe-action holds of a browser context
// (docs/safe-actions.md, docs/local-mode.md). Every browser context of a
// profile's browser is held as the person's policy says; Do is enable
// (claim the holds of Context in Profile's browser for Session, made
// stricter by Settings, never looser; the claim lasts until disable or
// until the connection closes), list (Hold's records, only those with
// Status when set), decide (Action: reject at once; approve only when the
// policy lets the client ask, and then the person decides on a page on
// the screen) or disable.
type SafeRequest struct {
	Do       string                   `json:"do"`
	Profile  string                   `json:"profile,omitempty"`
	Context  string                   `json:"context,omitempty"`
	Session  string                   `json:"session,omitempty"`
	Owner    string                   `json:"owner,omitempty"`
	Settings *contract.SafeActions    `json:"settings,omitempty"`
	Hold     string                   `json:"hold,omitempty"`
	Status   string                   `json:"status,omitempty"`
	Action   string                   `json:"action,omitempty"`
	Decision *contract.ActionDecision `json:"decision,omitempty"`
	// TestClick, from OPENBASE_TEST_CLICK, makes the confirmation page an
	// approve opens click its own Reject button ("reject"); nothing can
	// click Approve this way.
	TestClick string `json:"testClick,omitempty"`
}

// SafeReply answers a SafeRequest: the hold enable started, the records
// list found, or the action decide decided. Decided says the action had
// been decided already; Action is its record as it stands.
type SafeReply struct {
	Hold string `json:"hold,omitempty"`
	// Settings are the ones enable put in force: the person's policy, made
	// stricter by the request's. Notes say what of the request was not
	// applied, and why.
	Settings *contract.SafeActions `json:"settings,omitempty"`
	Notes    []string              `json:"notes,omitempty"`
	Actions  []contract.Action     `json:"actions,omitempty"`
	Action   *contract.Action      `json:"action,omitempty"`
	Decided  bool                  `json:"decided,omitempty"`
}

// RunRequest is a browse command (openbase b) for the daemon to run in the
// caller's own session: a browser context of its own that lasts between
// commands.
type RunRequest struct {
	// Session names the caller's session; Why says how it was chosen.
	Session string `json:"session"`
	Why     string `json:"why,omitempty"`
	// Anchor is a process whose exit ends the session (0: none).
	Anchor int `json:"anchor,omitempty"`
	// Args are the command and its arguments, paths made absolute.
	Args []string `json:"args"`
	// Script is the content of eval's file, read by the caller.
	Script string `json:"script,omitempty"`
	JSON   bool   `json:"json,omitempty"`
	// Profile, Headed, Offscreen and Browser start the session's browser,
	// as a lease does; BrowserError is why the caller found no browser.
	Profile      string `json:"profile,omitempty"`
	Headed       bool   `json:"headed,omitempty"`
	Offscreen    bool   `json:"offscreen,omitempty"`
	Browser      string `json:"browser,omitempty"`
	BrowserError string `json:"browserError,omitempty"`
	// Login names the saved login profile (openbase b --profile) the
	// session keeps its cookies and storage in; "" for none.
	Login string `json:"login,omitempty"`
	// TestClick, from OPENBASE_TEST_CLICK, makes a handoff, consent or
	// confirmation page click its own button: "done", "deny" or "reject".
	// It exists for tests and demonstrations; nothing can click Allow or
	// Approve this way.
	TestClick string `json:"testClick,omitempty"`
}

// RunReply is a browse command's result. The caller writes Files (images,
// PDFs) to their paths, so they belong to the caller.
type RunReply struct {
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
	Files  []File `json:"files,omitempty"`
}

// File is a file a browse command made.
type File struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// Reply is the daemon's answer.
type Reply struct {
	Error string `json:"error,omitempty"`
	// Lease: where to reach the browser's CDP (through this daemon's
	// socket; see CDPEndpoint).
	Endpoint string `json:"endpoint,omitempty"`
	Browser  string `json:"browser,omitempty"`
	Pid      int    `json:"pid,omitempty"`
	Headed   bool   `json:"headed,omitempty"`
	// Offscreen: the browser's windows are off the screen.
	Offscreen bool `json:"offscreen,omitempty"`
	// Started is set when this lease started the browser.
	Started bool `json:"started,omitempty"`
	// Note explains a lease that differs from the request (headed asked
	// of a browser already running headless).
	Note string `json:"note,omitempty"`
	// Status.
	Status *Status `json:"status,omitempty"`
	// Run: a browse command's result.
	Run *RunReply `json:"run,omitempty"`
	// Safe: a safe-action request's answer.
	Safe *SafeReply `json:"safe,omitempty"`
	// Hello: the daemon's answer to op hello.
	Hello *Hello `json:"hello,omitempty"`
}

// Status describes the daemon.
type Status struct {
	Pid      int        `json:"pid"`
	Socket   string     `json:"socket"`
	Clients  int        `json:"clients"`
	Browsers []Instance `json:"browsers"`
	// Version and Protocol are the daemon's; a daemon from before the
	// hello exchange sends neither.
	Version  string `json:"version,omitempty"`
	Protocol int    `json:"protocol,omitempty"`
	// Retiring: a newer openbase asked the daemon to hand over; it starts
	// no new sessions and exits when its last lease ends.
	Retiring bool `json:"retiring,omitempty"`
	// Attached are the connections that said hello or hold a lease.
	Attached []Attached `json:"attached,omitempty"`
}

// Attached is a client connected to the daemon.
type Attached struct {
	// Name, Pid, Version and Protocol are what the client said in its
	// hello; a client from before the hello exchange says nothing.
	Name     string `json:"name,omitempty"`
	Pid      int    `json:"pid,omitempty"`
	Version  string `json:"version,omitempty"`
	Protocol int    `json:"protocol,omitempty"`
	// Leases are the profiles it holds a lease on.
	Leases []string `json:"leases,omitempty"`
	// Self marks the connection that asked for the status.
	Self bool `json:"self,omitempty"`
}

// Instance is one profile's browser.
type Instance struct {
	Profile string    `json:"profile"`
	Browser string    `json:"browser"`
	Pid     int       `json:"pid"`
	Headed  bool      `json:"headed"`
	Leases  int       `json:"leases"`
	Since   time.Time `json:"since"`
}

// DaemonOptions configure RunDaemon.
type DaemonOptions struct {
	Dir string
	// Grace is how long a browser stays open after its last lease ends
	// (default 20 s), so a session that ends and starts again does not
	// wait for a new browser.
	Grace time.Duration
	// Idle is how long the daemon waits with no client before it exits
	// (default 60 s).
	Idle   time.Duration
	Logger *slog.Logger
	// Log receives the browsers' output (default discarded).
	Log io.Writer
	// Ready, when set, is called once the socket listens.
	Ready func()
	// Run serves browse commands (op run); nil: the daemon refuses them.
	Run func(ctx context.Context, r *RunRequest) *RunReply
	// Safe serves safe-action requests (op safe) of connection conn about
	// profile's browser. Left is called when a connection closes, to end
	// its holds. nil: the daemon refuses them.
	Safe func(ctx context.Context, conn int, profile string, r *SafeRequest) (*SafeReply, error)
	Left func(conn int)
	// Guard, when set, starts the safe-action interceptor of a profile's
	// browser (not of an on-screen one) as the daemon starts it, before any
	// client can reach it: every browser context of it is held as the
	// person's policy says (docs/local-mode.md). conn is a CDP connection
	// to the browser that is never cut off for falling behind; if it ends
	// while the browser runs, the daemon kills the browser before Chromium
	// can send what it held. kill kills the browser. stop is called after
	// the browser closed. An error stops the browser: nothing runs
	// unguarded.
	Guard func(ctx context.Context, profile string, conn net.Conn, kill func()) (stop func(), err error)

	// protocol is the protocol the daemon says it speaks (default
	// ProtocolVersion); tests set it to play an older or newer daemon.
	protocol int
}

// ErrDaemonRunning means another daemon already serves the socket.
var ErrDaemonRunning = errors.New("a local browser daemon is already running")

type daemon struct {
	o      DaemonOptions
	socket string
	stop   context.CancelFunc

	mu       sync.Mutex
	clients  int
	conns    int // numbers connections
	idle     *time.Timer
	browsers map[string]*instance
	// consent is the open consent page's lease, if any.
	consent *consentLease
	// peers are the open connections, by number.
	peers map[int]*peer
	// retiring: a client of a newer openbase asked the daemon to hand
	// over (op retire), or one asked it to stop. It takes no new lease
	// and exits when the last one ends.
	retiring bool
}

// peer is an open connection: its hello, once it said one, and the
// profiles it leases. leased is written by the connection's own goroutine
// with d.mu held.
type peer struct {
	hello  *Hello
	leased map[string]bool
}

// consentLease is an open consent page: its connection, on-screen browser
// and token.
type consentLease struct {
	conn    int
	profile string
	token   string
}

// windowSuffix marks a profile's on-screen browser; profile names cannot
// contain a dot, so it never names a profile of its own.
const windowSuffix = ".window"

type instance struct {
	profile string
	start   sync.Mutex // held while the browser starts
	// guarded by daemon.mu:
	chrome *Chrome
	leases int
	cdp    int // open CDP connections
	close  *time.Timer
	guard  func() // stops the browser's safe-action interceptor (DaemonOptions.Guard)
}

// closeBrowser closes the instance's browser, then its safe-action
// interceptor. d.mu is not held; in.start is.
func (d *daemon) closeBrowser(in *instance) {
	d.mu.Lock()
	c, stop := in.chrome, in.guard
	in.chrome, in.guard = nil, nil
	d.mu.Unlock()
	if c != nil {
		c.Close()
	}
	if stop != nil {
		stop()
	}
}

// guard starts the safe-action interceptor of a browser the daemon just
// started (DaemonOptions.Guard); nil without one, or for an on-screen
// browser, which a person drives.
func (d *daemon) guard(ctx context.Context, profile string, c *Chrome) (func(), error) {
	if d.o.Guard == nil || strings.HasSuffix(profile, windowSuffix) {
		return nil, nil
	}
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := c.mux.attachGuard(actx, c.kill)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("start the safe-action interceptor: %w", err)
	}
	ours, theirs := net.Pipe()
	go client.serve(bufio.NewReader(theirs), theirs, func() { _ = theirs.Close() })
	stop, err := d.o.Guard(ctx, profile, ours, c.kill)
	if err != nil {
		_ = ours.Close()
		return nil, err
	}
	return stop, nil
}

// RunDaemon serves the local browsers until ctx ends or no client has been
// connected for o.Idle. It closes every browser it started before it
// returns.
func RunDaemon(ctx context.Context, o DaemonOptions) error {
	if o.Grace <= 0 {
		o.Grace = 20 * time.Second
	}
	if o.Idle <= 0 {
		o.Idle = 60 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.protocol == 0 {
		o.protocol = ProtocolVersion
	}
	if err := ensureDir(o.Dir); err != nil {
		return err
	}
	sockets, err := socketPaths(o.Dir)
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: time.Second}
	for _, s := range sockets {
		if c, err := dialer.DialContext(ctx, "unix", s); err == nil {
			_ = c.Close()
			return ErrDaemonRunning
		}
	}
	socket := sockets[0]
	// Nothing answers: a socket file left by a daemon that crashed.
	_ = os.Remove(socket)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socket, err)
	}
	_ = os.Chmod(socket, 0o600)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	d := &daemon{o: o, socket: socket, stop: stop, browsers: map[string]*instance{}, peers: map[int]*peer{}}
	d.idle = time.AfterFunc(o.Idle, d.idleExit)
	o.Logger.Info("local browser daemon listening", "socket", socket, "pid", os.Getpid(), "version", version.Version, "protocol", o.protocol)
	if o.Ready != nil {
		o.Ready()
	}
	// The socket goes last: once ctx ends, connections close, then the
	// browsers, and only then the listener, which removes the socket. A
	// client of a newer openbase waits for the socket to go before it
	// starts a daemon of its own, so two daemons never run a browser on
	// the same profile directory.
	var (
		wg     sync.WaitGroup
		connMu sync.Mutex
		closed bool
	)
	wg.Go(func() { d.watch(ctx) })
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connMu.Lock()
			if closed {
				connMu.Unlock()
				_ = c.Close()
				continue
			}
			wg.Go(func() { d.serve(ctx, c) })
			connMu.Unlock()
		}
	}()
	select {
	case <-ctx.Done():
	case <-accepting: // the listener failed
	}
	stop()
	connMu.Lock()
	closed = true
	connMu.Unlock()
	served := make(chan struct{})
	go func() { wg.Wait(); close(served) }()
	select {
	case <-served:
	case <-time.After(serveEndWait):
		// A connection still writes to a browser that reads nothing any
		// more: only the browser's end frees it.
		d.mu.Lock()
		var stuck []*Chrome
		for _, in := range d.browsers {
			if in.chrome != nil {
				stuck = append(stuck, in.chrome)
			}
		}
		d.mu.Unlock()
		for _, c := range stuck {
			c.kill()
		}
		<-served
	}
	d.mu.Lock()
	all := d.browsers
	d.browsers = map[string]*instance{}
	d.mu.Unlock()
	for _, in := range all {
		in.start.Lock()
		d.closeBrowser(in)
		in.start.Unlock()
	}
	_ = ln.Close()
	<-accepting
	o.Logger.Info("local browser daemon stopped")
	return nil
}

// idleExit stops the daemon when still no client is connected.
func (d *daemon) idleExit() {
	d.mu.Lock()
	n := d.clients
	d.mu.Unlock()
	if n == 0 {
		d.o.Logger.Info("no local clients; the daemon exits")
		d.stop()
	}
}

func (d *daemon) serve(ctx context.Context, c net.Conn) {
	d.mu.Lock()
	d.clients++
	d.conns++
	conn := d.conns
	d.idle.Stop()
	leased := map[string]bool{}
	d.peers[conn] = &peer{leased: leased}
	d.mu.Unlock()
	defer func() {
		_ = c.Close()
		if d.o.Left != nil {
			d.o.Left(conn)
		}
		for p := range leased {
			d.release(p)
		}
		d.mu.Lock()
		if d.consent != nil && d.consent.conn == conn {
			d.consent = nil
		}
		delete(d.peers, conn)
		d.retireIfDoneLocked() // its leases may have been the last
		d.clients--
		if d.clients == 0 {
			d.idle.Reset(d.o.Idle)
		}
		d.mu.Unlock()
	}()
	stopClose := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stopClose()
	r := bufio.NewReader(c)
	enc := json.NewEncoder(c)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req Request
		var rep Reply
		if err := json.Unmarshal(line, &req); err != nil {
			rep.Error = "bad request: " + err.Error()
		} else if req.Op == "cdp" {
			d.serveCDP(ctx, c, r, enc, req)
			return
		} else {
			rep = d.handle(ctx, req, leased, conn)
		}
		if enc.Encode(rep) != nil {
			return
		}
		// A stop, or a retire, release or failed lease that leaves a
		// retiring daemon with no lease, ends it once the reply is out:
		// the connections close, then the browsers, then the socket
		// (RunDaemon).
		d.mu.Lock()
		if req.Op == "stop" && rep.Error == "" {
			d.stop()
		} else {
			d.retireIfDoneLocked()
		}
		d.mu.Unlock()
	}
}

func (d *daemon) handle(ctx context.Context, req Request, leased map[string]bool, conn int) Reply {
	switch req.Op {
	case "status":
		d.mu.Lock()
		defer d.mu.Unlock()
		return Reply{Status: d.statusLocked(conn)}
	case "hello":
		if req.Hello == nil {
			return Reply{Error: "hello: the request has no hello"}
		}
		h := Hello{Protocol: req.Hello.Protocol, Version: clean(req.Hello.Version, 40), Name: clean(req.Hello.Name, 160), Pid: req.Hello.Pid}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.peers[conn].hello = &h
		return Reply{Hello: &Hello{Protocol: d.o.protocol, Version: version.Version, Name: "openbase browser daemon", Pid: os.Getpid(), Retiring: d.retiring}}
	case "retire":
		d.mu.Lock()
		defer d.mu.Unlock()
		p := d.peers[conn]
		if p.hello == nil || p.hello.Protocol <= d.o.protocol {
			// An older client never retires a newer daemon, nor one
			// client another of the same openbase.
			return Reply{Error: fmt.Sprintf("only a client of a newer openbase can retire this daemon (protocol %d)", d.o.protocol)}
		}
		if !d.retiring {
			d.retiring = true
			d.o.Logger.Info("a newer openbase asked the daemon to hand over: it starts no new sessions and exits when its last lease ends", "by", p.hello.Name, "version", p.hello.Version, "protocol", p.hello.Protocol, "leases", d.leasesLocked())
		}
		// With no lease left it exits once the reply is out (serve).
		return Reply{Status: d.statusLocked(conn)}
	case "stop":
		d.mu.Lock()
		defer d.mu.Unlock()
		d.retiring = true
		who := "a client from an older openbase"
		if p := d.peers[conn]; p.hello != nil {
			who = p.hello.Name
		}
		d.o.Logger.Info("asked to stop; closing every session", "by", who, "leases", d.leasesLocked())
		return Reply{Status: d.statusLocked(conn)}
	case "safe":
		if d.o.Safe == nil || req.Safe == nil {
			return Reply{Error: "this daemon does not hold safe actions"}
		}
		p := req.Safe.Profile
		if p == "" {
			p = DefaultProfile
		}
		if err := ValidProfile(p); err != nil {
			return Reply{Error: err.Error()}
		}
		rep, err := d.o.Safe(ctx, conn, p, req.Safe)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		return Reply{Safe: rep}
	case "run":
		if d.o.Run == nil || req.Run == nil {
			return Reply{Error: "this daemon does not run browse commands"}
		}
		return Reply{Run: d.o.Run(ctx, req.Run)}
	case "release":
		if req.Profile == "" {
			req.Profile = DefaultProfile
		}
		if req.Window {
			req.Profile += windowSuffix
		}
		if leased[req.Profile] {
			d.mu.Lock()
			delete(leased, req.Profile)
			if d.consent != nil && d.consent.conn == conn && d.consent.profile == req.Profile {
				d.consent = nil
			}
			d.mu.Unlock()
			d.release(req.Profile)
		}
		return Reply{}
	case "lease":
		if req.Profile == "" {
			req.Profile = DefaultProfile
		}
		if err := ValidProfile(req.Profile); err != nil {
			return Reply{Error: err.Error()}
		}
		if req.Window {
			req.Profile += windowSuffix
		}
		leaseDisplay(&req)
		token, err := d.windowGate(req, leased, conn)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		rep, err := d.lease(ctx, req, !leased[req.Profile])
		if err != nil {
			if token != "" {
				d.mu.Lock()
				d.consent = nil
				d.mu.Unlock()
			}
			return Reply{Error: err.Error()}
		}
		d.mu.Lock()
		leased[req.Profile] = true
		d.mu.Unlock()
		rep.Endpoint = CDPEndpoint(d.socket, req.Profile, token)
		return rep
	}
	return Reply{Error: "unknown op " + req.Op}
}

// leaseAnswerWait is how long a running browser has to answer before a new
// session gets a fresh one instead. watchEvery is how often the daemon asks
// the browsers in use whether they still answer, and watchAnswerWait how long
// each has; one that says nothing twice in a row is killed. Variables for
// tests.
var (
	leaseAnswerWait = 15 * time.Second
	watchEvery      = 20 * time.Second
	watchAnswerWait = 15 * time.Second
	// serveEndWait is how long a stopping daemon gives its connections to
	// end before it kills the browsers they may be waiting on.
	serveEndWait = 10 * time.Second
)

// usable asks a running browser whether it answers before a new session gets
// it. One that others use must be silent twice, as for watch: they lose their
// tabs. The on-screen browser is not judged while a person may be using it.
func (d *daemon) usable(ctx context.Context, in *instance, c *Chrome, counted bool) bool {
	d.mu.Lock()
	others := in.cdp > 0 || in.leases > 1 || in.leases == 1 && !counted
	d.mu.Unlock()
	if others && strings.HasSuffix(in.profile, windowSuffix) {
		return true
	}
	return c.responds(ctx, leaseAnswerWait) || others && c.responds(ctx, leaseAnswerWait)
}

// watch kills browsers that stop answering while sessions use them, until ctx
// ends. Their clients' connections close, so a call that waits on one fails
// at once instead of hanging, and the next call starts a new browser. The
// on-screen browser is left alone: a person is using it.
func (d *daemon) watch(ctx context.Context) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var wg sync.WaitGroup
		d.mu.Lock()
		for name, in := range d.browsers {
			c := in.chrome
			if c == nil || in.leases == 0 && in.cdp == 0 || strings.HasSuffix(name, windowSuffix) {
				continue
			}
			wg.Go(func() {
				if !c.answers() || c.responds(ctx, watchAnswerWait) || c.responds(ctx, watchAnswerWait) || ctx.Err() != nil {
					return
				}
				d.o.Logger.Warn("local browser stopped answering; killing it", "profile", name, "pid", c.Pid)
				c.kill()
			})
		}
		d.mu.Unlock()
		wg.Wait()
	}
}

// lease returns the profile's browser, starting it when it is not running
// (first use, or it exited or crashed). count adds a lease: false when the
// client holds one already and asks again after its connection to the
// browser closed.
func (d *daemon) lease(ctx context.Context, req Request, count bool) (Reply, error) {
	d.mu.Lock()
	if count && d.retiring {
		d.mu.Unlock()
		return Reply{}, errRetiring
	}
	in := d.browsers[req.Profile]
	if in == nil {
		in = &instance{profile: req.Profile}
		d.browsers[req.Profile] = in
	}
	if count {
		in.leases++
	}
	if in.close != nil {
		in.close.Stop()
		in.close = nil
	}
	d.mu.Unlock()
	in.start.Lock()
	defer in.start.Unlock()
	d.mu.Lock()
	c := in.chrome
	d.mu.Unlock()
	if c != nil && c.answers() && !d.usable(ctx, in, c, count) {
		d.o.Logger.Warn("local browser stopped answering; killing it", "profile", req.Profile, "pid", c.Pid)
		c.kill()
	}
	started := false
	if c == nil || !c.answers() {
		if req.Browser == "" {
			d.undo(in, count)
			return Reply{}, errors.New("no browser to start: the client sends the one it found")
		}
		if c != nil {
			d.o.Logger.Warn("local browser exited; starting it again", "profile", req.Profile, "pid", c.Pid)
			d.closeBrowser(in)
		}
		var err error
		c, err = Launch(ctx, req.Browser, req.Profile, ProfileDir(d.o.Dir, req.Profile), req.Headed, req.Offscreen, d.o.Log)
		if err != nil {
			d.undo(in, count)
			return Reply{}, err
		}
		// The interceptor is in place before any client reaches the
		// browser; without it the browser does not run.
		stop, err := d.guard(ctx, req.Profile, c)
		if err != nil {
			c.kill()
			d.undo(in, count)
			return Reply{}, err
		}
		d.mu.Lock()
		in.guard = stop
		d.mu.Unlock()
		started = true
		d.o.Logger.Info("started local browser", "profile", req.Profile, "browser", c.Path, "pid", c.Pid, "headed", c.Headed, "offscreen", c.Offscreen)
		d.mu.Lock()
		in.chrome = c
		d.mu.Unlock()
	}
	rep := Reply{Browser: c.Path, Pid: c.Pid, Headed: c.Headed, Offscreen: c.Offscreen, Started: started}
	if want, have := displayMode(req.Headed, req.Offscreen), displayMode(c.Headed, c.Offscreen); want != have {
		rep.Note = fmt.Sprintf("profile %s's browser already runs %s for another session, so this one is %s too; use another profile (OPENBASE_LOCAL_PROFILE) for a %s one", req.Profile, have, have, want)
	}
	return rep, nil
}

// undo takes back a lease that failed.
func (d *daemon) undo(in *instance, count bool) {
	if count {
		d.release(in.profile)
	}
}

// release ends one lease of a profile; the browser closes after o.Grace
// with none.
func (d *daemon) release(profile string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	in := d.browsers[profile]
	if in == nil || in.leases == 0 {
		return
	}
	in.leases--
	if in.leases > 0 {
		return
	}
	if d.retiring && d.leasesLocked() == 0 {
		// The daemon exits once the reply to this release is out
		// (serve), and closes the browser then.
		return
	}
	in.close = time.AfterFunc(d.o.Grace, func() {
		in.start.Lock()
		defer in.start.Unlock()
		d.mu.Lock()
		if in.leases > 0 || in.chrome == nil {
			d.mu.Unlock()
			return
		}
		pid := in.chrome.Pid
		d.mu.Unlock()
		d.o.Logger.Info("no session uses the local browser; closing it", "profile", profile, "pid", pid)
		d.closeBrowser(in)
	})
}

// statusLocked describes the daemon to connection conn. d.mu is held.
func (d *daemon) statusLocked(conn int) *Status {
	st := &Status{Pid: os.Getpid(), Socket: d.socket, Clients: d.clients, Browsers: []Instance{}, Version: version.Version, Protocol: d.o.protocol, Retiring: d.retiring}
	for _, in := range d.browsers {
		if in.chrome != nil && in.chrome.answers() {
			st.Browsers = append(st.Browsers, Instance{Profile: in.profile, Browser: in.chrome.Path, Pid: in.chrome.Pid, Headed: in.chrome.Headed, Leases: in.leases, Since: in.chrome.Started})
		}
	}
	for id, p := range d.peers {
		if p.hello == nil && len(p.leased) == 0 {
			continue // a CDP connection, or a client that only asks
		}
		a := Attached{Self: id == conn, Leases: []string{}}
		if p.hello != nil {
			a.Name, a.Pid, a.Version, a.Protocol = p.hello.Name, p.hello.Pid, p.hello.Version, p.hello.Protocol
		}
		for profile := range p.leased {
			a.Leases = append(a.Leases, profile)
		}
		slices.Sort(a.Leases)
		st.Attached = append(st.Attached, a)
	}
	slices.SortFunc(st.Attached, func(a, b Attached) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return a.Pid - b.Pid
	})
	return st
}

// errRetiring refuses a new lease while the daemon hands over.
var errRetiring = errors.New("this local browser daemon is handing over to a newer openbase and starts no new sessions; it exits when its last session ends, and the next session starts on the newer openbase")

// leasesLocked counts the leases held and being taken. d.mu is held.
func (d *daemon) leasesLocked() int {
	n := 0
	for _, in := range d.browsers {
		n += in.leases
	}
	return n
}

// retireIfDoneLocked stops a retiring daemon that has no lease left: its
// connections close, then its browsers, then its socket. d.mu is held.
func (d *daemon) retireIfDoneLocked() {
	if !d.retiring || d.leasesLocked() > 0 {
		return
	}
	d.o.Logger.Info("the last session ended; the daemon hands over and exits")
	d.stop()
}

// windowGate keeps a consent page alone on the screen. A consent lease is
// refused while any on-screen window is open, and takes a token only its
// own CDP connection shows; while it lasts, no other on-screen window
// opens. It returns the consent lease's token.
func (d *daemon) windowGate(req Request, leased map[string]bool, conn int) (string, error) {
	if !req.Window && !req.Consent {
		return "", nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.consent != nil {
		return "", errors.New("a consent page is open on the screen: answer it first")
	}
	if !req.Consent {
		return "", nil
	}
	if !req.Window {
		return "", errors.New("a consent page needs the on-screen browser")
	}
	for name, in := range d.browsers {
		if strings.HasSuffix(name, windowSuffix) && (in.leases > 0 || in.cdp > 0) || leased[name] && strings.HasSuffix(name, windowSuffix) {
			return "", errors.New("another OpenBase window is open on the screen (a handoff): finish or close it first, then ask again")
		}
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	d.consent = &consentLease{conn: conn, profile: req.Profile, token: hex.EncodeToString(b)}
	return d.consent.token, nil
}

// raising are the commands that bring a window to the front or move it;
// while a consent page is open, only its own connection may send them.
var raising = map[string]bool{"Page.bringToFront": true, "Target.activateTarget": true, "Browser.setWindowBounds": true}

// serveCDP turns c into a CDP connection to a profile's running browser.
func (d *daemon) serveCDP(ctx context.Context, c net.Conn, r *bufio.Reader, enc *json.Encoder, req Request) {
	if req.Profile == "" {
		req.Profile = DefaultProfile
	}
	refuse := func(msg string) { _ = enc.Encode(Reply{Error: msg}) }
	if err := ValidProfile(req.Profile); err != nil {
		refuse(err.Error())
		return
	}
	if req.Window {
		req.Profile += windowSuffix
	}
	d.mu.Lock()
	in := d.browsers[req.Profile]
	var chrome *Chrome
	if in != nil {
		chrome = in.chrome
	}
	mine := d.consent != nil && req.Token != "" && req.Token == d.consent.token && d.consent.profile == req.Profile
	if d.consent != nil && req.Window && !mine {
		d.mu.Unlock()
		refuse("a consent page is open on the screen: answer it first")
		return
	}
	if chrome == nil || !chrome.answers() {
		d.mu.Unlock()
		refuse("profile " + req.Profile + " has no browser running: lease it first")
		return
	}
	in.cdp++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		in.cdp--
		d.mu.Unlock()
	}()
	gate := func(method string) error {
		if !raising[method] || mine {
			return nil
		}
		d.mu.Lock()
		open := d.consent != nil
		d.mu.Unlock()
		if open {
			return errors.New("a consent page is open on the screen: no other window may come to the front")
		}
		return nil
	}
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := chrome.mux.attach(actx, gate)
	cancel()
	if err != nil {
		refuse("connect to the browser: " + err.Error())
		return
	}
	if enc.Encode(Reply{}) != nil {
		client.close()
		return
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-client.gone:
		}
		_ = c.Close()
	}()
	client.serve(r, c, func() { _ = c.Close() })
}

// cdpScheme starts the endpoints CDPEndpoint makes.
const cdpScheme = "openbase-local:"

// CDPEndpoint names a profile's browser as reached through the daemon's
// socket (profile includes the on-screen suffix); token is a consent
// lease's, or "".
func CDPEndpoint(socket, profile, token string) string {
	q := url.Values{"profile": {profile}}
	if token != "" {
		q.Set("token", token)
	}
	return cdpScheme + socket + "#" + q.Encode()
}

// IsCDPEndpoint reports whether endpoint is one CDPEndpoint made.
func IsCDPEndpoint(endpoint string) bool { return strings.HasPrefix(endpoint, cdpScheme) }

// DialCDP connects to the browser a CDPEndpoint names. The connection
// carries NUL-terminated CDP messages each way.
func DialCDP(ctx context.Context, endpoint string) (net.Conn, error) {
	rest, ok := strings.CutPrefix(endpoint, cdpScheme)
	i := strings.LastIndex(rest, "#")
	if !ok || i < 0 {
		return nil, fmt.Errorf("not a local browser endpoint: %q", endpoint)
	}
	q, err := url.ParseQuery(rest[i+1:])
	if err != nil {
		return nil, err
	}
	req := Request{Op: "cdp", Profile: q.Get("profile"), Token: q.Get("token")}
	if p, ok := strings.CutSuffix(req.Profile, windowSuffix); ok {
		req.Profile, req.Window = p, true
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "unix", rest[:i])
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	} else {
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	}
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		_ = c.Close()
		return nil, err
	}
	// Read the single JSON reply line; any bytes buffered past '\n' belong to
	// the NUL-terminated CDP stream and are served through bufferedConn.
	br := bufio.NewReaderSize(c, 4096)
	var line []byte
	for {
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) > 64<<10 {
			_ = c.Close()
			return nil, errors.New("the local browser daemon sent a reply too long")
		}
		line = append(line, part...)
		if err == nil {
			line = line[:len(line)-1]
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			_ = c.Close()
			return nil, err
		}
	}
	_ = c.SetDeadline(time.Time{})
	var rep Reply
	if err := json.Unmarshal(line, &rep); err != nil {
		_ = c.Close()
		return nil, err
	}
	if rep.Error != "" {
		_ = c.Close()
		return nil, errors.New(rep.Error)
	}
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: c, r: br}, nil
	}
	return c, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	if b.r != nil {
		if b.r.Buffered() > 0 {
			return b.r.Read(p)
		}
		b.r = nil
	}
	return b.Conn.Read(p)
}

// displayMode names how a browser shows itself, for notes.
func displayMode(headed, offscreen bool) string {
	switch {
	case offscreen:
		return localdisplay.Offscreen.String()
	case headed:
		return localdisplay.Headed.String()
	}
	return localdisplay.Headless.String()
}

// leaseDisplay settles how a lease's browser shows itself. A person takes
// over in the on-screen browser (Window), so it is headed and never off the
// screen, whatever else the request asks; an off-screen browser is headed.
func leaseDisplay(req *Request) {
	if req.Window {
		req.Headed, req.Offscreen = true, false
	}
	if req.Offscreen {
		req.Headed = true
	}
}
