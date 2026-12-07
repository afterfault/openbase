// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package modal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// fake is an in-memory Modal. Hooks inject the failures the tests need.
type fake struct {
	mu      sync.Mutex
	n       int
	boxes   map[string]*fakeBox
	created []Spec
	snaps   map[string]map[string]string // snapshot ID to source tags

	createErr    error
	tunnelErr    error
	tunnelDelay  time.Duration
	terminateErr map[string]error
	listErr      error
	setTagsErr   error
	// onTerminate runs before a terminate takes effect (to stage races).
	onTerminate func(id string)
	// lists counts List calls.
	lists int
}

type fakeBox struct {
	tags map[string]string
	exit *int
	url  string
}

func newFake() *fake {
	return &fake{boxes: map[string]*fakeBox{}, snaps: map[string]map[string]string{}, terminateErr: map[string]error{}}
}

func (f *fake) add(tags map[string]string) string {
	f.n++
	id := fmt.Sprintf("sb-%d", f.n)
	f.boxes[id] = &fakeBox{tags: tags, url: "https://" + id + ".modal.test"}
	return id
}

func (f *fake) Create(_ context.Context, s Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, s)
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.add(s.Tags), nil
}

func (f *fake) Tunnel(ctx context.Context, id string, _ int, timeout time.Duration) (string, error) {
	f.mu.Lock()
	b, ok := f.boxes[id]
	err, delay := f.tunnelErr, f.tunnelDelay
	f.mu.Unlock()
	if !ok {
		return "", ErrGone
	}
	time.Sleep(delay)
	if err != nil {
		// A tunnel that never comes up: wait out the timeout like the SDK.
		select {
		case <-ctx.Done():
		case <-time.After(timeout):
		}
		return "", err
	}
	return b.url, nil
}

func (f *fake) Poll(_ context.Context, id string) (*int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.boxes[id]
	if !ok {
		return nil, ErrGone
	}
	return b.exit, nil
}

