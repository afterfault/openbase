// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/safeexec"
)

func TestIdentity(t *testing.T) {
	for _, c := range []struct {
		subnet       string
		slot         int
		addr, gw, mc string
	}{
		{"10.210.0.0/16", 0, "10.210.0.2", "10.210.0.1", "06:00:0a:d2:00:02"},
		{"10.210.0.0/16", 300, "10.210.1.46", "10.210.0.1", "06:00:0a:d2:01:2e"},
		{"10.210.7.9/16", 1, "10.210.0.3", "10.210.0.1", "06:00:0a:d2:00:03"},
		{"192.168.4.0/29", 4, "192.168.4.6", "192.168.4.1", "06:00:c0:a8:04:06"},
	} {
		a, g, m, err := identity(netip.MustParsePrefix(c.subnet), c.slot)
		if err != nil || a.String() != c.addr || g.String() != c.gw || m != c.mc {
			t.Errorf("%s slot %d: %s %s %s %v", c.subnet, c.slot, a, g, m, err)
		}
	}
	// A /29 has 8 addresses: network, gateway and broadcast leave 5 slots.
	if _, _, _, err := identity(netip.MustParsePrefix("192.168.4.0/29"), 5); err == nil {
		t.Error("slot past the subnet's last host was accepted")
	}
}

func testBase() Base {
	return Base{PoolToken: "pool", ControlURL: "http://10.210.0.1:8081",
		Config: contract.SessionConfig{Viewport: contract.Viewport{Width: 1280, Height: 720}, Headless: true, Warm: true}}
}

