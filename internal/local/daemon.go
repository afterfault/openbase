// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"
)

// The daemon owns the local browsers: one per profile, started on the first
// lease and closed a little after the last lease ends. Clients talk to it
// over a Unix socket in Dir, one JSON object per line each way. A lease lasts
// until the client releases it or its connection closes (the client exited
// or crashed). The daemon exits once no client has been connected for a
// while.

// Request is a client's message to the daemon.
type Request struct {
	// Op is lease, release, status or run.
	Op      string `json:"op"`
	Profile string `json:"profile,omitempty"`
	Headed  bool   `json:"headed,omitempty"`
	// Window asks for the profile's on-screen browser instead: a headed
	// one of its own (profile directory <profile>.window), which shows a
	// person a window to take over in (handoff) or to answer a consent page.
	Window bool `json:"window,omitempty"`
	// Browser is the executable to start when the profile has no browser
	// running; the client finds it, so its settings (OPENBASE_CHROME) apply.
	Browser string `json:"browser,omitempty"`
	// Run is a browse command (openbase b) for op run.
	Run *RunRequest `json:"run,omitempty"`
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
	// Profile, Headed and Browser start the session's browser, as a lease
	// does; BrowserError is why the caller found no browser.
	Profile      string `json:"profile,omitempty"`
	Headed       bool   `json:"headed,omitempty"`
	Browser      string `json:"browser,omitempty"`
	BrowserError string `json:"browserError,omitempty"`
	// Login names the saved login profile (openbase b --profile) the
	// session keeps its cookies and storage in; "" for none.
	Login string `json:"login,omitempty"`
	// TestClick, from OPENBASE_TEST_CLICK, makes a handoff or consent page
	// click its own button: "done" or "deny". It exists for tests and
	// demonstrations; nothing can click Allow this way.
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
	// Lease: the browser's CDP endpoint, on loopback.
	Endpoint string `json:"endpoint,omitempty"`
	Browser  string `json:"browser,omitempty"`
	Pid      int    `json:"pid,omitempty"`
	Headed   bool   `json:"headed,omitempty"`
	// Started is set when this lease started the browser.
	Started bool `json:"started,omitempty"`
	// Note explains a lease that differs from the request (headed asked
	// of a browser already running headless).
	Note string `json:"note,omitempty"`
	// Status.
	Status *Status `json:"status,omitempty"`
	// Run: a browse command's result.
	Run *RunReply `json:"run,omitempty"`
}

// Status describes the daemon.
type Status struct {
	Pid      int        `json:"pid"`
	Socket   string     `json:"socket"`
	Clients  int        `json:"clients"`
	Browsers []Instance `json:"browsers"`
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
}

// ErrDaemonRunning means another daemon already serves the socket.
var ErrDaemonRunning = errors.New("a local browser daemon is already running")

type daemon struct {
	o      DaemonOptions
	socket string
	stop   context.CancelFunc

	mu       sync.Mutex
	clients  int
	idle     *time.Timer
	browsers map[string]*instance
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
	close  *time.Timer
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
	if err := ensureDir(o.Dir); err != nil {
		return err
	}
	socket := SocketPath(o.Dir)
	dialer := net.Dialer{Timeout: time.Second}
	if c, err := dialer.DialContext(ctx, "unix", socket); err == nil {
		_ = c.Close()
		return ErrDaemonRunning
	}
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
	d := &daemon{o: o, socket: socket, stop: stop, browsers: map[string]*instance{}}
	d.idle = time.AfterFunc(o.Idle, d.idleExit)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	o.Logger.Info("local browser daemon listening", "socket", socket, "pid", os.Getpid())
	if o.Ready != nil {
		o.Ready()
	}
	var wg sync.WaitGroup
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		wg.Go(func() { d.serve(ctx, c) })
	}
	stop()
	wg.Wait()
	d.mu.Lock()
	all := d.browsers
	d.browsers = map[string]*instance{}
	d.mu.Unlock()
	for _, in := range all {
		in.start.Lock()
		d.mu.Lock()
		c := in.chrome
		in.chrome = nil
		d.mu.Unlock()
		in.start.Unlock()
		if c != nil {
			c.Close()
		}
	}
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
	d.idle.Stop()
	d.mu.Unlock()
	leased := map[string]bool{}
	defer func() {
		_ = c.Close()
		for p := range leased {
			d.release(p)
		}
		d.mu.Lock()
		d.clients--
		if d.clients == 0 {
			d.idle.Reset(d.o.Idle)
		}
		d.mu.Unlock()
	}()
	go func() {
		<-ctx.Done()
		_ = c.Close()
	}()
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
		} else {
			rep = d.handle(ctx, req, leased)
		}
		if enc.Encode(rep) != nil {
			return
		}
	}
}

