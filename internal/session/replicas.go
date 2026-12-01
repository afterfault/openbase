// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Horizontal scaling. Every replica runs the lifecycle loops of the sessions
// it owns (sessions.owner) and heartbeats a control_replicas row. When a
// replica misses heartbeats for the lease, the others adopt its sessions;
// a replica that cannot heartbeat for the lease stops its loops (fencing)
// without ending the sessions, and FinishOwned refuses a stale owner.
// Installation-wide work (sweeps, replay rendering, the warm pool manager)
// runs on the replica holding the "leader" lease. Releases and clients of
// sessions owned elsewhere travel through Postgres, with LISTEN/NOTIFY for
// promptness and polling every heartbeat as the fallback.

const leaderLease = "leader"

type clientOp struct {
	add           bool
	session, conn string
}

func (s *Service) tick() time.Duration { return max(s.cfg.Replica.Lease/5, 100*time.Millisecond) }

// register waits while another live process uses this replica name.
func (s *Service) register(ctx context.Context) error {
	for {
		ok, err := s.db.RegisterReplica(ctx, s.replica, s.nonce, s.cfg.Replica.Lease)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		s.logger.Warn("another live control-plane process uses this replica ID; waiting for its lease", "replica", s.replica)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.tick()):
		}
	}
}

// unregister hands this replica's sessions to the others at shutdown.
func (s *Service) unregister() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.db.DropLease(ctx, leaderLease, s.replica)
	if err := s.db.RemoveReplica(ctx, s.replica, s.nonce); err != nil {
		s.logger.Warn("replica row not removed; other replicas adopt its sessions after the lease", "error", err.Error())
	}
}

// heartbeat renews the replica row, fences on loss, and drives adoption,
// release polling, client recounts and the leader election.
func (s *Service) heartbeat() {
	t := time.NewTicker(s.tick())
	defer t.Stop()
	last := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(s.ctx, s.cfg.Replica.Lease/2)
		ok, err := s.db.Heartbeat(ctx, s.replica, s.nonce)
		switch {
		case err == nil && ok:
			last = time.Now()
			if err := s.db.RenewContextLeases(ctx, s.replica, s.contextLease()); err != nil && ctx.Err() == nil {
				s.logger.Warn("context lease renewal will retry", "error", err.Error())
			}
		case err == nil:
			// Our row was reaped or taken over: others may run our sessions.
			s.fence("replica row lost")
			if s.register(ctx) == nil {
				last = time.Now()
			}
		default:
			if time.Since(last) > s.cfg.Replica.Lease {
				s.fence("heartbeat failed for the replica lease")
			}
			cancel()
			continue
		}
		s.elect()
		select {
		case s.adoptNow <- struct{}{}:
		default: // an adoption is running; it is woken again after it
		}
		if ids, err := s.db.ReleaseRequests(ctx, s.replica); err == nil {
			for _, id := range ids {
				s.releaseLocal(id)
			}
		}
		s.recount(ctx, nil, true)
		cancel()
	}
}

// adoptTimeout bounds one adoption. Adoption lists the runtime's sandboxes,
// which a busy Docker host can take seconds to answer, so it runs beside the
// heartbeat, not inside its deadline: the replica row keeps being renewed
// while it waits.
const adoptTimeout = 30 * time.Second

// adopter runs an adoption after each successful heartbeat, one at a time.
func (s *Service) adopter() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.adoptNow:
		}
		ctx, cancel := context.WithTimeout(s.ctx, adoptTimeout)
		s.adoptTick(ctx)
		cancel()
	}
}

// adoptTick runs one adoption, reclaiming this replica's own unattached
// sessions when a fence asked for it. A failed adoption asks again, for the
// sessions created before the fence or before this adoption began: sessions
// this replica fenced, or took over in an adoption that failed partway, are
// owned here, so while it stays alive no other replica adopts them, and a
// create waiting on one would wait for good. Sessions created since are
// creates in flight and are not reclaimed.
func (s *Service) adoptTick(ctx context.Context) {
	began := time.Now()
	s.mu.Lock()
	before := s.reclaimBefore
	s.reclaimBefore = time.Time{}
	s.mu.Unlock()
	if err := s.adopt(ctx, before); err != nil {
		if before.IsZero() {
			before = began
		}
		s.mu.Lock()
		s.armReclaim(before)
		s.mu.Unlock()
		if s.ctx.Err() == nil {
			s.logger.Warn("session adoption will retry", "error", err.Error())
		}
	}
}