func TestStartRefusesWhatTheSnapshotCannotBecome(t *testing.T) {
	d := &Driver{base: testBase()}
	ok := runtime.Launch{ControlURL: "http://10.210.0.1:8081", Config: contract.SessionConfig{Viewport: contract.Viewport{Width: 1280, Height: 720}, Headless: true}}
	if err := d.startable(ok); err != nil {
		t.Fatalf("matching launch refused: %v", err)
	}
	ca := ok
	ca.Config.CACertificates = []string{"-----BEGIN CERTIFICATE-----"}
	fn := ok
	fn.FunctionVolume = "vol"
	ctl := ok
	ctl.ControlURL = "http://elsewhere:8081"
	vp := ok
	vp.Config.Viewport.Width = 800
	for name, l := range map[string]runtime.Launch{"ca": ca, "function": fn, "control": ctl, "viewport": vp} {
		if err := d.startable(l); !errors.Is(err, runtime.ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
	}
}

// stateDir is a state directory short enough for the driver's sockets: the
// test's temporary directory, a short directory under TMPDIR, or one under /tmp
// when TMPDIR itself is too long.
func stateDir(t *testing.T) string {
	t.Helper()
	if dir := filepath.Join(t.TempDir(), "state"); checkSocketDir(dir) == nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if dir, err := os.MkdirTemp("", "obfc"); err == nil {
		if checkSocketDir(dir) == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
		_ = os.RemoveAll(dir)
	}
	dir, err := os.MkdirTemp("/tmp", "obfc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestNew(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "snap")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: stateDir(t), Binary: "/usr/bin/firecracker", Snapshot: snap, Bridge: "fcbr0", Subnet: netip.MustParsePrefix("10.210.0.0/16")}
	if _, err := New(cfg); err == nil {
		t.Fatal("no base.json, no error")
	}
	b, _ := json.Marshal(testBase())
	if err := os.WriteFile(filepath.Join(snap, "base.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d.Policy() == "" || d.base.PoolToken != "pool" {
		t.Fatalf("policy %q base %+v", d.Policy(), d.base)
	}
	other := cfg
	other.Subnet = netip.MustParsePrefix("10.211.0.0/16")
	if d2, err := New(other); err != nil || d2.Policy() == d.Policy() {
		t.Fatalf("a different address plan keeps the policy: %v", err)
	}
	for _, s := range []string{"fd00::/64", "10.0.0.0/30"} {
		bad := cfg
		bad.Subnet = netip.MustParsePrefix(s)
		if _, err := New(bad); err == nil {
			t.Errorf("subnet %s accepted", s)
		}
	}
	for _, b := range []string{"obfct0", "-batch"} {
		bad := cfg
		bad.Bridge = b
		if _, err := New(bad); err == nil {
			t.Errorf("bridge %s accepted", b)
		}
	}
	// A state directory whose microVM sockets would not fit sun_path is
	// refused before any microVM starts, naming the directory.
	long := cfg
	long.Dir = filepath.Join(dir, strings.Repeat("d", 100))
	if _, err := New(long); err == nil || !strings.Contains(err.Error(), long.Dir) || !strings.Contains(err.Error(), "108 bytes") {
		t.Fatalf("long state directory: %v", err)
	}
	auto := cfg
	auto.Memory = "auto"
	// Memory mode "auto" uses file when no ws.json exists, and uffd with the
	// compiled prefetch once ws.json is present.
	dNone, err := New(auto)
	if err != nil {
		t.Fatalf("auto without ws.json: %v", err)
	}
	defer dNone.Close()
	if dNone.pages != nil || dNone.plan != nil {
		t.Fatalf("auto without ws.json opened uffd: pages=%v plan=%v", dNone.pages, dNone.plan)
	}
	if err := os.WriteFile(filepath.Join(snap, "mem.snap"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "ws.json"), []byte("[0,"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err == nil {
		t.Fatal("a damaged ws.json was ignored")
	}
	if err := os.WriteFile(filepath.Join(snap, "ws.json"), []byte("[0,4096]"), 0o600); err != nil {
		t.Fatal(err)
	}
	dAuto, err := New(auto)
	if err != nil {
		t.Fatalf("auto with ws.json: %v", err)
	}
	defer dAuto.Close()
	if dAuto.pages == nil || dAuto.plan == nil || dAuto.plan.Pages() != 2 {
		t.Fatalf("auto with ws.json: pages=%v plan=%v", dAuto.pages, dAuto.plan)
	}
	for _, mode := range []string{"", "file"} { // the default is file
		fileOnly := cfg
		fileOnly.Memory = mode
		dFile, err := New(fileOnly)
		if err != nil {
			t.Fatalf("memory %q with ws.json: %v", mode, err)
		}
		defer dFile.Close()
		if dFile.pages != nil || dFile.plan != nil {
			t.Fatalf("memory %q opened uffd: pages=%v plan=%v", mode, dFile.pages, dFile.plan)
		}
	}
	badMem := cfg
	badMem.Memory = "huge"
	if _, err := New(badMem); err == nil {
		t.Error("invalid memory mode accepted")
	}
}

// TestExitCodeOfAKilledProcess: a microVM killed by a signal has ended; its
// exit code must not be the -1 that means "still running".
func TestExitCodeOfAKilledProcess(t *testing.T) {
	prog, err := safeexec.Abs("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	cmd := prog.Command(context.Background(), "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	m := &Machine{cmd: cmd, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(m.exited) }()
	if m.ExitCode() != -1 {
		t.Fatal("a running process has an exit code")
	}
	m.Kill()
	if got := m.ExitCode(); got != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit code %d", got)
	}
	d := &Driver{vms: map[string]*vm{}}
	if i := d.instance(&vm{id: "x", m: m}); i.Running || i.ExitCode != 137 {
		t.Fatalf("%+v", i)
	}
}

func TestRestoreRefusesForeignSnapshotIDs(t *testing.T) {
	d := &Driver{cfg: Config{Dir: t.TempDir()}}
	for _, id := range []string{"", "../../etc", "0123456789abcdef0123456X", strings.Repeat("a", 25)} {
		if _, err := d.Restore(context.Background(), id, "s"); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("%q: err = %v", id, err)
		}
	}
}

func TestAgentPostRetriesWhileUnavailable(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pool" || r.URL.Path != contract.AgentPathClaim {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var c contract.ClaimRequest
		if json.NewDecoder(r.Body).Decode(&c) != nil || c.SessionID != "s1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := AgentPost(ctx, srv.URL, "pool", contract.AgentPathClaim, contract.ClaimRequest{SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d", calls.Load())
	}
	// Anything but 503 is final.
	if err := AgentPost(ctx, srv.URL, "wrong", contract.AgentPathClaim, contract.ClaimRequest{SessionID: "s1"}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
}

// fakeAPI records the requests a Machine sends to its API socket.
func fakeAPI(t *testing.T) (*Machine, chan [3]string) {
	t.Helper()
	sock := filepath.Join(stateDir(t), "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan [3]string, 8)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec // test
		b, _ := io.ReadAll(r.Body)
		got <- [3]string{r.Method, r.URL.Path, string(b)}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &Machine{API: NewClient(sock)}, got
}

func TestRestoreRequest(t *testing.T) {
	m, got := fakeAPI(t)
	ctx := context.Background()
	if err := m.Restore(ctx, Restore{State: "/s/vm.snap", Mem: "/s/mem.snap", UffdSocket: "/v/uffd.sock", Tap: "obfct3", Vsock: "/v/v.sock"}); err != nil {
		t.Fatal(err)
	}
	r := <-got
	var body struct {
		SnapshotPath string `json:"snapshot_path"`
		MemBackend   struct {
			Type string `json:"backend_type"`
			Path string `json:"backend_path"`
		} `json:"mem_backend"`
		ResumeVM bool `json:"resume_vm"`
		Net      []struct {
			IfaceID string `json:"iface_id"`
			Dev     string `json:"host_dev_name"`
		} `json:"network_overrides"`
		Vsock struct {
			Path string `json:"uds_path"`
		} `json:"vsock_override"`
		Track bool `json:"track_dirty_pages"`
	}
	if err := json.Unmarshal([]byte(r[2]), &body); err != nil {
		t.Fatal(err)
	}
	if r[0] != http.MethodPut || r[1] != "/snapshot/load" || body.SnapshotPath != "/s/vm.snap" || body.MemBackend.Type != "Uffd" ||
		body.MemBackend.Path != "/v/uffd.sock" || !body.ResumeVM || len(body.Net) != 1 || body.Net[0].IfaceID != "eth0" ||
		body.Net[0].Dev != "obfct3" || body.Vsock.Path != "/v/v.sock" || body.Track {
		t.Fatalf("%v %+v", r, body)
	}
	if err := m.Restore(ctx, Restore{State: "/s/vm.snap", Mem: "/s/mem.snap", TrackDirtyPages: true}); err != nil {
		t.Fatal(err)
	}
	if r := <-got; !strings.Contains(r[2], `"mem_backend":{"backend_path":"/s/mem.snap","backend_type":"File"}`) || strings.Contains(r[2], "overrides") ||
		!strings.Contains(r[2], `"track_dirty_pages":true`) {
		t.Fatalf("file backend: %s", r[2])
	}
	if err := m.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r[0] != http.MethodPatch || r[1] != "/vm" || r[2] != `{"state":"Paused"}` {
		t.Fatalf("pause: %v", r)
	}
}

func TestPrewarmRecoversAfterTransientError(t *testing.T) {
	dir := stateDir(t)
	stopCtx, stopCancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	var dropped atomic.Int32

	d := &Driver{
		cfg:                Config{Dir: dir, Prewarm: 2},
		vms:                map[string]*vm{},
		slots:              map[int]bool{},
		warm:               make(chan *warmVM, 2),
		refill:             make(chan struct{}, 1),
		stopCtx:            stopCtx,
		stopCancel:         stopCancel,
		prewarmBackoffBase: 5 * time.Millisecond,
		prewarmBackoffMax:  20 * time.Millisecond,
	}
	d.warmMaker = func(context.Context) (*warmVM, error) {
		n := attempts.Add(1)
		if n <= 2 {
			return nil, errors.New("transient tap error")
		}
		id := fmt.Sprintf("fc-%016d", n)
		wdir := filepath.Join(dir, "pre", id)
		if err := os.MkdirAll(wdir, 0o700); err != nil {
			return nil, err
		}
		return &warmVM{
			id:   id,
			dir:  wdir,
			slot: d.allocSlot(),
			m:    &Machine{exited: make(chan struct{})},
		}, nil
	}
	d.warmDropper = func(w *warmVM) {
		dropped.Add(1)
		if w.dir != "" {
			_ = os.RemoveAll(w.dir)
		}
		d.freeSlot(w.slot)
	}

	// Taking while the pool is still empty must return nil and signal refill
	// without stalling prewarmLoop.
	if w := d.takeWarm(); w != nil {
		t.Fatalf("empty pool returned %+v", w)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := d.PrewarmReady(ctx, 2); err != nil {
		t.Fatalf("PrewarmReady did not recover after transient errors: %v (attempts=%d)", err, attempts.Load())
	}
	if attempts.Load() < 4 {
		t.Fatalf("expected >= 4 attempts (2 errors + 2 successes), got %d", attempts.Load())
	}

	// Simulate one active session taken from the pool: Close must drain only
	// the remaining warm entries and leave the active session's directory
	// under pre/ untouched.
	active := d.takeWarm()
	if active == nil {
		t.Fatal("takeWarm returned nil after PrewarmReady(2)")
	}
	if err := d.PrewarmReady(ctx, 2); err != nil {
		t.Fatalf("pool did not refill after takeWarm: %v", err)
	}

	d.Close()
	if dropped.Load() < 2 {
		t.Fatalf("Close dropped %d warm entries, want >= 2", dropped.Load())
	}
	if _, err := os.Stat(active.dir); err != nil {
		t.Fatalf("Close deleted an active session's pre/ directory: %v", err)
	}

	// Once the active session is dropped after Close, pre/ is empty and removed.
	d.drop(&vm{id: active.id, dir: active.dir, slot: active.slot})
	if _, err := os.Stat(filepath.Join(dir, "pre")); !os.IsNotExist(err) {
		t.Fatalf("pre/ directory remained after last active VM dropped: %v", err)
	}
}

func TestGuestCallHonorsCancelAndDefaultDeadline(t *testing.T) {
	sock := filepath.Join(stateDir(t), "v.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	// Fake vsock proxy: completes CONNECT handshake, then hangs without replying.
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				br := bufio.NewReader(conn)
				if _, err := br.ReadString('\n'); err != nil {
					return
				}
				_, _ = fmt.Fprintln(conn, "OK 1024")
				<-done
			}(c)
		}
	}()

	// 1. A context with no deadline must still abort immediately on cancel.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	t0 := time.Now()
	if _, err := GuestCall(ctx, sock, GuestRequest{Op: "status"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GuestCall cancel err = %v, want context.Canceled", err)
	}
	if took := time.Since(t0); took > time.Second {
		t.Fatalf("GuestCall took %v to notice cancel", took)
	}

	// 2. When ctx has no deadline and is never cancelled, guestCallOnce must
	// still return after vsockCallTimeout instead of hanging indefinitely.
	orig := vsockCallTimeout
	vsockCallTimeout = 100 * time.Millisecond
	defer func() { vsockCallTimeout = orig }()

	t1 := time.Now()
	if _, err := guestCallOnce(context.Background(), sock, GuestRequest{Op: "status"}); err == nil {
		t.Fatal("guestCallOnce with hanging peer succeeded")
	}
	if took := time.Since(t1); took > time.Second {
		t.Fatalf("guestCallOnce took %v with 100ms default timeout", took)
	}
}
