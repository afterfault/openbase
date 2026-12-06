// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package modal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	sdk "github.com/modal-labs/modal-client/go"
)

// Spec is one sandbox the driver asks Modal for.
type Spec struct {
	Image       string
	Command     []string
	Env         map[string]string
	CPU         float64
	MemoryMiB   int
	Timeout     time.Duration
	IdleTimeout time.Duration
	Tags        map[string]string
	// Port is served through an encrypted Modal tunnel, reachable only from
	// InboundCIDRs.
	Port         int
	InboundCIDRs []string
	Egress       Egress
	// Snapshots enables memory snapshots of the sandbox (checkpoints).
	Snapshots bool
}

// Box is a listed sandbox.
type Box struct {
	ID   string
	Tags map[string]string
}

// API is the part of Modal the driver uses. The SDK implements it through
// Client; tests use a fake.
type API interface {
	Create(ctx context.Context, s Spec) (string, error)
	// Tunnel returns the HTTPS URL of the sandbox's tunnel to port.
	Tunnel(ctx context.Context, id string, port int, timeout time.Duration) (string, error)
	// Poll returns nil while the sandbox runs and its exit code afterwards;
	// ErrGone when Modal has no such sandbox.
	Poll(ctx context.Context, id string) (*int, error)
	Terminate(ctx context.Context, id string) error
	List(ctx context.Context, tags map[string]string) ([]Box, error)
	Tags(ctx context.Context, id string) (map[string]string, error)
	SetTags(ctx context.Context, id string, tags map[string]string) error
	// Logs returns the last lines the sandbox wrote.
	Logs(ctx context.Context, id string, lines int) (string, error)
	// Snapshot takes a memory snapshot. Modal terminates the sandbox.
	Snapshot(ctx context.Context, id string) (string, error)
	// Restore starts a new sandbox from a memory snapshot.
	Restore(ctx context.Context, snapshot string) (string, error)
}

// ErrGone reports a sandbox (or snapshot) Modal does not know.
var ErrGone = errors.New("modal: no such sandbox")

// Client adapts the Modal Go SDK. Sandbox handles are cached, since each
// FromID is a round trip.
type Client struct {
	mc  *sdk.Client
	app *sdk.App
	env string
	log *slog.Logger

	mu     sync.Mutex
	boxes  map[string]*sdk.Sandbox
	images map[string]*sdk.Image
	// tags caches each listed sandbox's tags for tagTTL: Modal's list has
	// none, and reading them is one call per sandbox. The TTL bounds how
	// long a restored sandbox can show its source's tags after SetTags on
	// another replica.
	tags map[string]tagEntry
}

type tagEntry struct {
	tags map[string]string
	at   time.Time
}

const tagTTL = time.Minute

// Connect opens the Modal client for environment and app (created when
// missing). The token comes from MODAL_TOKEN_ID and MODAL_TOKEN_SECRET or the
// Modal config file, as for the Modal CLI.
func Connect(ctx context.Context, environment, app string, log *slog.Logger) (*Client, error) {
	mc, err := sdk.NewClientWithOptions(&sdk.ClientParams{Environment: environment})
	if err != nil {
		return nil, fmt.Errorf("modal client: %w", err)
	}
	a, err := mc.Apps.FromName(ctx, app, &sdk.AppFromNameParams{Environment: environment, CreateIfMissing: true})
	if err != nil {
		mc.Close()
		return nil, fmt.Errorf("modal app %s in environment %s: %w", app, environment, err)
	}
	return &Client{mc: mc, app: a, env: environment, log: log, boxes: map[string]*sdk.Sandbox{}, images: map[string]*sdk.Image{}}, nil
}

// Close implements API.
func (c *Client) Close() { c.mc.Close() }

