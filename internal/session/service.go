// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package session owns session transitions, Docker reconciliation and gateway observations.
package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/telemetry"
)

const sweepInterval = 20 * time.Second

// ErrStart means the original create did not reach RUNNING.
var ErrStart = errors.New("browser did not start")

// StartError is ErrStart with the reason the session row keeps: why the
// sandbox could not start, or why the browser in it did not.
type StartError struct {
	Reason, Detail string
	// Retryable is true when a new create may succeed: the browser timed
	// out or exited while starting, which a busy host explains.
	Retryable bool
}

func (f StartError) Error() string { return "browser did not start: " + f.Detail }
func (f StartError) Unwrap() error { return ErrStart }

// Service has one lifecycle owner per live session. Gateway callbacks only
// update local state and wake that owner. No callback waits for Postgres or Docker.
type Service struct {
	cfg     config.Config
	db      *store.Store
	rt      runtime.Runtime
	blobs   blob.Store
	signer  auth.Signer
	gateway contract.Gateway
	logger  *slog.Logger
	http    *http.Client
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	live    map[string]*live
	logs    *logBuffer
	renders chan struct{}
	// sweepJobs removes function job containers no lease keeps (OnProjectDelete).
	sweepJobs func(context.Context) error
	// activity adds events to sessions' activity streams (SetActivity).
	activity func(session, typ string, data any)
	// memoryFloor is the session host's available memory under which new
	// starts are refused and warm-pool refills pause, with workingSet
	// counted for each start the host does not show yet; 0 when auto
	// capacity does not overcommit memory (resolveCapacity).
	memoryFloor, workingSet int64

	// Replica state (replicas.go): this process's name and nonce, sessions
	// whose clients connect here while another replica owns them, and the
	// leader-only workers.
	replica, nonce string
	// reclaimBefore, when set, makes the next adoption take back this
	// replica's own unattached sessions created before it: the time of a
	// fence or of an adoption that failed. admits holds when each create in
	// flight began admitting; until it is attached, its row is this
	// replica's and unattached too, and adoption leaves it alone.
	reclaimBefore time.Time
	admits        map[uint64]time.Time
	// adoptNow wakes the adopter after a heartbeat; fences counts fences,
	// so an adoption that overlapped one does not attach what it took.
	adoptNow    chan struct{}
	fences      uint64
	admitSeq    uint64
	remoteConns map[string]string
	clientQ     chan clientOp
	recounts    chan string
	saved       map[string]map[string]struct{}
	leaderMu    sync.Mutex
	leaderStop  context.CancelFunc
	leaderDone  chan struct{}
	// leaseUntil is how long the leader lease is known to be held; lastDone
	// is the latest leader term's, which the next term waits for.
	leaseUntil time.Time
	lastDone   chan struct{}
	// lease and lead replace the store's Lease and the leader work in tests.
	lease func(ctx context.Context, name, holder string, ttl time.Duration) (bool, error)
	lead  func(ctx context.Context)
	pools *pools
	// pauseSeq is the newest pause notification applied per session.
	pauseSeq map[string]int64
	events   Events
	fork     forkState
	forkq    liveForks
}

// Events receives session lifecycle events for webhooks. Emit must return quickly.
type Events interface {
	Emit(ctx context.Context, project, eventType string, data any)
}

// SetEvents installs the event sink before Start.
func (s *Service) SetEvents(e Events) { s.events = e }

func (s *Service) emit(project, eventType string, data any) {
	if s.events != nil {
		s.events.Emit(s.ctx, project, eventType, data)
	}
}

type live struct {
	// ctx ends when the replica stops running this session: shutdown, or
	// fencing after it lost its replica lease. Neither ends the session.
	ctx                   context.Context
	stop                  context.CancelFunc
	cancelStart           context.CancelFunc
	id                    string
	keepAlive             bool
	clients               map[string]struct{}
	remote                int
	disconnectAt          time.Time
	release, inspect, oom bool
	wake, ready, done     chan struct{}
	// ended closes once the session's row is final, before its sandbox is
	// torn down: a release returns then, not after the teardown.
	ended     chan struct{}
	endedOnce sync.Once
	// sandbox is the runtime's ID once started; checkpointing pauses
	// inspection while a snapshot ends the sandbox on purpose; endDetail is
	// the detail of a release's ending.
	sandbox       string
	checkpointing bool
	endDetail     string
	// paused: idle sleep froze the sandbox; resume: a client asked for it
	// back (WakeSession).
	paused, resume bool
}

