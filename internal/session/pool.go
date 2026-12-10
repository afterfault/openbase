// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Warm pools. The leader keeps each configured pool at its desired size of
// ready sandboxes: started with the pool's browser settings, health-checked,
// and retired after MaxAge. A session whose launch settings match a pool
// claims one ready sandbox (Postgres SKIP LOCKED, so each sandbox goes to one
// session), the agent swaps in the session's identity and settings, and the
// runtime relabels it as the session's. A claimed sandbox is never returned
// to the pool: it is removed when its session ends, like a cold one. Anything
// that fails falls back to a cold start with the pool's runtime class.

// claimWindow is the period of claims the scaler keeps ready for.
const claimWindow = time.Minute

type pools struct {
	s      *Service
	cfg    []config.WarmPool
	spec   map[string]string // pool name: fingerprint of its sandbox settings
	wake   chan struct{}
	mu     sync.Mutex
	state  map[string]*poolState
	pooler runtime.Pooler
	// cold counts this replica's cold starts in flight: while there are
	// any, a pool refills only up to its size, and grows past it after they
	// end, so a create the pool could not serve is not slowed by growth.
	cold atomic.Int32
	// paused: the last reconcile found the session host under its memory
	// floor and started no refill.
	paused bool
}

type poolState struct {
	inflight int
	failures int
	backoff  time.Time
	desired  int
	ready    int
	starting int
}

// PoolStatus is one pool's state for metrics and the admin API.
type PoolStatus struct {
	Name                     string
	Desired, Ready, Starting int
	Failures                 int
	BackoffUntil             time.Time
}

func newPools(s *Service) *pools {
	p := &pools{s: s, cfg: s.cfg.Warm.Pools, wake: make(chan struct{}, 1), state: map[string]*poolState{}, spec: map[string]string{}}
	p.pooler, _ = s.rt.(runtime.Pooler)
	for _, c := range p.cfg {
		p.state[c.Name] = &poolState{}
		p.spec[c.Name] = s.warmSpec(c)
	}
	return p
}

// warmSpec fingerprints everything a pooled sandbox is started with, except
// per-replica addresses, so a sandbox from before a settings change (browser
// image, runtime or RuntimeClass, limits, pool shape) is retired, not claimed.
func (s *Service) warmSpec(c config.WarmPool) string {
	wc := s.warmConfig(c, "")
	wc.SelfConnect = nil
	k := s.cfg.Kubernetes
	b, _ := json.Marshal([]any{c.Headless, c.Viewport, c.RuntimeClass, wc, s.cfg.Runtime, s.cfg.BrowserImage, s.cfg.DockerRuntime,
		s.cfg.SeccompProfile, s.cfg.Memory, s.cfg.NanoCPUs, s.cfg.PIDs, s.cfg.Shm,
		k.Namespace, k.Installation, k.RuntimeClass, k.Seccomp, k.CPURequest, k.ImagePullPolicy, k.ServiceAccount})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (p *pools) enabled() bool { return len(p.cfg) > 0 && p.pooler != nil }

// canServe reports whether a create the start cap refused may be admitted
// for a warm pool to serve: a pool has a ready browser, and the create is
// not a fork of a checkpoint (those are admitted as any create is). A live
// fork may be: its seed goes into a warm browser as into a cold one.
func (p *pools) canServe(ctx context.Context, cp store.CreateParams) bool {
	if !p.enabled() {
		return false
	}
	if _, ok := p.s.fork.starts.Load(cp.ID); ok {
		return false
	}
	for _, c := range p.cfg {
		if ok, err := p.s.db.HasReadyWarm(ctx, c.Name, p.spec[c.Name]); err == nil && ok {
			return true
		}
	}
	return false
}

// coldStart marks a cold start in flight; the returned func ends it and,
// with the last one, resumes refills.
func (p *pools) coldStart() func() {
	if !p.enabled() {
		return func() {}
	}
	p.cold.Add(1)
	return func() {
		if p.cold.Add(-1) == 0 {
			p.kick()
		}
	}
}

func (p *pools) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Status reports every pool as last seen by this replica's manager.
func (p *pools) Status() []PoolStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PoolStatus, 0, len(p.cfg))
	for _, c := range p.cfg {
		st := p.state[c.Name]
		out = append(out, PoolStatus{Name: c.Name, Desired: st.desired, Ready: st.ready, Starting: st.starting + st.inflight, Failures: st.failures, BackoffUntil: st.backoff})
	}
	return out
}

// PoolStatus reports the warm pools.
func (s *Service) PoolStatus() []PoolStatus { return s.pools.Status() }

