// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/afterfault/openbase/internal/version"
)

// Hand-over between openbase versions. A client opens every connection
// with a hello that carries the protocol it speaks, and the daemon answers
// with its own. A client that meets a daemon with an older protocol asks it
// to retire: the daemon takes no new lease, exits when its last lease ends,
// and closes its browsers before its socket goes. The client waits for that
// (at most retireWait) and starts a daemon of its own, so two daemons never
// run a browser on the same profile directory. A client that meets a daemon
// with the same or a newer protocol uses it, as before: an older client
// never retires a newer daemon. A daemon from before the hello exchange
// answers "unknown op hello"; it cannot retire, so the client says what to
// restart instead.

// ProtocolVersion is the protocol between local clients and the daemon.
// Raise it whenever the daemon changes in a way a client relies on: a
// client then has an older daemon hand over to its own. Daemons from before
// the hello exchange speak protocol 0.
const ProtocolVersion = 1

// Hello is what a client and the daemon say about themselves when a
// connection opens.
type Hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version,omitempty"`
	// Name says who the client is, for openbase browser status and for
	// the message a newer client shows while it waits for its leases.
	Name string `json:"name,omitempty"`
	Pid  int    `json:"pid,omitempty"`
	// Retiring, in the daemon's hello: it is handing over to a newer
	// openbase.
	Retiring bool `json:"retiring,omitempty"`
}

// clientProtocol is the protocol this client says it speaks; tests raise it
// to play a newer client.
var clientProtocol = ProtocolVersion

// retireWait bounds how long Dial waits for an older daemon to hand over.
var retireWait = 15 * time.Second

// daemonGone reports whether the daemon process pid has exited; tests that
// run the daemon in their own process replace it.
var daemonGone = func(pid int) bool { return !pidAlive(pid) }

// ErrOlderDaemon means the daemon running is from an older openbase that
// cannot hand over now; the error's message says what to restart or stop.
var ErrOlderDaemon = errors.New("the local browser daemon running now is from an older openbase")

// Daemon is what the daemon said in its hello; Protocol 0 for a daemon from
// before the hello exchange, which Dial returns only with NoSpawn set.
func (c *Client) Daemon() Hello {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.daemon
}

// hello opens the connection: it tells the daemon who this client is and
// learns the daemon's protocol. errPreHello: the daemon is from before
// the hello exchange.
func (c *Client) hello(ctx context.Context, name string) (Hello, error) {
	if name == "" {
		name = clientName()
	}
	ctx, cancel := context.WithTimeout(ctx, helloWait)
	defer cancel()
	rep, err := c.do(ctx, Request{Op: "hello", Hello: &Hello{Protocol: clientProtocol, Version: version.Version, Name: name, Pid: os.Getpid()}})
	if err != nil {
		if c.Alive() && strings.Contains(err.Error(), "unknown op hello") {
			return Hello{}, errPreHello
		}
		return Hello{}, err
	}
	if rep.Hello == nil {
		return Hello{}, errors.New("the local browser daemon answered hello with nothing")
	}
	c.mu.Lock()
	c.daemon = *rep.Hello
	c.mu.Unlock()
	return *rep.Hello, nil
}

// helloWait bounds the hello: a daemon answers it at once.
var helloWait = 10 * time.Second

var errPreHello = errors.New("the local browser daemon is from before the hello exchange")

// greet says hello on a connection Dial made and decides what to do with
// the daemon. It returns the client to use; or nil and nil when the daemon
// went away (it retired, or was stopping) and Dial is to start one; or an
// error. first is false for a daemon Dial has just started: one that is
// older still is not waited for again.
func (c *Client) greet(ctx context.Context, o ClientOptions, sockets []string, first bool) (*Client, error) {
	h, err := c.hello(ctx, o.Name)
	switch {
	case errors.Is(err, errPreHello):
		if o.NoSpawn {
			return c, nil // to look at, or to stop
		}
		msg := preHelloMessage(ctx, c)
		c.Close()
		return nil, fmt.Errorf("%w: %s", ErrOlderDaemon, msg)
	case errors.Is(err, os.ErrDeadlineExceeded):
		// Connected, but no answer: not a daemon that is stopping (that
		// closes the connection), so there is nothing to wait for.
		return nil, fmt.Errorf("the local browser daemon accepted the connection but did not answer within %s: %w; run openbase browser stop, or end the openbase process that holds %s", helloWait, err, sockets[0])
	case err != nil:
		if c.Alive() {
			c.Close()
			return nil, err
		}
		// The daemon closed the connection: it is stopping. Wait for
		// it to go, then start one.
		if o.NoSpawn {
			return nil, errNoDaemon
		}
		return nil, waitGone(ctx, sockets, 0, nil, o.Progress)
	case o.NoSpawn || h.Protocol > clientProtocol || h.Protocol == clientProtocol && !h.Retiring:
		return c, nil
	case !first:
		c.Close()
		return nil, fmt.Errorf("%w: the daemon that answered after this one started one (pid %d, openbase %s, protocol %d) is older than this openbase (protocol %d); run openbase browser status", ErrOlderDaemon, h.Pid, h.Version, h.Protocol, clientProtocol)
	}
	// Older, or retiring already for a newer one: wait for it to go.
	var st *Status
	if h.Protocol < clientProtocol {
		rep, err := c.do(ctx, Request{Op: "retire"})
		if err != nil && c.Alive() {
			c.Close()
			return nil, fmt.Errorf("ask the older local browser daemon (pid %d) to hand over: %w", h.Pid, err)
		}
		st = rep.Status
	}
	c.Close()
	return nil, waitGone(ctx, sockets, h.Pid, st, o.Progress)
}

