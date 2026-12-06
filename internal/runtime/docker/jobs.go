// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

const jobLabel = "openbase.job"
const jobOwnerLabel = "openbase.job_owner"
const volumeLabel = "openbase.function_volume"

// functionUID is the browser image's user, which owns the shared volume.
const functionUID = "10001"

func (d *Driver) createFunctionVolume(ctx context.Context, name string) error {
	_, err := d.c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Driver: "local",
		DriverOpts: map[string]string{"type": "tmpfs", "device": "tmpfs", "o": "size=8m,uid=" + functionUID + ",gid=" + functionUID + ",mode=0700"},
		Labels:     map[string]string{networkLabel: d.cfg.SessionNetwork, volumeLabel: "true"}})
	return err
}

func (d *Driver) removeFunctionVolume(ctx context.Context, name string) error {
	_, err := d.c.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true})
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// maxJobLine caps one output line. The rest of a longer line is dropped
// rather than split, so a line never starts in the middle of what the job
// printed (a secret cut in two would escape redaction). Control lines stay
// far below it.
const maxJobLine = 1 << 20

// lineWriter splits a stream into lines of at most maxJobLine bytes.
type lineWriter struct {
	mu     *sync.Mutex
	buf    bytes.Buffer
	stderr bool
	skip   bool // dropping the rest of an over-long line
	emit   func([]byte, bool)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if w.skip {
			if i < 0 {
				return n, nil
			}
			w.skip = false
			p = p[i+1:]
			continue
		}
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		w.buf.Write(chunk[:min(len(chunk), maxJobLine-w.buf.Len())])
		if i < 0 {
			if w.buf.Len() >= maxJobLine {
				w.flush()
				w.skip = true
			}
			return n, nil
		}
		w.flush()
		p = p[i+1:]
	}
	return n, nil
}

// flush emits the buffered line, if any.
func (w *lineWriter) flush() {
	if w.buf.Len() == 0 {
		return
	}
	line := bytes.TrimSuffix(append([]byte(nil), w.buf.Bytes()...), []byte("\r"))
	w.buf.Reset()
	w.mu.Lock()
	w.emit(line, w.stderr)
	w.mu.Unlock()
}

// RunJob runs one function container to completion. It has no network, a
// read-only root, no capabilities, the sessions' seccomp profile, no log
// driver (output reaches OpenBase only through the attach stream, so nothing
// lands on the host's disk) and the given memory, CPU and PID limits.
func (d *Driver) RunJob(ctx context.Context, j runtime.Job, onLine func([]byte, bool)) (runtime.JobResult, error) {
	hc := &container.HostConfig{
		NetworkMode: "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges", "seccomp=" + d.seccomp}, ReadonlyRootfs: true,
		LogConfig: container.LogConfig{Type: "none"},
		Tmpfs:     map[string]string{"/tmp": "rw,nosuid,nodev,size=256m,mode=1777"},
		Runtime:   d.cfg.DockerRuntime,
		Resources: container.Resources{Memory: j.Memory, MemorySwap: j.Memory, NanoCPUs: j.NanoCPUs, PidsLimit: &j.PIDs, Ulimits: noCoreDumps()},
	}
	if j.Volume != "" {
		hc.Mounts = []mount.Mount{{Type: mount.TypeVolume, Source: j.Volume, Target: contract.FunctionMount}}
	}
	created, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: "openbase-job-" + j.ID,
		Config: &container.Config{Image: j.Image, Env: j.Env, User: functionUID + ":" + functionUID, OpenStdin: true, StdinOnce: true,
			AttachStdin: true, AttachStdout: true, AttachStderr: true,
			Labels: d.withLabels(map[string]string{jobLabel: j.ID, jobOwnerLabel: j.Owner, networkLabel: d.cfg.SessionNetwork})},
		HostConfig: hc,
	})
	if err != nil {
		return runtime.JobResult{}, err
	}
	id := created.ID
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = d.c.ContainerRemove(cleanup, id, client.ContainerRemoveOptions{Force: true})
	}()
	attach, err := d.c.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		return runtime.JobResult{}, err
	}
	defer attach.Close()
	wait := d.c.ContainerWait(context.WithoutCancel(ctx), id, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err = d.c.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return runtime.JobResult{}, err
	}
	var mu sync.Mutex
	out := &lineWriter{mu: &mu, emit: onLine}
	errw := &lineWriter{mu: &mu, emit: onLine, stderr: true}
	copied := make(chan struct{})
	go func() {
		_, _ = stdcopy.StdCopy(out, errw, bufio.NewReader(attach.Reader))
		out.flush()
		errw.flush()
		close(copied)
	}()
	go func() {
		_, _ = io.Copy(attach.Conn, bytes.NewReader(j.Stdin))
		_ = attach.CloseWrite()
	}()
	select {
	case <-ctx.Done():
		kill, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = d.c.ContainerKill(kill, id, client.ContainerKillOptions{Signal: "KILL"})
		cancel()
		return runtime.JobResult{}, ctx.Err()
	case err := <-wait.Error:
		return runtime.JobResult{}, err
	case <-wait.Result:
	}
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
	}
	r, err := d.c.ContainerInspect(context.WithoutCancel(ctx), id, client.ContainerInspectOptions{})
	if err != nil {
		return runtime.JobResult{}, err
	}
	if r.Container.State == nil {
		return runtime.JobResult{}, errors.New("job state unavailable")
	}
	return runtime.JobResult{ExitCode: r.Container.State.ExitCode, OOMKilled: r.Container.State.OOMKilled}, nil
}

// The control plane enables Functions only for runtimes that run jobs.
var _ runtime.Jobs = (*Driver)(nil)

// SweepJobs removes this installation's job containers that keep does not
// report as live work. With several control-plane replicas on one host, keep
// spares the jobs other replicas still hold leases on.
func (d *Driver) SweepJobs(ctx context.Context, keep func(job, owner string) bool) error {
	r, err := d.c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", jobLabel).Add("label", networkLabel+"="+d.cfg.SessionNetwork)})
	if err != nil {
		return err
	}
	for _, item := range r.Items {
		if keep != nil && keep(item.Labels[jobLabel], item.Labels[jobOwnerLabel]) {
			continue
		}
		if _, err := d.c.ContainerRemove(ctx, item.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return err
		}
	}
	return nil
}