// warmConfig is the launch configuration of a pooled sandbox: what a
// session of this pool would get, minus everything applied at claim.
func (s *Service) warmConfig(pool config.WarmPool, id string) contract.SessionConfig {
	digest := sha256.Sum256([]byte(s.signer.SigningKey(runtime.WarmIdentity(id))))
	cfg := contract.SessionConfig{Viewport: pool.Viewport, Headless: pool.Headless, DisableSoftwareWebGL: !s.cfg.SoftwareWebGL, WebMCP: s.cfg.WebMCP, StartTimeoutMS: s.cfg.StartTimeoutLimit().Milliseconds(), Warm: true,
		SelfConnect: &contract.SelfConnect{ConnectURL: s.cfg.ConnectURL, SigningKeySHA256: hex.EncodeToString(digest[:])}}
	if !s.cfg.EgressDisabled {
		cfg.Egress = &contract.Egress{Allow: s.cfg.EgressAllow}
	}
	return cfg
}

// match finds the pool for a session's launch, or says why there is none.
func (p *pools) match(l runtime.Launch) (*config.WarmPool, string) {
	if !p.enabled() {
		return nil, ""
	}
	why := "no_pool"
	for i := range p.cfg {
		c := &p.cfg[i]
		if reason := contract.WarmBypass(p.s.warmConfig(*c, "match"), l.Config); reason == "" {
			return c, ""
		} else if why == "no_pool" {
			why = reason
		}
	}
	return nil, why
}

// errPoolEmpty: the pool had no ready sandbox to claim.
var errPoolEmpty = errors.New("warm pool is empty")

// startSandbox gets a session its sandbox: a warm claim when a pool matches,
// else a cold start. path records which, and why a pool was bypassed.
func (s *Service) startSandbox(ctx context.Context, r store.Session, l runtime.Launch) (runtime.Instance, string, error) {
	i, path, err := s.startOrClaim(ctx, r, l)
	// The seed leaves the map once the sandbox has it, not when Create
	// returns.
	if seed, ok := s.fork.seeds.LoadAndDelete(r.ID); ok && err == nil {
		var carried *contract.Carried
		carried, err = s.plantSeed(ctx, i, l, seed.(contract.Seed))
		if carried != nil {
			s.forkq.carried.Store(r.ID, carried)
		}
		path = "fork:" + path
	}
	return i, path, err
}

func (s *Service) startOrClaim(ctx context.Context, r store.Session, l runtime.Launch) (runtime.Instance, string, error) {
	if f, ok := s.fork.starts.Load(r.ID); ok {
		i, err := s.restore(ctx, r, l, f.(forkSource))
		return i, "fork", err
	}
	pool, why := s.pools.match(l)
	if pool == nil {
		if err := s.startSlot(ctx, r); err != nil {
			return runtime.Instance{}, store.StartQueued, err
		}
		defer s.pools.coldStart()()
		i, err := s.rt.Start(ctx, l)
		if why == "" {
			return i, "cold", err
		}
		return i, "cold:" + why, err
	}
	began := time.Now()
	i, err := s.claimWarm(ctx, *pool, r, l)
	if err == nil {
		s.logger.Info("session started from warm pool", "session_id", r.ID, "pool", pool.Name, "claim_ms", time.Since(began).Milliseconds())
		return i, "warm", nil
	}
	why = "claim_failed"
	if errors.Is(err, errPoolEmpty) {
		why = "pool_empty"
	} else {
		s.logger.Warn("warm claim failed; starting cold", "session_id", r.ID, "pool", pool.Name, "error", err.Error())
	}
	if err := s.startSlot(ctx, r); err != nil {
		return runtime.Instance{}, store.StartQueued, err
	}
	// Same isolation as the pool: its runtime class.
	l.RuntimeClass = pool.RuntimeClass
	defer s.pools.coldStart()()
	i, err = s.rt.Start(ctx, l)
	return i, "cold:" + why, err
}

