package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
)

// downloadGuard keeps the default browser context saving downloads straight
// into the directory the agent collects from.
//
// Preferences alone leave some downloads waiting for a decision no automated
// client can give: Chromium holds a file fetched over plain HTTP as an
// "Unconfirmed *.crdownload", and stops a page's later automatic downloads
// behind a permission prompt. Browser.setDownloadBehavior "allow" skips both,
// but Chromium resets it to the default when the CDP connection that set it
// closes, including when a client sets its own behavior and then disconnects.
// So the agent applies it on a private connection at startup and again whenever
// the last client connection closes. A connected client that sets its own
// behavior keeps it for as long as it stays connected.
//
// Three things narrow what the guard allows:
//   - a client that sets "deny" keeps it after it leaves: the guard re-applies
//     "deny", never "allow", until a client sets another behavior;
//   - when no client has been connected for abandonAfter (the gateway's idle
//     timeout), the guard hands the decision back to Chromium ("default"), so an
//     abandoned keepAlive session gets the prompt again;
//   - once the control plane refuses a download because the session reached its
//     download caps, the guard applies "deny" for the rest of the session.
type downloadGuard struct {
	dir          string
	settle       time.Duration
	abandonAfter time.Duration
	// replyTimeout bounds one command; backoff spaces the reconnect attempts.
	replyTimeout time.Duration
	backoff      []time.Duration
	log          *slog.Logger

	// cmd serializes the guard's own commands and owns conn.
	cmd  sync.Mutex
	conn *websocket.Conn

	mu        sync.Mutex
	ctx       context.Context
	endpoint  string
	id        int
	clients   int
	opens     int
	denied    bool
	limited   bool
	abandoned bool
}

func newDownloadGuard(dir string, log *slog.Logger) *downloadGuard {
	return &downloadGuard{dir: dir, settle: 250 * time.Millisecond, abandonAfter: 10 * time.Minute,
		replyTimeout: 30 * time.Second, backoff: []time.Duration{250 * time.Millisecond, time.Second, 4 * time.Second}, log: log}
}

// start connects to Chromium and applies the behavior. The guard redials the
// endpoint whenever its connection fails, until ctx ends.
func (g *downloadGuard) start(ctx context.Context, endpoint string) error {
	g.mu.Lock()
	g.ctx, g.endpoint = ctx, endpoint
	g.mu.Unlock()
	go func() {
		<-ctx.Done()
		g.cmd.Lock()
		if g.conn != nil {
			_ = g.conn.CloseNow()
			g.conn = nil
		}
		g.cmd.Unlock()
	}()
	return g.apply(false, 0)
}

// behaviorLocked returns the parameters the guard sets now. g.mu must be held.
func (g *downloadGuard) behaviorLocked() map[string]any {
	switch {
	case g.denied || g.limited:
		return map[string]any{"behavior": "deny"}
	case g.abandoned:
		return map[string]any{"behavior": "default"}
	default:
		return map[string]any{"behavior": "allow", "downloadPath": g.dir}
	}
}

// apply sets the guard's behavior on its private connection. When onlyIfQuiet
// is set it does nothing unless no client is connected and none has connected
// since opens was read; that check and the command's write happen under one
// lock, so a client that connects later sends its own commands after ours.
func (g *downloadGuard) apply(onlyIfQuiet bool, opens int) error {
	g.cmd.Lock()
	defer g.cmd.Unlock()
	var err error
	for attempt := 0; ; attempt++ {
		var sent bool
		sent, err = g.applyOnce(onlyIfQuiet, opens)
		if err == nil || !sent && errors.Is(err, errGuardStopped) {
			return nil
		}
		// A failed or slow command leaves the connection unusable (an expired
		// read context closes it), so drop it and redial on the next attempt.
		if g.conn != nil {
			_ = g.conn.CloseNow()
			g.conn = nil
		}
		if attempt >= len(g.backoff) {
			return err
		}
		g.mu.Lock()
		ctx := g.ctx
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(g.backoff[attempt]):
		}
	}
}

var errGuardStopped = errors.New("download guard stopped")

