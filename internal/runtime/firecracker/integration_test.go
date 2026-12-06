// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// TestDriverOnKVM runs the driver against a real base snapshot. It needs
// root, KVM, the bridge and a snapshot from bench/firecracker:
//
//	OPENBASE_FIRECRACKER_TEST_SNAPSHOT=/path/snaps/base OPENBASE_FIRECRACKER_TEST_BINARY=/path/firecracker \
//	OPENBASE_FIRECRACKER_TEST_BRIDGE=fcbr0 go test -tags integration -run TestDriverOnKVM ./internal/runtime/firecracker/
func TestDriverOnKVM(t *testing.T) {
	snap := os.Getenv("OPENBASE_FIRECRACKER_TEST_SNAPSHOT")
	if snap == "" {
		t.Skip("OPENBASE_FIRECRACKER_TEST_SNAPSHOT is not set")
	}
	for _, uffd := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "uffd"}[uffd], func(t *testing.T) { driverOnKVM(t, snap, uffd) })
	}
}

func driverOnKVM(t *testing.T, snap string, uffd bool) {
	cfg := Config{Dir: t.TempDir(), Binary: os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"), Snapshot: snap,
		Bridge: os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"), Subnet: netip.MustParsePrefix("10.210.0.0/16"), Uffd: uffd, CheckpointTTL: time.Hour}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := d.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	stopControl := stubControl(t, d.base.ControlURL)
	defer stopControl()
	defer func() {
		list, _ := d.List(ctx)
		for _, i := range list {
			_ = d.Remove(ctx, i.ID)
		}
	}()

	launch := runtime.Launch{SessionID: "it-" + randHex(4), Token: randHex(16), ControlURL: d.base.ControlURL,
		Config: contract.SessionConfig{Viewport: d.base.Config.Viewport, Headless: d.base.Config.Headless}}
	t0 := time.Now()
	inst, err := d.Start(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	healthy(ctx, t, inst.AgentURL, launch.Token)
	t.Logf("start to healthy: %v", time.Since(t0))
	if healthyOnce(ctx, inst.AgentURL, d.base.PoolToken) == nil {
		t.Error("the pool token still works after the claim")
	}
	if got, err := d.Inspect(ctx, inst.ID); err != nil || !got.Running || got.SessionID != launch.SessionID {
		t.Fatalf("inspect: %+v %v", got, err)
	}

	if err := d.Pause(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Inspect(ctx, inst.ID); !got.Paused {
		t.Fatal("not paused")
	}
	if err := d.Resume(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	healthy(ctx, t, inst.AgentURL, launch.Token)

	t1 := time.Now()
	cp, err := d.Checkpoint(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checkpoint: %v", time.Since(t1))
	if _, err := d.Inspect(ctx, inst.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("checkpointed microVM still listed: %v", err)
	}
	seen := map[string]bool{}
	for range 2 {
		t2 := time.Now()
		f, err := d.Restore(ctx, cp, "it-"+randHex(4))
		if err != nil {
			t.Fatal(err)
		}
		if seen[f.AgentURL] {
			t.Fatalf("two forks share %s", f.AgentURL)
		}
		seen[f.AgentURL] = true
		tok := randHex(16)
		if err := agentPost(ctx, f.AgentURL, launch.Token, contract.AgentPathRebind, contract.RebindRequest{SessionID: f.SessionID, Token: tok}); err != nil {
			t.Fatalf("rebind: %v", err)
		}
		healthy(ctx, t, f.AgentURL, tok)
		t.Logf("fork %s ready in %v", f.AgentURL, time.Since(t2))
	}
	list, _ := d.List(ctx)
	if len(list) != 2 {
		t.Fatalf("list: %+v", list)
	}
	for _, i := range list {
		if err := d.Remove(ctx, i.ID); err != nil {
			t.Fatal(err)
		}
	}
	if list, _ := d.List(ctx); len(list) != 0 {
		t.Fatalf("left behind: %+v", list)
	}
	if ents, _ := os.ReadDir(filepath.Join(cfg.Dir, "vms")); len(ents) != 0 {
		t.Fatalf("state left behind: %d", len(ents))
	}
}

func healthyOnce(ctx context.Context, agent, token string) error {
	one, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(one, http.MethodGet, agent+contract.AgentPathHealth, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

func healthy(ctx context.Context, t *testing.T, agent, token string) {
	t.Helper()
	var err error
	for ctx.Err() == nil {
		if err = healthyOnce(ctx, agent, token); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s not healthy: %v", agent, err)
}

// stubControl answers the agent's control-plane callbacks: 200 for the
// heartbeat (.../alive), 204 for the rest.
func stubControl(t *testing.T, control string) func() {
	t.Helper()
	u, err := url.Parse(control)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", u.Host)
	if err != nil {
		t.Fatalf("stub control plane on %s: %v", u.Host, err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.HasSuffix(r.URL.Path, "/alive") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	return func() { _ = srv.Close() }
}
