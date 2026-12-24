// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// Client is a connection to the daemon. Its leases end when it closes, or
// when the process holding it exits.
type Client struct {
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
	// daemon is what the daemon said in its hello (hello.go).
	daemon Hello
}

// ClientOptions configure Dial.
type ClientOptions struct {
	Dir string
	// Spawn starts the daemon when none answers; default: this executable
	// with "browser daemon", detached so it outlives this process. Nil
	// with NoSpawn set: never start one.
	Spawn   func(dir string) error
	NoSpawn bool
	// Name says who this client is, in openbase browser status and in
	// what a newer openbase says while it waits for this client's
	// sessions to end; default: this program, its pid and the program
	// that started it.
	Name string
	// Progress, when set, hears once what Dial waits for while a daemon
	// of an older openbase hands over (at most 15 seconds).
	Progress func(msg string)
}

// spawnWait bounds how long Dial waits for a daemon it started.
var spawnWait = 10 * time.Second

// Dial connects to the daemon, starting it when none runs. A daemon of an
// older openbase is asked to hand over first (hello.go); with NoSpawn set,
// Dial connects to whichever daemon runs.
func Dial(ctx context.Context, o ClientOptions) (*Client, error) {
	sockets, err := socketPaths(o.Dir)
	if err != nil {
		return nil, err
	}
	if c, err := dialAny(ctx, sockets); err == nil {
		got, err := c.greet(ctx, o, sockets, true)
		if got != nil || err != nil {
			return got, err
		}
		// It handed over and is gone: start one.
	}
	if o.NoSpawn {
		return nil, errNoDaemon
	}
	spawn := o.Spawn
	if spawn == nil {
		spawn = SpawnDaemon
	}
	// Clients that start together (several agent sessions opening at once)
	// start one daemon: the one that takes the spawn lock starts it, the
	// others wait for its socket.
	if release, ok := spawnLock(o.Dir); ok {
		defer release()
		if c, err := dialAny(ctx, sockets); err == nil {
			return c.started(ctx, o, sockets) // started while this client took the lock
		}
		if err := spawn(o.Dir); err != nil {
			return nil, fmt.Errorf("start the local browser daemon: %w", err)
		}
	}
	deadline := time.Now().Add(spawnWait)
	var last error
	wait := 10 * time.Millisecond
	for time.Now().Before(deadline) {
		c, err := dialAny(ctx, sockets)
		if err == nil {
			return c.started(ctx, o, sockets)
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 100*time.Millisecond)
	}
	return nil, fmt.Errorf("the local browser daemon did not answer on %s within %s (%w); its log is %s", sockets[0], spawnWait, last, lastLog(o.Dir))
}

// started greets a daemon that has just started.
func (c *Client) started(ctx context.Context, o ClientOptions, sockets []string) (*Client, error) {
	got, err := c.greet(ctx, o, sockets, false)
	if got == nil && err == nil {
		err = errors.New("the local browser daemon that just started went away again; its log is " + lastLog(o.Dir))
	}
	return got, err
}

// dialAny connects to the daemon on the first of sockets that answers.
func dialAny(ctx context.Context, sockets []string) (*Client, error) {
	var first error
	for _, s := range sockets {
		c, err := dialSocket(ctx, s)
		if err == nil {
			return c, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

func dialSocket(ctx context.Context, socket string) (*Client, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	return &Client{conn: c, r: bufio.NewReader(c)}, nil
}

// SpawnDaemon starts "<this executable> browser daemon" detached from this
// process, with its output in dir/daemon.log.
func SpawnDaemon(dir string) error {
	if err := ensureDir(dir); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "daemon.log")
	log, err := daemonLog(logPath)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	start := func(detach bool) error {
		prog, err := safeexec.Abs(exe) // this executable
		if err != nil {
			return err
		}
		// The daemon outlives this client: no context ends it.
		cmd := prog.Command(context.Background(), "browser", "daemon")
		cmd.Env = append(os.Environ(), "OPENBASE_LOCAL_DIR="+dir)
		cmd.Stdout, cmd.Stderr = log, log
		cmd.Dir = dir
		detached(cmd, detach)
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
	// Leaving the parent's job (Windows) lets the daemon outlive an MCP
	// client that kills its whole process tree; not every job allows it.
	if err := start(true); err != nil {
		return start(false)
	}
	return nil
}

// daemonLog creates a new daemon's log; the one before is kept as .old.
// Windows cannot rename a file that is still open, and a browser helper that
// outlived the last daemon keeps its log open: the new daemon then logs to a
// file named after the time, rather than not start.
func daemonLog(path string) (*os.File, error) {
	base := strings.TrimSuffix(path, ".log")
	// Such logs from before go once nothing holds them.
	if old, err := filepath.Glob(base + "-*.log"); err == nil {
		for _, p := range old {
			_ = os.Remove(p)
		}
	}
	_ = os.Rename(path, path+".old")
	f, err := safefile.CreateFile(path, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return safefile.CreateFile(base+time.Now().UTC().Format("-20060102-150405.000")+".log", 0o600)
	}
	return f, err
}

// lastLog is the log of the daemon that started last (daemonLog).
func lastLog(dir string) string {
	path := filepath.Join(dir, "daemon.log")
	newest, _ := os.Stat(path)
	others, _ := filepath.Glob(filepath.Join(dir, "daemon-*.log"))
	for _, p := range others {
		if st, err := os.Stat(p); err == nil && (newest == nil || st.ModTime().After(newest.ModTime())) {
			path, newest = p, st
		}
	}
	return path
}

// do sends one request and reads its reply.
func (c *Client) do(ctx context.Context, req Request) (Reply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return Reply{}, errors.New("the connection to the local browser daemon is closed")
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2*leaseAnswerWait + startWait + 15*time.Second)
	}
	conn := c.conn // lost clears c.conn
	_ = conn.SetDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	b, _ := json.Marshal(req)
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		return Reply{}, c.lost(err)
	}
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		return Reply{}, c.lost(err)
	}
	var rep Reply
	if err := json.Unmarshal(line, &rep); err != nil {
		return Reply{}, err
	}
	if rep.Error != "" {
		return rep, errors.New(rep.Error)
	}
	return rep, nil
}