// applyOnce runs one attempt. g.cmd must be held. It reports whether a command was sent.
func (g *downloadGuard) applyOnce(onlyIfQuiet bool, opens int) (bool, error) {
	g.mu.Lock()
	ctx, endpoint := g.ctx, g.endpoint
	g.mu.Unlock()
	if ctx == nil || ctx.Err() != nil {
		return false, errGuardStopped
	}
	if g.conn == nil {
		conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
		if err != nil {
			return true, err
		}
		g.conn = conn
	}
	g.mu.Lock()
	if onlyIfQuiet && (g.clients != 0 || g.opens != opens) {
		g.mu.Unlock()
		return false, errGuardStopped
	}
	g.id++
	id := g.id
	msg, err := json.Marshal(map[string]any{"id": id, "method": "Browser.setDownloadBehavior", "params": g.behaviorLocked()})
	if err == nil {
		write, cancel := context.WithTimeout(ctx, g.replyTimeout)
		err = g.conn.Write(write, websocket.MessageText, msg)
		cancel()
	}
	g.mu.Unlock()
	if err != nil {
		return true, err
	}
	read, cancel := context.WithTimeout(ctx, g.replyTimeout)
	defer cancel()
	for {
		_, data, err := g.conn.Read(read)
		if err != nil {
			return true, err
		}
		var reply struct {
			ID    int
			Error json.RawMessage
		}
		if json.Unmarshal(data, &reply) != nil || reply.ID != id {
			continue
		}
		if reply.Error != nil {
			return true, errors.New("chromium rejected Browser.setDownloadBehavior")
		}
		return true, nil
	}
}

// opened records a client CDP connection.
func (g *downloadGuard) opened() {
	g.mu.Lock()
	g.clients++
	g.opens++
	reclaim := g.abandoned && g.ctx != nil
	g.abandoned = false
	g.mu.Unlock()
	if reclaim {
		// The session was handed back to Chromium's default; a returning client
		// gets the guard's behavior again.
		go func() {
			if err := g.apply(false, 0); err != nil {
				g.log.Warn("download behavior could not be restored")
			}
		}()
	}
}

// closed records the end of a client CDP connection and, when it was the last
// one, restores the behavior once Chromium has processed the disconnect.
func (g *downloadGuard) closed() {
	g.mu.Lock()
	g.clients--
	idle, opens, ctx := g.clients == 0, g.opens, g.ctx
	g.mu.Unlock()
	if !idle || ctx == nil {
		return
	}
	go func() {
		// Chromium handles the closed socket asynchronously, so its reset can land
		// after the first attempt; the second covers a slow teardown.
		waits := []time.Duration{g.settle, 4 * g.settle}
		for _, wait := range waits {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if !g.quiet(opens) {
				return
			}
			if err := g.apply(true, opens); err != nil {
				g.log.Warn("download behavior could not be restored")
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(g.abandonAfter - 5*g.settle):
		}
		g.mu.Lock()
		if g.clients != 0 || g.opens != opens {
			g.mu.Unlock()
			return
		}
		g.abandoned = true
		g.mu.Unlock()
		if err := g.apply(true, opens); err != nil {
			g.log.Warn("download behavior could not be reset for an idle session")
		}
	}()
}

func (g *downloadGuard) quiet(opens int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.clients == 0 && g.opens == opens
}

// clientBehavior records a behavior a client set itself. "deny" stays in force
// after the client leaves; any other behavior clears it.
func (g *downloadGuard) clientBehavior(behavior string) {
	g.mu.Lock()
	g.denied = behavior == "deny"
	g.mu.Unlock()
}

// limit makes the guard deny downloads for the rest of the session.
func (g *downloadGuard) limit() {
	g.mu.Lock()
	already := g.limited
	g.limited = true
	g.mu.Unlock()
	if !already {
		if err := g.apply(false, 0); err != nil {
			g.log.Warn("download behavior could not be set to deny")
		}
	}
}

// watchCommands returns a wsrelay tap for client-to-Chromium traffic that
// reports each setDownloadBehavior call to the guard.
func (g *downloadGuard) watchCommands() func() wsrelay.Tap {
	return func() wsrelay.Tap { return &commandTap{g: g} }
}

// commandTap keeps the start of one client message; CDP download commands are
// small, so longer messages are not inspected.
type commandTap struct {
	g    *downloadGuard
	buf  bytes.Buffer
	skip bool
}

const commandTapLimit = 4 << 10

func (t *commandTap) Write(p []byte) (int, error) {
	if !t.skip {
		if t.buf.Len()+len(p) > commandTapLimit {
			t.skip = true
			t.buf.Reset()
		} else {
			t.buf.Write(p)
		}
	}
	return len(p), nil
}

func (t *commandTap) Abort() { t.skip = true }

func (t *commandTap) Finish() {
	if t.skip || !bytes.Contains(t.buf.Bytes(), []byte("etDownloadBehavior")) {
		return
	}
	var msg struct {
		Method string
		Params struct{ Behavior string }
	}
	if json.Unmarshal(t.buf.Bytes(), &msg) != nil {
		return
	}
	if msg.Method == "Browser.setDownloadBehavior" || msg.Method == "Page.setDownloadBehavior" {
		t.g.clientBehavior(msg.Params.Behavior)
	}
}
