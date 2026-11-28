// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package modal runs session sandboxes on Modal (modal.com): one Modal
// Sandbox per session, reached through an encrypted Modal tunnel that only
// the control plane's addresses may open. See docs/runtimes/modal.md.
package modal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// Sandbox tags. Every sandbox carries the installation tag, so a sweep only
// ever sees this installation's sandboxes, and its session's ID.
const (
	// TagOpenBase (value "1") is on every sandbox OpenBase creates; sweeps
	// select by it and never list a workspace's other sandboxes.
	TagOpenBase     = "openbase"
	TagInstallation = "openbase-installation"
	TagSession      = "openbase-session"
	// TagRun groups the sandboxes of one test or benchmark run.
	TagRun = "openbase-run"
)

// browserUID is the browser image's unprivileged user. Modal starts the
// command as root; setpriv drops to this user before the entrypoint runs,
// as the image's USER does under Docker.
const browserUID = "10001"

// Config is the driver's part of the control-plane settings.
type Config struct {
	Image        string
	Installation string
	// Run, when set, tags every sandbox with TagRun (tests and benchmarks).
	Run       string
	CPU       float64
	MemoryMiB int
	// MaxLifetime is the sandbox's hard Modal timeout; IdleTimeout ends a
	// sandbox with no tunnel or exec activity for that long.
	MaxLifetime, IdleTimeout time.Duration
	// TunnelTimeout bounds the wait for the sandbox's tunnel at start.
	TunnelTimeout time.Duration
	// InboundCIDRs are the only sources allowed to open the agent tunnel:
	// the control plane's egress addresses.
	InboundCIDRs []string
	// InboundAllowBroad accepts inbound prefixes wider than an IPv4 /16 or
	// an IPv6 /48 (OPENBASE_MODAL_INBOUND_ALLOW_BROAD).
	InboundAllowBroad bool
	// EgressCIDRs is the default outbound allowlist (PublicIPv4 unless the
	// operator narrows it); BlockEgress allows only the control plane.
	EgressCIDRs []string
	BlockEgress bool
	// ControlURL is the control plane's internal URL as sandboxes reach it.
	ControlURL string
	// Snapshots enables memory snapshots on every sandbox (checkpoints).
	Snapshots bool
	// Env is the image's environment, which a filesystem snapshot drops.
	Env map[string]string
	// Entrypoint is the image's entrypoint.
	Entrypoint []string
}

// Driver implements runtime.Runtime and runtime.Checkpointer on Modal.
type Driver struct {
	api         API
	cfg         Config
	log         *slog.Logger
	controlHost string
	poll        time.Duration

	mu   sync.Mutex
	urls map[string]string // sandbox ID to agent URL
	sess map[string]string // sandbox ID to session ID
}

