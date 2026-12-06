// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/seccomplog"
)

const seccompLogLabel = "openbase.seccomp_log"

// debugProfile adds SECCOMP_FILTER_FLAG_LOG to a Docker seccomp profile:
// the kernel then writes an audit record for every call the filter refuses.
func debugProfile(profile []byte) (string, error) {
	var p map[string]json.RawMessage
	if err := json.Unmarshal(profile, &p); err != nil {
		return "", err
	}
	var flags []string
	if raw, ok := p["flags"]; ok {
		if err := json.Unmarshal(raw, &flags); err != nil {
			return "", fmt.Errorf("seccomp profile flags: %w", err)
		}
	}
	for _, f := range flags {
		if f == "SECCOMP_FILTER_FLAG_LOG" {
			return string(profile), nil
		}
	}
	b, err := json.Marshal(append(flags, "SECCOMP_FILTER_FLAG_LOG"))
	if err != nil {
		return "", err
	}
	p["flags"] = b
	out, err := json.Marshal(p)
	return string(out), err
}

// debugRuntime is the OCI runtime sessions run under, when the Engine's
// seccomp denials reach the host kernel log: runc only. gVisor (runsc)
// filters inside its own kernel and kata inside a VM.
func debugRuntime(configured, daemonDefault string) bool {
	name := configured
	if name == "" {
		name = daemonDefault
	}
	return name == "" || name == "runc" || strings.HasSuffix(name, "/runc")
}

// denialSessions maps the containers in denial records to the sessions they
// run.
type denialSessions struct {
	inspect func(context.Context, string) (runtime.Instance, error)
	known   map[string]string
}

// session returns the session a container runs: "" for containers that are
// not this installation's sandboxes (other workloads on the host), which are
// never reported, and for pooled sandboxes until they are claimed. ok is
// false when the container could not be inspected. Pooled sandboxes are not
// remembered: a claim gives the same container a session.
func (c *denialSessions) session(ctx context.Context, container string) (sid string, ok bool) {
	if sid, ok := c.known[container]; ok {
		return sid, true
	}
	i, err := c.inspect(ctx, container)
	switch {
	case err != nil && !errors.Is(err, contract.ErrNotFound):
		return "", false
	case err != nil:
		i = runtime.Instance{}
	case i.Pool != "":
		return "", true
	}
	if len(c.known) >= 4096 {
		clear(c.known)
	}
	c.known[container] = i.SessionID
	return i.SessionID, true
}

// Denials runs a reader container that follows the host's kernel log and
// reports the seccomp denials of this installation's sandboxes until ctx
// ends. It needs OPENBASE_SANDBOX_DEBUG and the runc runtime.
func (d *Driver) Denials(ctx context.Context, notify func(runtime.Denial)) error {
	if !d.debug {
		return fmt.Errorf("sandbox debug logging needs OPENBASE_SANDBOX_DEBUG and the runc runtime: %w", runtime.ErrUnsupported)
	}
	sum := sha256.Sum256([]byte(d.cfg.Replica.ID + "\x00" + d.cfg.SessionNetwork))
	name := "openbase-seccomp-log-" + hex.EncodeToString(sum[:6])
	// A reader left by an earlier run of this replica.
	if _, err := d.c.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	created, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{Image: d.cfg.BrowserImage, User: "0:0", Entrypoint: []string{"/usr/local/bin/openbase-agent", "seccomp-log"},
			AttachStdout: true, AttachStderr: true,
			Labels: map[string]string{seccompLogLabel: d.cfg.Replica.ID, networkLabel: d.cfg.SessionNetwork}},
		// Reading /dev/kmsg needs CAP_SYSLOG; the host PID namespace maps
		// an audit record's PID to its container through /proc.
		HostConfig: &container.HostConfig{
			NetworkMode: "none", PidMode: "host", CapDrop: []string{"ALL"}, CapAdd: []string{"CAP_SYSLOG"},
			SecurityOpt: []string{"no-new-privileges"}, ReadonlyRootfs: true, AutoRemove: true,
			Resources: container.Resources{Memory: 64 << 20, PidsLimit: new(int64(16)), Ulimits: noCoreDumps(),
				Devices: []container.DeviceMapping{{PathOnHost: "/dev/kmsg", PathInContainer: "/dev/kmsg", CgroupPermissions: "r"}}},
		},
	})
	if err != nil {
		return err
	}
	id := created.ID
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = d.c.ContainerRemove(cleanup, id, client.ContainerRemoveOptions{Force: true})
	}()
	attach, err := d.c.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdout: true, Stderr: true})
	if err != nil {
		return err
	}
	defer attach.Close()
	// The hijacked stream does not end with ctx: close it so the copy below
	// returns when the replica stops.
	stop := context.AfterFunc(ctx, attach.Close)
	defer stop()
	if _, err = d.c.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return err
	}
	sessions := &denialSessions{inspect: d.Inspect, known: map[string]string{}}
	var mu sync.Mutex
	var stderr []string
	out := &lineWriter{mu: &mu, emit: func(line []byte, isErr bool) {
		if isErr {
			stderr = append(stderr[max(0, len(stderr)-4):], string(line))
			return
		}
		var den seccomplog.Denial
		if json.Unmarshal(line, &den) != nil || den.Container == "" {
			return
		}
		sid, ok := sessions.session(ctx, den.Container)
		if ok && sid != "" {
			notify(runtime.Denial{SessionID: sid, At: time.Now(), Denial: den})
		}
	}}
	errw := &lineWriter{mu: &mu, emit: out.emit, stderr: true}
	_, err = stdcopy.StdCopy(out, errw, bufio.NewReader(attach.Reader))
	out.flush()
	errw.flush()
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		err = errors.New("the reader exited")
	}
	return fmt.Errorf("seccomp log reader: %w: %s", err, strings.Join(stderr, "; "))
}
