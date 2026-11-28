// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
)

// serveFunction answers the session's function container on a unix socket in
// the volume only the two containers share. The function container has no
// network of its own: its CDP connection and every outbound request arrive
// here, and outbound requests go through the same egress proxy as the
// browser, so the session's address policy, allowed domains and proxies
// apply to the function too.
func serveFunction(ctx context.Context, path string, a *api, logger *slog.Logger) (stop func()) {
	_ = os.Remove(path)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		logger.Error("function socket unavailable")
		return func() {}
	}
	_ = os.Chmod(path, 0o600)
	server := &http.Server{Handler: http.HandlerFunc(a.functionHandler), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() { _ = server.Serve(ln); close(done) }()
	return func() { _ = server.Close(); <-done }
}

func (a *api) functionHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect || r.URL.IsAbs() {
		if eg := a.state.egress; eg != nil {
			eg.ServeHTTP(w, r)
			return
		}
		wsrelay.HTTPError(w, http.StatusForbidden, "this server runs sessions without the egress proxy")
		return
	}
	v := a.ready.Load()
	if v == nil {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "Chromium unavailable")
		return
	}
	switch r.URL.Path {
	case "/json/version", "/json/version/":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"Browser": v.Browser, "User-Agent": v.UserAgent,
			"webSocketDebuggerUrl": "ws://" + r.Host + contract.AgentPathBrowserCDP})
	case contract.AgentPathBrowserCDP:
		// The function's client connects from 127.0.0.1 inside its own
		// container; the socket itself is the access control.
		a.proxy(w, r, v.Endpoint, &websocket.AcceptOptions{InsecureSkipVerify: true})
	default:
		wsrelay.HTTPError(w, http.StatusNotFound, "Unknown function endpoint")
	}
}