// startSlot waits until a session admitted for a warm pool that must start
// cold after all has a start slot (OPENBASE_MAX_STARTING), or ctx ends.
func (s *Service) startSlot(ctx context.Context, r store.Session) error {
	if r.StartPath != store.StartQueued {
		return nil
	}
	for {
		ok, err := s.db.TakeStartSlot(ctx, r.ID, s.cfg.MaxStarting)
		if ok {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			s.logger.Warn("start slot check will retry", "session_id", r.ID, "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for a start slot: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *Service) claimWarm(ctx context.Context, pool config.WarmPool, r store.Session, l runtime.Launch) (runtime.Instance, error) {
	w, err := s.db.ClaimWarm(ctx, pool.Name, s.pools.spec[pool.Name], r.ID)
	if errors.Is(err, contract.ErrNotFound) {
		// A miss is demand too: a burst larger than the pool grows it.
		if s.db.WarmMiss(ctx, pool.Name) == nil {
			_ = s.db.Notify(ctx, "pool")
		}
		return runtime.Instance{}, errPoolEmpty
	}
	if err != nil {
		return runtime.Instance{}, err
	}
	_ = s.db.Notify(ctx, "pool") // the leader refills now
	fail := func(err error) (runtime.Instance, error) {
		rm, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
		defer cancel()
		_ = s.rt.Remove(rm, w.RuntimeID)
		_, _ = s.db.DeleteWarm(rm, w.ID)
		return runtime.Instance{}, err
	}
	if l.Config.Egress != nil && l.Config.Egress.Exit != "" {
		// Adopt only an agent that carries the exit: an older pooled image
		// would accept the claim and ignore it. Without it the session
		// starts cold, where the start's own check refuses it.
		h, err := s.agentGet(ctx, runtime.WarmIdentity(w.ID), w.AgentURL, contract.AgentPathHealth, nil)
		if err != nil {
			return fail(err)
		}
		if missing := missingCapability(h, []string{contract.AgentCapabilityExit}); missing != "" {
			return fail(fmt.Errorf("pooled agent does not support %s", missing))
		}
	}
	body, err := json.Marshal(contract.ClaimRequest{SessionID: r.ID, Token: l.Token, Config: l.Config})
	if err != nil {
		return fail(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.AgentURL+contract.AgentPathClaim, bytes.NewReader(body))
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.signer.AgentToken(runtime.WarmIdentity(w.ID)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req) // #nosec G704 -- address recorded from the runtime, redirects disabled.
	if err != nil {
		return fail(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("agent refused the claim: HTTP %d", resp.StatusCode))
	}
	i, err := s.pools.pooler.Claim(ctx, w.RuntimeID, r.ID)
	if err != nil {
		return fail(err)
	}
	_, _ = s.db.DeleteWarm(ctx, w.ID)
	return i, nil
}

// run is the pool manager; it runs on the leader.
func (p *pools) run(ctx context.Context) {
	if len(p.cfg) == 0 {
		return
	}
	if p.pooler == nil {
		p.s.logger.Warn("the session runtime does not support warm pools; OPENBASE_WARM_POOLS is ignored")
		return
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		work, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := p.reconcile(work, ctx, &starts); err != nil && work.Err() == nil {
			p.s.logger.Warn("warm pool reconcile will retry", "error", err.Error())
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.wake:
		}
	}
}

func (p *pools) reconcile(ctx, life context.Context, starts *sync.WaitGroup) error {
	s := p.s
	// Instances first, rows second: a start writes its row (AddWarm) before
	// it creates the sandbox, so every listed sandbox whose start is still
	// running already has its row, and only a sandbox with no row at all is
	// an orphan.
	list, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	rows, err := s.db.Warms(ctx)
	if err != nil {
		return err
	}
	instances := map[string]runtime.Instance{}
	for _, i := range list {
		if i.Pool != "" {
			instances[i.WarmID] = i
		}
	}
	known := map[string]bool{}
	p.mu.Lock()
	inflight := map[string]int{}
	for name, st := range p.state {
		inflight[name] = st.inflight
	}
	p.mu.Unlock()
	counts := map[string]*poolState{}
	for _, c := range p.cfg {
		counts[c.Name] = &poolState{}
	}
	now := time.Now()
	for _, w := range rows {
		known[w.ID] = true
		pool := p.pool(w.Pool)
		inst, has := instances[w.ID]
		switch w.State {
		case "starting":
			// A start by an earlier leader that never finished.
			if inflight[w.Pool] == 0 && now.Sub(w.CreatedAt) > s.cfg.StartTimeoutLimit()+15*time.Second {
				p.drop(ctx, w, inst, has)
				continue
			}
			if c := counts[w.Pool]; c != nil && inflight[w.Pool] == 0 {
				c.starting++
			}
		case "ready":
			switch {
			case pool == nil || w.Spec != p.spec[w.Pool]:
				p.drop(ctx, w, inst, has) // pool removed or its settings changed
			case !has || !inst.Running:
				p.drop(ctx, w, inst, has)
			case w.ReadyAt != nil && now.Sub(*w.ReadyAt) > pool.MaxAge:
				if ok, _ := s.db.RetireWarm(ctx, w.ID); ok {
					_ = s.rt.Remove(ctx, w.RuntimeID)
				}
			default:
				counts[w.Pool].ready++
			}
		case "claimed":
			// The claiming replica died between claim and relabel.
			if w.ClaimedAt != nil && now.Sub(*w.ClaimedAt) > time.Minute {
				p.drop(ctx, w, inst, has)
			}
		}
	}
	for id, inst := range instances {
		if known[id] {
			continue
		}
		// A claim renames its sandbox before it deletes the row, so a
		// sandbox listed before a claim and read without a row after it is
		// a session's now: look again before removing it.
		if cur, err := s.rt.Inspect(ctx, inst.ID); err != nil || cur.Pool == "" {
			continue
		}
		_ = s.rt.Remove(ctx, inst.ID) // no row: left by a crashed start
	}
	live := -1
	low := s.hostMemoryLow()
	p.mu.Lock()
	if low != p.paused {
		if low {
			s.logger.Warn("warm pool refills paused: the session host's available memory is under OPENBASE_HOST_MEMORY_FLOOR", "floor_mib", s.memoryFloor>>20)
		} else {
			s.logger.Info("warm pool refills resumed: the session host's available memory is back over its floor")
		}
		p.paused = low
	}
	p.mu.Unlock()
	for _, c := range p.cfg {
		desired, err := p.desired(ctx, c, &live)
		if err != nil {
			return err
		}
		got := counts[c.Name]
		p.mu.Lock()
		st := p.state[c.Name]
		st.desired, st.ready, st.starting = desired, got.ready, got.starting
		have := got.ready + got.starting + st.inflight
		n := min(desired-have, s.cfg.Warm.Parallel-st.inflight)
		if p.cold.Load() > 0 {
			// Refills run alongside cold starts up to the pool's size, so
			// steady churn cannot keep the pool empty.
			n = min(n, c.Size-have)
		}
		if now.Before(st.backoff) || low {
			n = 0
		}
		if n > 0 {
			st.inflight += n
		}
		p.mu.Unlock()
		for range max(n, 0) {
			starts.Go(func() { p.start(life, c) })
		}
		if excess := got.ready - desired; excess > 0 {
			p.shrink(ctx, rows, c.Name, excess)
		}
	}
	return nil
}

// desired is how many ready browsers pool c keeps: its size; with a ratio,
// at least ratio × the live sessions and the claims and misses of the last
// claimWindow; always within its min and max. live caches the live count
// (negative: not read yet).
func (p *pools) desired(ctx context.Context, c config.WarmPool, live *int) (int, error) {
	desired := c.Size
	if c.Ratio > 0 {
		if *live < 0 {
			n, err := p.s.db.CountLive(ctx)
			if err != nil {
				return 0, err
			}
			*live = n
		}
		claims, err := p.s.db.WarmClaims(ctx, c.Name, claimWindow)
		if err != nil {
			return 0, err
		}
		desired = max(desired, int(math.Ceil(c.Ratio*float64(*live))), claims)
	}
	return min(max(desired, c.Min), c.Max), nil
}

// retireStale takes out of the pools, before this replica admits its first
// create, the ready browsers no create should take: those of a pool no
// longer configured (or of any pool, with none configured), those started
// under other settings, and those above what their pool keeps ready now.
// Their rows go at once, so no create can claim one; their sandboxes, and
// pooled sandboxes of a pool no longer configured whose start never
// finished, are removed in the background. The leader's reconcile retires
// them too, but one by one once it runs, and not at all with no pool
// configured.
func (p *pools) retireStale(ctx context.Context) error {
	if p.pooler == nil {
		return nil
	}
	s := p.s
	rows, err := s.db.Warms(ctx)
	if err != nil {
		return err
	}
	var gone []string
	retire := func(w store.Warm) {
		if ok, _ := s.db.RetireWarm(ctx, w.ID); ok && w.RuntimeID != "" {
			gone = append(gone, w.RuntimeID)
		}
	}
	keep := map[string]bool{} // pooled sandboxes another start or claim owns
	ready := map[string][]store.Warm{}
	now := time.Now()
	for _, w := range rows {
		switch {
		case w.State == "starting" && p.pool(w.Pool) == nil && now.Sub(w.CreatedAt) > s.cfg.StartTimeoutLimit()+15*time.Second:
			_, _ = s.db.DeleteWarm(ctx, w.ID) // a start that never finished
		case w.State != "ready":
			keep[w.ID] = true
		case p.pool(w.Pool) == nil || w.Spec != p.spec[w.Pool]:
			retire(w)
		default:
			ready[w.Pool] = append(ready[w.Pool], w)
		}
	}
	live := -1
	for _, c := range p.cfg {
		desired, err := p.desired(ctx, c, &live)
		if err != nil {
			return err
		}
		if rs := ready[c.Name]; len(rs) > desired {
			s.logger.Info("warm browsers above the pool's size retired at start", "pool", c.Name, "retired", len(rs)-desired, "kept", desired)
			for _, w := range rs[desired:] { // the newest, as shrink does
				retire(w)
			}
		}
	}
	list, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	var orphans []string
	for _, i := range list {
		if i.Pool != "" && p.pool(i.Pool) == nil && !keep[i.WarmID] && !slices.Contains(gone, i.ID) {
			orphans = append(orphans, i.ID)
		}
	}
	if len(gone)+len(orphans) == 0 {
		return nil
	}
	s.logger.Info("removing warm browsers the pools no longer keep", "retired", len(gone), "without_row", len(orphans))
	s.wg.Go(func() {
		for _, id := range gone {
			_ = s.rt.Remove(s.ctx, id)
		}
		for _, id := range orphans {
			// Look again: a claim in flight on another replica renames it.
			if cur, err := s.rt.Inspect(s.ctx, id); err == nil && cur.Pool != "" {
				_ = s.rt.Remove(s.ctx, id)
			}
		}
	})
	return nil
}

func (p *pools) pool(name string) *config.WarmPool {
	for i := range p.cfg {
		if p.cfg[i].Name == name {
			return &p.cfg[i]
		}
	}
	return nil
}

func (p *pools) drop(ctx context.Context, w store.Warm, inst runtime.Instance, has bool) {
	if ok, _ := p.s.db.RetireWarm(ctx, w.ID); !ok && w.State != "claimed" {
		return
	}
	if w.State == "claimed" {
		_, _ = p.s.db.DeleteWarm(ctx, w.ID)
	}
	if has && inst.Pool != "" {
		_ = p.s.rt.Remove(ctx, inst.ID)
	}
}

// shrink retires the newest ready sandboxes above the desired size.
func (p *pools) shrink(ctx context.Context, rows []store.Warm, pool string, n int) {
	for i := len(rows) - 1; i >= 0 && n > 0; i-- {
		w := rows[i]
		if w.Pool != pool || w.State != "ready" {
			continue
		}
		if ok, _ := p.s.db.RetireWarm(ctx, w.ID); ok {
			_ = p.s.rt.Remove(ctx, w.RuntimeID)
			n--
		}
	}
}

// start brings one pooled sandbox to ready, or backs the pool off.
func (p *pools) start(ctx context.Context, c config.WarmPool) {
	s := p.s
	err := p.startOne(ctx, c)
	p.mu.Lock()
	st := p.state[c.Name]
	st.inflight--
	if err != nil && ctx.Err() == nil {
		st.failures++
		wait := min(time.Duration(1<<min(st.failures-1, 6))*time.Second, time.Minute)
		st.backoff = time.Now().Add(wait)
		s.logger.Warn("warm sandbox failed to start; pool backs off", "pool", c.Name, "retry_in", wait.String(), "error", err.Error())
	} else if err == nil {
		st.failures = 0
		st.backoff = time.Time{}
	}
	p.mu.Unlock()
	if err == nil {
		p.kick()
	}
}

func (p *pools) startOne(ctx context.Context, c config.WarmPool) error {
	s := p.s
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	if err := s.db.AddWarm(ctx, id, c.Name, p.spec[c.Name]); err != nil {
		return err
	}
	ok := false
	var inst runtime.Instance
	defer func() {
		if !ok {
			rm, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if inst.ID != "" {
				_ = s.rt.Remove(rm, inst.ID)
			}
			_, _ = s.db.DeleteWarm(rm, id)
		}
	}()
	deadline := time.Now().Add(s.startTimeout())
	startCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	identity := runtime.WarmIdentity(id)
	var err error
	inst, err = p.pooler.StartWarm(startCtx, runtime.WarmLaunch{ID: id, Pool: c.Name, Token: s.signer.AgentToken(identity),
		ControlURL: s.cfg.InternalURL, Config: s.warmConfig(c, id), RuntimeClass: c.RuntimeClass})
	if err != nil {
		return err
	}
	if err := s.db.WarmStarted(ctx, id, inst.ID, inst.AgentURL); err != nil {
		return err
	}
	for {
		if err := s.agent(startCtx, identity, inst.AgentURL, contract.AgentPathHealth, nil); err == nil {
			break
		}
		select {
		case <-startCtx.Done():
			return errors.New("pooled agent health check timed out")
		case <-time.After(150 * time.Millisecond):
		}
	}
	ready, err := s.db.WarmReady(ctx, id)
	if err != nil || !ready {
		return errors.Join(err, errors.New("pool row vanished while starting"))
	}
	ok = true
	return nil
}
