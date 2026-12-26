// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/safeexec"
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
	t.Run("prewarm", func(t *testing.T) { prewarmOnKVM(t, snap) })
	t.Run("sweep", func(t *testing.T) { sweepOnKVM(t, snap) })
	if taps := hostTaps(); len(taps) != 0 {
		t.Fatalf("taps left on the host: %v", taps)
	}
}

// hostTaps lists the driver's tap devices on the host.
func hostTaps() []string {
	var taps []string
	links, _ := net.Interfaces()
	for _, l := range links {
		if isTap(l.Name) {
			taps = append(taps, l.Name)
		}
	}
	return taps
}

func linkExists(name string) bool {
	_, err := os.Stat("/sys/class/net/" + name)
	return err == nil
}

// sweepOnKVM leaves what a crashed control plane would (a Firecracker
// process with no parent to kill it, its tap and its directory) and checks
// that Sweep removes all three.
func sweepOnKVM(t *testing.T, snap string) {
	cfg := Config{Dir: stateDir(t), Binary: os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"), Snapshot: snap,
		Bridge: os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"), Subnet: netip.MustParsePrefix("10.210.0.0/16"), Memory: "file", CheckpointTTL: time.Hour}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	stale := filepath.Join(cfg.Dir, "vms", "fc-stale")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := createTap(tapName(4000)); err != nil {
		t.Fatal(err)
	}
	prog, err := safeexec.Abs(cfg.Binary)
	if err != nil {
		t.Fatal(err)
	}
	orphan := prog.Command(context.Background(), "--api-sock", filepath.Join(stale, "api.sock"), "--id", "fc-stale")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- orphan.Wait() }()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(stale, "api.sock")); err == nil {
			break
		}
		if time.Since(start) > time.Minute {
			t.Fatal("the orphan never opened its API socket")
		}
	}
	d.Sweep()
	select {
	case err := <-exited:
		t.Logf("orphan Firecracker ended: %v", err)
	case <-time.After(10 * time.Second):
		_ = orphan.Process.Kill()
		t.Fatal("Sweep left the orphan Firecracker running")
	}
	if linkExists(tapName(4000)) {
		t.Fatal("Sweep left the tap")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("Sweep left the directory: %v", err)
	}
}

func prewarmOnKVM(t *testing.T, snap string) {
	cfg := Config{Dir: stateDir(t), Binary: os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"), Snapshot: snap,
		Bridge: os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"), Subnet: netip.MustParsePrefix("10.210.0.0/16"),
		Memory: "auto", Prewarm: 2, CheckpointTTL: time.Hour}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := d.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.PrewarmReady(ctx, 2); err != nil {
		t.Fatalf("prewarm ready: %v", err)
	}
	stopControl := stubControl(t, d.base.ControlURL)
	defer stopControl()
	launch := runtime.Launch{SessionID: "it-pre-" + randHex(4), Token: randHex(16), ControlURL: d.base.ControlURL,
		Config: contract.SessionConfig{Viewport: d.base.Config.Viewport, Headless: d.base.Config.Headless}}
	t0 := time.Now()
	inst, err := d.Start(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	healthy(ctx, t, inst.AgentURL, launch.Token)
	t.Logf("prewarmed start to healthy: %v", time.Since(t0))
	if healthyOnce(ctx, inst.AgentURL, d.base.PoolToken) == nil {
		t.Error("the pool token still works after the claim")
	}
	v, _ := d.get(inst.ID)
	if b, err := os.ReadFile("/sys/class/net/" + v.tap + "/brport/isolated"); err != nil || strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("tap %s is not an isolated bridge port: %q %v", v.tap, b, err)
	}
	if err := d.Remove(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if taps := hostTaps(); len(taps) != 0 {
		t.Fatalf("Close left prewarmed taps behind: %v", taps)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "pre")); !os.IsNotExist(err) {
		t.Fatalf("Close left prewarm directory behind: %v", err)
	}
}

// TestStartCDPLatencyOnKVM measures the product path end to end:
// New -> Ping -> PrewarmReady -> Driver.Start -> first Browser.getVersion CDP
// reply, logging p50 and max over at least 5 starts.
//
//	OPENBASE_FIRECRACKER_TEST_SNAPSHOT=/path/snaps/opt OPENBASE_FIRECRACKER_TEST_BINARY=/path/firecracker \
//	OPENBASE_FIRECRACKER_TEST_BRIDGE=fcbr0 go test -v -count=1 -tags integration -run TestStartCDPLatencyOnKVM ./internal/runtime/firecracker/
func TestStartCDPLatencyOnKVM(t *testing.T) {
	snap := os.Getenv("OPENBASE_FIRECRACKER_TEST_SNAPSHOT")
	if snap == "" {
		t.Skip("OPENBASE_FIRECRACKER_TEST_SNAPSHOT is not set")
	}
	runs := 5
	if s := os.Getenv("OPENBASE_FIRECRACKER_TEST_RUNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 5 {
			t.Fatalf("OPENBASE_FIRECRACKER_TEST_RUNS=%q must be an integer >= 5", s)
		}
		runs = n
	}
	modes := []string{"auto", "file"}
	if m := os.Getenv("OPENBASE_FIRECRACKER_TEST_MEMORY"); m != "" {
		modes = strings.Split(m, ",")
	}
	for _, mode := range modes {
		mode = strings.TrimSpace(mode)
		t.Run(mode, func(t *testing.T) { startCDPLatencyOnKVM(t, snap, mode, runs) })
	}
	if taps := hostTaps(); len(taps) != 0 {
		t.Fatalf("taps left on the host: %v", taps)
	}
}

