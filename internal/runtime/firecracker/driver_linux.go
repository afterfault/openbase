// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// agentPort is the session agent's port inside the microVM.
const agentPort = 9223

// Driver runs each session in a microVM restored from the base snapshot.
// It is experimental: there is no jailer, no per-session firewall and no
// state across control-plane restarts (docs/runtimes/firecracker.md).
type Driver struct {
	cfg      Config
	base     Base
	policy   string
	pages    *PageServer
	prefetch []uint64
	events   chan runtime.Event
	// diff is true when checkpoints are diff snapshots
	// (Config.FullCheckpoints off): microVMs load with dirty page tracking.
	diff bool

	mu    sync.Mutex
	vms   map[string]*vm
	slots map[int]bool
}

type vm struct {
	id, session, dir string
	slot             int
	addr, gateway    netip.Addr
	mac, tap         string
	m                *Machine
	us               *UffdSession
	console          *os.File
	paused, removed  bool
	// op orders pause, resume and checkpoint, which all change the vCPUs'
	// state.
	op sync.Mutex
	// image is the memory file the guest's memory equals but for the pages
	// written since (the dirty page log): the file it was restored from,
	// then its last checkpoint's. Open, it outlives a deleted checkpoint.
	// Nil when unknown, as after a failed snapshot: the next checkpoint is
	// then full. Guarded by op.
	image *os.File
	// last describes the last checkpoint (tests read it). Guarded by op.
	last checkpointStats
	// release frees the host resources the microVM held (its tap and page
	// server) exactly once, whether it was removed or crashed. Its slot is
	// freed only after, so a tap of the same name is never another VM's.
	release sync.Once
}

var (
	_ runtime.Runtime          = (*Driver)(nil)
	_ runtime.Pauser           = (*Driver)(nil)
	_ runtime.Checkpointer     = (*Driver)(nil)
	_ runtime.LiveCheckpointer = (*Driver)(nil)
	_ runtime.HostReporter     = (*Driver)(nil)
	_ runtime.Maintainer       = (*Driver)(nil)
)

// New reads the base snapshot's settings; Ping checks the host.
func New(cfg Config) (*Driver, error) {
	if !cfg.Subnet.IsValid() || !cfg.Subnet.Addr().Is4() || cfg.Subnet.Bits() > 29 {
		return nil, errors.New("firecracker: the subnet must be an IPv4 prefix of /29 or wider")
	}
	if cfg.Dir == "" || cfg.Snapshot == "" || cfg.Binary == "" || cfg.Bridge == "" {
		return nil, errors.New("firecracker: dir, snapshot, binary and bridge are required")
	}
	if err := checkBridge(cfg.Bridge); err != nil {
		return nil, err
	}
	if err := checkSocketDir(cfg.Dir); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(cfg.Snapshot, "base.json"))
	if err != nil {
		return nil, fmt.Errorf("firecracker: base snapshot settings: %w", err)
	}
	d := &Driver{cfg: cfg, events: make(chan runtime.Event, 1024), vms: map[string]*vm{}, slots: map[int]bool{}}
	if err := json.Unmarshal(b, &d.base); err != nil {
		return nil, fmt.Errorf("firecracker: base.json: %w", err)
	}
	if d.base.PoolToken == "" {
		return nil, errors.New("firecracker: base.json has no pool token")
	}
	sum := sha256.Sum256(append(b, cfg.Subnet.String()...))
	d.policy = hex.EncodeToString(sum[:])
	if cfg.Uffd {
		if d.pages, err = NewPageServer(filepath.Join(cfg.Snapshot, "mem.snap")); err != nil {
			return nil, err
		}
		// A working set recorded on an earlier restore (fcspike burst
		// -record) is copied in ahead of the faults.
		if ws, err := os.ReadFile(filepath.Join(cfg.Snapshot, "ws.json")); err == nil {
			_ = json.Unmarshal(ws, &d.prefetch)
		}
	}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "vms"), 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.checkpoints(), 0o700); err != nil {
		return nil, err
	}
	if !cfg.FullCheckpoints {
		if err := exactHoles(cfg.checkpoints()); err != nil {
			return nil, err
		}
		d.diff = true
	}
	return d, nil
}