func (f *fake) Terminate(_ context.Context, id string) error {
	if f.onTerminate != nil {
		f.onTerminate(id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.terminateErr[id]; err != nil {
		return err
	}
	b, ok := f.boxes[id]
	if !ok || b.exit != nil {
		return ErrGone
	}
	code := 137
	b.exit = &code
	return nil
}

func (f *fake) List(_ context.Context, tags map[string]string) ([]Box, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Box
	for id, b := range f.boxes {
		if b.exit != nil {
			continue
		}
		match := true
		for k, v := range tags {
			if b.tags[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, Box{ID: id, Tags: b.tags})
		}
	}
	slices.SortFunc(out, func(a, b Box) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fake) Tags(_ context.Context, id string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.boxes[id]; ok {
		return b.tags, nil
	}
	return nil, ErrGone
}

func (f *fake) SetTags(_ context.Context, id string, tags map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setTagsErr != nil {
		return f.setTagsErr
	}
	f.boxes[id].tags = tags
	return nil
}

func (f *fake) Logs(context.Context, string, int) (string, error) { return "chromium exited", nil }

func (f *fake) Snapshot(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.boxes[id]
	if !ok || b.exit != nil {
		return "", ErrGone
	}
	code := 0
	b.exit = &code // Modal ends the source sandbox.
	snap := "sn-" + id
	f.snaps[snap] = b.tags
	return snap, nil
}

func (f *fake) Restore(_ context.Context, snap string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tags, ok := f.snaps[snap]
	if !ok {
		return "", ErrGone
	}
	return f.add(tags), nil
}

func (f *fake) running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.boxes {
		if b.exit == nil {
			n++
		}
	}
	return n
}

func testConfig() Config {
	return Config{Image: "openbase-browser:vtest", Installation: "inst", Run: "run-1", CPU: 1, MemoryMiB: 2048,
		MaxLifetime: time.Hour, IdleTimeout: 10 * time.Minute, TunnelTimeout: 50 * time.Millisecond,
		InboundCIDRs: []string{"203.0.113.7/32"}, ControlURL: "https://control.example.com", Snapshots: true, Env: ImageEnv}
}

func newDriver(t *testing.T, f *fake, mutate func(*Config)) *Driver {
	t.Helper()
	cfg := testConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	d, err := New(f, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.poll = 10 * time.Millisecond
	return d
}

func launchOf(id string, eg *contract.Egress) runtime.Launch {
	return runtime.Launch{SessionID: id, Token: "secret-token", ControlURL: "https://control.example.com",
		Config: contract.SessionConfig{Egress: eg}}
}

func TestNewRefusesUnsafeConfig(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"plain http control URL": func(c *Config) { c.ControlURL = "http://control.example.com" },
		"no inbound allowlist":   func(c *Config) { c.InboundCIDRs = nil },
		"private control IP":     func(c *Config) { c.ControlURL = "https://10.0.0.5" },
		"private egress range":   func(c *Config) { c.EgressCIDRs = []string{"10.0.0.0/8"} },
		"no image":               func(c *Config) { c.Image = "" },
	} {
		cfg := testConfig()
		mutate(&cfg)
		if _, err := New(newFake(), cfg, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStartCreatesTaggedLockedDownSandbox(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, nil)
	inst, err := d.Start(context.Background(), launchOf("s1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !inst.Running || inst.AgentURL != "https://"+inst.ID+".modal.test" || inst.SessionID != "s1" {
		t.Fatalf("instance %+v", inst)
	}
	s := f.created[0]
	want := map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagSession: "s1", TagRun: "run-1"}
	for k, v := range want {
		if s.Tags[k] != v {
			t.Errorf("tag %s = %q, want %q", k, s.Tags[k], v)
		}
	}
	if s.Timeout != time.Hour || s.IdleTimeout != 10*time.Minute {
		t.Errorf("timeouts %v / %v", s.Timeout, s.IdleTimeout)
	}
	if !slices.Equal(s.InboundCIDRs, []string{"203.0.113.7/32"}) || s.Port != contract.AgentPort {
		t.Errorf("tunnel not restricted: %v port %d", s.InboundCIDRs, s.Port)
	}
	if s.Command[0] != "setpriv" || !slices.Contains(s.Command, "--reuid="+browserUID) {
		t.Errorf("command does not drop root: %v", s.Command)
	}
	if s.Env[contract.EnvAgentToken] != "secret-token" || s.Env["PATH"] != ImageEnv["PATH"] {
		t.Errorf("env misses token or image PATH")
	}
	if len(s.Egress.CIDRs) == 0 || s.Egress.Block || len(s.Egress.Domains) > 0 {
		t.Errorf("default egress %+v", s.Egress)
	}
	if err := CheckPublic(s.Egress.CIDRs); err != nil {
		t.Errorf("default egress includes a private range: %v", err)
	}
}

func TestStartCreateFails(t *testing.T) {
	f := newFake()
	f.createErr = errors.New("quota exceeded")
	d := newDriver(t, f, nil)
	inst, err := d.Start(context.Background(), launchOf("s1", nil))
	if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("err %v", err)
	}
	if inst.ID != "" || f.running() != 0 {
		t.Fatalf("instance %+v, running %d", inst, f.running())
	}
}

func TestStartTunnelNeverReady(t *testing.T) {
	f := newFake()
	f.tunnelErr = errors.New("tunnel not ready")
	d := newDriver(t, f, nil)
	t0 := time.Now()
	inst, err := d.Start(context.Background(), launchOf("s1", nil))
	if err == nil {
		t.Fatal("start succeeded without a tunnel")
	}
	if time.Since(t0) > 5*time.Second {
		t.Fatalf("start did not honour the tunnel timeout")
	}
	// The sandbox exists, so its ID comes back for the caller to remove.
	if inst.ID == "" || inst.Running || inst.AgentURL != "" {
		t.Fatalf("instance %+v", inst)
	}
	if err := d.Remove(context.Background(), inst.ID); err != nil || f.running() != 0 {
		t.Fatalf("remove: %v, running %d", err, f.running())
	}
}

func TestSandboxDiesMidSession(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inst, err := d.Start(ctx, launchOf("s1", nil))
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan runtime.Event, 4)
	go func() { _ = d.Watch(ctx, func(e runtime.Event) { events <- e }) }()
	// Watch reports a sandbox that was running at its last list and is gone
	// from this one, so the sandbox ends only after Watch has listed it.
	// A fixed sleep here was not enough on a loaded host: Watch's first
	// list then came after the exit and never saw the sandbox running.
	listed := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.lists > 0
	}
	for deadline := time.Now().Add(10 * time.Second); !listed(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Watch never listed the sandboxes")
		}
	}
	f.mu.Lock()
	code := 139
	f.boxes[inst.ID].exit = &code
	f.mu.Unlock()
	select {
	case e := <-events:
		if e.SessionID != "s1" {
			t.Fatalf("event for %q", e.SessionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event for the dead sandbox")
	}
	got, err := d.Inspect(ctx, inst.ID)
	if err != nil || got.Running || got.ExitCode != 139 {
		t.Fatalf("inspect %+v %v", got, err)
	}
	if logs, _ := d.Logs(ctx, inst.ID, 50); logs == "" {
		t.Error("no logs for the failure detail")
	}
	// Modal forgets the sandbox entirely: not found, not an error.
	f.mu.Lock()
	delete(f.boxes, inst.ID)
	f.mu.Unlock()
	if _, err := d.Inspect(ctx, inst.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("inspect of a vanished sandbox: %v", err)
	}
	if err := d.Remove(ctx, inst.ID); err != nil {
		t.Fatalf("remove of a vanished sandbox: %v", err)
	}
}

func TestWatchSurvivesListErrors(t *testing.T) {
	f := newFake()
	f.listErr = errors.New("modal unavailable")
	d := newDriver(t, f, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := d.Watch(ctx, func(runtime.Event) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("watch ended with %v", err)
	}
}

func TestOnlyOwnSandboxesAreSeen(t *testing.T) {
	f := newFake()
	other := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "someone-else", TagSession: "x"})
	foreign := f.add(map[string]string{"project": "anymo"})
	d := newDriver(t, f, nil)
	mine, err := d.Start(context.Background(), launchOf("s1", nil))
	if err != nil {
		t.Fatal(err)
	}
	list, err := d.List(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("list %+v %v", list, err)
	}
	for _, id := range []string{other, foreign} {
		if _, err := d.Inspect(context.Background(), id); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("inspect %s: %v", id, err)
		}
	}
	n, err := Sweep(context.Background(), f, "inst", "")
	if err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if f.running() != 2 {
		t.Fatalf("sweep touched other sandboxes: %d left of 2", f.running())
	}
}