// waitGone waits until the daemon (pid, 0 when unknown) has gone: its
// socket no longer answers and its process has exited, which it does only
// after closing its browsers. st is its status as the wait starts, if
// known. It waits at most retireWait, and says once through progress what
// it waits for.
func waitGone(ctx context.Context, sockets []string, pid int, st *Status, progress func(string)) error {
	deadline := time.Now().Add(retireWait)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	told := false
	wait := 20 * time.Millisecond
	for {
		answers := false
		if c, err := dialAny(ctx, sockets); err == nil {
			answers = true
			sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			if s, err := c.Status(sctx); err == nil {
				st, pid = s, s.Pid
			}
			cancel()
			c.Close()
		}
		if !answers && (pid == 0 || daemonGone(pid)) {
			return nil
		}
		if !told && progress != nil && st != nil {
			progress(fmt.Sprintf("waiting up to %s for the local browser daemon of an older openbase (pid %d) to hand over to this one; it exits when its last session ends. %s", time.Until(deadline).Round(time.Second), pid, holders(st)))
			told = true
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w: %s", ErrOlderDaemon, waitedMessage(pid, st))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 200*time.Millisecond)
	}
}

// waitedMessage says why the older daemon has not handed over yet.
func waitedMessage(pid int, st *Status) string {
	v := ""
	if st != nil && st.Version != "" {
		v = ", openbase " + st.Version
	}
	return fmt.Sprintf("it (pid %d%s) is handing over to this openbase (%s) and exits when its last session ends, but within %s it had not: %s End those sessions (session_release, or restart the apps that hold them), or run openbase browser stop to end them now, then try again.", pid, v, version.Version, retireWait, holders(st))
}

// holders names the clients that hold leases in st.
func holders(st *Status) string {
	if st == nil {
		return "Its sessions are not known."
	}
	var names []string
	for _, a := range st.Attached {
		if len(a.Leases) > 0 && !a.Self {
			names = append(names, describe(a)+" ("+strings.Join(a.Leases, ", ")+")")
		}
	}
	if len(names) == 0 {
		return "No session holds it any more."
	}
	return "Sessions still on it: " + strings.Join(names, "; ") + "."
}

// describe names an attached client.
func describe(a Attached) string {
	if a.Name == "" {
		return "a client of an openbase from before the hello exchange"
	}
	if a.Version != "" {
		return a.Name + ", openbase " + a.Version
	}
	return a.Name
}

// preHelloMessage says what to do about a daemon from before the hello
// exchange: it cannot hand over, so the clients that hold it have to
// restart (or, where it can be, it is stopped).
func preHelloMessage(ctx context.Context, c *Client) string {
	pid, clients := 0, 0
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	if st, err := c.Status(sctx); err == nil {
		pid, clients = st.Pid, st.Clients-1 // not this connection
	}
	cancel()
	var b strings.Builder
	fmt.Fprintf(&b, "it (pid %d) was started by an openbase from before daemons could hand over to a newer one, so it cannot hand over to this openbase (%s), and this openbase does not use it. ", pid, version.Version)
	ps := otherOpenbases(pid)
	if len(ps) == 0 && clients > 0 {
		fmt.Fprintf(&b, "%d other %s open to it. ", clients, plural(clients, "connection is", "connections are"))
	}
	if len(ps) > 0 {
		fmt.Fprintf(&b, "Restart the apps that run openbase mcp with the older openbase, so that they run this one; openbase processes running now: %s. ", strings.Join(ps, "; "))
	} else {
		b.WriteString("Restart the apps that run openbase mcp (an MCP client such as Claude Code or Claude Desktop, an editor), so that they run this openbase. ")
	}
	if canSignalStop {
		b.WriteString("Or run openbase browser stop to end it now (their sessions end; their next page call starts this openbase's daemon). ")
	}
	b.WriteString("It also exits by itself a minute after its last client leaves.")
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// otherOpenbases describes the openbase processes of this user other than
// this one and the daemon (pid), each with the program that started it.
func otherOpenbases(daemon int) []string {
	ps, err := processes()
	if err != nil {
		return nil
	}
	names := map[string]bool{"openbase": true}
	if exe, err := os.Executable(); err == nil {
		names[programName(filepath.Base(exe))] = true
	}
	byPid := map[int]process{}
	for _, p := range ps {
		byPid[p.pid] = p
	}
	var out []string
	for _, p := range ps {
		if p.pid == os.Getpid() || p.pid == daemon || !names[programName(p.name)] {
			continue
		}
		s := fmt.Sprintf("pid %d", p.pid)
		if parent, ok := byPid[p.ppid]; ok && parent.name != "" {
			s += fmt.Sprintf(", started by %s (pid %d)", parent.name, parent.pid)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// programName is a process name compared across platforms: without .exe,
// in lower case, cut to the 15 bytes Linux keeps.
func programName(name string) string {
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	if len(name) > 15 {
		name = name[:15]
	}
	return name
}

// clientName is how this process names itself in its hello: the program and
// its subcommand, its pid, and the program that started it.
var clientName = sync.OnceValue(func() string {
	name := "openbase"
	if len(os.Args) > 1 {
		name += " " + os.Args[1]
	}
	name += fmt.Sprintf(" (pid %d)", os.Getpid())
	if pp := os.Getppid(); pp > 1 {
		if p, err := processInfo(pp); err == nil && p.name != "" {
			name += fmt.Sprintf(", started by %s (pid %d)", p.name, pp)
		}
	}
	return name
})

// clean keeps a client's words fit for a terminal: printable characters
// only, at most n of them.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return strings.TrimSpace(s)
}

// process is one process of this user's.
type process struct {
	pid, ppid int
	name      string
}

// Stop ends the daemon for dir at once: its sessions end, its browsers
// close, and it exits. It waits for it to go and returns what it stopped.
// A daemon from before the hello exchange is asked to stop with a signal
// where there is one (not on Windows).
func Stop(ctx context.Context, dir string) (string, error) {
	sockets, err := socketPaths(dir)
	if err != nil {
		return "", err
	}
	c, err := Dial(ctx, ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		return "no local browser daemon is running", nil
	}
	defer c.Close()
	h := c.Daemon()
	var st *Status
	if h.Protocol == 0 {
		s, err := c.Status(ctx)
		if err != nil {
			return "", err
		}
		if !canSignalStop {
			return "", fmt.Errorf("%w: %s", ErrOlderDaemon, preHelloMessage(ctx, c))
		}
		st, h.Pid = s, s.Pid
		if err := signalStop(s.Pid); err != nil {
			return "", fmt.Errorf("stop the local browser daemon (pid %d): %w", s.Pid, err)
		}
	} else {
		rep, err := c.do(ctx, Request{Op: "stop"})
		if err != nil {
			return "", err
		}
		st = rep.Status
	}
	c.Close()
	// Stopping closes every browser, each within a few seconds.
	wctx, cancel := context.WithTimeout(ctx, retireWait+15*time.Second)
	defer cancel()
	if err := waitGoneFor(wctx, sockets, h.Pid); err != nil {
		return "", err
	}
	ended := 0
	if st != nil {
		for _, b := range st.Browsers {
			ended += b.Leases
		}
	}
	v := "openbase " + h.Version
	if h.Version == "" {
		v = "an older openbase"
	}
	return fmt.Sprintf("stopped the local browser daemon (pid %d, %s); %d %s ended", h.Pid, v, ended, plural(ended, "session", "sessions")), nil
}

// waitGoneFor waits until ctx ends for the daemon (pid) to go.
func waitGoneFor(ctx context.Context, sockets []string, pid int) error {
	for {
		c, err := dialAny(ctx, sockets)
		if err == nil {
			c.Close()
		} else if daemonGone(pid) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the local browser daemon (pid %d) has not exited yet: %w", pid, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
