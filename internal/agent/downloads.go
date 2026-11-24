package agent

import (
	"context"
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
type downloadGuard struct {
	dir    string
	settle time.Duration
	log    *slog.Logger

	mu      sync.Mutex
	ctx     context.Context
	conn    *websocket.Conn
	id      int
	clients int
	opens   int
}

func newDownloadGuard(dir string, log *slog.Logger) *downloadGuard {
	return &downloadGuard{dir: dir, settle: 250 * time.Millisecond, log: log}
}

// start connects to Chromium and applies the behavior. The connection lasts until ctx ends.
func (g *downloadGuard) start(ctx context.Context, endpoint string) error {
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.ctx, g.conn = ctx, conn
	g.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = conn.CloseNow()
	}()
	return g.apply()
}

func (g *downloadGuard) apply() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conn == nil {
		return nil
	}
	g.id++
	ctx, cancel := context.WithTimeout(g.ctx, 2*time.Second)
	defer cancel()
	return call(ctx, g.conn, g.id, "Browser.setDownloadBehavior",
		map[string]any{"behavior": "allow", "downloadPath": g.dir}, nil)
}

// opened records a client CDP connection.
func (g *downloadGuard) opened() {
	g.mu.Lock()
	g.clients++
	g.opens++
	g.mu.Unlock()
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
		for _, wait := range []time.Duration{g.settle, 4 * g.settle} {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			g.mu.Lock()
			quiet := g.clients == 0 && g.opens == opens
			g.mu.Unlock()
			if !quiet {
				return
			}
			if err := g.apply(); err != nil {
				g.log.Warn("download behavior could not be restored")
				return
			}
		}
	}()
}