func TestListLooksUpTunnelOfAdoptedSandbox(t *testing.T) {
	f := newFake()
	id := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "run-1", TagSession: "old"})
	d := newDriver(t, f, nil) // a new control plane: nothing cached
	list, err := d.List(context.Background())
	if err != nil || len(list) != 1 || list[0].AgentURL != "https://"+id+".modal.test" || list[0].SessionID != "old" {
		t.Fatalf("list %+v %v", list, err)
	}
}

func TestKeepAliveSandboxHasNoIdleTimeout(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, nil)
	l := launchOf("kept", nil)
	l.KeepAlive = true
	if _, err := d.Start(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Start(context.Background(), launchOf("plain", nil)); err != nil {
		t.Fatal(err)
	}
	// Modal ends a sandbox with no tunnel traffic after the idle timeout; a
	// keepAlive session has none while it waits for its client to return.
	if s := f.created[0]; s.IdleTimeout != 0 || s.Timeout != time.Hour {
		t.Errorf("keepAlive sandbox: idle %v, lifetime %v; want no idle timeout, lifetime 1h", s.IdleTimeout, s.Timeout)
	}
	if s := f.created[1]; s.IdleTimeout != 10*time.Minute {
		t.Errorf("other sandbox: idle %v, want 10m", s.IdleTimeout)
	}
}

func TestRunOnlySeesItsOwnSandboxes(t *testing.T) {
	f := newFake()
	other := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "run-2", TagSession: "s-other"})
	mine := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "run-1", TagSession: "s-mine"})
	d := newDriver(t, f, nil) // Run: run-1
	list, err := d.List(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != mine {
		t.Fatalf("run-1 lists %+v (%v); want only %s, never run-2's %s", list, err, mine, other)
	}
}

func TestListLooksUpTunnelsInParallel(t *testing.T) {
	f := newFake()
	for i := range 8 {
		f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "run-1", TagSession: fmt.Sprint("s", i)})
	}
	f.tunnelDelay = 100 * time.Millisecond
	d := newDriver(t, f, nil)
	t0 := time.Now()
	list, err := d.List(context.Background())
	if err != nil || len(list) != 8 {
		t.Fatalf("list %d %v", len(list), err)
	}
	if took := time.Since(t0); took > 500*time.Millisecond {
		t.Errorf("8 tunnel lookups of 100ms took %v: one after another", took)
	}
	for _, i := range list {
		if i.AgentURL == "" {
			t.Errorf("%s has no agent URL", i.ID)
		}
	}
}