// armReclaim makes the next adoption reclaim this replica's unattached
// sessions created before t (or a later time already asked for); mu is held.
func (s *Service) armReclaim(t time.Time) {
	if t.After(s.reclaimBefore) {
		s.reclaimBefore = t
	}
}

// fence stops every local lifecycle loop without ending its session.
func (s *Service) fence(why string) {
	s.stopLeading()
	s.mu.Lock()
	n := len(s.live)
	for id, l := range s.live {
		if len(l.clients) > 0 {
			s.saved[id] = maps.Clone(l.clients)
		}
		l.stop()
	}
	s.armReclaim(time.Now())
	s.fences++
	s.mu.Unlock()
	if n > 0 {
		s.logger.Warn("replica fenced; local sessions detached until re-adopted", "reason", why, "sessions", n)
	}
}

// elect acquires or renews the leader lease and starts or stops leader work.
// It has its own deadline, shorter than the heartbeat's, and the lease is
// trusted only until leaseUntil: the time the call started plus the lease,
// less a tick of margin. Postgres sets the expiry after the call starts, so
// no other replica can take the lease before then. Leadership ends at that
// time whatever happens to the renewals (errors, stalls), see watchLease.
func (s *Service) elect() {
	ctx, cancel := context.WithTimeout(s.ctx, s.tick())
	defer cancel()
	lease := s.lease
	if lease == nil {
		lease = s.db.Lease
	}
	started := time.Now()
	ok, err := lease(ctx, leaderLease, s.replica, s.cfg.Replica.Lease)
	switch {
	case err != nil:
		if s.leaseExpired() {
			s.stopLeading()
		}
	case ok:
		s.leaderMu.Lock()
		s.leaseUntil = started.Add(s.cfg.Replica.Lease - s.tick())
		s.leaderMu.Unlock()
		s.startLeading()
	default:
		s.stopLeading()
	}
}

func (s *Service) leaseExpired() bool {
	s.leaderMu.Lock()
	defer s.leaderMu.Unlock()
	return !time.Now().Before(s.leaseUntil)
}