// New checks the configuration; it makes no Modal calls.
func New(api API, cfg Config, log *slog.Logger) (*Driver, error) {
	u, err := url.Parse(cfg.ControlURL)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("modal runtime: the control URL has no host")
	}
	if u.Scheme != "https" {
		return nil, errors.New("modal runtime: OPENBASE_INTERNAL_URL must be an https URL that Modal sandboxes can reach")
	}
	if len(cfg.InboundCIDRs) == 0 {
		return nil, errors.New("modal runtime: OPENBASE_MODAL_INBOUND_CIDRS is required (the control plane's egress addresses), so only the control plane can open a session's tunnel")
	}
	if wide := config.BroadCIDRs(cfg.InboundCIDRs); len(wide) > 0 && !cfg.InboundAllowBroad {
		return nil, fmt.Errorf("modal runtime: inbound %s is open to much of the internet; set OPENBASE_MODAL_INBOUND_ALLOW_BROAD=true to accept it", strings.Join(wide, ", "))
	}
	if cfg.Installation == "" || cfg.Image == "" {
		return nil, errors.New("modal runtime: installation and image are required")
	}
	if cfg.MaxLifetime%time.Second != 0 || cfg.IdleTimeout%time.Second != 0 {
		return nil, errors.New("modal runtime: the sandbox lifetime and idle timeout must be whole seconds")
	}
	if !cfg.BlockEgress {
		if len(cfg.EgressCIDRs) == 0 {
			cfg.EgressCIDRs = PublicIPv4()
		}
		if err := CheckPublic(cfg.EgressCIDRs); err != nil {
			return nil, fmt.Errorf("modal runtime: OPENBASE_MODAL_EGRESS: %w", err)
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && denied(ip) {
			return nil, errors.New("modal runtime: the control URL is a private address, which Modal sandboxes cannot reach")
		}
	}
	if len(cfg.Entrypoint) == 0 {
		cfg.Entrypoint = []string{"/usr/local/bin/openbase-entrypoint"}
	}
	if cfg.TunnelTimeout <= 0 {
		cfg.TunnelTimeout = time.Minute
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Driver{api: api, cfg: cfg, log: log, controlHost: strings.ToLower(u.Hostname()), poll: 5 * time.Second,
		urls: map[string]string{}, sess: map[string]string{}}, nil
}

func (d *Driver) tags(session string) map[string]string {
	t := map[string]string{TagOpenBase: "1", TagInstallation: d.cfg.Installation, TagSession: session}
	if d.cfg.Run != "" {
		t[TagRun] = d.cfg.Run
	}
	return t
}

// selector matches this installation's sandboxes (of this run, when set)
// and nothing else, so one run never sees, or sweeps, another's.
func (d *Driver) selector() map[string]string {
	t := map[string]string{TagOpenBase: "1", TagInstallation: d.cfg.Installation}
	if d.cfg.Run != "" {
		t[TagRun] = d.cfg.Run
	}
	return t
}

// Ping lists this installation's sandboxes: it needs a valid token and the
// environment.
func (d *Driver) Ping(ctx context.Context) error {
	_, err := d.api.List(ctx, d.selector())
	return err
}

// Start creates the sandbox and waits for its tunnel. A failure after the
// sandbox exists returns its ID, so the caller removes it.
func (d *Driver) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	switch {
	case l.FunctionVolume != "" || l.Config.FunctionSocket != "":
		return runtime.Instance{}, unsupported("function sessions need a shared volume with a function container")
	case l.Config.Warm:
		return runtime.Instance{}, unsupported("warm pools are not supported")
	}
	eg, err := d.egress(l.Config.Egress)
	if err != nil {
		return runtime.Instance{}, err
	}
	cfg, err := json.Marshal(l.Config)
	if err != nil {
		return runtime.Instance{}, err
	}
	env := map[string]string{}
	for k, v := range d.cfg.Env {
		env[k] = v
	}
	env[contract.EnvSessionID] = l.SessionID
	env[contract.EnvAgentToken] = l.Token
	env[contract.EnvControlURL] = l.ControlURL
	env[contract.EnvSessionConfig] = string(cfg)
	cmd := append([]string{"setpriv", "--reuid=" + browserUID, "--regid=" + browserUID, "--clear-groups", "--"}, d.cfg.Entrypoint...)
	// Modal's idle timeout counts tunnel and exec traffic only. A keepAlive
	// session waits, with no client and so no traffic, for one to come back:
	// it gets no idle timeout. The session's own timeout ends it, and
	// MaxLifetime bounds a sandbox no control plane is left to end.
	idle := d.cfg.IdleTimeout
	if l.KeepAlive {
		idle = 0
	}
	id, err := d.api.Create(ctx, Spec{
		Image: d.cfg.Image, Command: cmd, Env: env, CPU: d.cfg.CPU, MemoryMiB: d.cfg.MemoryMiB,
		Timeout: d.cfg.MaxLifetime, IdleTimeout: idle, Tags: d.tags(l.SessionID),
		Port: contract.AgentPort, InboundCIDRs: d.cfg.InboundCIDRs, Egress: eg, Snapshots: d.cfg.Snapshots,
	})
	if err != nil {
		return runtime.Instance{}, fmt.Errorf("modal sandbox create: %w", err)
	}
	return d.attach(ctx, id, l.SessionID)
}

