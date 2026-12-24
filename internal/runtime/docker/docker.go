// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package docker launches hardened Chromium sandboxes through the Docker Engine API.
package docker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/telemetry"
)

const managed = "openbase.managed"
const sessionLabel = "openbase.session_id"
const networkLabel = "openbase.network"
const warmLabel = "openbase.warm"
const warmIDLabel = "openbase.warm_id"

// attemptLabel is unique to each container create, so the cleanup of a
// failed create removes that create's container and never a later one
// under the same name.
const attemptLabel = "openbase.create_attempt"

const sessionPrefix = "openbase-session-"
const warmPrefix = "openbase-warm-"

// Driver uses the local Docker socket.
type Driver struct {
	c       *client.Client
	cfg     config.Config
	seccomp string
	// debug: OPENBASE_SANDBOX_DEBUG under runc; the profile logs denials.
	debug bool
	iso   isolation
	// dropping counts this process's sandbox removals in flight whose
	// sandbox had a network of its own.
	dropping atomic.Int32
}

var _ runtime.NetworkReporter = (*Driver)(nil)

// New validates the configured seccomp file before creating any sandbox.
func New(cfg config.Config) (*Driver, error) {
	b, err := os.ReadFile(cfg.SeccompProfile) // #nosec G304 -- operator-supplied profile, never a request field.
	if err != nil {
		return nil, fmt.Errorf("read seccomp profile: %w", err)
	}
	var policy struct {
		DefaultAction string `json:"defaultAction"`
	}
	if err := json.Unmarshal(b, &policy); err != nil || policy.DefaultAction == "" {
		return nil, errors.New("invalid Docker seccomp profile")
	}
	c, err := client.New()
	if err != nil {
		return nil, err
	}
	d := &Driver{c: c, cfg: cfg, seccomp: string(b)}
	if cfg.SandboxDebug {
		var daemonDefault string
		if cfg.DockerRuntime == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			info, err := c.Info(ctx, client.InfoOptions{})
			cancel()
			if err != nil {
				_ = c.Close()
				return nil, fmt.Errorf("docker info: %w", err)
			}
			daemonDefault = info.Info.DefaultRuntime
		}
		if d.debug = debugRuntime(cfg.DockerRuntime, daemonDefault); d.debug {
			if d.seccomp, err = debugProfile(b); err != nil {
				_ = c.Close()
				return nil, fmt.Errorf("seccomp profile: %w", err)
			}
		}
	}
	return d, nil
}

// Host reports the Docker daemon's CPUs and memory, where every session runs.
func (d *Driver) Host(ctx context.Context) (runtime.Host, error) {
	info, err := d.c.Info(ctx, client.InfoOptions{})
	if err != nil {
		return runtime.Host{}, err
	}
	return runtime.Host{CPUs: info.Info.NCPU, Memory: info.Info.MemTotal, Daemon: d.c.DaemonHost()}, nil
}

// Close releases the Docker client transport.
func (d *Driver) Close() error { return d.c.Close() }

// EnsureNetwork finds or creates the session bridge and returns its gateway.
// Sandboxes run on networks of their own (isolation.go) unless
// OPENBASE_SESSION_NETWORKS=shared puts them all on this one; a control plane
// on the host listens on its gateway.
func (d *Driver) EnsureNetwork(ctx context.Context) (string, error) {
	name := d.cfg.SessionNetwork
	n, err := d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		_, createErr := d.c.NetworkCreate(ctx, name, client.NetworkCreateOptions{Driver: "bridge"})
		n, err = d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if err != nil && createErr != nil {
			return "", createErr
		}
	}
	if err != nil {
		return "", err
	}
	if n.Network.Driver != "bridge" {
		return "", errors.New("session network must be a Docker bridge")
	}
	for _, ip := range n.Network.IPAM.Config {
		if ip.Gateway.IsValid() {
			return ip.Gateway.String(), nil
		}
	}
	return "", errors.New("session network has no IPAM gateway")
}

// Ping checks the Engine without listing unrelated containers.
func (d *Driver) Ping(ctx context.Context) error {
	_, err := d.c.Ping(ctx, client.PingOptions{})
	return err
}

// Start creates and starts one browser. A partial start returns the immutable
// container ID so the lifecycle owner can persist the failure before cleanup.
func (d *Driver) Start(ctx context.Context, l runtime.Launch) (_ runtime.Instance, err error) {
	ctx, done := telemetry.StartRuntime(ctx, "docker")
	defer func() { done(err) }()
	labels := d.withLabels(map[string]string{managed: "true", sessionLabel: l.SessionID, networkLabel: d.cfg.SessionNetwork})
	return d.start(ctx, sessionPrefix+l.SessionID, l.SessionID, labels, l.FunctionVolume, l.Token, l.ControlURL, l.Config)
}

