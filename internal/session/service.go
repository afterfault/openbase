// Package session owns session transitions, Docker reconciliation and gateway observations.
package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

const sweepInterval = 20 * time.Second

// ErrStart means the original create did not reach RUNNING.
var ErrStart = errors.New("browser did not start")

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
	events  Events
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
	cancelStart           context.CancelFunc
	id                    string
	keepAlive             bool
	clients               map[string]struct{}
	disconnectAt          time.Time
	release, inspect, oom bool
	wake, ready, done     chan struct{}
}

// New constructs the directory and observer before the gateway is wired.
func New(parent context.Context, cfg config.Config, db *store.Store, rt runtime.Runtime, blobs blob.Store, logger *slog.Logger) *Service {
	ctx, cancel := context.WithCancel(parent)
	return &Service{cfg: cfg, db: db, rt: rt, blobs: blobs, signer: auth.NewSigner(cfg.SecretKey), logger: logger, ctx: ctx, cancel: cancel, live: make(map[string]*live), logs: newLogBuffer(), renders: make(chan struct{}, 1),
		http: &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Start reconciles the installation before public requests can be accepted.
func (s *Service) Start(ctx context.Context, g contract.Gateway) error {
	s.gateway = g
	instances, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	records, err := s.db.Live(ctx)
	if err != nil {
		return err
	}
	wanted := make(map[string]bool, len(records))
	for _, r := range records {
		wanted[r.ID] = true
	}
	found := make(map[string]runtime.Instance, len(instances))
	for _, i := range instances {
		if !wanted[i.SessionID] {
			if err := s.rt.Remove(ctx, i.ID); err != nil {
				return err
			}
			continue
		}
		found[i.SessionID] = i
	}
	for _, r := range records {
		i, ok := found[r.ID]
		if !ok || !i.Running || i.OOMKilled {
			end := exit(i)
			if !ok {
				end = lost()
			}
			if _, err := s.db.Finish(ctx, r.ID, end.status, end.reason, end.detail); err != nil {
				return err
			}
			g.CloseSession(r.ID, contract.DisconnectSessionEnded)
			if ok {
				if err := s.rt.Remove(ctx, i.ID); err != nil {
					return err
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
		s.attach(r, i, false)
	}
	s.wg.Go(s.watchEvents)
	s.wg.Go(s.maintenance)
	s.wg.Go(s.writeLogs)
	s.wg.Go(s.renderReplays)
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
	s.wg.Wait()
	s.http.CloseIdleConnections()
}

// ReattachWindow is how long a client of a non-keepAlive session that was
// running before a restart has to reconnect, on top of DisconnectGrace.
const ReattachWindow = time.Minute

func (s *Service) attach(r store.Session, i runtime.Instance, fresh bool) {
	l := &live{id: r.ID, keepAlive: r.KeepAlive, clients: make(map[string]struct{}), wake: make(chan struct{}, 1), ready: make(chan struct{}), done: make(chan struct{})}
	if !fresh && !r.KeepAlive {
		l.disconnectAt = time.Now().Add(ReattachWindow + s.cfg.DisconnectGrace)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	s.live[r.ID] = l
	s.wg.Go(func() { s.run(l, r, i, fresh) })
}

// Create commits admission before launching the sandbox. The worker continues if the caller disconnects.
func (s *Service) Create(ctx context.Context, p store.CreateParams) (store.Session, error) {
	r, fresh, err := s.db.Admit(ctx, p)
	if err != nil {
		return r, err
	}
	if fresh {
		s.emit(r.ProjectID, "session.created", map[string]any{"sessionId": r.ID, "status": r.Status, "createdAt": r.CreatedAt})
		s.attach(r, runtime.Instance{}, true)
	}
	return s.createResult(ctx, r)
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
		return r, ErrStart
	}
	return r.Original(), nil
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
	for {
		s.mu.Lock()
		l := s.live[id]
		if l != nil {
			l.release = true
			if l.cancelStart != nil {
				l.cancelStart()
			}
			signal(l)
		}
		s.mu.Unlock()
		if l == nil && !r.Live() {
			return r, nil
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
			done = l.done
		}
	} else {
		fallback = time.After(25 * time.Millisecond)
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

// ClientConnected cancels a scheduled last-client or restart deadline.
func (s *Service) ClientConnected(id, conn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[id]; l != nil && !l.keepAlive {
		l.clients[conn] = struct{}{}
		l.disconnectAt = time.Time{}
		signal(l)
	}
}

// ClientDisconnected arms grace only when a known last client leaves.
func (s *Service) ClientDisconnected(id, conn string, _ contract.DisconnectReason) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live[id]
	if l == nil || l.keepAlive {
		return
	}
	if _, ok := l.clients[conn]; !ok {
		return
	}
	delete(l.clients, conn)
	if len(l.clients) == 0 {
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
		if err := s.clean(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("sandbox or extension cleanup will retry")
		}
		if m, ok := s.rt.(runtime.Maintainer); ok {
			if err := m.Maintain(ctx, s.runtimeEvent); err != nil && ctx.Err() == nil {
				s.logger.Warn("runtime maintenance will retry", "error", err.Error())
			}
		}
		cancel()
	}
}
func (s *Service) clean(ctx context.Context) error {
	list, err := s.rt.List(ctx)
	if err != nil {
		return err
	}
	for _, i := range list {
		s.mu.Lock()
		active := s.live[i.SessionID] != nil
		s.mu.Unlock()
		if active {
			continue
		}
		r, err := s.db.Lookup(ctx, i.SessionID)
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			return err
		}
		if !r.Live() {
			if err := s.rt.Remove(ctx, i.ID); err != nil {
				return err
			}
		}
	}
	if err := s.db.UnlockStale(ctx); err != nil {
		return err
	}
	if err := s.retain(ctx); err != nil {
		return err
	}
	return s.db.CollectExtensions(ctx, s.blobs.Remove)
}