// attach waits for a new sandbox's tunnel and records it.
func (d *Driver) attach(ctx context.Context, id, session string) (runtime.Instance, error) {
	agent, err := d.api.Tunnel(ctx, id, contract.AgentPort, d.cfg.TunnelTimeout)
	if err != nil {
		return runtime.Instance{ID: id, SessionID: session}, fmt.Errorf("modal tunnel: %w", err)
	}
	d.mu.Lock()
	d.urls[id], d.sess[id] = agent, session
	d.mu.Unlock()
	return runtime.Instance{ID: id, SessionID: session, AgentURL: agent, Running: true}, nil
}

func (d *Driver) cached(id string) (agent, session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.urls[id], d.sess[id]
}

func (d *Driver) forget(id string) {
	d.mu.Lock()
	delete(d.urls, id)
	delete(d.sess, id)
	d.mu.Unlock()
}

// Inspect reports one sandbox of this installation; any other is not found.
func (d *Driver) Inspect(ctx context.Context, id string) (runtime.Instance, error) {
	agent, session := d.cached(id)
	if session == "" {
		t, err := d.api.Tags(ctx, id)
		if errors.Is(err, ErrGone) {
			return runtime.Instance{}, contract.ErrNotFound
		}
		if err != nil {
			return runtime.Instance{}, err
		}
		if t[TagInstallation] != d.cfg.Installation || t[TagSession] == "" {
			return runtime.Instance{}, contract.ErrNotFound
		}
		session = t[TagSession]
	}
	code, err := d.api.Poll(ctx, id)
	if errors.Is(err, ErrGone) {
		d.forget(id)
		return runtime.Instance{}, contract.ErrNotFound
	}
	if err != nil {
		return runtime.Instance{}, err
	}
	i := runtime.Instance{ID: id, SessionID: session, Running: code == nil}
	if code != nil {
		i.ExitCode = *code
		d.forget(id)
		return i, nil
	}
	if agent == "" {
		if agent, err = d.api.Tunnel(ctx, id, contract.AgentPort, 10*time.Second); err != nil {
			return runtime.Instance{}, err
		}
		d.mu.Lock()
		d.urls[id], d.sess[id] = agent, session
		d.mu.Unlock()
	}
	i.AgentURL = agent
	return i, nil
}

// List returns this installation's running sandboxes. Modal lists only
// running ones; an exited sandbox's session finds out through Inspect.
func (d *Driver) List(ctx context.Context) ([]runtime.Instance, error) {
	boxes, err := d.api.List(ctx, d.selector())
	if err != nil {
		return nil, err
	}
	all := make([]runtime.Instance, len(boxes))
	gone := make([]bool, len(boxes))
	// Sandboxes an earlier control plane started: each tunnel URL is looked
	// up once, a few at a time. A sandbox without one cannot serve its
	// session; a lookup that fails is retried on the next list.
	sem := make(chan struct{}, tunnelLookups)
	var wg sync.WaitGroup
	for n, b := range boxes {
		all[n] = runtime.Instance{ID: b.ID, SessionID: b.Tags[TagSession], Running: true}
		if agent, _ := d.cached(b.ID); agent != "" {
			all[n].AgentURL = agent
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			agent, err := d.api.Tunnel(ctx, b.ID, contract.AgentPort, 10*time.Second)
			switch {
			case err == nil:
				d.mu.Lock()
				d.urls[b.ID], d.sess[b.ID] = agent, all[n].SessionID
				d.mu.Unlock()
				all[n].AgentURL = agent
			case errors.Is(err, ErrGone):
				gone[n] = true
			}
		})
	}
	wg.Wait()
	out := make([]runtime.Instance, 0, len(all))
	for n, i := range all {
		if !gone[n] {
			out = append(out, i)
		}
	}
	return out, nil
}

// tunnelLookups bounds the concurrent tunnel lookups of one List.
const tunnelLookups = 8