// lost closes a connection that failed, so the next Dial starts over.
func (c *Client) lost(err error) error {
	_ = c.conn.Close()
	c.conn = nil
	return fmt.Errorf("the local browser daemon connection closed: %w", err)
}

// Alive reports whether the connection to the daemon is still open.
func (c *Client) Alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Lease returns a running browser for the profile (starting it if needed)
// and holds it until Release or Close. Asking again for a profile the
// client holds does not add a lease; it restarts a browser that exited.
func (c *Client) Lease(ctx context.Context, profile string, headed bool, browserPath string) (Reply, error) {
	return c.LeaseOffscreen(ctx, profile, headed, false, browserPath)
}

// LeaseOffscreen is Lease that can ask for a headed browser with its
// windows off the screen (localdisplay.Offscreen).
func (c *Client) LeaseOffscreen(ctx context.Context, profile string, headed, offscreen bool, browserPath string) (Reply, error) {
	return c.do(ctx, Request{Op: "lease", Profile: profile, Headed: headed || offscreen, Offscreen: offscreen, Browser: browserPath})
}

// LeaseWindow returns the profile's on-screen browser: headed, with a
// profile directory of its own, so a person can see and use its windows.
func (c *Client) LeaseWindow(ctx context.Context, profile, browserPath string) (Reply, error) {
	return c.do(ctx, Request{Op: "lease", Profile: profile, Window: true, Browser: browserPath})
}

// LeaseConsentWindow leases the on-screen browser for a consent page. The
// daemon refuses it while another on-screen window is open, and refuses any
// other on-screen window while it lasts.
func (c *Client) LeaseConsentWindow(ctx context.Context, profile, browserPath string) (Reply, error) {
	return c.do(ctx, Request{Op: "lease", Profile: profile, Window: true, Consent: true, Browser: browserPath})
}

// ReleaseWindow ends the client's lease on the profile's on-screen browser.
func (c *Client) ReleaseWindow(ctx context.Context, profile string) error {
	_, err := c.do(ctx, Request{Op: "release", Profile: profile, Window: true})
	return err
}

// Release ends the client's lease on a profile.
func (c *Client) Release(ctx context.Context, profile string) error {
	_, err := c.do(ctx, Request{Op: "release", Profile: profile})
	return err
}

// Status describes the daemon and its browsers.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	rep, err := c.do(ctx, Request{Op: "status"})
	if err != nil {
		return nil, err
	}
	return rep.Status, nil
}

// Run sends a browse command to the daemon and waits for its result.
func (c *Client) Run(ctx context.Context, r *RunRequest) (*RunReply, error) {
	rep, err := c.do(ctx, Request{Op: "run", Run: r})
	if err != nil {
		return nil, err
	}
	if rep.Run == nil {
		return nil, errors.New("the local browser daemon sent no result")
	}
	return rep.Run, nil
}

// Safe sends a safe-action request to the daemon (see SafeRequest).
func (c *Client) Safe(ctx context.Context, r *SafeRequest) (*SafeReply, error) {
	rep, err := c.do(ctx, Request{Op: "safe", Safe: r})
	if err != nil {
		if strings.Contains(err.Error(), "unknown op") || strings.Contains(err.Error(), "does not hold safe actions") {
			return nil, errors.New("the local browser daemon running now is from an older openbase and cannot hold safe actions: restart the apps that run openbase mcp with the older openbase, or run openbase browser stop to end it, then start the session again (it also exits by itself a minute after its last client leaves)")
		}
		return nil, err
	}
	if rep.Safe == nil {
		return nil, errors.New("the local browser daemon sent no safe-action answer")
	}
	return rep.Safe, nil
}

// Close ends the connection and with it the client's leases.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

// spawnLockStale is when a spawn lock is taken to be left by a client that
// died while starting the daemon.
const spawnLockStale = 30 * time.Second

// spawnLock takes dir/spawn.lock, which marks a client starting the daemon.
// It reports false while another client holds it.
func spawnLock(dir string) (release func(), ok bool) {
	if err := ensureDir(dir); err != nil {
		return nil, false
	}
	path := filepath.Join(dir, "spawn.lock")
	for range 2 {
		if err := safefile.Create(path, nil, 0o600); err == nil {
			return func() { _ = os.Remove(path) }, true
		}
		fi, serr := os.Stat(path)
		if serr != nil || time.Since(fi.ModTime()) < spawnLockStale {
			return nil, false
		}
		_ = os.Remove(path) // left by a client that died while starting
	}
	return nil, false
}