// Sweep removes what a control plane that crashed left on this host: its
// Firecracker processes (normally killed with it, by Pdeathsig), their tap
// devices (persistent until deleted) and their directories. Taps are named
// for this runtime (tapPrefix), so only one control plane per host may run
// it. The control plane calls it once, before it starts any microVM.
func (d *Driver) Sweep() {
	vms := filepath.Join(d.cfg.Dir, "vms") + "/"
	procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range procs {
		b, err := os.ReadFile(p) // #nosec G304 -- a numeric /proc entry from the glob above
		if err != nil {
			continue
		}
		args := strings.Split(string(b), "\x00")
		for i, a := range args {
			if a == "--api-sock" && i+1 < len(args) && strings.HasPrefix(args[i+1], vms) {
				var pid int
				if _, err := fmt.Sscanf(p, "/proc/%d/cmdline", &pid); err == nil {
					_ = unix.Kill(pid, unix.SIGKILL)
				}
			}
		}
	}
	if links, err := net.Interfaces(); err == nil {
		for _, l := range links {
			if isTap(l.Name) {
				_ = ip("link", "del", l.Name)
			}
		}
	}
	_ = os.RemoveAll(vms)
}

// Ping checks KVM, the binary, the snapshot and the bridge.
func (d *Driver) Ping(context.Context) error {
	if err := unix.Access("/dev/kvm", unix.R_OK|unix.W_OK); err != nil {
		return fmt.Errorf("firecracker: /dev/kvm: %w", err)
	}
	for _, p := range []string{d.cfg.Binary, filepath.Join(d.cfg.Snapshot, "vm.snap"), filepath.Join(d.cfg.Snapshot, "mem.snap")} {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("firecracker: %w", err)
		}
	}
	if _, err := net.InterfaceByName(d.cfg.Bridge); err != nil {
		return fmt.Errorf("firecracker: bridge %s: %w", d.cfg.Bridge, err)
	}
	return nil
}

// Start restores the base snapshot and claims its warm agent for the session.
func (d *Driver) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	if err := d.startable(l); err != nil {
		return runtime.Instance{}, err
	}
	claim := contract.ClaimRequest{SessionID: l.SessionID, Token: l.Token, Config: l.Config}
	image := d.openImage(d.cfg.Snapshot)
	v, err := d.restore(ctx, d.cfg.Snapshot, l.SessionID, &claim)
	if err != nil {
		closeImage(image)
		return runtime.Instance{}, err
	}
	d.setImage(v, image)
	return d.instance(v), nil
}

// startable refuses what a restored warm agent cannot become.
func (d *Driver) startable(l runtime.Launch) error {
	if l.FunctionVolume != "" {
		return fmt.Errorf("%w: function sessions need a shared volume", runtime.ErrUnsupported)
	}
	if why := contract.WarmBypass(d.base.Config, l.Config); why != "" {
		return fmt.Errorf("%w: the session needs a fresh browser (%s); the firecracker runtime only restores its base snapshot", runtime.ErrUnsupported, why)
	}
	if l.ControlURL != d.base.ControlURL {
		return fmt.Errorf("%w: the base snapshot's agent reports to %s, not %s", runtime.ErrUnsupported, d.base.ControlURL, l.ControlURL)
	}
	return nil
}