// StartWarm starts a pooled sandbox. It carries no session label; Claim
// renames it to the session's container name.
func (d *Driver) StartWarm(ctx context.Context, l runtime.WarmLaunch) (_ runtime.Instance, err error) {
	ctx, done := telemetry.StartRuntime(ctx, "docker")
	defer func() { done(err) }()
	labels := d.withLabels(map[string]string{managed: "true", warmLabel: l.Pool, warmIDLabel: l.ID, networkLabel: d.cfg.SessionNetwork})
	return d.start(ctx, warmPrefix+l.ID, runtime.WarmIdentity(l.ID), labels, "", l.Token, l.ControlURL, l.Config)
}

// withLabels adds the operator's OPENBASE_SESSION_LABELS to a container's own
// labels. The driver's own keys win over an extra label with the same key.
func (d *Driver) withLabels(own map[string]string) map[string]string {
	out := make(map[string]string, len(d.cfg.SessionLabels)+len(own))
	maps.Copy(out, d.cfg.SessionLabels)
	maps.Copy(out, own)
	return out
}

// Claim hands a ready pooled sandbox to a session. Docker labels are
// immutable, so the container name carries the session from now on.
func (d *Driver) Claim(ctx context.Context, id, sessionID string) (runtime.Instance, error) {
	i, err := d.Inspect(ctx, id)
	if err != nil {
		return runtime.Instance{}, err
	}
	if i.Pool == "" || !i.Running {
		return runtime.Instance{}, errors.New("sandbox is not a running pooled sandbox")
	}
	if _, err := d.c.ContainerRename(ctx, i.ID, client.ContainerRenameOptions{NewName: sessionPrefix + sessionID}); err != nil {
		return runtime.Instance{}, err
	}
	return d.Inspect(ctx, i.ID)
}

func (d *Driver) start(ctx context.Context, name, identity string, labels map[string]string, functionVolume, token, control string, sc contract.SessionConfig) (runtime.Instance, error) {
	cfg := d.cfg
	sc.Firewall = !cfg.SessionFirewallOff
	b, err := json.Marshal(sc)
	if err != nil {
		return runtime.Instance{}, err
	}
	control = d.internalURL(control)
	netName := d.sessionNetworkName(identity)
	if err := d.prepareNetwork(ctx, netName, control); err != nil {
		_ = d.dropNetwork(context.WithoutCancel(ctx), netName)
		return runtime.Instance{}, err
	}
	labels[sessionNetLabel] = netName
	var mounts []mount.Mount
	if functionVolume != "" {
		if err := d.createFunctionVolume(ctx, functionVolume); err != nil {
			_ = d.dropNetwork(context.WithoutCancel(ctx), netName)
			return runtime.Instance{}, err
		}
		labels[volumeLabel] = functionVolume
		mounts = []mount.Mount{{Type: mount.TypeVolume, Source: functionVolume, Target: contract.FunctionMount}}
	}
	attempt := rand.Text()
	labels[attemptLabel] = attempt
	result, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{Image: cfg.BrowserImage, Labels: labels, Env: []string{
			contract.EnvSessionID + "=" + identity, contract.EnvAgentToken + "=" + token,
			contract.EnvControlURL + "=" + control, contract.EnvSessionConfig + "=" + string(b),
		}},
		HostConfig: &container.HostConfig{
			NetworkMode: container.NetworkMode(netName), CapDrop: []string{"ALL"},
			SecurityOpt: []string{"no-new-privileges", "seccomp=" + d.seccomp}, ReadonlyRootfs: true,
			Tmpfs:   map[string]string{"/tmp": "rw,nosuid,nodev,mode=1777", "/home/openbase": "rw,nosuid,nodev,mode=0700,uid=1000,gid=1000"},
			Runtime: cfg.DockerRuntime, ShmSize: cfg.Shm, Mounts: mounts, OomScoreAdj: sessionOOMScoreAdj,
			Resources: container.Resources{Memory: cfg.Memory, MemorySwap: cfg.Memory, NanoCPUs: cfg.NanoCPUs, PidsLimit: &cfg.PIDs, Ulimits: noCoreDumps()},
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{netName: {}}},
	})
	if err != nil {
		// dockerd may have created the container although the call failed:
		// under load its answer can arrive after ctx ended. Nothing else
		// knows the container's ID, so remove it by its name and attempt.
		// The schedule is read here, not in the goroutine, which outlives
		// this call: a test that shortens abandonRetries puts it back when it
		// ends, while abandon may still be waiting.
		go d.abandon(context.WithoutCancel(ctx), abandonRetries, name, attempt, functionVolume, netName)
		return runtime.Instance{}, fmt.Errorf("docker create: %w", err)
	}
	instance := runtime.Instance{ID: result.ID, SessionID: labels[sessionLabel], Pool: labels[warmLabel], WarmID: labels[warmIDLabel]}
	onInstallation := false
	if netName != cfg.SessionNetwork {
		if onInstallation, err = d.joinInstallation(ctx, result.ID); err != nil {
			return instance, err
		}
	}
	if _, err = d.c.ContainerStart(ctx, result.ID, client.ContainerStartOptions{}); err != nil {
		return instance, fmt.Errorf("docker start: %w", err)
	}
	if !cfg.SessionFirewallOff {
		f, err := d.firewallFor(ctx, result.ID, netName, control, onInstallation)
		if err == nil {
			err = d.applyFirewall(ctx, result.ID, f)
		}
		if err != nil {
			return instance, err
		}
	}
	state, err := d.Inspect(ctx, result.ID)
	if err != nil {
		return instance, err
	}
	return state, nil
}

