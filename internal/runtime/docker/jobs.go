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

// lineWriter splits a stream into lines of at most 64 KiB.
type lineWriter struct {
	mu     *sync.Mutex
	buf    bytes.Buffer
	stderr bool
	emit   func([]byte, bool)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		b := w.buf.Bytes()
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if len(b) >= 64<<10 {
				w.flush()
			}
			return len(p), nil
		}
		line := append([]byte(nil), b[:i]...)
		w.buf.Next(i + 1)
		w.mu.Lock()
		w.emit(bytes.TrimSuffix(line, []byte("\r")), w.stderr)
		w.mu.Unlock()
	}
}

func (w *lineWriter) flush() {
	if w.buf.Len() == 0 {
		return
	}
	line := append([]byte(nil), w.buf.Bytes()...)
	w.buf.Reset()
	w.mu.Lock()
	w.emit(line, w.stderr)
	w.mu.Unlock()
}

// RunJob runs one function container to completion. It has no network, a
// read-only root, no capabilities and the given memory, CPU and PID limits.
func (d *Driver) RunJob(ctx context.Context, j runtime.Job, onLine func([]byte, bool)) (runtime.JobResult, error) {
	hc := &container.HostConfig{
		NetworkMode: "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"}, ReadonlyRootfs: true,
		Tmpfs:     map[string]string{"/tmp": "rw,nosuid,nodev,size=256m,mode=1777"},
		Runtime:   d.cfg.DockerRuntime,
		Resources: container.Resources{Memory: j.Memory, MemorySwap: j.Memory, NanoCPUs: j.NanoCPUs, PidsLimit: &j.PIDs},
	}
	if j.Volume != "" {
		hc.Mounts = []mount.Mount{{Type: mount.TypeVolume, Source: j.Volume, Target: contract.FunctionMount}}
	}
	created, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: "openbase-job-" + j.ID,
		Config: &container.Config{Image: j.Image, Env: j.Env, User: functionUID + ":" + functionUID, OpenStdin: true, StdinOnce: true,
			AttachStdin: true, AttachStdout: true, AttachStderr: true,
			Labels: map[string]string{jobLabel: j.ID, networkLabel: d.cfg.SessionNetwork}},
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

// SweepJobs removes this installation's leftover job containers and function volumes.
func (d *Driver) SweepJobs(ctx context.Context) error {
	r, err := d.c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", jobLabel).Add("label", networkLabel+"="+d.cfg.SessionNetwork)})
	if err != nil {
		return err
	}
	for _, item := range r.Items {
		if _, err := d.c.ContainerRemove(ctx, item.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return err
		}
	}
	return nil
}
