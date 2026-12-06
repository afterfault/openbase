// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package docker

import (
	"context"
	"errors"
	"io"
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

// lateCreates is a Docker socket proxy that passes every request to dockerd
// but holds the answer to a container create until the caller gave up: what
// a loaded daemon does when a create takes longer than the start timeout.
func lateCreates(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	// A unix socket path must be short (108 bytes); t.TempDir can be longer.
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
	var created atomic.Int32
	proxy := &httputil.ReverseProxy{Transport: daemon, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "http", Host: "docker"})
	}}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: timed(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/containers/create") {
			proxy.ServeHTTP(w, r)
			return
		}
		out := r.Clone(context.WithoutCancel(r.Context()))
		out.URL.Scheme, out.URL.Host, out.RequestURI = "http", "docker", ""
		began := time.Now()
		resp, err := daemon.RoundTrip(out)
		if err != nil {
			debugAnswer("late create (error "+err.Error()+")", began, 0)
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		debugAnswer("late create", began, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusCreated {
			created.Add(1)
		} else {
			t.Logf("create answered %d: %s", resp.StatusCode, body)
		}
		<-r.Context().Done() // the answer never reaches the caller
	}))}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "unix://" + sock, &created
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A create that dockerd carries out after the caller's deadline must not
// leave the container behind: nothing else knows its ID, it never starts,
// and the session it was for has already failed.
func TestStartRemovesContainerOfTimedOutCreate(t *testing.T) {
	defer func(r []time.Duration) { abandonRetries = r }(abandonRetries)
	abandonRetries = []time.Duration{0, 500 * time.Millisecond, 2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}
	host, created := lateCreates(t)
	c, err := client.New(client.WithHost(host))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	network := "openbase-abandon-" + uuid.NewString()[:8]
	d := &Driver{c: c, cfg: config.Config{SessionNetwork: network, BrowserImage: config.IntegrationImage(), PIDs: 64}, seccomp: "unconfined"}
	if _, err := d.EnsureNetwork(t.Context()); err != nil {
		t.Fatal(err)
	}
	session := uuid.NewString()
	// Per-session networks need a control plane to name; none answers there.
	const control = "http://127.0.0.1:8080"
	sessionNet := d.sessionNetworkName(session)
	name := sessionPrefix + session
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		_ = exec.Command("docker", "network", "rm", sessionNet).Run()
		_ = exec.Command("docker", "network", "rm", network).Run()
	})

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = d.Start(ctx, runtime.Launch{SessionID: session, ControlURL: control})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start = %v, want the deadline", err)
	}
	// dockerd may still be creating it when Start gives up.
	for wait := time.Now().Add(30 * time.Second); created.Load() != 1; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(wait) {
			t.Fatal("dockerd did not create the container; the test did not reproduce a late create")
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for docker(t, "ps", "-aq", "--filter", "name=^"+name+"$") != "" {
		if time.Now().After(deadline) {
			t.Fatalf("container %s of the timed-out create is still there (%s)", name, docker(t, "ps", "-a", "--filter", "name=^"+name+"$", "--format", "{{.State}}"))
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Its session network goes with it.
	for docker(t, "network", "ls", "-q", "--filter", "name=^"+sessionNet+"$") != "" {
		if time.Now().After(deadline) {
			t.Fatalf("session network %s of the timed-out create is still there", sessionNet)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