func startCDPLatencyOnKVM(t *testing.T, snap, mode string, runs int) {
	cfg := Config{
		Dir:           stateDir(t),
		Binary:        os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"),
		Snapshot:      snap,
		Bridge:        os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"),
		Subnet:        netip.MustParsePrefix("10.210.0.0/16"),
		Memory:        mode,
		Prewarm:       2,
		CheckpointTTL: time.Hour,
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := d.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	stopControl := stubControl(t, d.base.ControlURL)
	defer stopControl()

	type runStats struct {
		start, cdp    time.Duration
		prewarm       bool
		combinedClaim bool
		faults        int64
		prefetched    int64
	}
	runOne := func(label string, checkSecurity bool) runStats {
		if err := d.PrewarmReady(ctx, 1); err != nil {
			t.Fatalf("%s prewarm ready: %v", label, err)
		}
		launch := runtime.Launch{
			SessionID:  "it-lat-" + randHex(4),
			Token:      randHex(16),
			ControlURL: d.base.ControlURL,
			Config:     contract.SessionConfig{Viewport: d.base.Config.Viewport, Headless: d.base.Config.Headless},
		}
		t0 := time.Now()
		inst, err := d.Start(ctx, launch)
		if err != nil {
			t.Fatalf("%s Start: %v", label, err)
		}
		st := runStats{start: time.Since(t0)}
		if err := cdpFirstReply(ctx, inst.AgentURL, launch.Token); err != nil {
			_ = d.Remove(ctx, inst.ID)
			t.Fatalf("%s first CDP reply: %v", label, err)
		}
		st.cdp = time.Since(t0)
		v, _ := d.get(inst.ID)
		if v != nil {
			st.prewarm = strings.Contains(v.dir, string(os.PathSeparator)+"pre"+string(os.PathSeparator))
			st.combinedClaim = v.claimedInIdentity
			if v.us != nil {
				st.faults = v.us.Faults.Load()
				st.prefetched = v.us.Prefetched.Load()
			}
		}
		if checkSecurity {
			if healthyOnce(ctx, inst.AgentURL, d.base.PoolToken) == nil {
				t.Errorf("%s: pool token still accepted after claim", label)
			}
			if v == nil {
				t.Errorf("%s: missing vm entry", label)
			} else if b, err := os.ReadFile("/sys/class/net/" + v.tap + "/brport/isolated"); err != nil || strings.TrimSpace(string(b)) != "1" {
				t.Errorf("%s: tap %s not isolated: %q %v", label, v.tap, b, err)
			}
		}
		if err := d.Remove(ctx, inst.ID); err != nil {
			t.Fatalf("%s Remove: %v", label, err)
		}
		return st
	}

	// One warm-up restore warms the host page cache (relevant for file mode)
	// before measuring steady-state restores.
	if err := d.PrewarmReady(ctx, 2); err != nil {
		t.Fatalf("initial prewarm ready: %v", err)
	}
	w := runOne("warmup", true)
	t.Logf("warmup: start=%v cdp=%v prewarm=%v combinedClaim=%v faults=%d/%d load=%s",
		w.start.Round(time.Millisecond), w.cdp.Round(time.Millisecond), w.prewarm, w.combinedClaim, w.faults, w.prefetched, loadavg())

	starts := make([]time.Duration, 0, runs)
	cdps := make([]time.Duration, 0, runs)
	loadStart := loadavg()
	for i := range runs {
		st := runOne(fmt.Sprintf("run-%d", i+1), false)
		starts = append(starts, st.start)
		cdps = append(cdps, st.cdp)
		t.Logf("run %d/%d: start=%v cdp=%v prewarm=%v combinedClaim=%v faults=%d/%d load=%s",
			i+1, runs, st.start.Round(time.Millisecond), st.cdp.Round(time.Millisecond), st.prewarm, st.combinedClaim, st.faults, st.prefetched, loadavg())
	}
	loadEnd := loadavg()

	slices.Sort(starts)
	slices.Sort(cdps)
	prefetchPages := 0
	if d.plan != nil {
		prefetchPages = d.plan.Pages()
	}
	t.Logf("mode=%s uffd=%v prefetch=%d runs=%d load=%s->%s start p50=%v max=%v cdp min=%v p50=%v max=%v",
		mode, d.pages != nil, prefetchPages, runs, loadStart, loadEnd,
		pct(starts, 50), starts[len(starts)-1].Round(time.Millisecond),
		cdps[0].Round(time.Millisecond), pct(cdps, 50), cdps[len(cdps)-1].Round(time.Millisecond))

	d.Close()
	if taps := hostTaps(); len(taps) != 0 {
		t.Fatalf("Close left prewarmed taps behind: %v", taps)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "pre")); !os.IsNotExist(err) {
		t.Fatalf("Close left prewarm directory behind: %v", err)
	}
}