// New constructs the directory and observer before the gateway is wired.
func New(parent context.Context, cfg config.Config, db *store.Store, rt runtime.Runtime, blobs blob.Store, logger *slog.Logger) *Service {
	ctx, cancel := context.WithCancel(parent)
	s := &Service{cfg: cfg, db: db, rt: rt, blobs: blobs, signer: auth.NewSigner(cfg.SecretKey), logger: logger, ctx: ctx, cancel: cancel, live: make(map[string]*live), logs: newLogBuffer(), renders: make(chan struct{}, 1),
		replica: cfg.Replica.ID, nonce: uuid.NewString(), remoteConns: map[string]string{}, clientQ: make(chan clientOp, 4096), recounts: make(chan string, 256), saved: map[string]map[string]struct{}{}, pauseSeq: map[string]int64{}, admits: map[uint64]time.Time{}, adoptNow: make(chan struct{}, 1),
		http: &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	s.pools = newPools(s)
	if s.cfg.Replica.Lease == 0 {
		s.cfg.Replica.Lease = 10 * time.Second
	}
	if s.replica == "" {
		s.replica = "openbase"
	}
	return s
}

// Start registers this replica, removes sandboxes of ended sessions, adopts
// the sessions no live replica runs and starts the workers, before public
// requests can be accepted.
func (s *Service) Start(ctx context.Context, g contract.Gateway) error {
	s.gateway = g
	s.resolveCapacity(ctx)
	if err := s.register(ctx); err != nil {
		return err
	}
	// Before the first create: no create takes a browser a pool no longer
	// keeps.
	if err := s.pools.retireStale(ctx); err != nil {
		s.logger.Warn("warm browsers from an earlier pool configuration left for the pool manager", "error", err.Error())
	}
	instances, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	for _, i := range instances {
		if i.Pool != "" {
			continue
		}
		// One sandbox that cannot be looked up or removed must not keep the
		// control plane down: the leader's sweep retries it.
		r, err := s.db.Lookup(ctx, i.SessionID)
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			s.logger.Warn("sandbox left for the cleanup sweep: session lookup failed", "session_id", i.SessionID, "error", err.Error())
			continue
		}
		if !r.Live() && s.removable(r, err) {
			if err := s.rt.Remove(ctx, i.ID); err != nil {
				s.logger.Warn("sandbox of an ended session left for the cleanup sweep", "session_id", i.SessionID, "error", err.Error())
			}
		}
	}
	// Sessions this replica's name owns from before it started have no
	// lifecycle loop here yet.
	if err := s.adopt(ctx, time.Now()); err != nil {
		return err
	}
	s.elect()
	s.wg.Go(s.watchEvents)
	s.wg.Go(s.maintenance)
	s.wg.Go(s.writeLogs)
	s.wg.Go(s.heartbeat)
	s.wg.Go(s.adopter)
	s.wg.Go(s.listen)
	s.wg.Go(s.sendClients)
	s.wg.Go(s.recountLoop)
	if s.cfg.SandboxDebug {
		s.wg.Go(s.watchDenials)
	}
	return nil
}

// admitSkew allows for the control plane's and Postgres's clocks differing
// when adoption compares a create's start with its row's created_at.
const admitSkew = time.Second