// Remove terminates the sandbox; an unknown or finished one is not an error.
func (d *Driver) Remove(ctx context.Context, id string) error {
	err := d.api.Terminate(ctx, id)
	if errors.Is(err, ErrGone) {
		err = nil
	}
	if err == nil {
		d.forget(id)
	}
	return err
}

// Watch polls the sandbox list, since Modal has no event stream: a sandbox
// that leaves the list asks its session to inspect it.
func (d *Driver) Watch(ctx context.Context, notify func(runtime.Event)) error {
	t := time.NewTicker(d.poll)
	defer t.Stop()
	var seen map[string]string
	for {
		boxes, err := d.api.List(ctx, d.selector())
		if err == nil {
			now := make(map[string]string, len(boxes))
			for _, b := range boxes {
				now[b.ID] = b.Tags[TagSession]
			}
			for id, session := range seen {
				if _, ok := now[id]; !ok && session != "" {
					notify(runtime.Event{SessionID: session})
				}
			}
			seen = now
		} else if ctx.Err() == nil {
			d.log.Warn("modal sandbox list failed; retrying", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Logs returns the sandbox's last log lines, for failure details.
func (d *Driver) Logs(ctx context.Context, id string, lines int) (string, error) {
	return d.api.Logs(ctx, id, lines)
}

// Checkpoint takes a memory snapshot of the sandbox. Modal ends the sandbox
// as part of it.
func (d *Driver) Checkpoint(ctx context.Context, id string) (string, error) {
	if !d.cfg.Snapshots {
		return "", unsupported("checkpoints are off (OPENBASE_MODAL_SNAPSHOTS)")
	}
	snap, err := d.api.Snapshot(ctx, id)
	d.forget(id)
	if errors.Is(err, ErrGone) {
		return "", contract.ErrNotFound
	}
	return snap, err
}

// Policy is a digest of the settings a restored sandbox keeps from its
// snapshot and cannot take new values for: the image, the inbound and
// outbound allowlists and the lifetimes. A checkpoint records it, and a fork
// is refused once the server's settings differ.
func (d *Driver) Policy() string {
	in := slices.Sorted(slices.Values(d.cfg.InboundCIDRs))
	out := slices.Sorted(slices.Values(d.cfg.EgressCIDRs))
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "image %s\ninbound %s\negress %s block=%v control=%s\nlifetime %d idle %d\n",
		d.cfg.Image, strings.Join(in, ","), strings.Join(out, ","), d.cfg.BlockEgress, d.controlHost,
		d.cfg.MaxLifetime/time.Second, d.cfg.IdleTimeout/time.Second)
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// Restore starts a new sandbox from a memory snapshot and labels it as
// session's. The restored agent still has the identity it had at the
// snapshot; the caller re-identifies it when session is a different one.
func (d *Driver) Restore(ctx context.Context, snapshot, session string) (runtime.Instance, error) {
	id, err := d.api.Restore(ctx, snapshot)
	if errors.Is(err, ErrGone) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if err != nil {
		return runtime.Instance{}, fmt.Errorf("modal restore: %w", err)
	}
	if err := d.api.SetTags(ctx, id, d.tags(session)); err != nil {
		_ = d.api.Terminate(context.WithoutCancel(ctx), id)
		return runtime.Instance{}, fmt.Errorf("modal restore: tag: %w", err)
	}
	return d.attach(ctx, id, session)
}

// Sweep terminates every sandbox of installation (and of run, when set) in
// the client's app: the cleanup for sandboxes no control plane will remove.
func Sweep(ctx context.Context, api API, installation, run string) (int, error) {
	tags := map[string]string{TagOpenBase: "1", TagInstallation: installation}
	if run != "" {
		tags[TagRun] = run
	}
	boxes, err := api.List(ctx, tags)
	if err != nil {
		return 0, err
	}
	n := 0
	var failed error
	for _, b := range boxes {
		if err := api.Terminate(ctx, b.ID); err != nil && !errors.Is(err, ErrGone) {
			failed = errors.Join(failed, err)
			continue
		}
		n++
	}
	return n, failed
}
