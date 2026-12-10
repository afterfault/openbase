// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

// Command fcspike measures the experimental Firecracker runtime on one host:
// it boots the base microVM and snapshots it (boot), restores bursts of
// clones (burst), live-forks a logged-in session (fork) and hibernates and
// wakes one (hibernate). Results go to -out as JSON. See
// docs/runtimes/firecracker.md for how the numbers were taken.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/contract"
	fc "github.com/afterfault/openbase/internal/runtime/firecracker"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

var (
	work         = flag.String("work", "/var/lib/fcspike", "spike directory (build-rootfs.sh's WORK)")
	fcBin        = flag.String("firecracker", "", "firecracker binary (default WORK/bin/firecracker)")
	kernel       = flag.String("kernel", "", "guest kernel (default WORK/kernel/vmlinux)")
	rootfs       = flag.String("rootfs", "", "root filesystem (default WORK/rootfs/rootfs.ext4)")
	snapName     = flag.String("snap", "base", "snapshot name under WORK/snaps")
	n            = flag.Int("n", 1, "clones")
	backend      = flag.String("backend", "file", "memory backend: file or uffd")
	prefetch     = flag.String("prefetch", "", "uffd: page offsets file to prefetch")
	record       = flag.String("record", "", "uffd: write faulted page offsets of clone 0 here")
	use          = flag.Bool("use", false, "burst: open the in-VM app in a new browser context per clone, then measure memory again")
	hold         = flag.Duration("hold", 3*time.Second, "burst: settle time before memory is measured")
	reps         = flag.Int("reps", 5, "hibernate: wake repetitions")
	vcpus        = flag.Int("vcpus", 1, "boot: vCPUs")
	memMiB       = flag.Int("mem", 1024, "boot: guest memory MiB")
	out          = flag.String("out", "", "results file (default WORK/results/<cmd>-<time>.json)")
	tag          = flag.String("tag", "", "label stored with the results")
	guestTimeout = flag.Duration("guest-timeout", 60*time.Second, "per clone: restore to CDP-ready deadline")
	realtime     = flag.Bool("clock-realtime", false, "advance kvmclock by the time since the snapshot (needs a host whose KVM reports KVM_CLOCK_REALTIME)")
	prespawn     = flag.Bool("prespawn", true, "burst: pre-spawn Firecracker processes with API sockets ready before timing starts")
	netlinkFlag  = flag.Bool("netlink", true, "burst: use direct netlink + static ARP/FDB instead of ip subprocesses")
	combined     = flag.Bool("combined", true, "burst: send identity and claim in one vsock round trip")
	prefetchMode = flag.String("prefetch-mode", "fault-order", "uffd prefetch mode: off, concurrent, before, fault-order, window, after-load")
	recordCDP    = flag.Bool("record-cdp", true, "uffd -record: save the working set captured at CDP-ready rather than after post-ready checks")
	bootEth0Down = flag.Bool("eth0-down", true, "boot: bring guest eth0 down before taking snapshot to avoid RCU close on restore")
	poolToken    = "fcspike-pool-token" //nolint:gosec // the spike's fixed warm-pool token on a private bridge
)

const (
	bridge   = "fcbr0"
	hostIP   = "10.210.0.1"
	baseIP   = "10.210.0.2"
	baseMAC  = "06:00:0a:d2:00:02"
	baseTap  = "fcb0"
	ctlAddr  = hostIP + ":18090"
	appAddr  = hostIP + ":18080"
	tlsAddr  = hostIP + ":18443"
	bootArgs = "console=ttyS0 reboot=k panic=1 pci=off ro root=/dev/vda init=/sbin/fcinit quiet " +
		"ip=" + baseIP + "::" + hostIP + ":255.255.0.0::eth0:off"
)

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	if len(os.Args) < 2 {
		log.Fatal("usage: fcspike boot|burst|fork|hibernate [flags]")
	}
	cmd := os.Args[1]
	_ = flag.CommandLine.Parse(os.Args[2:])
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(fcBin, *work+"/bin/firecracker")
	def(kernel, *work+"/kernel/vmlinux")
	def(rootfs, *work+"/rootfs/rootfs.ext4")
	def(out, fmt.Sprintf("%s/results/%s-%s.json", *work, cmd, time.Now().UTC().Format("20060102T150405")))
	ctx := context.Background()
	go control()
	res := map[string]any{"cmd": cmd, "tag": *tag, "start": time.Now().UTC(), "loadBefore": loadavg(), "args": os.Args[2:]}
	var err error
	switch cmd {
	case "boot":
		err = boot(ctx, res)
	case "burst":
		err = burst(ctx, res)
	case "fork":
		err = fork(ctx, res)
	case "hibernate":
		err = hibernate(ctx, res)
	default:
		err = errors.New("unknown command " + cmd)
	}
	res["loadAfter"] = loadavg()
	if err != nil {
		res["error"] = err.Error()
	}
	_ = os.MkdirAll(filepath.Dir(*out), 0o750)
	b, _ := json.MarshalIndent(res, "", "  ")
	_ = safefile.WriteAtomic(*out, b, 0o644)
	log.Printf("results: %s", *out)
	if err != nil {
		log.Fatal(err)
	}
}