// adopt takes over live sessions that no live replica runs and reconciles
// each with its sandbox: a missing or exited sandbox ends the session, a
// running one gets a lifecycle loop here. With reclaimBefore set it also
// takes back this replica's own unattached sessions created before then,
// except creates still in flight.
func (s *Service) adopt(ctx context.Context, reclaimBefore time.Time) error {
	s.mu.Lock()
	fences := s.fences
	local := make([]string, 0, len(s.live))
	for id := range s.live {
		local = append(local, id)
	}
	cutoff := reclaimBefore
	for _, began := range s.admits {
		if !cutoff.IsZero() && began.Add(-admitSkew).Before(cutoff) {
			cutoff = began.Add(-admitSkew)
		}
	}
	if cutoff != reclaimBefore {
		// Rows from before the cutoff are reclaimed now, the rest at the
		// next adoption, when those creates have attached their sessions.
		s.armReclaim(reclaimBefore)
	}
	s.mu.Unlock()
	records, err := s.db.Adopt(ctx, s.replica, s.cfg.Replica.Lease, local, cutoff)
	if err != nil || len(records) == 0 {
		return err
	}
	instances, err := s.rt.List(ctx)
	if err != nil {
		// Owned now but not attached: the next adoption reclaims them.
		s.mu.Lock()
		s.armReclaim(time.Now())
		s.mu.Unlock()
		return err
	}
	found := make(map[string]runtime.Instance, len(instances))
	for _, i := range instances {
		if i.Pool == "" {
			found[i.SessionID] = i
		}
	}
	for _, r := range records {
		i, ok := found[r.ID]
		if !ok || !i.Running || i.OOMKilled {
			end := exit(i)
			if !ok {
				end = lost()
			}
			if _, err := s.db.FinishOwned(ctx, r.ID, s.replica, end.status, end.reason, end.detail); err != nil && !errors.Is(err, store.ErrNotOwner) {
				return err
			}
			// Its sandbox is gone, so nothing will save the context: free it
			// now rather than after the lock's save window.
			if r.ContextPersist {
				if err := s.db.UnlockContexts(ctx, r.ID); err != nil {
					s.logger.Warn("context lock of a lost session left for the stale sweep", "session_id", r.ID)
				}
			}
			telemetry.SessionEnded(ctx, r.ID, end.status, string(end.reason))
			s.ended(r.ID)
			if ok {
				if err := s.rt.Remove(ctx, i.ID); err != nil {
					s.logger.Warn("sandbox of an ended session left for the cleanup sweep", "session_id", r.ID, "error", err.Error())
				}
			}
			continue
		}
		if r.Status == store.Running {
			r, err = s.db.Ready(ctx, r.ID, i.AgentURL)
			if err != nil {
				return err
			}
		}
		if !s.adoptPaused(r, i) {
			// Still frozen: the next adoption tries again.
			s.mu.Lock()
			s.armReclaim(time.Now())
			s.mu.Unlock()
			continue
		}
		s.mu.Lock()
		fenced := s.fences != fences
		if fenced {
			s.armReclaim(time.Now())
		}
		s.mu.Unlock()
		if fenced {
			// Owned here but not attached: the adoption after the fence
			// reclaims it.
			continue
		}
		s.logger.Info("session adopted", "session_id", r.ID, "replica", s.replica)
		s.attach(r, i, false)
	}
	return nil
}

// Close drops clients and stops local workers. Reconciliation reattaches the sandboxes.
func (s *Service) Close() {
	s.cancel()
	s.mu.Lock()
	ids := make([]string, 0, len(s.live))
	for id := range s.live {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.gateway.CloseSession(id, contract.DisconnectClientClosed)
	}
	s.stopLeading()
	s.wg.Wait()
	s.unregister()
	s.http.CloseIdleConnections()
}

// ReattachWindow is how long a client of a non-keepAlive session that was
// running before a restart has to reconnect, on top of DisconnectGrace.
const ReattachWindow = time.Minute

func (s *Service) attach(r store.Session, i runtime.Instance, fresh bool) {
	l := &live{id: r.ID, keepAlive: r.KeepAlive, clients: make(map[string]struct{}), release: r.ReleaseRequested, wake: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{}), ended: make(chan struct{}), sandbox: i.ID,
		paused: r.PausedAt != nil}
	l.ctx, l.stop = context.WithCancel(s.ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || s.live[r.ID] != nil {
		l.stop()
		return
	}
	if kept := s.saved[r.ID]; kept != nil {
		// Clients that stayed connected while this replica was fenced.
		l.clients = kept
		delete(s.saved, r.ID)
	}
	if !fresh && !r.KeepAlive && len(l.clients) == 0 {
		l.disconnectAt = time.Now().Add(ReattachWindow + s.cfg.DisconnectGrace)
	}
	s.live[r.ID] = l
	s.wg.Go(func() { s.run(l, r, i, fresh) })
}

