// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// Client talks to one Firecracker process over its API socket.
type Client struct{ hc *http.Client }

// NewClient returns a client for the API socket at sock.
func NewClient(sock string) *Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}, MaxIdleConnsPerHost: 1}
	return &Client{hc: &http.Client{Transport: tr}}
}

func (c *Client) call(ctx context.Context, method, path string, body any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://firecracker"+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("firecracker %s %s: %d %s", method, path, resp.StatusCode, bytes.TrimSpace(msg))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// Put sends PUT path with a JSON body.
func (c *Client) Put(ctx context.Context, path string, body any) error {
	return c.call(ctx, http.MethodPut, path, body)
}

// Patch sends PATCH path with a JSON body.
func (c *Client) Patch(ctx context.Context, path string, body any) error {
	return c.call(ctx, http.MethodPatch, path, body)
}

// Machine is one Firecracker process and the directory it owns.
type Machine struct {
	ID, Dir string
	API     *Client
	cmd     *exec.Cmd
	exited  chan struct{}
}

// Process says how to start a Firecracker process.
type Process struct {
	Binary, Dir, ID string
	// Console receives the guest serial console and Firecracker's log.
	Console io.Writer
}

// Spawn starts Firecracker and waits until its API socket answers.
func Spawn(ctx context.Context, p Process) (*Machine, error) {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, err
	}
	sock := p.Dir + "/api.sock"
	_ = os.Remove(sock)
	prog, err := safeexec.Abs(p.Binary)
	if err != nil {
		return nil, err
	}
	// The process outlives ctx, which only bounds the wait for its socket.
	cmd := prog.Command(context.Background(), "--api-sock", sock, "--id", p.ID, "--level", "Warn")
	cmd.Dir = p.Dir
	cmd.Stdout, cmd.Stderr = p.Console, p.Console
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	m := &Machine{ID: p.ID, Dir: p.Dir, API: NewClient(sock), cmd: cmd, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(m.exited) }()
	wait := 200 * time.Microsecond
	for {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err == nil {
			_ = c.Close()
			return m, nil
		}
		select {
		case <-ctx.Done():
			m.Kill()
			return nil, ctx.Err()
		case <-m.exited:
			return nil, errors.New("firecracker exited before its API socket opened")
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Millisecond)
	}
}

// Pid is the Firecracker process ID.
func (m *Machine) Pid() int { return m.cmd.Process.Pid }

// Exited is closed once the process has ended.
func (m *Machine) Exited() <-chan struct{} { return m.exited }

// ExitCode is the process's exit code once Exited is closed, else -1. A
// process killed by a signal reports 128 plus the signal, as a shell does,
// never -1: that would read as still running.
func (m *Machine) ExitCode() int {
	select {
	case <-m.exited:
		if code := m.cmd.ProcessState.ExitCode(); code >= 0 {
			return code
		}
		if ws, ok := m.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return 128
	default:
		return -1
	}
}

// Kill ends the process and waits for it.
func (m *Machine) Kill() {
	_ = m.cmd.Process.Kill()
	<-m.exited
}

// Boot describes a microVM booted from a kernel and a root filesystem.
type Boot struct {
	Kernel, Rootfs, BootArgs string
	VCPUs, MemMiB            int
	Tap, MAC                 string
	VsockPath                string
}

// Boot configures the machine and starts it.
func (m *Machine) Boot(ctx context.Context, b Boot) error {
	steps := []struct {
		path string
		body any
	}{
		{"/boot-source", map[string]any{"kernel_image_path": b.Kernel, "boot_args": b.BootArgs}},
		{"/drives/rootfs", map[string]any{"drive_id": "rootfs", "path_on_host": b.Rootfs, "is_root_device": true, "is_read_only": true}},
		{"/machine-config", map[string]any{"vcpu_count": b.VCPUs, "mem_size_mib": b.MemMiB, "smt": false}},
		{"/network-interfaces/eth0", map[string]any{"iface_id": "eth0", "host_dev_name": b.Tap, "guest_mac": b.MAC}},
		{"/vsock", map[string]any{"guest_cid": 3, "uds_path": b.VsockPath}},
		{"/entropy", map[string]any{}},
		{"/actions", map[string]any{"action_type": "InstanceStart"}},
	}
	for _, s := range steps {
		if err := m.API.Put(ctx, s.path, s.body); err != nil {
			return err
		}
	}
	return nil
}

// Pause freezes the vCPUs.
func (m *Machine) Pause(ctx context.Context) error {
	return m.API.Patch(ctx, "/vm", map[string]string{"state": "Paused"})
}

// Resume thaws the vCPUs.
func (m *Machine) Resume(ctx context.Context) error {
	return m.API.Patch(ctx, "/vm", map[string]string{"state": "Resumed"})
}

// Snapshot writes a full snapshot of a paused machine, synced to disk.
func (m *Machine) Snapshot(ctx context.Context, state, mem string) error {
	return m.CreateSnapshot(ctx, SnapshotRequest{State: state, Mem: mem, Sync: true})
}

// SnapshotRequest says what PUT /snapshot/create writes.
type SnapshotRequest struct {
	State, Mem string
	// Diff writes only the guest pages written since the machine's last
	// snapshot or restore, which needs dirty page tracking from the load on
	// (Restore.TrackDirtyPages). Mem is then as long as guest memory, with a
	// hole wherever a page was not written.
	Diff bool
	// Sync has Firecracker fsync both files before it answers.
	Sync bool
}

// CreateSnapshot writes a snapshot of a paused machine.
func (m *Machine) CreateSnapshot(ctx context.Context, s SnapshotRequest) error {
	typ := "Full"
	if s.Diff {
		typ = "Diff"
	}
	return m.API.Put(ctx, "/snapshot/create", map[string]any{"snapshot_type": typ, "snapshot_path": s.State, "mem_file_path": s.Mem,
		"sync_snapshot_files": s.Sync})
}

// Restore says how to load a snapshot into a fresh process.
type Restore struct {
	State, Mem string
	// UffdSocket, when set, serves guest memory through a userfaultfd page
	// server listening there instead of mapping Mem privately.
	UffdSocket    string
	Tap, Vsock    string
	ClockRealtime bool
	// TrackDirtyPages turns on KVM's dirty page log, which diff snapshots
	// need.
	TrackDirtyPages bool
	// NoResume leaves the vCPUs paused after loading the snapshot so the
	// caller can prefetch pages before calling Machine.Resume.
	NoResume bool
}

// Restore loads a snapshot and resumes the guest (unless NoResume is set).
func (m *Machine) Restore(ctx context.Context, r Restore) error {
	backend := map[string]any{"backend_type": "File", "backend_path": r.Mem}
	if r.UffdSocket != "" {
		backend = map[string]any{"backend_type": "Uffd", "backend_path": r.UffdSocket}
	}
	body := map[string]any{"snapshot_path": r.State, "mem_backend": backend, "resume_vm": !r.NoResume,
		"clock_realtime": r.ClockRealtime, "track_dirty_pages": r.TrackDirtyPages}
	if r.Tap != "" {
		body["network_overrides"] = []map[string]string{{"iface_id": "eth0", "host_dev_name": r.Tap}}
	}
	if r.Vsock != "" {
		body["vsock_override"] = map[string]string{"uds_path": r.Vsock}
	}
	return m.API.Put(ctx, "/snapshot/load", body)
}