// restore starts a microVM from a snapshot directory with a new identity:
// its own tap, MAC and address, the host's clock and the session ID. The
// guest's kernel reseeds its random number generator itself (VM generation
// ID). For a start from the base snapshot (claim set), the warm agent is
// claimed over vsock too. Only then does the tap join the bridge, as an
// isolated port: two copies never answer for the same address, no clone can
// reach another, and the pool token every clone shares is refused by every
// agent the network can reach.
func (d *Driver) restore(ctx context.Context, snap, session string, claim *contract.ClaimRequest) (_ *vm, err error) {
	base := claim != nil
	v := &vm{id: "fc-" + randHex(8), session: session}
	d.mu.Lock()
	for d.slots[v.slot] {
		v.slot++
	}
	d.slots[v.slot] = true
	d.mu.Unlock()
	defer func() {
		if err != nil {
			d.drop(v)
		}
	}()
	if v.addr, v.gateway, v.mac, err = identity(d.cfg.Subnet, v.slot); err != nil {
		return nil, err
	}
	v.tap = tapName(v.slot)
	v.dir = filepath.Join(d.cfg.Dir, "vms", v.id)
	if err = os.MkdirAll(v.dir, 0o700); err != nil {
		return nil, err
	}
	if v.console, err = safefile.CreateFile(filepath.Join(v.dir, "console.log"), 0o600); err != nil {
		return nil, err
	}
	_ = ip("link", "del", v.tap)
	// The tap stays down, carrying nothing, until it joins the bridge.
	if err = ip("tuntap", "add", "dev", v.tap, "mode", "tap"); err != nil {
		return nil, err
	}
	r := Restore{State: filepath.Join(snap, "vm.snap"), Mem: filepath.Join(snap, "mem.snap"), Tap: v.tap, Vsock: filepath.Join(v.dir, "v.sock"),
		TrackDirtyPages: d.diff}
	if base && d.pages != nil {
		r.UffdSocket = filepath.Join(v.dir, "uffd.sock")
		if v.us, err = d.pages.Listen(r.UffdSocket, false); err != nil {
			return nil, err
		}
		if len(d.prefetch) > 0 {
			us := v.us
			go func() {
				select {
				case <-us.Ready():
					us.Prefetch(d.prefetch, 4096)
				case <-time.After(time.Minute):
				}
			}()
		}
	}
	if v.m, err = Spawn(ctx, Process{Binary: d.cfg.Binary, Dir: v.dir, ID: v.id, Console: v.console}); err != nil {
		return nil, err
	}
	if err = v.m.Restore(ctx, r); err != nil {
		return nil, err
	}
	rep, err := GuestCall(ctx, r.Vsock, GuestRequest{Op: "identity", MAC: v.mac, IP: v.addr.String(), Prefix: d.cfg.Subnet.Bits(),
		Gateway: v.gateway.String(), UnixNanos: time.Now().UnixNano(), Session: session})
	if err == nil && !rep.OK {
		err = errors.New(rep.Error)
	}
	if err != nil {
		return nil, fmt.Errorf("firecracker: guest identity: %w", err)
	}
	if claim != nil {
		body, merr := json.Marshal(claim)
		if merr != nil {
			return nil, merr
		}
		if _, err = GuestCall(ctx, r.Vsock, GuestRequest{Op: "claim", Token: d.base.PoolToken, Claim: body}); err != nil {
			return nil, fmt.Errorf("firecracker: claim: %w", err)
		}
	}
	if err = ip("link", "set", v.tap, "master", d.cfg.Bridge); err != nil {
		return nil, err
	}
	// Isolated bridge ports forward only to the bridge's own (host) port.
	if err = ip("link", "set", v.tap, "type", "bridge_slave", "isolated", "on"); err != nil {
		return nil, err
	}
	if err = ip("link", "set", v.tap, "up"); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.vms[v.id] = v
	d.mu.Unlock()
	go d.watch(v)
	return v, nil
}

// identity derives slot's address, gateway and MAC from the subnet.
func identity(subnet netip.Prefix, slot int) (addr, gateway netip.Addr, mac string, err error) {
	p := subnet.Masked()
	b := p.Addr().As4()
	first := binary.BigEndian.Uint32(b[:])
	size := uint64(1) << (32 - p.Bits())
	// Network, gateway and broadcast take three addresses.
	if slot < 0 || uint64(slot)+3 >= size { //nolint:gosec // slot >= 0 is checked first
		return addr, gateway, "", fmt.Errorf("firecracker: subnet %s is full", subnet)
	}
	var a, g [4]byte
	binary.BigEndian.PutUint32(a[:], first+uint32(slot)+2) //nolint:gosec // bounded by size above
	binary.BigEndian.PutUint32(g[:], first+1)
	return netip.AddrFrom4(a), netip.AddrFrom4(g), fmt.Sprintf("06:00:%02x:%02x:%02x:%02x", a[0], a[1], a[2], a[3]), nil
}

func (d *Driver) watch(v *vm) {
	<-v.m.Exited()
	d.mu.Lock()
	removed := v.removed
	d.mu.Unlock()
	if removed {
		return
	}
	// A crashed microVM gives up its tap at once; the session layer removes
	// the rest when it ends the session.
	d.release(v)
	select {
	case d.events <- runtime.Event{SessionID: v.session}:
	default: // the maintenance sweep inspects it anyway
	}
}

// drop ends a microVM and frees everything it held.
func (d *Driver) drop(v *vm) {
	d.mu.Lock()
	v.removed = true
	delete(d.vms, v.id)
	d.mu.Unlock()
	if v.m != nil {
		v.m.Kill()
	}
	d.setImage(v, nil)
	d.release(v)
	if v.console != nil {
		_ = v.console.Close()
	}
	if v.dir != "" {
		_ = os.RemoveAll(v.dir)
	}
	d.mu.Lock()
	delete(d.slots, v.slot)
	d.mu.Unlock()
}

// release deletes the microVM's tap (and with it its bridge port) and stops
// its page server, once.
func (d *Driver) release(v *vm) {
	v.release.Do(func() {
		if v.us != nil {
			_ = v.us.Close()
		}
		if v.tap != "" {
			_ = ip("link", "del", v.tap)
		}
	})
}