// admitting marks a create in flight until the returned func is called,
// after its session is attached (or its admission failed).
func (s *Service) admitting() func() {
	s.mu.Lock()
	s.admitSeq++
	id := s.admitSeq
	s.admits[id] = time.Now()
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.admits, id)
		s.mu.Unlock()
	}
}

// Create commits admission before launching the sandbox. The worker continues if the caller disconnects.
func (s *Service) Create(ctx context.Context, p store.CreateParams) (_ store.Session, err error) {
	ctx, op := telemetry.StartCreate(ctx)
	defer func() { op.End(err, createOutcome(err)) }()
	p.Owner = s.replica
	p.ContextLease = s.contextLease()
	p.MaxSessions, p.MaxStarting, p.RetryAfter = s.cfg.MaxSessions, s.cfg.MaxStarting, s.cfg.CapacityRetryAfter
	p.Memory = s.memoryGuard()
	admitted := s.admitting()
	r, fresh, err := s.db.Admit(ctx, p)
	if errors.Is(err, store.ErrStartCapacity) {
		if pool, ok := s.pools.canServe(ctx, p); ok {
			// A claim from a warm pool starts no browser: the start cap
			// does not hold it back while the pool has a browser to spare.
			// If the claim misses after all, it waits for a start slot
			// before it starts cold, up to startWait (startOrClaim).
			p.WarmFirst, p.WarmPool, p.WarmSpec = true, pool, s.pools.spec[pool]
			r, fresh, err = s.db.Admit(ctx, p)
		}
	}
	s.noteStart(p, err)
	if err != nil {
		admitted()
		return r, err
	}
	if fresh {
		op.Admitted(r.ID)
		s.emit(r.ProjectID, "session.created", map[string]any{"sessionId": r.ID, "status": r.Status, "createdAt": r.CreatedAt})
		s.attach(r, runtime.Instance{}, true)
	}
	admitted()
	res, err := s.createResult(ctx, r)
	if fresh {
		op.SetPath(metricPath(res.StartPath))
	}
	return res, err
}

// metricPath maps a start path to the create-latency metric's fixed values:
// warm, cold (no pool, pool empty, failed claim) or bypass (settings a pool
// cannot serve).
func metricPath(path string) string {
	switch path {
	case "warm":
		return telemetry.PathWarm
	case "", "cold", "cold:pool_empty", "cold:claim_failed":
		return telemetry.PathCold
	}
	return telemetry.PathBypass
}

// Replay returns the original create result before interpreting a retried payload.
func (s *Service) Replay(ctx context.Context, project, key string) (store.Session, error) {
	r, err := s.db.Retry(ctx, project, key)
	if err != nil {
		return r, err
	}
	return s.createResult(ctx, r)
}
func (s *Service) createResult(ctx context.Context, r store.Session) (store.Session, error) {
	var err error
	for r.RunningAt == nil && r.Live() {
		if err := s.await(ctx, r.ID, false); err != nil {
			return r, err
		}
		r, err = s.db.Get(ctx, r.ProjectID, r.ID)
		if err != nil {
			return r, err
		}
	}
	if r.RunningAt == nil {
		if r.FailureReason == contract.FailureUnsupported {
			return r, Refusal{Err: refusal(r.FailureDetail)}
		}
		if r.FailureReason == contract.FailureCapacity {
			// Refused after admission (startSlot): the same answer as a
			// refusal at admission.
			if r.FailureDetail == lowMemoryDetail {
				return r, &store.Busy{Err: store.ErrMemoryCapacity, RetryAfter: s.cfg.CapacityRetryAfter}
			}
			return r, &store.Busy{Err: store.ErrStartCapacity, RetryAfter: s.cfg.CapacityRetryAfter, Limit: s.cfg.MaxStarting, Starting: s.cfg.MaxStarting}
		}
		detail := r.FailureDetail
		if detail == "" {
			detail = endedBeforeStart(r)
		}
		return r, StartError{Reason: string(r.FailureReason), Detail: detail, Retryable: retryable(ending{reason: r.FailureReason})}
	}
	return r.Original(), nil
}