func TestNewRefusesBroadInboundAndFractionalSeconds(t *testing.T) {
	for _, cidrs := range [][]string{{"0.0.0.0/0"}, {"::/0"}, {"203.0.113.7/32", "10.0.0.0/8"}, {"2001:db8::/32"}} {
		cfg := testConfig()
		cfg.InboundCIDRs = cidrs
		if _, err := New(newFake(), cfg, nil); err == nil {
			t.Errorf("inbound %v accepted", cidrs)
		}
		cfg.InboundAllowBroad = true
		if _, err := New(newFake(), cfg, nil); err != nil {
			t.Errorf("inbound %v with the explicit flag: %v", cidrs, err)
		}
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.IdleTimeout = 90500 * time.Millisecond },
		func(c *Config) { c.MaxLifetime = time.Hour + time.Second/2 },
	} {
		cfg := testConfig()
		mutate(&cfg)
		if _, err := New(newFake(), cfg, nil); err == nil {
			t.Errorf("fractional seconds accepted: %v / %v", cfg.MaxLifetime, cfg.IdleTimeout)
		}
	}
}

func TestPolicyFollowsWhatARestoreKeeps(t *testing.T) {
	base := newDriver(t, newFake(), nil).Policy()
	if again := newDriver(t, newFake(), func(c *Config) { c.Run, c.CPU = "other", 4 }).Policy(); again != base {
		t.Error("policy changed with settings a restore does not keep")
	}
	for name, mutate := range map[string]func(*Config){
		"image":    func(c *Config) { c.Image = "im-other" },
		"inbound":  func(c *Config) { c.InboundCIDRs = []string{"198.51.100.1/32"} },
		"egress":   func(c *Config) { c.EgressCIDRs = []string{"8.8.8.0/24"} },
		"block":    func(c *Config) { c.BlockEgress = true },
		"idle":     func(c *Config) { c.IdleTimeout = time.Minute },
		"lifetime": func(c *Config) { c.MaxLifetime = 2 * time.Hour },
	} {
		if newDriver(t, newFake(), mutate).Policy() == base {
			t.Errorf("%s change kept the policy digest", name)
		}
	}
}

func TestSweeperRaces(t *testing.T) {
	f := newFake()
	for i := range 20 {
		f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagSession: fmt.Sprint(i)})
	}
	// Two sweepers (two control planes starting at once) see the same list;
	// whichever terminates second gets ErrGone, which is success.
	var wg sync.WaitGroup
	counts := make([]int, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			counts[i], errs[i] = Sweep(context.Background(), f, "inst", "")
		}()
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("sweep errors %v %v", errs[0], errs[1])
	}
	if f.running() != 0 || counts[0]+counts[1] < 20 {
		t.Fatalf("running %d after sweeps of %v", f.running(), counts)
	}

	// A sandbox that ends between list and terminate is not a failure; one
	// Modal refuses to terminate is reported and the rest still go.
	f = newFake()
	a := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst"})
	b := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst"})
	c := f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst"})
	f.onTerminate = func(id string) {
		if id == a {
			f.mu.Lock()
			delete(f.boxes, a)
			f.mu.Unlock()
		}
	}
	f.terminateErr[b] = errors.New("internal error")
	n, err := Sweep(context.Background(), f, "inst", "")
	if err == nil || !strings.Contains(err.Error(), "internal error") || n != 2 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if code, _ := f.Poll(context.Background(), c); code == nil {
		t.Fatal("a failing terminate stopped the sweep")
	}
}

func TestSweepByRunLeavesOtherRuns(t *testing.T) {
	f := newFake()
	f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "a"})
	f.add(map[string]string{TagOpenBase: "1", TagInstallation: "inst", TagRun: "b"})
	if n, err := Sweep(context.Background(), f, "inst", "a"); err != nil || n != 1 || f.running() != 1 {
		t.Fatalf("sweep %d %v, running %d", n, err, f.running())
	}
}