func (d *Driver) instance(v *vm) runtime.Instance {
	d.mu.Lock()
	defer d.mu.Unlock()
	code := v.m.ExitCode()
	return runtime.Instance{ID: v.id, SessionID: v.session, AgentURL: agentURL(v), Running: code < 0, Paused: v.paused && code < 0, ExitCode: max(code, 0)}
}

func agentURL(v *vm) string { return fmt.Sprintf("http://%s", netip.AddrPortFrom(v.addr, agentPort)) }

func (d *Driver) get(id string) (*vm, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.vms[id]
	if !ok {
		return nil, contract.ErrNotFound
	}
	return v, nil
}

// Inspect reports a microVM this driver started.
func (d *Driver) Inspect(_ context.Context, id string) (runtime.Instance, error) {
	v, err := d.get(id)
	if err != nil {
		return runtime.Instance{}, err
	}
	return d.instance(v), nil
}

// List reports every microVM this driver started.
func (d *Driver) List(context.Context) ([]runtime.Instance, error) {
	d.mu.Lock()
	vs := make([]*vm, 0, len(d.vms))
	for _, v := range d.vms {
		vs = append(vs, v)
	}
	d.mu.Unlock()
	out := make([]runtime.Instance, 0, len(vs))
	for _, v := range vs {
		out = append(out, d.instance(v))
	}
	return out, nil
}

// Remove ends a microVM; an unknown one is already gone.
func (d *Driver) Remove(_ context.Context, id string) error {
	if v, err := d.get(id); err == nil {
		d.drop(v)
	}
	return nil
}

// Watch reports microVMs that exited by themselves.
func (d *Driver) Watch(ctx context.Context, notify func(runtime.Event)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-d.events:
			notify(e)
		}
	}
}

// Pause freezes a microVM's vCPUs; its memory stays resident.
func (d *Driver) Pause(ctx context.Context, id string) error { return d.setPaused(ctx, id, true) }

// Resume continues a paused microVM.
func (d *Driver) Resume(ctx context.Context, id string) error { return d.setPaused(ctx, id, false) }

func (d *Driver) setPaused(ctx context.Context, id string, paused bool) error {
	v, err := d.get(id)
	if err != nil {
		return err
	}
	v.op.Lock()
	defer v.op.Unlock()
	d.mu.Lock()
	same := v.paused == paused
	d.mu.Unlock()
	if same {
		return nil
	}
	if paused {
		err = v.m.Pause(ctx)
	} else {
		err = v.m.Resume(ctx)
	}
	if err == nil {
		d.mu.Lock()
		v.paused = paused
		d.mu.Unlock()
	}
	return err
}

// Checkpoint writes a snapshot of a microVM, which keeps running: its vCPUs
// stop only while Firecracker writes the snapshot, then go on where they
// were, with the same session, address and connections. A microVM that was
// paused stays paused.
//
// With diff checkpoints the vCPUs stop only while Firecracker writes the
// pages the guest wrote since its last snapshot or restore. Every other page
// equals the microVM's image, which nothing writes, so it is copied from
// there once the vCPUs run again, and the checkpoint is still the guest as it
// was when they stopped. A failed snapshot or copy forgets the image, since
// Firecracker may have marked pages clean that it did not write; the next
// checkpoint is then full.
//
// The files are not synced to disk: a checkpoint serves forks on this host
// while it runs, and Restore refuses one written before the host restarted.
func (d *Driver) Checkpoint(ctx context.Context, id string) (string, error) {
	v, err := d.get(id)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(filepath.Join(d.cfg.Snapshot, "mem.snap"))
	if err != nil {
		return "", err
	}
	root := d.cfg.checkpoints()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	// Guest memory, and room for the device state.
	if err := hasRoom(root, info.Size()+1<<20); err != nil {
		return "", err
	}
	snap := randHex(12)
	dir := filepath.Join(root, snap)
	mem := filepath.Join(dir, "mem.snap")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	if err := writeBoot(dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	v.op.Lock()
	defer v.op.Unlock()
	diff := d.diff && v.image != nil
	d.mu.Lock()
	paused := v.paused
	d.mu.Unlock()
	t0 := time.Now()
	if !paused {
		if err := v.m.Pause(ctx); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	err = v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "vm.snap"), Mem: mem, Diff: diff, Sync: d.cfg.syncCheckpoints})
	if !paused {
		// The source resumes whether or not the snapshot was written, even
		// when the caller has gone.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		rerr := v.m.Resume(rctx)
		cancel()
		if err == nil && rerr != nil {
			err = fmt.Errorf("firecracker: resume after the snapshot: %w", rerr)
		}
	}
	st := checkpointStats{pause: time.Since(t0), diff: diff, written: info.Size()}
	if err == nil && diff {
		t1 := time.Now()
		st.written, err = fillHoles(mem, v.image)
		st.fill = time.Since(t1)
	}
	if err != nil {
		d.setImageLocked(v, nil)
		_ = os.RemoveAll(dir)
		return "", err
	}
	v.last = st
	d.setImageLocked(v, d.openFile(mem))
	return snap, nil
}