// endedBeforeStart says why a session that ended without a failure detail
// never got its browser.
func endedBeforeStart(r store.Session) string {
	switch r.Status {
	case store.Completed:
		return "the session was released before its browser started"
	case store.TimedOut:
		return "the session's timeout passed before its browser started"
	}
	return fmt.Sprintf("the session ended (%s) before its browser started", r.Status)
}

func signal(l *live) {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Release requests a terminal transition and waits through sandbox removal.
func (s *Service) Release(ctx context.Context, project, id string) (store.Session, error) {
	r, err := s.db.Get(ctx, project, id)
	if err != nil {
		return r, err
	}
	asked := false
	for {
		l := s.releaseLocal(id)
		// A final row answers the release; a sandbox still being torn down
		// here finishes without the caller.
		if !r.Live() {
			return r, nil
		}
		if l == nil && !asked {
			// Another replica owns the session: ask it through Postgres.
			if err := s.db.RequestRelease(ctx, id); err != nil {
				return r, err
			}
			asked = true
		}
		if err := s.await(ctx, id, true); err != nil {
			return r, err
		}
		r, err = s.db.Get(ctx, project, id)
		if err != nil {
			return r, err
		}
	}
}

func (s *Service) await(ctx context.Context, id string, ending bool) error {
	s.mu.Lock()
	l := s.live[id]
	s.mu.Unlock()
	var done <-chan struct{}
	var fallback <-chan time.Time
	if l != nil {
		done = l.ready
		if ending {
			done = l.ended
		}
	} else {
		fallback = time.After(50 * time.Millisecond)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-done:
	case <-fallback:
	}
	return nil
}

// releaseLocal asks the local lifecycle loop of a session, if any, to end it.
func (s *Service) releaseLocal(id string) *live {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live[id]
	if l != nil {
		l.release = true
		if l.cancelStart != nil {
			l.cancelStart()
		}
		signal(l)
	}
	return l
}

// ClientConnected cancels a scheduled last-client or restart deadline. A
// client of a session another replica owns is recorded for that owner.
func (s *Service) ClientConnected(id, conn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[id]; l != nil {
		if !l.keepAlive {
			l.clients[conn] = struct{}{}
			l.disconnectAt = time.Time{}
			signal(l)
		}
		return
	}
	s.remoteConns[conn] = id
	s.queueClient(clientOp{add: true, session: id, conn: conn})
}

// ClientDisconnected arms grace only when a known last client leaves.
func (s *Service) ClientDisconnected(id, conn string, _ contract.DisconnectReason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid, ok := s.remoteConns[conn]; ok && sid == id {
		delete(s.remoteConns, conn)
		s.queueClient(clientOp{session: id, conn: conn})
		return
	}
	l := s.live[id]
	if l == nil || l.keepAlive {
		return
	}
	if _, ok := l.clients[conn]; !ok {
		return
	}
	delete(l.clients, conn)
	if len(l.clients) == 0 && l.remote == 0 {
		l.disconnectAt = time.Now().Add(s.cfg.DisconnectGrace)
		signal(l)
	}
}

// runtimeEvent makes a live session inspect its sandbox now.
func (s *Service) runtimeEvent(e runtime.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[e.SessionID]; l != nil {
		l.inspect = true
		l.oom = l.oom || e.OOM
		signal(l)
	}
}

func (s *Service) watchEvents() {
	for s.ctx.Err() == nil {
		err := s.rt.Watch(s.ctx, s.runtimeEvent)
		if s.ctx.Err() != nil {
			return
		}
		s.logger.Warn("runtime event stream disconnected", "retry_in", "1s", "error_type", fmt.Sprintf("%T", err))
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
func (s *Service) maintenance() {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		if m, ok := s.rt.(runtime.Maintainer); ok {
			if err := m.Maintain(ctx, s.runtimeEvent); err != nil && ctx.Err() == nil {
				s.logger.Warn("runtime maintenance will retry", "error", err.Error())
			}
		}
		cancel()
	}
}

// removable reports whether the sandbox of a session that is not live may
// be removed; lookup is the session lookup's error. On Modal, sandboxes live
// in a workspace other deployments may share, so a sandbox of a session this
// database does not know is not this control plane's to remove (Modal's
// idle timeout and OPENBASE_MODAL_MAX_LIFETIME end it). And a sandbox
// labelled with a session checkpointed in the last RestoreWindow is a fork's
// sandbox, restored with its source's labels, that its fork relabels.
func (s *Service) removable(r store.Session, lookup error) bool {
	if s.cfg.Runtime != config.RuntimeModal {
		return true
	}
	if errors.Is(lookup, contract.ErrNotFound) {
		return false
	}
	return r.FailureDetail != detailCheckpointed || r.EndedAt == nil || time.Since(*r.EndedAt) > RestoreWindow
}

// Sandbox removal on a busy Docker host can take many seconds (inspect,
// stop, remove). removeTimeout bounds each removal, and removeParallel
// removals run at once, so one slow removal does not use up the time the
// others need and ended sandboxes are removed faster than sessions end.
const (
	removeTimeout  = 30 * time.Second
	removeParallel = 4
)

// removeEnded removes the sandboxes of sessions that have ended.
func (s *Service) removeEnded(ctx context.Context) error {
	list, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	var (
		failed error
		ids    []string
	)
	for _, i := range list {
		if i.Pool != "" {
			continue // the pool manager owns unclaimed pooled sandboxes
		}
		s.mu.Lock()
		active := s.live[i.SessionID] != nil
		s.mu.Unlock()
		if active {
			continue
		}
		// One sandbox that fails does not hold up the rest; the error is
		// returned at the end and the sweep retries.
		r, err := s.db.Lookup(ctx, i.SessionID)
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			failed = cmp.Or(failed, err)
			continue
		}
		if !r.Live() && s.removable(r, err) {
			ids = append(ids, i.ID)
		}
	}
	if n, err := s.removeAll(ctx, ids, removeTimeout); err != nil {
		s.logger.Warn("sandboxes of ended sessions not removed; the next sweep retries", "count", n, "error", err.Error())
		failed = cmp.Or(failed, err)
	}
	return failed
}

// removeAll removes the sandboxes ids, removeParallel at a time, each within
// its own timeout, and reports how many it could not remove.
func (s *Service) removeAll(ctx context.Context, ids []string, timeout time.Duration) (int, error) {
	var (
		mu     sync.Mutex
		n      int
		failed error
		wg     sync.WaitGroup
	)
	slots := make(chan struct{}, removeParallel)
	for _, id := range ids {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			mu.Lock()
			n, failed = n+1, cmp.Or(failed, ctx.Err())
			mu.Unlock()
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			rm, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if err := s.rt.Remove(rm, id); err != nil {
				mu.Lock()
				n, failed = n+1, cmp.Or(failed, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return n, failed
}

// clean is the rest of the leader's sweep: stale locks, expired
// checkpoints, retention and unused extensions.
func (s *Service) clean(ctx context.Context) error {
	var failed error
	if err := s.db.UnlockStale(ctx); err != nil {
		return err
	}
	// A checkpoint past its memory snapshot's retention can never be forked.
	if n, err := s.db.DeleteExpiredCheckpoints(ctx); err != nil {
		failed = cmp.Or(failed, err)
	} else if n > 0 {
		s.logger.Info("expired checkpoints removed", "count", n)
	}
	if err := s.retain(ctx); err != nil {
		return err
	}
	if err := s.db.CollectExtensions(ctx, s.blobs.Remove); err != nil {
		return err
	}
	return failed
}