// sessionOOMScoreAdj is the oom_score_adj every process in a session sandbox
// starts with, so that a page that runs out of memory costs its tab and not
// the session. The kernel's OOM killer kills the process with the most
// resident memory plus oom_score_adj thousandths of the sandbox's memory
// limit. Chromium raises its renderers to 300 and its utility and GPU
// processes to 200 (raising needs no capability); the agent, tini, the
// display and audio servers and Chromium's crash handler keep this value, and
// the agent puts the browser process and its zygotes, which Chromium sets to
// 0 as they start, back at it (internal/agent/oomscore.go). At 0, Docker's
// default, the browser process, whose resident memory is mostly the Chromium
// binary it maps, ranked right after the renderers at a small limit, and an
// out-of-memory page killed it when the killer took more than one victim (it
// does not wait for a dying victim whose threads have all exited, so several
// kills can land within milliseconds). With a gap of at least 1000 every
// renderer and utility process ranks above every process the session needs.
// Only the runtime can set the floor: lowering oom_score_adj below the value
// a process started with needs CAP_SYS_RESOURCE, which the sandbox does not
// have. -999, not -1000: those processes stay killable as a last resort, when
// nothing else is left to free memory.
const sessionOOMScoreAdj = -999

// noCoreDumps is the core size limit of every container the driver starts:
// zero, soft and hard. Docker otherwise gives containers dockerd's own limit,
// unlimited under its systemd unit, and a crashing process then dumps core
// through the host's kernel.core_pattern: piped to a handler such as
// systemd-coredump, the crashed process (a Chromium renderer, a function's
// runtime) stays alive until its whole memory has been streamed to the host,
// and the dump, which holds session data, is kept on the host's disk. The
// handler skips the dump at once when the limit is zero. The agent sets the same
// limit itself, for runtimes where the container's limits cannot be set.
func noCoreDumps() []*container.Ulimit {
	return []*container.Ulimit{{Name: "core", Soft: 0, Hard: 0}}
}

// abandonRetries is when abandon looks for the container of a failed create,
// counted from the failure: dockerd may still be creating it.
var abandonRetries = []time.Duration{0, 2 * time.Second, 10 * time.Second, 30 * time.Second, 90 * time.Second}

