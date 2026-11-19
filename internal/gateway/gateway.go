// Package gateway is the CDP WebSocket gateway: it authenticates connect
// requests, proxies CDP frames between clients and session agents, records the
// CDP log and reports connection lifecycle to the session service.
//
// This file fixes the constructor the control plane wires against. The
// implementation is delivered by the gateway track (see docs/ARCHITECTURE.md);
// until then every connect request is refused with 503.
package gateway

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Options configures a Gateway.
type Options struct {
	Directory contract.SessionDirectory
	Observer  contract.ConnectionObserver
	Logs      contract.LogSink
	Logger    *slog.Logger
	// IdleTimeout closes a client connection after this long without a frame
	// in either direction. Zero means 10 minutes, Browserbase's limit.
	IdleTimeout time.Duration
}

// Gateway implements contract.Gateway.
type Gateway struct {
	opts Options
}

var _ contract.Gateway = (*Gateway)(nil)

// New returns a Gateway. It does not start goroutines until a client connects.
func New(opts Options) *Gateway {
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = 10 * time.Minute
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Gateway{opts: opts}
}

// ServeHTTP handles connect requests on "/", "/connect" and
// "/devtools/page/{targetId}".
func (g *Gateway) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"statusCode":503,"error":"Service Unavailable","message":"CDP gateway is not available in this build"}`))
}

// CloseSession ends every client connection to a session.
func (g *Gateway) CloseSession(string, contract.DisconnectReason) {}

// ActiveConnections reports open client connections for a session.
func (g *Gateway) ActiveConnections(string) int { return 0 }