func TestEgressRefusals(t *testing.T) {
	for name, eg := range map[string]*contract.Egress{
		"private allow range":         {Allow: []string{"10.0.0.0/8"}},
		"metadata allow":              {Allow: []string{"169.254.169.254/32"}},
		"ipv6 allow range":            {Allow: []string{"2001:db8::/32"}},
		"private proxy":               {Routes: []contract.ProxyRoute{{Server: "http://192.168.0.2:3128"}}},
		"proxy without host":          {Routes: []contract.ProxyRoute{{Server: "http://"}}},
		"proxy IP under domains":      {AllowedDomains: []string{"example.com"}, Routes: []contract.ProxyRoute{{Server: "http://203.0.113.9:3128"}}},
		"ip literal domain":           {AllowedDomains: []string{"93.184.216.34"}},
		"wildcard domain":             {AllowedDomains: []string{"*.example.com"}},
		"domain with port":            {AllowedDomains: []string{"example.com:8443"}},
		"domains combined with allow": {AllowedDomains: []string{"example.com"}, Allow: []string{"8.8.8.0/24"}},
	} {
		f := newFake()
		d := newDriver(t, f, nil)
		_, err := d.Start(context.Background(), launchOf("s1", eg))
		if !errors.Is(err, runtime.ErrUnsupported) {
			t.Errorf("%s: err %v, want ErrUnsupported", name, err)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: created a sandbox anyway", name)
		}
	}
	f := newFake()
	d := newDriver(t, f, nil)
	for name, l := range map[string]runtime.Launch{
		"function": {SessionID: "f", FunctionVolume: "vol"},
		"warm":     {SessionID: "w", Config: contract.SessionConfig{Warm: true}},
	} {
		if _, err := d.Start(context.Background(), l); !errors.Is(err, runtime.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEgressMappingNeverWidens(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, nil)
	if _, err := d.Start(context.Background(), launchOf("s1", &contract.Egress{
		AllowedDomains: []string{"Example.com.", "api.test.org"},
		Routes:         []contract.ProxyRoute{{Server: "http://user:pw@proxy.example.net:3128"}},
	})); err != nil {
		t.Fatal(err)
	}
	got := f.created[0].Egress
	want := []string{"*.api.test.org", "*.example.com", "api.test.org", "control.example.com", "example.com", "proxy.example.net"}
	if !slices.Equal(got.Domains, want) || len(got.CIDRs) > 0 {
		t.Fatalf("domains %v cidrs %v", got.Domains, got.CIDRs)
	}

	// Blocked egress reaches only the control plane.
	f = newFake()
	d = newDriver(t, f, func(c *Config) { c.BlockEgress = true })
	if _, err := d.Start(context.Background(), launchOf("s2", &contract.Egress{AllowedDomains: []string{"example.com"}})); err != nil {
		t.Fatal(err)
	}
	if got := f.created[0].Egress; !slices.Equal(got.Domains, []string{"control.example.com"}) || len(got.CIDRs) > 0 {
		t.Fatalf("blocked egress %+v", got)
	}

	// An operator's narrower CIDR list is used as is.
	f = newFake()
	d = newDriver(t, f, func(c *Config) { c.EgressCIDRs = []string{"8.8.8.0/24"} })
	if _, err := d.Start(context.Background(), launchOf("s3", &contract.Egress{})); err != nil {
		t.Fatal(err)
	}
	if got := f.created[0].Egress.CIDRs; !slices.Equal(got, []string{"8.8.8.0/24"}) {
		t.Fatalf("cidrs %v", got)
	}
}

func TestPublicIPv4ExcludesPrivateRanges(t *testing.T) {
	cidrs := PublicIPv4()
	if err := CheckPublic(cidrs); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cidrs, "1.0.0.0/8") && !slices.ContainsFunc(cidrs, func(c string) bool { return strings.HasPrefix(c, "1.") }) {
		t.Fatalf("public space missing: %v", cidrs[:5])
	}
}

func TestCheckpointAndRestore(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, nil)
	ctx := context.Background()
	src, err := d.Start(ctx, launchOf("src", nil))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := d.Checkpoint(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Inspect(ctx, src.ID); got.Running {
		t.Fatal("source still running after a memory snapshot")
	}
	fork, err := d.Restore(ctx, snap, "fork-1")
	if err != nil || !fork.Running || fork.SessionID != "fork-1" || fork.ID == src.ID {
		t.Fatalf("restore %+v %v", fork, err)
	}
	if tags, _ := f.Tags(ctx, fork.ID); tags[TagSession] != "fork-1" || tags[TagOpenBase] != "1" {
		t.Fatalf("fork tags %v", tags)
	}
	if _, err := d.Restore(ctx, "sn-missing", "x"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("restore of a missing snapshot: %v", err)
	}
	if _, err := d.Checkpoint(ctx, "sb-missing"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("checkpoint of a missing sandbox: %v", err)
	}

	// A restored sandbox that cannot be tagged is ended, not leaked.
	f.setTagsErr = errors.New("tags failed")
	before := f.running()
	src2, _ := d.Start(ctx, launchOf("src2", nil))
	snap2, _ := d.Checkpoint(ctx, src2.ID)
	if _, err := d.Restore(ctx, snap2, "fork-2"); err == nil {
		t.Fatal("restore succeeded without tags")
	}
	if f.running() != before {
		t.Fatalf("untagged restore leaked: %d running, want %d", f.running(), before)
	}
}

func TestCheckpointNeedsSnapshotsEnabled(t *testing.T) {
	f := newFake()
	d := newDriver(t, f, func(c *Config) { c.Snapshots = false })
	inst, _ := d.Start(context.Background(), launchOf("s1", nil))
	if _, err := d.Checkpoint(context.Background(), inst.ID); !errors.Is(err, runtime.ErrUnsupported) {
		t.Fatalf("checkpoint with snapshots off: %v", err)
	}
	if f.running() != 1 {
		t.Fatal("refused checkpoint ended the sandbox")
	}
}

func TestCopyStaysInBuildContext(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "token.toml")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "policy.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "link.json")); err != nil {
		t.Fatal(err)
	}
	df := func(src string) string {
		return "FROM debian:12 AS runtime\nRUN true\nFROM runtime\nCOPY " + src + " /etc/openbase/policy.json\nENTRYPOINT [\"/e\"]\n"
	}
	rel, err := filepath.Rel(root, secret)
	if err != nil {
		t.Fatal(err)
	}
	// docker build refuses each of these: outside of the build context.
	for _, src := range []string{rel, "../../../root/.modal.toml", "/root/.modal.toml", "sub/../../x", "link.json"} {
		if rec, err := ParseDockerfile(strings.NewReader(df(src)), root, "runtime", nil); err == nil {
			t.Errorf("COPY %s accepted: %s would go into the image", src, rec.Files[0].Local)
		}
	}
	rec, err := ParseDockerfile(strings.NewReader(df("./policy.json")), root, "runtime", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, _ := filepath.EvalSymlinks(filepath.Join(root, "policy.json")); rec.Files[0].Local != resolved {
		t.Errorf("context file resolved to %s", rec.Files[0].Local)
	}
}

