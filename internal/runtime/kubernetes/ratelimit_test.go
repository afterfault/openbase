// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package kubernetes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Sessions that start together keep the API client busy. The readiness probe
// must still answer at once: three late answers take the control plane out of
// its Service, and every client is refused.
func TestPingDoesNotWaitForSessionWork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","metadata":{},"items":[]}`)
	}))
	defer srv.Close()
	cfg := testConfig()
	cfg.Kubernetes.Kubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(cfg.Kubernetes.Kubeconfig, fmt.Appendf(nil, `apiVersion: v1
kind: Config
current-context: c
clusters: [{name: c, cluster: {server: %q}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
users: [{name: u, user: {}}]
`, srv.URL), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	// More work than the rate limit lets through for some seconds.
	for range 4 * clientBurst {
		wg.Go(func() { _, _ = d.List(ctx) })
	}
	time.Sleep(200 * time.Millisecond)
	for range 3 {
		at := time.Now()
		if err := d.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(at); took > 500*time.Millisecond {
			t.Errorf("Ping took %s behind session work", took)
		}
	}
}