// abandon removes the container a failed create may have left under name,
// looking at each time in schedule (abandonRetries) counted from the failure,
// the function volume made for it and its session network (dropNetwork
// keeps the shared network and networks that are not ours). Only a managed
// container on its session network that carries this create's attempt label
// is removed: the name is reused by the start's retry and by a claimed
// pooled sandbox (Claim renames it), and neither is this create's.
func (d *Driver) abandon(parent context.Context, schedule []time.Duration, name, attempt, functionVolume, netName string) {
	began := time.Now()
	for _, at := range schedule {
		time.Sleep(time.Until(began.Add(at)))
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		id, mine, err := d.attempted(ctx, name, attempt)
		switch {
		case err != nil:
		case id != "" && !mine:
			// The name is another create's now; nothing of this one is left.
			cancel()
			return
		case mine:
			_, err = d.c.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			if err == nil || errdefs.IsNotFound(err) {
				if functionVolume != "" {
					_ = d.removeFunctionVolume(ctx, functionVolume)
				}
				_ = d.dropNetwork(ctx, netName)
				cancel()
				return
			}
		}
		cancel()
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if functionVolume != "" {
		_ = d.removeFunctionVolume(ctx, functionVolume)
	}
	_ = d.dropNetwork(ctx, netName)
}

// attempted looks up the container under name: its ID, and whether it is a
// managed container on its session network made by the create attempt.
func (d *Driver) attempted(ctx context.Context, name, attempt string) (id string, mine bool, err error) {
	r, err := d.c.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	c := r.Container
	if c.Config == nil || c.HostConfig == nil {
		return c.ID, false, nil
	}
	l := c.Config.Labels
	_, onOurs := d.runsOn(l, string(c.HostConfig.NetworkMode))
	mine = l[managed] == "true" && l[attemptLabel] == attempt && onOurs
	return c.ID, mine, nil
}

// Inspect gets the private address and definitive exit state.
func (d *Driver) Inspect(ctx context.Context, id string) (runtime.Instance, error) {
	r, err := d.c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if err != nil {
		return runtime.Instance{}, err
	}
	c := r.Container
	if c.Config == nil || c.HostConfig == nil || c.State == nil || c.Config.Labels[managed] != "true" {
		return runtime.Instance{}, contract.ErrNotFound
	}
	netName, ok := d.runsOn(c.Config.Labels, string(c.HostConfig.NetworkMode))
	if !ok {
		return runtime.Instance{}, contract.ErrNotFound
	}
	i := runtime.Instance{ID: c.ID, SessionID: c.Config.Labels[sessionLabel], Running: c.State.Running, Paused: c.State.Paused, ExitCode: c.State.ExitCode, OOMKilled: c.State.OOMKilled}
	name := strings.TrimPrefix(c.Name, "/")
	if pool := c.Config.Labels[warmLabel]; pool != "" {
		// A pooled sandbox belongs to a session once Claim renamed it.
		if sid, ok := strings.CutPrefix(name, sessionPrefix); ok {
			i.SessionID = sid
		} else {
			i.Pool, i.WarmID = pool, c.Config.Labels[warmIDLabel]
		}
	}
	if c.NetworkSettings != nil {
		if ep := c.NetworkSettings.Networks[netName]; ep != nil && ep.IPAddress.IsValid() {
			i.AgentURL = "http://" + net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(contract.AgentPort))
		}
	}
	return i, nil
}

// Pause freezes a running session sandbox (the cgroup freezer, docker
// pause). Only containers this driver manages are touched.
func (d *Driver) Pause(ctx context.Context, id string) error {
	i, err := d.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if i.SessionID == "" || !i.Running {
		return contract.ErrNotRunning
	}
	if i.Paused {
		return nil
	}
	_, err = d.c.ContainerPause(ctx, i.ID, client.ContainerPauseOptions{})
	if errdefs.IsConflict(err) && strings.Contains(err.Error(), "already paused") {
		return nil
	}
	return err
}

// Resume thaws a sandbox Pause froze.
func (d *Driver) Resume(ctx context.Context, id string) error {
	i, err := d.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if !i.Paused {
		return nil
	}
	_, err = d.c.ContainerUnpause(ctx, i.ID, client.ContainerUnpauseOptions{})
	if errdefs.IsConflict(err) && strings.Contains(err.Error(), "not paused") {
		return nil
	}
	return err
}