func TestDockerfileRecipe(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	fh, err := os.Open(filepath.Join(root, "images", "browser", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	agent := filepath.Join(t.TempDir(), "openbase-agent")
	if err := os.WriteFile(agent, []byte("agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := ParseDockerfile(fh, root, "runtime", map[string]string{"/openbase-agent": agent})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Base, "debian:") || !strings.Contains(r.Base, "@sha256:") {
		t.Errorf("base %q is not the pinned runtime stage", r.Base)
	}
	// The driver passes ImageEnv to every sandbox, since a filesystem
	// snapshot drops the image's ENV: it must match the Dockerfile.
	for k, v := range r.Env {
		if ImageEnv[k] != v {
			t.Errorf("Dockerfile ENV %s=%q but ImageEnv has %q", k, v, ImageEnv[k])
		}
	}
	if !slices.Equal(r.Entrypoint, []string{"/usr/local/bin/openbase-entrypoint"}) {
		t.Errorf("entrypoint %v", r.Entrypoint)
	}
	if !slices.ContainsFunc(r.Files, func(f File) bool { return f.Local == agent }) {
		t.Errorf("agent binary not copied: %+v", r.Files)
	}
	tag, err := r.Tag()
	again, _ := r.Tag()
	if err != nil || tag != again || !strings.HasPrefix(tag, "v") {
		t.Errorf("tag %q %v", tag, err)
	}
	other := r
	other.Commands = append(slices.Clone(r.Commands), "RUN true")
	if t2, _ := other.Tag(); t2 == tag {
		t.Error("tag ignores the commands")
	}
	if err := os.WriteFile(agent, []byte("agent v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if t3, _ := r.Tag(); t3 == tag {
		t.Error("tag ignores the agent binary")
	}
}