func (d *daemon) handle(ctx context.Context, req Request, leased map[string]bool) Reply {
	switch req.Op {
	case "status":
		return Reply{Status: d.status()}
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
			delete(leased, req.Profile)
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
			req.Headed = true
		}
		rep, err := d.lease(ctx, req, !leased[req.Profile])
		if err != nil {
			return Reply{Error: err.Error()}
		}
		leased[req.Profile] = true
		return rep
	}
	return Reply{Error: "unknown op " + req.Op}
}

// lease returns the profile's browser, starting it when it is not running
// (first use, or it exited or crashed). count adds a lease: false when the
// client holds one already and asks again after its connection to the
// browser closed.
func (d *daemon) lease(ctx context.Context, req Request, count bool) (Reply, error) {
	d.mu.Lock()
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
	started := false
	if c == nil || !c.Alive() {
		if req.Browser == "" {
			d.undo(in, count)
			return Reply{}, errors.New("no browser to start: the client sends the one it found")
		}
		if c != nil {
			d.o.Logger.Warn("local browser exited; starting it again", "profile", req.Profile, "pid", c.Pid)
		}
		var err error
		c, err = Launch(ctx, req.Browser, req.Profile, ProfileDir(d.o.Dir, req.Profile), req.Headed, d.o.Log)
		if err != nil {
			d.undo(in, count)
			return Reply{}, err
		}
		started = true
		d.o.Logger.Info("started local browser", "profile", req.Profile, "browser", c.Path, "pid", c.Pid, "headed", c.Headed)
		d.mu.Lock()
		in.chrome = c
		d.mu.Unlock()
	}
	rep := Reply{Endpoint: c.Endpoint, Browser: c.Path, Pid: c.Pid, Headed: c.Headed, Started: started}
	if req.Headed != c.Headed {
		mode := "headless"
		if c.Headed {
			mode = "headed"
		}
		rep.Note = fmt.Sprintf("profile %s's browser already runs %s for another session, so this one is %s too; use another profile (OPENBASE_LOCAL_PROFILE) for a %s one", req.Profile, mode, mode, map[bool]string{true: "headed", false: "headless"}[req.Headed])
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
	in.close = time.AfterFunc(d.o.Grace, func() {
		in.start.Lock()
		defer in.start.Unlock()
		d.mu.Lock()
		if in.leases > 0 || in.chrome == nil {
			d.mu.Unlock()
			return
		}
		c := in.chrome
		in.chrome = nil
		d.mu.Unlock()
		d.o.Logger.Info("no session uses the local browser; closing it", "profile", profile, "pid", c.Pid)
		c.Close()
	})
}

func (d *daemon) status() *Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := &Status{Pid: os.Getpid(), Socket: d.socket, Clients: d.clients, Browsers: []Instance{}}
	for _, in := range d.browsers {
		if in.chrome != nil && in.chrome.Alive() {
			st.Browsers = append(st.Browsers, Instance{Profile: in.profile, Browser: in.chrome.Path, Pid: in.chrome.Pid, Headed: in.chrome.Headed, Leases: in.leases, Since: in.chrome.Started})
		}
	}
	return st
}
