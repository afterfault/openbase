// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package docker

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
)

// The first create fails fast (dockerd 500), the lifecycle's
// retryStart starts again under the same name, and a container start takes
// 3 s on a busy daemon. abandon's probes for the first create then find the
// retry's container under the same name, created but not running yet, and
// must leave it: it carries another create's attempt label.
func TestAbandonSparesTheRetriedContainer(t *testing.T) {
	dir, err := os.MkdirTemp("", "ob")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	daemon := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}
	proxy := &httputil.ReverseProxy{Transport: daemon, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "http", Host: "docker"})
	}}
	var creates atomic.Int32
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: timed(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/create") && creates.Add(1) == 1 {
			http.Error(w, `{"message":"transient daemon error"}`, http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start") {
			time.Sleep(3 * time.Second) // a loaded daemon
		}
		proxy.ServeHTTP(w, r)
	}))}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := client.New(client.WithHost("unix://" + sock))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	network := "openbase-retry-" + uuid.NewString()[:8]
	d := &Driver{c: c, cfg: config.Config{SessionNetwork: network, BrowserImage: config.IntegrationImage(), PIDs: 64, SessionFirewallOff: true}, seccomp: "unconfined"}
	if _, err := d.EnsureNetwork(t.Context()); err != nil {
		t.Fatal(err)
	}
	session := uuid.NewString()
	// Per-session networks need a control plane to name; none answers there.
	const control = "http://127.0.0.1:8080"
	sessionNet := d.sessionNetworkName(session)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", sessionPrefix+session).Run()
		_ = exec.Command("docker", "network", "rm", sessionNet).Run()
		_ = exec.Command("docker", "network", "rm", network).Run()
	})
	// A short abandon schedule, so the test sees it give up and clean up.
	saved := abandonRetries
	abandonRetries = []time.Duration{0, 2 * time.Second, 10 * time.Second}
	t.Cleanup(func() { abandonRetries = saved })
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if _, err := d.Start(ctx, runtime.Launch{SessionID: session, ControlURL: control}); err == nil {
		t.Fatal("first start should fail fast")
	}
	// lifecycle.retryStart: failed.ID is empty, so nothing is removed; retry.
	i, err := d.Start(ctx, runtime.Launch{SessionID: session, ControlURL: control})
	if err != nil {
		t.Fatalf("retried start failed: %v", err)
	}
	if i.ID == "" {
		t.Fatalf("retried start gave no container: %+v", i)
	}
	// The agent exits soon (it may already have, on a busy host) (this launch has no control plane); the
	// container must still be there for the lifecycle to read its exit.
	time.Sleep(11 * time.Second) // past abandon's 10 s probe
	if _, err = d.Inspect(t.Context(), i.ID); err != nil {
		t.Fatalf("retried container removed by the failed create's cleanup: %v", err)
	}
	// Past abandon's last probe (10 s) and its give-up: the session network
	// the retry uses stays.
	time.Sleep(5 * time.Second)
	if out, err := exec.Command("docker", "network", "inspect", sessionNet).CombinedOutput(); err != nil {
		t.Fatalf("the failed create's cleanup removed the retry's network: %v %s", err, out)
	}
}