// control is a stand-in control plane. A claimed agent's heartbeat
// (.../alive) needs 200, or the agent stops itself after 20 misses (10 min);
// every other callback gets 204.
func control() {
	_ = http.ListenAndServe(ctlAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec // local spike stub
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.HasSuffix(r.URL.Path, "/alive") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func loadavg() string {
	b, _ := os.ReadFile("/proc/loadavg")
	p, _ := os.ReadFile("/proc/pressure/cpu")
	return strings.TrimSpace(string(b)) + " | " + strings.ReplaceAll(strings.TrimSpace(string(p)), "\n", " ; ")
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// logFile replaces path with a new, empty log file.
func logFile(path string) (*os.File, error) {
	_ = os.Remove(path)
	return safefile.CreateFile(path, 0o644)
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

func run(name string, args ...string) error {
	p, err := safeexec.Fixed(name)
	if err != nil {
		return err
	}
	out, err := p.Command(context.Background(), args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, bytes.TrimSpace(out))
	}
	return nil
}

// sessionConfig is the warm agent's launch configuration; a claim must send
// the same one.
// sessionConfig is the warm agent's launch settings: FCSPIKE_LAUNCH, the same
// JSON build-rootfs.sh wrote into the guest, or the spike's headless default.
func sessionConfig() json.RawMessage {
	cfg := map[string]any{"viewport": map[string]int{"width": 1280, "height": 720}, "headless": true}
	if s := os.Getenv("FCSPIKE_LAUNCH"); s != "" {
		cfg = map[string]any{}
		if err := json.Unmarshal([]byte(s), &cfg); err != nil {
			log.Fatalf("FCSPIKE_LAUNCH: %v", err)
		}
	}
	cfg["warm"] = true
	b, _ := json.Marshal(cfg)
	return b
}

// ---- boot -----------------------------------------------------------------

func boot(ctx context.Context, res map[string]any) error {
	dir := *work + "/runs/base"
	_ = os.RemoveAll(dir)
	console, err := logFile(*work + "/logs/base-console.log")
	if err != nil {
		return err
	}
	defer console.Close() //nolint:errcheck // log
	t0 := time.Now()
	m, err := fc.Spawn(ctx, fc.Process{Binary: *fcBin, Dir: dir, ID: "fcbase", Console: console})
	if err != nil {
		return err
	}
	defer m.Kill()
	_ = run("ip", "link", "set", baseTap, "master", bridge)
	if err := m.Boot(ctx, fc.Boot{Kernel: *kernel, Rootfs: *rootfs, BootArgs: bootArgs, VCPUs: *vcpus, MemMiB: *memMiB,
		Tap: baseTap, MAC: baseMAC, VsockPath: dir + "/v.sock"}); err != nil {
		return err
	}
	tBoot := time.Now()
	wait, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	for {
		rep, err := fc.GuestCall(wait, dir+"/v.sock", fc.GuestRequest{Op: "status"})
		if err != nil {
			l, _ := fc.GuestCall(ctx, dir+"/v.sock", fc.GuestRequest{Op: "log"})
			return fmt.Errorf("base never became ready: %w; agent log tail: %s", err, l.Log)
		}
		if rep.Ready {
			break
		}
		if wait.Err() != nil {
			l, _ := fc.GuestCall(ctx, dir+"/v.sock", fc.GuestRequest{Op: "log"})
			return fmt.Errorf("base never became ready; agent log tail: %s", l.Log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	tReady := time.Now()
	res["bootToAgentReadyMs"] = ms(tReady.Sub(tBoot))
	res["spawnToAgentReadyMs"] = ms(tReady.Sub(t0))
	log.Printf("base ready: %.0f ms after InstanceStart", ms(tReady.Sub(tBoot)))
	// The agent answers CDP with the pool token before any claim.
	v, err := cdpVersion(wait, baseIP, poolToken)
	if err != nil {
		l, _ := fc.GuestCall(ctx, dir+"/v.sock", fc.GuestRequest{Op: "log"})
		return fmt.Errorf("CDP on the base: %w; agent log: %s", err, l.Log)
	}
	res["browser"] = v
	// Wait until Chromium finishes its startup background work so restored
	// clones do not replay startup CPU and page faults.
	time.Sleep(2 * time.Second)
	for range 20 {
		c1 := procCPU(m.Pid())["total"]
		time.Sleep(500 * time.Millisecond)
		c2 := procCPU(m.Pid())["total"]
		if c2-c1 <= 20 {
			break
		}
	}
	if *bootEth0Down {
		_, _ = fc.GuestCall(ctx, dir+"/v.sock", fc.GuestRequest{Op: "eth0down"})
		time.Sleep(100 * time.Millisecond)
	}
	snap := *work + "/snaps/" + *snapName
	_ = os.MkdirAll(snap, 0o750)
	t1 := time.Now()
	if err := m.Pause(ctx); err != nil {
		return err
	}
	if err := m.Snapshot(ctx, snap+"/vm.snap", snap+"/mem.snap"); err != nil {
		return err
	}
	res["snapshotMs"] = ms(time.Since(t1))
	// base.json tells the runtime driver how the warm agent was started.
	var cfg contract.SessionConfig
	_ = json.Unmarshal(sessionConfig(), &cfg)
	base, _ := json.Marshal(fc.Base{PoolToken: poolToken, ControlURL: "http://" + ctlAddr, Config: cfg})
	if err := safefile.WriteSecret(snap+"/base.json", base); err != nil {
		return err
	}
	res["smapsAtSnapshot"] = smaps(m.Pid())
	_ = run("ip", "link", "set", baseTap, "nomaster")
	log.Printf("snapshot %s written in %.0f ms", snap, ms(time.Since(t1)))
	return nil
}

// ---- clones ---------------------------------------------------------------

type clone struct {
	I        int                `json:"i"`
	IP       string             `json:"ip"`
	MAC      string             `json:"mac"`
	Session  string             `json:"session"`
	Ms       map[string]float64 `json:"ms"`
	Guest    fc.GuestReply      `json:"guest"`
	SkewMs   float64            `json:"guestClockSkewMs"`
	Err      string             `json:"error,omitempty"`
	Faults   int64              `json:"uffdFaults,omitempty"`
	Zero     int64              `json:"uffdZeroPages,omitempty"`
	Pref     int64              `json:"uffdPrefetched,omitempty"`
	CPUms    float64            `json:"firecrackerCpuMsAtReady"`
	CPU      map[string]float64 `json:"firecrackerCpuSplitMs"`
	token    string
	dir      string
	tap      string
	m        *fc.Machine
	us       *fc.UffdSession
	console  *os.File
	recorded []uint64
	stopped  bool
}

func cloneID(i int) (ip, mac, tap string) {
	return fmt.Sprintf("10.210.%d.%d", 1+i/250, 2+i%250), fmt.Sprintf("06:00:0a:d2:%02x:%02x", 1+i/250, 2+i%250), fmt.Sprintf("fct%d", i)
}

type restoreOpts struct {
	snap       string
	ps         *fc.PageServer
	plan       *fc.PrefetchPlan
	record     bool
	claim      bool   // claim the warm agent with a new session
	rebindFrom string // rebind a forked agent, authorized by this token
	keepID     *clone // wake: same identity
	preM       *fc.Machine
	preDir     string
	preConsole *os.File
	gwMAC      string
}

func restore(ctx context.Context, i int, o restoreOpts) (c *clone) {
	ip, mac, tap := cloneID(i)
	c = &clone{I: i, IP: ip, MAC: mac, tap: tap, Session: "fc-" + randHex(6), token: randHex(16), Ms: map[string]float64{}}
	if k := o.keepID; k != nil {
		c.IP, c.MAC, c.tap, c.Session, c.token = k.IP, k.MAC, k.tap, k.Session, k.token
	}
	if o.preM != nil {
		c.dir = o.preDir
		c.console = o.preConsole
		c.m = o.preM
	} else {
		c.dir = fmt.Sprintf("%s/runs/c%d", *work, i)
		_ = os.RemoveAll(c.dir)
		_ = os.MkdirAll(c.dir, 0o700)
		c.console, _ = logFile(c.dir + "/console.log")
	}
	fail := func(err error) *clone {
		c.Err = err.Error()
		return c
	}
	t0 := time.Now()
	mark := func(k string) { c.Ms[k] = ms(time.Since(t0)) }
	snap := *work + "/snaps/" + o.snap
	prefetchBefore := o.ps != nil && o.plan != nil && *prefetchMode == "before"
	prefetchAfterLoad := o.ps != nil && o.plan != nil && *prefetchMode == "after-load"
	r := fc.Restore{State: snap + "/vm.snap", Mem: snap + "/mem.snap", Tap: c.tap, Vsock: c.dir + "/v.sock",
		ClockRealtime: *realtime, NoResume: prefetchBefore}
	if o.ps != nil {
		us, err := o.ps.Listen(c.dir+"/uffd.sock", o.record)
		if err != nil {
			return fail(err)
		}
		c.us = us
		r.UffdSocket = c.dir + "/uffd.sock"
		if o.plan != nil && !prefetchBefore && !prefetchAfterLoad {
			plan := o.plan
			go func() {
				select {
				case <-us.Ready():
					us.PrefetchPlan(plan, false)
				case <-time.After(30 * time.Second):
				}
			}()
		}
	}
	if c.m == nil {
		m, err := fc.Spawn(ctx, fc.Process{Binary: *fcBin, Dir: c.dir, ID: fmt.Sprintf("fc%d", i), Console: c.console})
		if err != nil {
			return fail(err)
		}
		c.m = m
	}
	m := c.m
	mark("spawn")
	if err := m.Restore(ctx, r); err != nil {
		return fail(err)
	}
	if prefetchAfterLoad {
		plan, us := o.plan, c.us
		go func() {
			select {
			case <-us.Ready():
				us.PrefetchPlan(plan, false)
			case <-time.After(30 * time.Second):
			}
		}()
	}
	if prefetchBefore {
		select {
		case <-c.us.Ready():
			c.us.PrefetchPlan(o.plan, true)
		case <-ctx.Done():
			return fail(ctx.Err())
		}
		mark("prefetch")
		if err := m.Resume(ctx); err != nil {
			return fail(err)
		}
	}
	mark("loaded")
	gctx, cancel := context.WithTimeout(ctx, *guestTimeout)
	defer cancel()
	sent := time.Now().UnixNano()
	req := fc.GuestRequest{Op: "identity", MAC: c.MAC, IP: c.IP, Prefix: 16,
		Gateway: hostIP, GatewayMAC: o.gwMAC, UnixNanos: sent, Session: c.Session}
	if o.claim && *combined {
		claimBody, _ := json.Marshal(map[string]any{"sessionId": c.Session, "token": c.token, "config": sessionConfig()})
		req.Token = poolToken
		req.Claim = claimBody
	}
	rep, err := fc.GuestCall(gctx, c.dir+"/v.sock", req)
	if err != nil {
		return fail(fmt.Errorf("identity: %w", err))
	}
	c.Guest = rep
	c.SkewMs = ms(time.Duration(rep.BeforeNanos - sent))
	mark("identity")
	if *netlinkFlag {
		if err := fc.AttachTap(c.tap, bridge, false); err != nil {
			return fail(err)
		}
		if addr, err := netip.ParseAddr(c.IP); err == nil {
			if hw, err := net.ParseMAC(c.MAC); err == nil {
				_ = fc.PrimeNeighbor(bridge, c.tap, addr, hw)
			}
		}
	} else {
		if err := run("ip", "link", "set", c.tap, "master", bridge); err != nil {
			return fail(err)
		}
	}
	mark("net")
	switch {
	case o.claim && *combined && rep.Claimed:
		mark("claim")
	case o.claim:
		if err := agentPost(gctx, c.IP, poolToken, "/v1/claim", map[string]any{"sessionId": c.Session, "token": c.token, "config": sessionConfig()}); err != nil {
			return fail(fmt.Errorf("claim: %w", err))
		}
		mark("claim")
	case o.rebindFrom != "":
		if err := agentPost(gctx, c.IP, o.rebindFrom, "/v1/x/rebind", map[string]any{"sessionId": c.Session, "token": c.token}); err != nil {
			return fail(fmt.Errorf("rebind: %w", err))
		}
		mark("claim")
	}
	if _, err := cdpVersion(gctx, c.IP, c.token); err != nil {
		diag := ""
		if c.us != nil {
			diag = fmt.Sprintf(" uffd faults=%d zero=%d prefetched=%d", c.us.Faults.Load(), c.us.Zero.Load(), c.us.Prefetched.Load())
		}
		lctx, lcancel := context.WithTimeout(context.Background(), 10*time.Second)
		if l, lerr := fc.GuestCall(lctx, c.dir+"/v.sock", fc.GuestRequest{Op: "log"}); lerr == nil {
			diag += " agent log: " + l.Log[max(0, len(l.Log)-1500):]
		} else {
			diag += " guest log: " + lerr.Error()
		}
		lcancel()
		return fail(fmt.Errorf("cdp: %w;%s", err, diag))
	}
	mark("cdp")
	if o.record && *recordCDP && c.us != nil {
		c.recorded = c.us.Recorded()
	}
	c.CPU = procCPU(m.Pid())
	c.CPUms = c.CPU["total"]
	return c
}

// procCPU splits a Firecracker process's CPU time: guest (vCPUs running
// guest code), vmmUser (the VMM's own user time) and hostKernel (KVM exits,
// page faults and I/O handled by the host kernel).
func procCPU(pid int) map[string]float64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	s := string(b)
	fs := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
	if len(fs) < 41 {
		return nil
	}
	f := func(i int) float64 { v, _ := strconv.ParseFloat(fs[i], 64); return v * 10 } // USER_HZ is 100
	u, k, g := f(11), f(12), f(40)
	return map[string]float64{"total": u + k, "guest": g, "vmmUser": u - g, "hostKernel": k}
}

// cpuCounters samples the scope's CPU accounting and the host's steal time.
func cpuCounters() map[string]float64 {
	out := map[string]float64{}
	b, _ := os.ReadFile("/proc/self/cgroup")
	path := strings.TrimSpace(strings.TrimPrefix(string(b), "0::"))
	if v, err := os.ReadFile("/sys/fs/cgroup" + path + "/cpu.stat"); err == nil { //nolint:gosec // the spike's own cgroup in cgroupfs
		for _, l := range strings.Split(string(v), "\n") {
			fs := strings.Fields(l)
			if len(fs) == 2 && (fs[0] == "usage_usec" || fs[0] == "throttled_usec" || fs[0] == "nr_throttled") {
				out[fs[0]], _ = strconv.ParseFloat(fs[1], 64)
			}
		}
	}
	if v, err := os.ReadFile("/proc/stat"); err == nil {
		fs := strings.Fields(strings.SplitN(string(v), "\n", 2)[0])
		if len(fs) > 8 {
			st, _ := strconv.ParseFloat(fs[8], 64)
			out["hostStealMs"] = st * 10
		}
	}
	return out
}

func cpuDelta(a, b map[string]float64, wall time.Duration) map[string]float64 {
	out := map[string]float64{}
	for k, v := range b {
		out[k] = v - a[k]
	}
	out["scopeCores"] = math.Round(out["usage_usec"]/float64(wall.Microseconds())*100) / 100
	return out
}

func (c *clone) stop() {
	if c.stopped {
		return
	}
	c.stopped = true
	if c.m != nil {
		c.m.Kill()
	}
	if c.us != nil {
		_ = c.us.Close()
		c.Faults, c.Zero, c.Pref = c.us.Faults.Load(), c.us.Zero.Load(), c.us.Prefetched.Load()
	}
	if c.console != nil {
		_ = c.console.Close()
	}
	if *netlinkFlag {
		if addr, err := netip.ParseAddr(c.IP); err == nil {
			fc.ClearNeighbor(bridge, addr)
		}
		_ = fc.DetachTap(c.tap, true)
	} else {
		_ = run("ip", "link", "set", c.tap, "nomaster")
	}
}

func agentPost(ctx context.Context, ip, token, path string, body any) error {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+ip+":9223"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	var last error
	for wait := time.Millisecond; ctx.Err() == nil; wait = min(wait*2, 50*time.Millisecond) {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			last = err
			time.Sleep(wait)
			req, _ = http.NewRequestWithContext(ctx, http.MethodPost, "http://"+ip+":9223"+path, bytes.NewReader(b))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			continue
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("%d %s", resp.StatusCode, bytes.TrimSpace(msg))
		}
		return nil
	}
	return fmt.Errorf("%w (last: %w)", ctx.Err(), last)
}

// ---- CDP ------------------------------------------------------------------

type cdp struct {
	c  *websocket.Conn
	id int
}

func dialCDP(ctx context.Context, ip, token string) (*cdp, error) {
	c, _, err := websocket.Dial(ctx, "ws://"+ip+":9223/cdp", &websocket.DialOptions{ //nolint:bodyclose // websocket.Dial closes the handshake response body
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(64 << 20)
	return &cdp{c: c}, nil
}

func (p *cdp) close() { _ = p.c.CloseNow() }

func (p *cdp) call(ctx context.Context, session, method string, params any, res any) error {
	p.id++
	id := p.id
	req := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		req["sessionId"] = session
	}
	b, _ := json.Marshal(req)
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	for {
		_, msg, err := p.c.Read(ctx)
		if err != nil {
			return err
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &r) != nil || r.ID != id {
			continue
		}
		if r.Error != nil {
			return errors.New(method + ": " + r.Error.Message)
		}
		if res != nil {
			return json.Unmarshal(r.Result, res)
		}
		return nil
	}
}

func cdpVersion(ctx context.Context, ip, token string) (string, error) {
	var last error
	for wait := time.Millisecond; ctx.Err() == nil; wait = min(wait*2, 50*time.Millisecond) {
		p, err := dialCDP(ctx, ip, token)
		if err == nil {
			var v struct{ Product string }
			err = p.call(ctx, "", "Browser.getVersion", map[string]any{}, &v)
			p.close()
			if err == nil {
				return v.Product, nil
			}
		}
		last = err
		time.Sleep(wait)
	}
	return "", fmt.Errorf("%w (last: %w)", ctx.Err(), last)
}

// eval runs expr in the page target whose URL starts with prefix.
func (p *cdp) eval(ctx context.Context, prefix, expr string) (string, error) {
	var t struct {
		TargetInfos []struct{ TargetID, Type, URL string } `json:"targetInfos"`
	}
	if err := p.call(ctx, "", "Target.getTargets", map[string]any{}, &t); err != nil {
		return "", err
	}
	for _, ti := range t.TargetInfos {
		if ti.Type != "page" || !strings.HasPrefix(ti.URL, prefix) {
			continue
		}
		var a struct{ SessionID string }
		if err := p.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, &a); err != nil {
			return "", err
		}
		defer p.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": a.SessionID}, nil) //nolint:errcheck // best effort
		var r struct {
			Result struct {
				Value any `json:"value"`
			} `json:"result"`
			ExceptionDetails *struct {
				Text      string `json:"text"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if err := p.call(ctx, a.SessionID, "Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true}, &r); err != nil {
			return "", err
		}
		if e := r.ExceptionDetails; e != nil {
			msg := e.Text
			if e.Exception != nil {
				msg += " " + e.Exception.Description
			}
			return "", errors.New("exception: " + msg)
		}
		switch v := r.Result.Value.(type) {
		case string:
			return v, nil
		default:
			b, _ := json.Marshal(v)
			return string(b), nil
		}
	}
	return "", fmt.Errorf("no page at %s", prefix)
}

func openPage(ctx context.Context, ip, token, url, context string) error {
	p, err := dialCDP(ctx, ip, token)
	if err != nil {
		return err
	}
	defer p.close()
	params := map[string]any{"url": url}
	if context != "" {
		params["browserContextId"] = context
	}
	if err := p.call(ctx, "", "Target.createTarget", params, nil); err != nil {
		return err
	}
	for ctx.Err() == nil {
		if s, err := p.eval(ctx, url, "document.readyState"); err == nil && s == "complete" {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return ctx.Err()
}

const randExpr = `JSON.stringify({math: Math.random(), crypto: crypto.getRandomValues(new Uint32Array(2)).join('-'), uuid: crypto.randomUUID ? crypto.randomUUID() : 'insecure-context', now: Date.now()})`

// ---- memory ---------------------------------------------------------------

func smaps(pid int) map[string]int64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // procfs
	out := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) == 3 && fs[2] == "kB" {
			v, _ := strconv.ParseInt(fs[1], 10, 64)
			out[strings.TrimSuffix(fs[0], ":")] = v
		}
	}
	return out
}

func cgroupMem() map[string]int64 {
	b, _ := os.ReadFile("/proc/self/cgroup")
	path := strings.TrimSpace(strings.TrimPrefix(string(b), "0::"))
	out := map[string]int64{}
	if v, err := os.ReadFile("/sys/fs/cgroup" + path + "/memory.current"); err == nil { //nolint:gosec // the spike's own cgroup in cgroupfs
		out["current"], _ = strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
	}
	if v, err := os.ReadFile("/sys/fs/cgroup" + path + "/memory.stat"); err == nil { //nolint:gosec // the spike's own cgroup in cgroupfs
		for _, l := range strings.Split(string(v), "\n") {
			fs := strings.Fields(l)
			if len(fs) == 2 && (fs[0] == "anon" || fs[0] == "file" || fs[0] == "shmem" || fs[0] == "file_mapped") {
				out[fs[0]], _ = strconv.ParseInt(fs[1], 10, 64)
			}
		}
	}
	return out
}

func memSummary(cs []*clone) map[string]any {
	keys := []string{"Rss", "Pss", "Pss_Anon", "Pss_File", "Shared_Clean", "Private_Clean", "Private_Dirty", "Anonymous"}
	sum := map[string]int64{}
	var per []int64
	live := 0
	for _, c := range cs {
		if c.m == nil || c.Err != "" {
			continue
		}
		s := smaps(c.m.Pid())
		live++
		for _, k := range keys {
			sum[k] += s[k]
		}
		per = append(per, s["Pss"])
	}
	self := smaps(os.Getpid())
	out := map[string]any{"clones": live, "sumKiB": sum, "harnessPssKiB": self["Pss"], "cgroup": cgroupMem()}
	if live > 0 {
		avg := map[string]float64{}
		for _, k := range keys {
			avg[k+"MiB"] = math.Round(float64(sum[k])/float64(live)/1024*10) / 10
		}
		out["perCloneAvg"] = avg
		total := float64(sum["Pss"] + self["Pss"])
		out["pssPerCloneMiB"] = math.Round(total/float64(live)/1024*10) / 10
		out["clonesPerGiB"] = math.Round(float64(live)*1024*1024/total*10) / 10
		slices.Sort(per)
		out["pssMaxMiB"] = float64(per[len(per)-1]) / 1024
	}
	return out
}

// ---- stats ----------------------------------------------------------------

func pct(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	slices.Sort(s)
	i := int(math.Ceil(p*float64(len(s)))) - 1
	return s[max(i, 0)]
}

func phaseStats(cs []*clone) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"spawn", "prefetch", "loaded", "identity", "net", "claim", "cdp"} {
		var v []float64
		for _, c := range cs {
			if x, ok := c.Ms[k]; ok && c.Err == "" {
				v = append(v, x)
			}
		}
		if len(v) > 0 {
			out[k] = map[string]float64{"p50": pct(v, .5), "p95": pct(v, .95), "max": pct(v, 1), "min": pct(v, 0)}
		}
	}
	return out
}

func uniq(vals []string) int {
	m := map[string]bool{}
	for _, v := range vals {
		m[v] = true
	}
	return len(m)
}

// ---- burst ----------------------------------------------------------------

func readOffsets(path string) []uint64 {
	b, err := os.ReadFile(path) //nolint:gosec // the -prefetch file the operator named
	if err != nil {
		return nil
	}
	var o []uint64
	_ = json.Unmarshal(b, &o)
	return o
}

func burst(ctx context.Context, res map[string]any) error {
	o := restoreOpts{snap: *snapName, claim: true}
	if *netlinkFlag {
		o.gwMAC, _ = fc.BridgeMAC(bridge)
	}
	if *backend == "uffd" {
		ps, err := fc.NewPageServer(*work + "/snaps/" + *snapName + "/mem.snap")
		if err != nil {
			return err
		}
		defer ps.Close() //nolint:errcheck // end of run
		o.ps = ps
		pfPath := *prefetch
		if pfPath == "" && *record == "" {
			// Default to ws.json in the snapshot directory when recorded.
			cand := *work + "/snaps/" + *snapName + "/ws.json"
			if _, err := os.Stat(cand); err == nil {
				pfPath = cand
			}
		}
		if pfPath != "" && *prefetchMode != "off" {
			offs := readOffsets(pfPath)
			window := 0
			switch *prefetchMode {
			case "fault-order":
				window = 1
			case "window", "after-load":
				window = 512
			}
			o.plan = ps.CompilePrefetch(offs, 4096, window)
			res["prefetchPages"] = o.plan.Pages()
			res["prefetchRuns"] = o.plan.Runs()
		}
	}
	preMs := make([]*fc.Machine, *n)
	preDirs := make([]string, *n)
	preCons := make([]*os.File, *n)
	if *prespawn {
		var pwg sync.WaitGroup
		for i := range *n {
			pwg.Add(1)
			go func() {
				defer pwg.Done()
				dir := fmt.Sprintf("%s/runs/c%d", *work, i)
				_ = os.RemoveAll(dir)
				_ = os.MkdirAll(dir, 0o700)
				cf, _ := logFile(dir + "/console.log")
				m, err := fc.Spawn(ctx, fc.Process{Binary: *fcBin, Dir: dir, ID: fmt.Sprintf("fc%d", i), Console: cf})
				if err == nil {
					preMs[i], preDirs[i], preCons[i] = m, dir, cf
				}
			}()
		}
		pwg.Wait()
	}
	res["memBefore"] = cgroupMem()
	cpu0 := cpuCounters()
	cs := make([]*clone, *n)
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := range *n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			oo := o
			oo.record = *record != "" && i == 0
			oo.preM, oo.preDir, oo.preConsole = preMs[i], preDirs[i], preCons[i]
			cs[i] = restore(ctx, i, oo)
		}()
	}
	wg.Wait()
	res["wallMs"] = ms(time.Since(t0))
	res["cpuDuringRestore"] = cpuDelta(cpu0, cpuCounters(), time.Since(t0))
	defer func() {
		for _, c := range cs {
			c.stop()
		}
		if *record != "" && cs[0].us != nil {
			offs := cs[0].recorded
			if len(offs) == 0 {
				offs = cs[0].us.Recorded()
			}
			b, _ := json.Marshal(offs)
			_ = safefile.WriteAtomic(*record, b, 0o644)
		}
		res["clones"] = cs
	}()
	fails := 0
	var rnd, crnd, mrnd, uuids, boot []string
	var skews []float64
	for _, c := range cs {
		if c.Err != "" {
			fails++
			log.Printf("clone %d: %s", c.I, c.Err)
			continue
		}
		rnd = append(rnd, c.Guest.Rand)
		boot = append(boot, c.Guest.BootID)
		skews = append(skews, math.Abs(c.SkewMs))
	}
	res["failures"] = fails
	res["phases"] = phaseStats(cs)
	var cpus, guest, kern []float64
	var faults []float64
	for _, c := range cs {
		if c.Err == "" {
			cpus = append(cpus, c.CPUms)
			guest = append(guest, c.CPU["guest"])
			kern = append(kern, c.CPU["hostKernel"])
			if c.us != nil {
				faults = append(faults, float64(c.us.Faults.Load()))
			}
		}
	}
	res["cpuMsPerClone"] = map[string]float64{"p50": pct(cpus, .5), "p95": pct(cpus, .95), "guestP50": pct(guest, .5), "hostKernelP50": pct(kern, .5)}
	if len(faults) > 0 {
		res["uffdFaultsAtReady"] = map[string]float64{"p50": pct(faults, .5), "max": pct(faults, 1)}
	}
	log.Printf("cpu: %v cpuMs/clone %v faults %v", res["cpuDuringRestore"], res["cpuMsPerClone"], res["uffdFaultsAtReady"])
	log.Printf("burst n=%d backend=%s: %d failed; phases %v", *n, *backend, fails, res["phases"])
	time.Sleep(*hold)
	if *record != "" && *recordCDP && cs[0].us != nil {
		cs[0].recorded = cs[0].us.Recorded()
	}
	res["memReady"] = memSummary(cs)
	log.Printf("memory ready: %v", res["memReady"])
	// Page-level randomness and per-clone browser contexts.
	var ctxIDs []string
	var mu sync.Mutex
	var wg2 sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, c := range cs {
		if c.Err != "" {
			continue
		}
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
			defer cancel()
			p, err := dialCDP(cctx, c.IP, c.token)
			if err != nil {
				log.Printf("clone %d: post-ready dialCDP: %v", c.I, err)
				return
			}
			defer p.close()
			s, err := p.eval(cctx, "about:blank", randExpr)
			var r struct {
				Math   float64
				Crypto string
				UUID   string
			}
			if err == nil && json.Unmarshal([]byte(s), &r) == nil {
				mu.Lock()
				mrnd = append(mrnd, strconv.FormatFloat(r.Math, 'g', -1, 64))
				crnd = append(crnd, r.Crypto)
				uuids = append(uuids, r.UUID)
				mu.Unlock()
			} else if err != nil {
				log.Printf("clone %d: page eval: %v", c.I, err)
			}
			var bc struct{ BrowserContextID string }
			if err := p.call(cctx, "", "Target.createBrowserContext", map[string]any{}, &bc); err == nil {
				mu.Lock()
				ctxIDs = append(ctxIDs, bc.BrowserContextID)
				mu.Unlock()
				if *use {
					if err := openPage(cctx, c.IP, c.token, "http://127.0.0.1:8080/", bc.BrowserContextID); err != nil {
						log.Printf("clone %d: open app: %v", c.I, err)
					}
				}
			} else {
				log.Printf("clone %d: createBrowserContext: %v", c.I, err)
			}
		}()
	}
	wg2.Wait()
	res["identity"] = map[string]any{
		"live": len(rnd), "uniqueGuestGetrandom": uniq(rnd), "uniqueBootID": uniq(boot),
		"pagesSampled": len(mrnd), "uniqueMathRandom": uniq(mrnd), "uniqueCryptoGetRandomValues": uniq(crnd), "uniqueRandomUUID": uniq(uuids),
		"uniqueBrowserContextIDs": uniq(ctxIDs), "browserContexts": len(ctxIDs),
		"guestClockSkewBeforeFixMs": map[string]float64{"p50": pct(skews, .5), "max": pct(skews, 1)},
	}
	log.Printf("identity: %v", res["identity"])
	if *use {
		time.Sleep(*hold)
		res["memAfterUse"] = memSummary(cs)
		log.Printf("memory after use: %v", res["memAfterUse"])
	}
	return nil
}

// ---- fork -----------------------------------------------------------------

func startHostApp() (*exec.Cmd, error) {
	logf, _ := logFile(*work + "/logs/hostapp.log")
	app, err := safeexec.Abs(*work + "/bin/fcapp")
	if err != nil {
		return nil, err
	}
	cmd := app.Command(context.Background(), "-addr", appAddr, "-tls-addr", tlsAddr, "-cert", *work+"/tls/server.pem", "-key", *work+"/tls/server.key")
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	for range 100 {
		if c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", appAddr); err == nil {
			_ = c.Close()
			return cmd, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cmd, errors.New("host app did not start")
}

const appURL = "http://127.0.0.1:8080/?ext=ws://" + appAddr + "/ws"

const checkExpr = `(async () => {
  const before = JSON.parse(snapshot());
  const local = await ping('local', 'ping', 2000);
  const ext = await ping('ext', 'ping', 2000);
  const me = await fetch('/me').then(r => r.json()).catch(e => ({error: String(e)}));
  const tls = await fetch('https://` + tlsAddr + `/tls').then(r => r.json()).catch(e => ({error: String(e)}));
  return JSON.stringify({before, local, ext, me, tls, rnd: JSON.parse(` + randExpr + `)});
})()`

// tlsTwice fetches the TLS endpoint twice over two connections (the server
// closes each): the second resumes when the browser caches TLS sessions.
const tlsTwice = `(async () => { const a = await fetch('https://` + tlsAddr + `/tls').then(r => r.json()).catch(e => ({error: String(e)})); const b = await fetch('https://` + tlsAddr + `/tls').then(r => r.json()).catch(e => ({error: String(e)})); return JSON.stringify([a, b]); })()`

func fork(ctx context.Context, res map[string]any) error {
	app, err := startHostApp()
	if err != nil {
		return err
	}
	defer func() { _ = app.Process.Kill(); _ = app.Wait() }()
	src := restore(ctx, 200, restoreOpts{snap: *snapName, claim: true})
	defer src.stop()
	if src.Err != "" {
		return errors.New("source: " + src.Err)
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := openPage(cctx, src.IP, src.token, appURL, ""); err != nil {
		return fmt.Errorf("source page: %w", err)
	}
	p, err := dialCDP(cctx, src.IP, src.token)
	if err != nil {
		return err
	}
	// The host's test certificate is self-signed; forks inherit this.
	if err := p.call(cctx, "", "Security.setIgnoreCertificateErrors", map[string]any{"ignore": true}, nil); err != nil {
		log.Printf("setIgnoreCertificateErrors: %v", err)
	}
	if _, err := p.eval(cctx, "http://127.0.0.1:8080/", "login('alice').then(JSON.stringify)"); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if s, err := p.eval(cctx, "http://127.0.0.1:8080/", tlsTwice); err == nil {
		res["sourceTLSControl"] = json.RawMessage(s)
	} else {
		res["sourceTLSControl"] = err.Error()
	}
	pre, err := p.eval(cctx, "http://127.0.0.1:8080/", checkExpr)
	p.close()
	if err != nil {
		return fmt.Errorf("source check: %w", err)
	}
	res["sourceBefore"] = json.RawMessage(pre)
	log.Printf("source before fork: %s", pre)
	// Live snapshot: the source pauses only while its memory is written.
	snap := *work + "/snaps/fork"
	_ = os.MkdirAll(snap, 0o750)
	t0 := time.Now()
	if err := src.m.Pause(ctx); err != nil {
		return err
	}
	if err := src.m.Snapshot(ctx, snap+"/vm.snap", snap+"/mem.snap"); err != nil {
		return err
	}
	if err := src.m.Resume(ctx); err != nil {
		return err
	}
	res["sourcePausedMs"] = ms(time.Since(t0))
	log.Printf("live snapshot: source paused %.0f ms", ms(time.Since(t0)))
	forks := make([]*clone, *n)
	var wg sync.WaitGroup
	t1 := time.Now()
	for i := range *n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			forks[i] = restore(ctx, 300+i, restoreOpts{snap: "fork", rebindFrom: src.token})
		}()
	}
	wg.Wait()
	res["forkWallMs"] = ms(time.Since(t1))
	defer func() {
		for _, f := range forks {
			f.stop()
		}
	}()
	res["forkPhases"] = phaseStats(forks)
	log.Printf("forks: %v", res["forkPhases"])
	checks := make([]json.RawMessage, *n)
	later := make([]json.RawMessage, *n)
	for i, f := range forks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f.Err != "" {
				checks[i] = json.RawMessage(strconv.Quote("error: " + f.Err))
				return
			}
			fctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			p, err := dialCDP(fctx, f.IP, f.token)
			if err != nil {
				checks[i] = json.RawMessage(strconv.Quote("cdp: " + err.Error()))
				return
			}
			defer p.close()
			s, err := p.eval(fctx, "http://127.0.0.1:8080/", checkExpr)
			if err != nil {
				s = strconv.Quote(err.Error())
			}
			checks[i] = json.RawMessage(s)
			time.Sleep(4 * time.Second)
			s, err = p.eval(fctx, "http://127.0.0.1:8080/", checkExpr)
			if err != nil {
				s = strconv.Quote(err.Error())
			}
			later[i] = json.RawMessage(s)
		}()
	}
	wg.Wait()
	res["forks"] = forks
	res["forkChecks"] = checks
	res["forkChecksAfter4s"] = later
	if p, err := dialCDP(cctx, src.IP, src.token); err == nil {
		s, _ := p.eval(cctx, "http://127.0.0.1:8080/", checkExpr)
		res["sourceAfter"] = json.RawMessage(s)
		p.close()
	}
	res["memForks"] = memSummary(append([]*clone{src}, forks...))
	return nil
}

// ---- hibernate ------------------------------------------------------------

func fadviseDrop(path string) error {
	f, err := os.Open(path) //nolint:gosec // spike files
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

func duKiB(path string) int64 {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return 0
	}
	return st.Blocks / 2
}

func hibernate(ctx context.Context, res map[string]any) error {
	app, err := startHostApp()
	if err != nil {
		return err
	}
	defer func() { _ = app.Process.Kill(); _ = app.Wait() }()
	cur := restore(ctx, 400, restoreOpts{snap: *snapName, claim: true})
	if cur.Err != "" {
		cur.stop()
		return errors.New("session: " + cur.Err)
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	if err := openPage(cctx, cur.IP, cur.token, appURL, ""); err != nil {
		cancel()
		cur.stop()
		return err
	}
	if p, err := dialCDP(cctx, cur.IP, cur.token); err == nil {
		_ = p.call(cctx, "", "Security.setIgnoreCertificateErrors", map[string]any{"ignore": true}, nil)
		_, _ = p.eval(cctx, "http://127.0.0.1:8080/", "login('bob').then(JSON.stringify)")
		p.close()
	}
	cancel()
	time.Sleep(time.Second)
	var rounds []map[string]any
	snap := *work + "/snaps/hib"
	_ = os.MkdirAll(snap, 0o750)
	for r := range *reps * 2 {
		cold := r%2 == 1
		round := map[string]any{"cold": cold}
		t0 := time.Now()
		if err := cur.m.Pause(ctx); err != nil {
			return err
		}
		if err := cur.m.Snapshot(ctx, snap+"/vm.snap", snap+"/mem.snap"); err != nil {
			return err
		}
		round["hibernateMs"] = ms(time.Since(t0))
		cur.stop()
		round["memFileKiB"], round["stateFileKiB"] = duKiB(snap+"/mem.snap"), duKiB(snap+"/vm.snap")
		if cold {
			_ = fadviseDrop(snap + "/mem.snap")
			_ = fadviseDrop(snap + "/vm.snap")
		}
		time.Sleep(500 * time.Millisecond)
		next := restore(ctx, 400, restoreOpts{snap: "hib", keepID: cur})
		round["wake"] = next.Ms
		if next.Err != "" {
			round["error"] = next.Err
			rounds = append(rounds, round)
			res["rounds"] = rounds
			next.stop()
			return errors.New("wake: " + next.Err)
		}
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if p, err := dialCDP(wctx, next.IP, next.token); err == nil {
			s, _ := p.eval(wctx, "http://127.0.0.1:8080/", checkExpr)
			round["check"] = json.RawMessage(s)
			p.close()
		}
		cancel()
		log.Printf("round %d cold=%v: hibernate %.0f ms, wake to CDP %.0f ms", r, cold, round["hibernateMs"], next.Ms["cdp"])
		rounds = append(rounds, round)
		cur = next
	}
	cur.stop()
	res["rounds"] = rounds
	var warm, coldv []float64
	for _, r := range rounds {
		w := r["wake"].(map[string]float64)["cdp"]
		if r["cold"].(bool) {
			coldv = append(coldv, w)
		} else {
			warm = append(warm, w)
		}
	}
	res["wakeWarmMs"] = map[string]float64{"p50": pct(warm, .5), "max": pct(warm, 1)}
	res["wakeColdMs"] = map[string]float64{"p50": pct(coldv, .5), "max": pct(coldv, 1)}
	return nil
}