// List includes exited containers so a missed die event is recoverable.
func (d *Driver) List(ctx context.Context) ([]runtime.Instance, error) {
	r, err := d.c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", managed+"=true")})
	if err != nil {
		return nil, err
	}
	list := make([]runtime.Instance, 0, len(r.Items))
	live := map[string]bool{}
	for _, item := range r.Items {
		netName, ok := d.runsOn(item.Labels, item.HostConfig.NetworkMode)
		if !ok {
			continue
		}
		live[netName] = true
		i, err := d.Inspect(ctx, item.ID)
		if errors.Is(err, contract.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		list = append(list, i)
	}
	if err := d.sweepNetworks(ctx, live); err != nil {
		// The next inventory retries; the sessions listed are still right.
		slog.Default().Warn("session network sweep failed", "error", err.Error())
	}
	return list, nil
}

// runsOn is the network a managed container runs on, if it is one of this
// installation's: its own session network, or the shared one (also every
// sandbox started before per-session networks).
func (d *Driver) runsOn(labels map[string]string, mode string) (string, bool) {
	name := labels[sessionNetLabel]
	if name == "" {
		name = d.cfg.SessionNetwork
	}
	if mode != name {
		return "", false
	}
	if name != d.cfg.SessionNetwork && (labels[networkLabel] != d.cfg.SessionNetwork || !strings.HasPrefix(name, d.cfg.SessionNetwork+"-")) {
		return "", false
	}
	return name, true
}

// Remove stops then removes an owned container and any anonymous volumes.
func (d *Driver) Remove(ctx context.Context, id string) error {
	found, err := d.Inspect(ctx, id)
	if errors.Is(err, contract.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	i := struct {
		runtime.Instance
		functionVolume, network string
	}{Instance: found}
	if v, err := d.c.ContainerInspect(ctx, i.ID, client.ContainerInspectOptions{}); err == nil && v.Container.Config != nil {
		i.functionVolume = v.Container.Config.Labels[volumeLabel]
		i.network = v.Container.Config.Labels[sessionNetLabel]
	}
	if i.network != "" && i.network != d.cfg.SessionNetwork {
		d.dropping.Add(1)
		defer d.dropping.Add(-1)
	}
	if i.Paused {
		// A frozen agent cannot act on the stop signal.
		if _, err := d.c.ContainerUnpause(ctx, i.ID, client.ContainerUnpauseOptions{}); err != nil && !errdefs.IsNotFound(err) && !errdefs.IsConflict(err) {
			return err
		}
	}
	if i.Running {
		seconds := 2
		_, err = d.c.ContainerStop(ctx, i.ID, client.ContainerStopOptions{Timeout: &seconds})
		if err != nil && !errdefs.IsNotFound(err) && !errdefs.IsNotModified(err) {
			return err
		}
	}
	_, err = d.c.ContainerRemove(ctx, i.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if err != nil && !errdefs.IsNotFound(err) {
		// dockerd answers 409 when another caller (a replica shutting down,
		// say) is already removing the container; that removal finishes it.
		if !errdefs.IsConflict(err) || !strings.Contains(err.Error(), "already in progress") {
			return err
		}
		if err := d.waitGone(ctx, i.ID); err != nil {
			return err
		}
	}
	var errs []error
	if i.functionVolume != "" {
		errs = append(errs, d.removeFunctionVolume(ctx, i.functionVolume))
	}
	// Nothing else runs on a sandbox's own network once it is gone.
	errs = append(errs, d.dropNetwork(ctx, i.network))
	return errors.Join(errs...)
}

// waitGone waits for a removal another caller started to finish, so the
// function volume can be removed after it.
func (d *Driver) waitGone(ctx context.Context, id string) error {
	for {
		if _, err := d.c.ContainerInspect(ctx, id, client.ContainerInspectOptions{}); errdefs.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Watch delivers relevant notifications. Reconnect and the periodic inventory
// sweep are owned by the lifecycle service.
func (d *Driver) Watch(ctx context.Context, notify func(runtime.Event)) error {
	f := make(client.Filters).Add("type", "container").Add("label", managed+"=true").Add("event", "die", "oom", "destroy")
	stream := d.c.Events(ctx, client.EventsListOptions{Filters: f})
	// A control plane in a container joins the session networks other
	// replicas create as they appear, so it can reach every session.
	var nets client.EventsResult
	if self, err := d.locate(ctx); err != nil {
		return err
	} else if self != "" {
		nets = d.c.Events(ctx, client.EventsListOptions{Filters: make(client.Filters).Add("type", "network").Add("event", "create")})
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-stream.Err:
			return err
		case err := <-nets.Err:
			return err
		case e, ok := <-nets.Messages:
			if !ok {
				return nil
			}
			if name := e.Actor.Attributes["name"]; strings.HasPrefix(name, d.cfg.SessionNetwork+"-") {
				go func() {
					if err := d.joinIfOurs(ctx, name); err != nil && ctx.Err() == nil {
						slog.Default().Warn("joining a session network failed", "network", name, "error", err.Error())
					}
				}()
			}
		case e, ok := <-stream.Messages:
			if !ok {
				return nil
			}
			a := e.Actor.Attributes
			if n := a[networkLabel]; n != "" && n != d.cfg.SessionNetwork {
				continue
			}
			id := a[sessionLabel]
			if id == "" && a[warmLabel] != "" {
				id, _ = strings.CutPrefix(a["name"], sessionPrefix)
			}
			if id != "" {
				notify(runtime.Event{SessionID: id, OOM: strings.EqualFold(string(e.Action), "oom")})
			}
		}
	}
}

// EnsureImage pulls the browser image when the daemon does not have it, so a
// prebuilt install needs no separate pull step.
func (d *Driver) EnsureImage(ctx context.Context) error {
	_, err := d.c.ImageInspect(ctx, d.cfg.BrowserImage)
	if err == nil || !errdefs.IsNotFound(err) {
		return err
	}
	resp, err := d.c.ImagePull(ctx, d.cfg.BrowserImage, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Close() }()
	return resp.Wait(ctx)
}