// cdpFirstReply connects to the agent's /cdp WebSocket and waits for one
// Browser.getVersion reply using tight exponential retry (no 50 ms polling lag).
func cdpFirstReply(ctx context.Context, agent, token string) error {
	var last error
	for wait := time.Millisecond; ctx.Err() == nil; wait = min(wait*2, 20*time.Millisecond) {
		c, err := openCDP(ctx, agent, contract.AgentPathBrowserCDP, token)
		if err == nil {
			_, err = c.call(ctx, "Browser.getVersion", nil)
			_ = c.c.CloseNow()
			if err == nil {
				return nil
			}
		}
		last = err
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return fmt.Errorf("%s never answered CDP: %w (last: %w)", agent, ctx.Err(), last)
}

func driverOnKVM(t *testing.T, snap string, uffd bool) {
	mem := "file"
	if uffd {
		mem = "uffd"
	}
	cfg := Config{Dir: stateDir(t), Binary: os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"), Snapshot: snap,
		Bridge: os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"), Subnet: netip.MustParsePrefix("10.210.0.0/16"), Memory: mem, Uffd: uffd, CheckpointTTL: time.Hour}
	testCheckpoints(t, &cfg)
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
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
	v, _ := d.get(inst.ID)
	if b, err := os.ReadFile("/sys/class/net/" + v.tap + "/brport/isolated"); err != nil || strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("tap %s is not an isolated bridge port: %q %v", v.tap, b, err)
	}
	if m, err := os.Readlink("/sys/class/net/" + v.tap + "/master"); err != nil || filepath.Base(m) != cfg.Bridge {
		t.Fatalf("tap %s is not on %s: %q %v", v.tap, cfg.Bridge, m, err)
	}

	// A second clone of the same snapshot: its kernel RNG must differ (VM
	// generation ID). Then it crashes: its tap goes at once and the session
	// layer hears of it.
	launch2 := runtime.Launch{SessionID: "it-" + randHex(4), Token: randHex(16), ControlURL: d.base.ControlURL, Config: launch.Config}
	inst2, err := d.Start(ctx, launch2)
	if err != nil {
		t.Fatal(err)
	}
	healthy(ctx, t, inst2.AgentURL, launch2.Token)
	v2, _ := d.get(inst2.ID)
	r1, err1 := GuestCall(ctx, filepath.Join(v.dir, "v.sock"), GuestRequest{Op: "rand"})
	r2, err2 := GuestCall(ctx, filepath.Join(v2.dir, "v.sock"), GuestRequest{Op: "rand"})
	if err1 != nil || err2 != nil || r1.Rand == "" || r1.Rand == r2.Rand {
		t.Fatalf("clone RNG: %q %q %v %v", r1.Rand, r2.Rand, err1, err2)
	}
	t.Logf("clone getrandom: %s / %s", r1.Rand, r2.Rand)
	if err := syscall.Kill(v2.m.Pid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-d.events:
		if e.SessionID != launch2.SessionID {
			t.Fatalf("event for %q", e.SessionID)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no event for the crashed microVM")
	}
	if linkExists(v2.tap) {
		t.Fatalf("the crashed microVM's tap %s is still there", v2.tap)
	}
	if got, err := d.Inspect(ctx, inst2.ID); err != nil || got.Running {
		t.Fatalf("crashed microVM: %+v %v", got, err)
	}
	if err := d.Remove(ctx, inst2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v2.dir); !os.IsNotExist(err) {
		t.Fatalf("the crashed microVM's directory is still there: %v", err)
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
	t.Logf("checkpoint: %v; %s", time.Since(t1), lastCheckpoint(d, inst.ID))
	// A checkpoint is live: the source goes on, as itself.
	if got, err := d.Inspect(ctx, inst.ID); err != nil || !got.Running || got.Paused {
		t.Fatalf("checkpointed microVM: %+v %v", got, err)
	}
	healthy(ctx, t, inst.AgentURL, launch.Token)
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
		if err := AgentPost(ctx, f.AgentURL, launch.Token, contract.AgentPathRebind, contract.RebindRequest{SessionID: f.SessionID, Token: tok}); err != nil {
			t.Fatalf("rebind: %v", err)
		}
		healthy(ctx, t, f.AgentURL, tok)
		t.Logf("fork %s ready in %v", f.AgentURL, time.Since(t2))
	}
	list, _ := d.List(ctx)
	if len(list) != 3 {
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
	if taps := hostTaps(); len(taps) != 0 {
		t.Fatalf("taps left behind: %v", taps)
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