func (s *Service) startLeading() {
	s.leaderMu.Lock()
	defer s.leaderMu.Unlock()
	if s.leaderStop != nil || s.ctx.Err() != nil || !time.Now().Before(s.leaseUntil) {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	prev := s.lastDone
	s.leaderStop, s.leaderDone, s.lastDone = cancel, done, done
	s.logger.Info("replica is the leader", "replica", s.replica)
	s.wg.Go(func() {
		defer close(done)
		if prev != nil {
			<-prev // a term that expired on its own may still be winding down
		}
		var w sync.WaitGroup
		w.Go(func() { s.watchLease(ctx, done) })
		if s.lead != nil {
			w.Go(func() { s.lead(ctx) })
		} else {
			w.Go(func() { s.leaderSweep(ctx) })
			w.Go(func() { s.renderReplays(ctx) })
			w.Go(func() { s.pools.run(ctx) })
		}
		w.Wait()
	})
}

// watchLease ends the leader term done the moment its lease may have
// expired, without waiting for a renewal to fail.
func (s *Service) watchLease(ctx context.Context, done chan struct{}) {
	for {
		s.leaderMu.Lock()
		if s.leaderDone != done {
			s.leaderMu.Unlock()
			return
		}
		left := time.Until(s.leaseUntil)
		if left <= 0 {
			stop := s.leaderStop
			s.leaderStop, s.leaderDone = nil, nil
			s.leaderMu.Unlock()
			stop()
			s.logger.Warn("replica stopped leading: the leader lease was not renewed in time", "replica", s.replica)
			return
		}
		s.leaderMu.Unlock()
		t := time.NewTimer(left)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (s *Service) stopLeading() {
	s.leaderMu.Lock()
	stop, done := s.leaderStop, s.leaderDone
	s.leaderStop, s.leaderDone = nil, nil
	s.leaderMu.Unlock()
	if stop != nil {
		stop()
		<-done
		s.logger.Info("replica stopped leading", "replica", s.replica)
	}
}

// Leading reports whether this replica holds the leader lease.
func (s *Service) Leading() bool {
	s.leaderMu.Lock()
	defer s.leaderMu.Unlock()
	return s.leaderStop != nil
}

// Replica is this process's replica name.
func (s *Service) Replica() string { return s.replica }

// leaderSweep runs the installation-wide cleanup on the leader only.
func (s *Service) leaderSweep(ctx context.Context) {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// Sandbox removal gets its own budget: on a busy Docker host it can
		// take most of a sweep, and the rest must still run.
		rm, cancelRm := context.WithTimeout(ctx, 3*sweepInterval)
		if err := s.removeEnded(rm); err != nil && rm.Err() == nil {
			s.logger.Warn("sandbox cleanup will retry", "error", err.Error())
		}
		cancelRm()
		work, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := s.clean(work); err != nil && work.Err() == nil {
			s.logger.Warn("sandbox or extension cleanup will retry")
		}
		if err := s.db.ReapReplicas(work, s.cfg.Replica.Lease); err != nil && work.Err() == nil {
			s.logger.Warn("replica reaping will retry")
		}
		s.closeEndedHolds(work)
		cancel()
	}
}

// listen receives cross-replica signals until shutdown.
func (s *Service) listen() {
	for s.ctx.Err() == nil {
		err := s.db.Listen(s.ctx, func() {}, s.signal)
		if s.ctx.Err() != nil {
			return
		}
		s.logger.Warn("session notifications disconnected; polling until reconnected", "error_type", fmt.Sprintf("%T", err))
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) signal(payload string) {
	kind, id, _ := strings.Cut(payload, ":")
	switch kind {
	case "release":
		s.releaseLocal(id)
	case "wake":
		s.wakeLocal(id)
	case "pause":
		s.pauseSignal(id)
	case "clients":
		select {
		case s.recounts <- id:
		default:
		}
	case "ended":
		s.mu.Lock()
		delete(s.pauseSeq, id)
		local := s.live[id] != nil
		for conn, sid := range s.remoteConns {
			if sid == id {
				delete(s.remoteConns, conn)
			}
		}
		s.mu.Unlock()
		if !local {
			s.gateway.CloseSession(id, contract.DisconnectSessionEnded)
		}
	case "pool":
		s.pools.kick()
	}
}

// ended closes a finished session's clients here and on the other replicas.
func (s *Service) ended(id string) {
	s.gateway.CloseSession(id, contract.DisconnectSessionEnded)
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	_ = s.db.Notify(ctx, "ended:"+id)
}

// queueClient records a remote client change in order; mu is held.
func (s *Service) queueClient(op clientOp) {
	select {
	case s.clientQ <- op:
	default:
		s.logger.Warn("remote client queue full; the owner may end an idle session early", "session_id", op.session)
	}
}

func (s *Service) sendClients() {
	for {
		var op clientOp
		select {
		case <-s.ctx.Done():
			return
		case op = <-s.clientQ:
		}
		for attempt := 0; s.ctx.Err() == nil; attempt++ {
			ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
			var err error
			if op.add {
				err = s.db.AddClient(ctx, op.session, op.conn, s.replica)
			} else {
				err = s.db.RemoveClient(ctx, op.session, op.conn)
			}
			if err == nil {
				_ = s.db.Notify(ctx, "clients:"+op.session)
			}
			cancel()
			if err == nil || attempt == 4 {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func (s *Service) recountLoop() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case id := <-s.recounts:
			ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
			s.recount(ctx, []string{id}, false)
			cancel()
		}
	}
}

// recount updates owned sessions' counts of clients connected through other
// replicas. ids nil means every owned session.
func (s *Service) recount(ctx context.Context, ids []string, periodic bool) {
	s.mu.Lock()
	if ids == nil {
		for id, l := range s.live {
			if !l.keepAlive {
				ids = append(ids, id)
			}
		}
	} else {
		ids = slices.DeleteFunc(ids, func(id string) bool { l := s.live[id]; return l == nil || l.keepAlive })
	}
	s.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	counts, err := s.db.RemoteClients(ctx, ids, s.cfg.Replica.Lease)
	if err != nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		l := s.live[id]
		if l == nil {
			continue
		}
		prev, n := l.remote, counts[id]
		l.remote = n
		switch {
		case n > 0 && prev == 0:
			l.disconnectAt = time.Time{}
			signal(l)
		case n == 0 && prev > 0 && len(l.clients) == 0:
			grace := s.cfg.DisconnectGrace
			if periodic {
				// Found by polling: the clients' replica may have died, so
				// they get the restart window to reconnect elsewhere.
				grace += ReattachWindow
			}
			l.disconnectAt = now.Add(grace)
			signal(l)
		}
	}
}

func (s *Service) recordStartPath(id, path string) {
	if path == "" {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	_ = s.db.SetStartPath(ctx, id, path)
}

// contextLease is how long a persisting session's context writer lease lasts
// between renewals: six replica leases, so a replica that died has its
// sessions adopted (and their leases renewed) long before they expire.
func (s *Service) contextLease() time.Duration { return 6 * s.cfg.Replica.Lease }