// checkpointStats describes a checkpoint: how long the vCPUs stopped, whether
// it was a diff, the bytes Firecracker wrote and how long the copy took.
type checkpointStats struct {
	pause, fill time.Duration
	diff        bool
	written     int64
}

// openImage opens the memory file of snapshot directory snap, which a
// microVM about to be restored from it will equal: the image its first diff
// checkpoint is completed from. It is nil without diff checkpoints, or on an
// error, after which that first checkpoint is full.
func (d *Driver) openImage(snap string) *os.File {
	return d.openFile(filepath.Join(snap, "mem.snap"))
}

func (d *Driver) openFile(mem string) *os.File {
	if !d.diff {
		return nil
	}
	f, err := os.Open(mem) // #nosec G304 -- a snapshot file this driver names
	if err != nil {
		return nil
	}
	return f
}

func closeImage(f *os.File) {
	if f != nil {
		_ = f.Close()
	}
}

// setImage replaces a microVM's image; a removed microVM keeps none.
func (d *Driver) setImage(v *vm, f *os.File) {
	v.op.Lock()
	defer v.op.Unlock()
	d.mu.Lock()
	removed := v.removed
	d.mu.Unlock()
	if removed {
		closeImage(f)
		f = nil
	}
	d.setImageLocked(v, f)
}

func (d *Driver) setImageLocked(v *vm, f *os.File) {
	closeImage(v.image)
	v.image = f
}

// LiveCheckpoints is true: Checkpoint leaves the microVM running.
func (d *Driver) LiveCheckpoints() bool { return true }

// SnapshotTTL is how long Maintain keeps a checkpoint.
func (d *Driver) SnapshotTTL() time.Duration { return d.cfg.CheckpointTTL }

// DeleteSnapshot removes a checkpoint. microVMs restored from it keep their
// memory: each maps the file, which outlives its name until they end.
func (d *Driver) DeleteSnapshot(_ context.Context, snapshot string) error {
	if !validSnapshot(snapshot) {
		return nil
	}
	return os.RemoveAll(filepath.Join(d.cfg.checkpoints(), snapshot))
}

// validSnapshot reports whether snapshot is a checkpoint name Checkpoint
// could have made, so it is safe in a path.
func validSnapshot(snapshot string) bool {
	return len(snapshot) == 24 && strings.Trim(snapshot, "0123456789abcdef") == ""
}

// Restore starts a copy of a checkpoint with its own identity, labelled as
// session's; the session then rebinds its agent.
func (d *Driver) Restore(ctx context.Context, snapshot, session string) (runtime.Instance, error) {
	if !validSnapshot(snapshot) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	dir := filepath.Join(d.cfg.checkpoints(), snapshot)
	if _, err := os.Stat(filepath.Join(dir, "vm.snap")); err != nil {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if !sameBoot(dir) {
		return runtime.Instance{}, fmt.Errorf("%w: checkpoint %s was written before the host restarted", contract.ErrNotFound, snapshot)
	}
	image := d.openImage(dir)
	v, err := d.restore(ctx, dir, session, nil)
	if err != nil {
		closeImage(image)
		return runtime.Instance{}, err
	}
	d.setImage(v, image)
	return d.instance(v), nil
}

// Policy digests the base snapshot's settings and the address plan.
func (d *Driver) Policy() string { return d.policy }

// Maintain deletes checkpoints older than CheckpointTTL.
func (d *Driver) Maintain(context.Context, func(runtime.Event)) error {
	dir := d.cfg.checkpoints()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil //nolint:nilerr // none yet
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > d.cfg.CheckpointTTL {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// Host reports this host's CPUs and memory.
func (d *Driver) Host(context.Context) (runtime.Host, error) {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		return runtime.Host{}, err
	}
	return runtime.Host{CPUs: goruntime.NumCPU(), Memory: int64(si.Totalram) * int64(si.Unit)}, nil //nolint:gosec // host memory fits
}

func ip(args ...string) error {
	p, err := safeexec.Fixed("ip")
	if err != nil {
		return err
	}
	out, err := p.Command(context.Background(), args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ip %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