func (c *Client) image(ctx context.Context, ref string) (*sdk.Image, error) {
	c.mu.Lock()
	im := c.images[ref]
	c.mu.Unlock()
	if im != nil {
		return im, nil
	}
	var err error
	if strings.HasPrefix(ref, "im-") {
		im, err = c.mc.Images.FromID(ctx, ref, nil)
	} else {
		im, err = c.mc.Images.FromName(ctx, ref, &sdk.ImageFromNameParams{Environment: c.env})
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.images[ref] = im
	c.mu.Unlock()
	return im, nil
}

// Create implements API.
func (c *Client) Create(ctx context.Context, s Spec) (string, error) {
	im, err := c.image(ctx, s.Image)
	if err != nil {
		return "", fmt.Errorf("modal image %s: %w", s.Image, err)
	}
	p := &sdk.SandboxCreateParams{
		CPU: s.CPU, CPULimit: s.CPU, MemoryMiB: s.MemoryMiB, MemoryLimitMiB: s.MemoryMiB,
		Timeout: s.Timeout, IdleTimeout: s.IdleTimeout, Command: s.Command, Env: s.Env, Tags: s.Tags,
		InboundCIDRAllowlist: s.InboundCIDRs, ExperimentalEnableSnapshot: s.Snapshots,
	}
	if s.Port != 0 {
		p.EncryptedPorts = []int{s.Port}
	}
	switch {
	case s.Egress.Block:
		p.BlockNetwork = true
	case len(s.Egress.Domains) > 0:
		p.OutboundDomainAllowlist = &sdk.Allowlist{Entries: s.Egress.Domains} //nolint:staticcheck // SA1019: OutboundRouteTLS allows less (tcp/443 TLS only); migration in #173
	case len(s.Egress.CIDRs) > 0:
		p.OutboundCIDRAllowlist = &sdk.Allowlist{Entries: s.Egress.CIDRs} //nolint:staticcheck // SA1019: moves with the domain allowlist in #173
	default:
		return "", errors.New("modal: refusing a sandbox with unrestricted egress")
	}
	sb, err := c.mc.Sandboxes.Create(ctx, c.app, im, p)
	if err != nil {
		return "", err
	}
	c.keep(sb)
	return sb.SandboxID, nil
}

func (c *Client) keep(sb *sdk.Sandbox) {
	c.mu.Lock()
	c.boxes[sb.SandboxID] = sb
	c.mu.Unlock()
}

func (c *Client) box(ctx context.Context, id string) (*sdk.Sandbox, error) {
	c.mu.Lock()
	sb := c.boxes[id]
	c.mu.Unlock()
	if sb != nil {
		return sb, nil
	}
	sb, err := c.mc.Sandboxes.FromID(ctx, id, nil)
	if err != nil {
		return nil, gone(err)
	}
	c.keep(sb)
	return sb, nil
}

func gone(err error) error {
	var nf sdk.NotFoundError
	if errors.As(err, &nf) {
		return fmt.Errorf("%w: %w", ErrGone, err)
	}
	return err
}

// Tunnel implements API.
func (c *Client) Tunnel(ctx context.Context, id string, port int, timeout time.Duration) (string, error) {
	sb, err := c.box(ctx, id)
	if err != nil {
		return "", err
	}
	t, err := sb.Tunnels(ctx, timeout, nil)
	if err != nil {
		return "", gone(err)
	}
	tun := t[port]
	if tun == nil {
		return "", fmt.Errorf("modal: sandbox %s has no tunnel for port %d", id, port)
	}
	return tun.URL(), nil
}

// Poll implements API.
func (c *Client) Poll(ctx context.Context, id string) (*int, error) {
	sb, err := c.box(ctx, id)
	if err != nil {
		return nil, err
	}
	code, err := sb.Poll(ctx, nil)
	return code, gone(err)
}

// Terminate implements API.
func (c *Client) Terminate(ctx context.Context, id string) error {
	sb, err := c.box(ctx, id)
	if err != nil {
		return err
	}
	_, err = sb.Terminate(ctx, nil)
	if err == nil {
		c.mu.Lock()
		delete(c.boxes, id)
		c.mu.Unlock()
	}
	return gone(err)
}

// List implements API.
func (c *Client) List(ctx context.Context, tags map[string]string) ([]Box, error) {
	seq, err := c.mc.Sandboxes.List(ctx, &sdk.SandboxListParams{AppID: c.app.AppID, Tags: tags, Environment: c.env})
	if err != nil {
		return nil, err
	}
	var out []Box
	seen := map[string]bool{}
	for sb, err := range seq {
		if err != nil {
			return nil, err
		}
		seen[sb.SandboxID] = true
		t, ok := c.cachedTags(sb.SandboxID)
		if !ok {
			if t, err = sb.GetTags(ctx, nil); err != nil {
				// One sandbox whose tags cannot be read is left out of this
				// list rather than failing it for every other sandbox.
				if !errors.Is(gone(err), ErrGone) {
					c.log.Warn("modal sandbox tags unreadable; left out of this list", "sandbox_id", sb.SandboxID, "error", err.Error())
				}
				continue
			}
			c.setCachedTags(sb.SandboxID, t)
		}
		c.keep(sb)
		out = append(out, Box{ID: sb.SandboxID, Tags: t})
	}
	c.mu.Lock()
	for id := range c.tags {
		if !seen[id] {
			delete(c.tags, id)
		}
	}
	c.mu.Unlock()
	return out, nil
}

func (c *Client) cachedTags(id string) (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.tags[id]
	return e.tags, ok && time.Since(e.at) < tagTTL
}

func (c *Client) setCachedTags(id string, t map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tags == nil {
		c.tags = map[string]tagEntry{}
	}
	c.tags[id] = tagEntry{tags: t, at: time.Now()}
}

// Tags implements API.
func (c *Client) Tags(ctx context.Context, id string) (map[string]string, error) {
	sb, err := c.box(ctx, id)
	if err != nil {
		return nil, err
	}
	t, err := sb.GetTags(ctx, nil)
	return t, gone(err)
}

// SetTags implements API.
func (c *Client) SetTags(ctx context.Context, id string, tags map[string]string) error {
	sb, err := c.box(ctx, id)
	if err != nil {
		return err
	}
	if err := gone(sb.SetTags(ctx, tags, nil)); err != nil {
		return err
	}
	c.setCachedTags(id, tags)
	return nil
}

// Logs implements API.
func (c *Client) Logs(ctx context.Context, id string, lines int) (string, error) {
	sb, err := c.box(ctx, id)
	if err != nil {
		return "", err
	}
	seq, err := sb.Logs.Tail(ctx, &sdk.LogTailParams{Entries: lines})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for e, err := range seq {
		if err != nil {
			return b.String(), err
		}
		b.WriteString(strings.TrimRight(e.Message, "\n"))
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// Snapshot implements API.
func (c *Client) Snapshot(ctx context.Context, id string) (string, error) {
	sb, err := c.box(ctx, id)
	if err != nil {
		return "", err
	}
	snap, err := sb.ExperimentalSnapshot(ctx, nil)
	if err != nil {
		return "", gone(err)
	}
	c.mu.Lock()
	delete(c.boxes, id)
	c.mu.Unlock()
	return snap.SnapshotID, nil
}

// Restore implements API.
func (c *Client) Restore(ctx context.Context, snapshot string) (string, error) {
	snap, err := c.mc.SandboxSnapshots.FromID(ctx, snapshot, nil)
	if err != nil {
		return "", gone(err)
	}
	empty := ""
	sb, err := c.mc.Sandboxes.ExperimentalFromSnapshot(ctx, snap, &sdk.SandboxExperimentalFromSnapshotParams{Name: &empty})
	if err != nil {
		return "", gone(err)
	}
	c.keep(sb)
	return sb.SandboxID, nil
}

// LookupImage returns a published image's ID, or "" when there is none.
func (c *Client) LookupImage(ctx context.Context, ref string) (string, error) {
	im, err := c.mc.Images.FromName(ctx, ref, &sdk.ImageFromNameParams{Environment: c.env})
	var nf sdk.NotFoundError
	if errors.As(err, &nf) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return im.ImageID, nil
}

// BuildBase has Modal build the registry base and the recipe's commands.
func (c *Client) BuildBase(ctx context.Context, base string, commands []string) (string, error) {
	im, err := c.mc.Images.FromRegistry(base, nil).DockerfileCommands(commands, nil).Build(ctx, c.app, nil)
	if err != nil {
		return "", err
	}
	return im.ImageID, nil
}

// Assemble copies files into a network-less build sandbox and saves its
// filesystem as an image that does not expire.
func (c *Client) Assemble(ctx context.Context, image string, files []File) (string, error) {
	im, err := c.mc.Images.FromID(ctx, image, nil)
	if err != nil {
		return "", err
	}
	sb, err := c.mc.Sandboxes.Create(ctx, c.app, im, &sdk.SandboxCreateParams{
		Command: []string{"sleep", "infinity"}, Timeout: 10 * time.Minute, IdleTimeout: 5 * time.Minute,
		BlockNetwork: true, CPU: 0.5, MemoryMiB: 512, Tags: map[string]string{TagOpenBase: "1", TagRun: "image-build"},
	})
	if err != nil {
		return "", err
	}
	defer func() { _, _ = sb.Terminate(context.WithoutCancel(ctx), nil) }()
	for _, f := range files {
		if err := sb.Filesystem.CopyFromLocal(ctx, f.Local, f.Remote, nil); err != nil {
			return "", fmt.Errorf("copy %s: %w", f.Remote, err)
		}
		p, err := sb.Exec(ctx, []string{"chmod", fmt.Sprintf("%o", f.Mode), f.Remote}, nil)
		if err != nil {
			return "", err
		}
		if code, err := p.Wait(ctx, nil); err != nil || code != 0 {
			return "", fmt.Errorf("chmod %s: exit %d: %w", f.Remote, code, err)
		}
	}
	out, err := sb.SnapshotFilesystem(ctx, &sdk.SandboxSnapshotFilesystemParams{Timeout: 5 * time.Minute, TTL: sdk.NoExpiryTTL})
	if err != nil {
		return "", err
	}
	return out.ImageID, nil
}

// PublishImage names an image in the environment.
func (c *Client) PublishImage(ctx context.Context, image, ref string) error {
	im, err := c.mc.Images.FromID(ctx, image, nil)
	if err != nil {
		return err
	}
	return im.Publish(ctx, ref, &sdk.ImagePublishParams{Environment: c.env})
}
