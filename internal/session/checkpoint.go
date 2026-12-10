// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Experimental checkpoint/fork. A checkpoint is a memory snapshot of a
// running session's sandbox (Modal with OPENBASE_MODAL_SNAPSHOTS, or a
// runtime.LiveCheckpointer such as Firecracker). On Modal taking one ends the
// session: Modal terminates a sandbox it snapshots. A live checkpoint pauses
// the sandbox while its snapshot is written and the session goes on. Forks
// are new sessions whose sandboxes are restored from the snapshot, with the
// browser's memory, tabs, cookies and storage as they were.
var (
	// ErrCheckpointsOff means the server does not offer checkpoints.
	ErrCheckpointsOff = errors.New("checkpoints are not enabled on this server (Modal runtime with OPENBASE_MODAL_SNAPSHOTS=true, or the Firecracker runtime)")
	// ErrCheckpointExpired means the memory snapshot is past Modal's retention.
	ErrCheckpointExpired = errors.New("the checkpoint's memory snapshot has expired")
	// ErrCheckpointStale means the server's Modal settings changed since the
	// checkpoint was taken; a restored sandbox would keep the old ones.
	ErrCheckpointStale = errors.New("the server's Modal settings (image, network allowlists or sandbox lifetimes) changed after this checkpoint was taken, and a fork would run with the old ones; take a new checkpoint")
	// ErrForkCount is a fork count outside 1 to MaxForks.
	ErrForkCount = fmt.Errorf("count must be 1 to %d", MaxForks)
	// ErrCheckpointElsewhere means a live checkpoint's files are on the host
	// of another server replica, the only one that can fork it.
	ErrCheckpointElsewhere = errors.New("this checkpoint is held by another server replica: the Firecracker runtime keeps a checkpoint on the host that took it, and only that replica can fork it")
	// ErrCheckpointBusy means the session is being checkpointed, released or
	// is run by another replica.
	ErrCheckpointBusy = errors.New("the session cannot be checkpointed right now")
)

const (
	// CheckpointTTL is how long Modal keeps a memory snapshot.
	CheckpointTTL = 7 * 24 * time.Hour
	// MaxForks bounds one fork request; project concurrency still applies.
	MaxForks = 50
	// checkpointTimeout bounds a snapshot, which runs to its end even when
	// the client that asked for it goes away.
	checkpointTimeout = 5 * time.Minute
	// RestoreWindow is how long a sandbox labelled with a checkpointed
	// session is left alone: it is a fork's sandbox, restored with its
	// source's labels, until the fork relabels it.
	RestoreWindow = 10 * time.Minute
)

// detailCheckpointed is the end detail of a session that was checkpointed.
const detailCheckpointed = "checkpointed"

// forkSource is what a fork's start needs: the snapshot and the token the
// restored agent still answers to.
type forkSource struct {
	snapshot, source string
}

// checkpointStore is the part of the store checkpoints use.
type checkpointStore interface {
	Get(ctx context.Context, project, id string) (store.Session, error)
	AddCheckpoint(ctx context.Context, c store.Checkpoint) (store.Checkpoint, error)
	GetCheckpoint(ctx context.Context, project, id string) (store.Checkpoint, error)
	DeleteCheckpoint(ctx context.Context, project, id string) error
	AddFork(ctx context.Context, checkpoint, session string) error
}

// forkState holds starts in flight; it lives beside the Service's fields so
// the zero Service works. db and create replace the store and Create in
// tests.
type forkState struct {
	starts sync.Map // session ID to forkSource
	seeds  sync.Map // session ID to the contract.Seed of a live fork
	db     checkpointStore
	create func(context.Context, store.CreateParams) (store.Session, error)
}

func (s *Service) checkpoints() checkpointStore {
	if s.fork.db != nil {
		return s.fork.db
	}
	return s.db
}

func (s *Service) checkpointer() (runtime.Checkpointer, bool) {
	if lc, ok := s.liveCheckpointer(); ok {
		return lc, true
	}
	cp, ok := s.rt.(runtime.Checkpointer)
	return cp, ok && s.cfg.Runtime == config.RuntimeModal && s.cfg.Modal.Snapshots
}

// liveCheckpointer is the runtime when its checkpoints leave the source
// running (Firecracker).
func (s *Service) liveCheckpointer() (runtime.LiveCheckpointer, bool) {
	lc, ok := s.rt.(runtime.LiveCheckpointer)
	return lc, ok && lc.LiveCheckpoints()
}

// CheckpointsEnabled reports whether the experimental endpoints work here.
func (s *Service) CheckpointsEnabled() bool {
	_, ok := s.checkpointer()
	return ok
}

// CheckpointsEndSource reports whether taking a checkpoint ends its session
// (Modal), as opposed to pausing it while the snapshot is written.
func (s *Service) CheckpointsEndSource() bool {
	_, live := s.liveCheckpointer()
	return !live
}

func refuse(why string) error { return fmt.Errorf("%w: %s", runtime.ErrUnsupported, why) }

// Checkpoint snapshots a running session this replica runs. It ends the
// session unless the runtime checkpoints live (CheckpointsEndSource).
func (s *Service) Checkpoint(ctx context.Context, project, id string) (store.Checkpoint, error) {
	cp, ok := s.checkpointer()
	if !ok {
		return store.Checkpoint{}, ErrCheckpointsOff
	}
	db := s.checkpoints()
	r, err := db.Get(ctx, project, id)
	if err != nil {
		return store.Checkpoint{}, err
	}
	if r.Status != store.Running {
		return store.Checkpoint{}, contract.ErrNotRunning
	}
	switch {
	case r.RecordSession:
		return store.Checkpoint{}, refuse("a recorded session cannot be checkpointed, since a fork would have no recording start; create it with browserSettings.recordSession false")
	case r.FunctionBridge:
		return store.Checkpoint{}, refuse("a function session cannot be checkpointed")
	case r.ContextPersist:
		return store.Checkpoint{}, refuse("a session that saves its context cannot be checkpointed")
	case len(r.Egress) > 0:
		if e, err := s.openEgress(r); err == nil && e.Exit != "" {
			// A fork from a checkpoint is rebound to new settings after the
			// restore; nothing would keep it on the source's exit.
			return store.Checkpoint{}, refuse("a session that uses a home exit cannot be checkpointed; a live fork (POST /v1/sessions/{id}/fork) keeps its home exit")
		}
		return store.Checkpoint{}, refuse("a session with proxy or navigation settings cannot be checkpointed yet")
	}
	s.mu.Lock()
	l := s.live[id]
	busy := l == nil || l.sandbox == "" || l.checkpointing || l.release
	if !busy {
		l.checkpointing = true
	}
	s.mu.Unlock()
	if busy {
		return store.Checkpoint{}, ErrCheckpointBusy
	}
	// The snapshot and its record run to their end even when the client
	// goes away: Modal may already have ended the sandbox, and a snapshot
	// with no record could be neither forked nor found.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkpointTimeout)
	defer cancel()
	// The snapshot copies the agent, held requests and their timers
	// included, and a fork would release them again: seal first, so the
	// snapshot holds no pending action and no approval still on its way.
	// A live checkpoint's source keeps running, so its seal never rejects
	// what is pending: the checkpoint is refused instead (sealIfIdle), and
	// the seal only refuses new holds while the snapshot is written.
	safe := r.Observe.SafeActions != nil
	lc, live := s.liveCheckpointer()
	unseal := func() {
		if !safe {
			return
		}
		c, stop := context.WithTimeout(bg, 5*time.Second)
		defer stop()
		if err := s.sealHolds(c, r, false, ""); err != nil {
			s.logger.Warn("safe-action holds stay sealed after a failed checkpoint", "session_id", id)
		}
	}
	if safe {
		c, stop := context.WithTimeout(bg, 10*time.Second)
		var err error
		if live {
			err = s.sealIfIdle(c, r)
		} else {
			err = s.sealHolds(c, r, true, "checkpoint")
		}
		stop()
		if err != nil {
			unseal()
			s.mu.Lock()
			l.checkpointing = false
			signal(l)
			s.mu.Unlock()
			if errors.Is(err, ErrHoldsPending) || errors.Is(err, runtime.ErrUnsupported) {
				return store.Checkpoint{}, err
			}
			return store.Checkpoint{}, fmt.Errorf("%w: its safe-action holds could not be closed first", ErrCheckpointBusy)
		}
	}
	snap, err := cp.Checkpoint(bg, l.sandbox)
	if err != nil {
		unseal()
		s.mu.Lock()
		l.checkpointing, l.inspect = false, true
		signal(l)
		s.mu.Unlock()
		return store.Checkpoint{}, fmt.Errorf("checkpoint: %w", err)
	}
	ttl := CheckpointTTL
	if live {
		ttl = lc.SnapshotTTL()
	}
	recorded := snap
	if live {
		recorded = liveSnapshotID(snap, s.replica)
	}
	c := store.Checkpoint{ID: "ckpt_" + uuid.NewString(), ProjectID: project, SessionID: id,
		SnapshotID: recorded, ExpiresAt: time.Now().Add(ttl), Policy: cp.Policy()}
	saved, err := db.AddCheckpoint(bg, c)
	s.mu.Lock()
	if live {
		// The source was only paused for the snapshot and goes on.
		l.checkpointing = false
	} else {
		// The sandbox is gone either way: the session ends as completed.
		l.release, l.endDetail = true, detailCheckpointed
	}
	signal(l)
	s.mu.Unlock()
	if live {
		// The snapshot holds the sealed agent; the source's holds open again.
		unseal()
		if err != nil {
			// Nothing can fork a snapshot with no record.
			if derr := lc.DeleteSnapshot(bg, snap); derr != nil {
				s.logger.Warn("unrecorded checkpoint snapshot not deleted", "session_id", id, "error", derr.Error())
			}
		}
	}
	if err != nil {
		return store.Checkpoint{}, err
	}
	s.emit(project, "session.checkpointed", map[string]any{"sessionId": id, "checkpointId": saved.ID})
	return saved, nil
}

// DeleteCheckpoint removes a checkpoint so nothing can fork it. Modal has no
// call to delete a memory snapshot: it stays in the Modal workspace until
// Modal's own retention ends it (docs/runtimes/modal.md). A live
// checkpointer's snapshot is deleted with it.
func (s *Service) DeleteCheckpoint(ctx context.Context, project, id string) error {
	if _, ok := s.checkpointer(); !ok {
		return ErrCheckpointsOff
	}
	db := s.checkpoints()
	lc, live := s.liveCheckpointer()
	if !live {
		return db.DeleteCheckpoint(ctx, project, id)
	}
	c, err := db.GetCheckpoint(ctx, project, id)
	if err != nil {
		return err
	}
	if err := db.DeleteCheckpoint(ctx, project, id); err != nil {
		return err
	}
	snap, owner := splitLiveSnapshot(c.SnapshotID)
	if owner != s.replica {
		// Its files are on the replica that took it, whose maintenance
		// deletes them at the end of their TTL.
		return nil
	}
	return lc.DeleteSnapshot(ctx, snap)
}

// liveSnapshotID is a live checkpoint's SnapshotID as recorded: the
// runtime's snapshot and the replica whose host holds its files, which only
// that replica can restore. A replica ID has no ':' (config).
func liveSnapshotID(snap, replica string) string { return snap + ":" + replica }

func splitLiveSnapshot(id string) (snap, replica string) {
	snap, replica, _ = strings.Cut(id, ":")
	return snap, replica
}

// Fork starts n sessions from a checkpoint with the settings in p. It
// returns the sessions that started and, when some did not, the first error.
func (s *Service) Fork(ctx context.Context, project, checkpoint string, n int, p store.CreateParams) ([]store.Session, error) {
	cp, ok := s.checkpointer()
	if !ok {
		return nil, ErrCheckpointsOff
	}
	if n < 1 || n > MaxForks {
		return nil, ErrForkCount
	}
	db := s.checkpoints()
	c, err := db.GetCheckpoint(ctx, project, checkpoint)
	if err != nil {
		return nil, err
	}
	if !time.Now().Before(c.ExpiresAt) {
		return nil, ErrCheckpointExpired
	}
	if c.Policy != cp.Policy() {
		return nil, ErrCheckpointStale
	}
	snapshot := c.SnapshotID
	if _, live := s.liveCheckpointer(); live {
		var owner string
		if snapshot, owner = splitLiveSnapshot(c.SnapshotID); owner != s.replica {
			return nil, ErrCheckpointElsewhere
		}
	}
	if len(p.Egress) > 0 || p.ContextID != "" || p.RecordSession || p.FunctionBridge {
		return nil, refuse("a fork keeps its checkpoint's browser; proxy, navigation, context and recording settings cannot be applied to it")
	}
	create := s.Create
	if s.fork.create != nil {
		create = s.fork.create
	}
	out := make([]store.Session, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			q := p
			q.ID, q.IdempotencyKey = uuid.NewString(), ""
			s.fork.starts.Store(q.ID, forkSource{snapshot: snapshot, source: c.SessionID})
			defer s.fork.starts.Delete(q.ID)
			out[i], errs[i] = create(ctx, q)
			// Only a fork that started is listed under its checkpoint.
			if errs[i] == nil {
				if err := db.AddFork(context.WithoutCancel(ctx), c.ID, out[i].ID); err != nil {
					s.logger.Warn("fork not recorded against its checkpoint", "session_id", out[i].ID, "error", err.Error())
				}
			}
		})
	}
	wg.Wait()
	started := out[:0]
	var first error
	for i := range out {
		if errs[i] == nil {
			started = append(started, out[i])
		} else if first == nil {
			first = errs[i]
		}
	}
	if len(started) == 0 {
		return nil, first
	}
	return started, first
}

// restore is a fork's start: a new sandbox from the snapshot, then the
// agent is given the new session's identity.
func (s *Service) restore(ctx context.Context, r store.Session, l runtime.Launch, f forkSource) (runtime.Instance, error) {
	cp, ok := s.checkpointer()
	if !ok {
		return runtime.Instance{}, ErrCheckpointsOff
	}
	i, err := cp.Restore(ctx, f.snapshot, r.ID)
	if err != nil {
		return i, err
	}
	req := contract.RebindRequest{SessionID: r.ID, Token: l.Token}
	if eg := l.Config.Egress; eg != nil {
		req.UsageURL, req.ViolationsURL = eg.UsageURL, eg.ViolationsURL
	}
	if sc := l.Config.SelfConnect; sc != nil {
		req.SelfConnectSHA256 = sc.SigningKeySHA256
	}
	// The restored agent still enforces its source's safe-action policy.
	// The fork's (the source's own with the project's current minimum)
	// replaces it, or the agent refuses the rebind and the fork fails.
	req.SafeActions = l.Config.SafeActions
	body, err := json.Marshal(req)
	if err != nil {
		return i, err
	}
	// The restored agent answers to its source's token. Its tunnel can take
	// a few seconds to pass requests, so the rebind retries until the start
	// deadline; a lost reply is recognised by the new token working.
	// last keeps the agent's newest answer: an attempt that the deadline
	// cut off says less than the refusal before it.
	var last error
	for {
		err := s.rebind(ctx, i.AgentURL, s.signer.AgentToken(f.source), body)
		if err == nil {
			return i, nil
		}
		if errors.Is(err, runtime.ErrUnsupported) {
			// The agent cannot enforce the fork's settings; asking again
			// gets the same answer.
			return i, err
		}
		if last == nil || ctx.Err() == nil {
			last = err
		}
		if s.agent(ctx, r.ID, i.AgentURL, contract.AgentPathHealth, nil) == nil {
			return i, nil
		}
		select {
		case <-ctx.Done():
			return i, fmt.Errorf("fork rebind: %w (last attempt: %w)", ctx.Err(), last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Service) rebind(ctx context.Context, agent, token string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, agent+contract.AgentPathRebind, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req) // #nosec G704 -- address recorded from the runtime, redirects disabled.
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusConflict:
		// The agent is up, answers to the source's token and refuses the
		// fork's settings (RebindRequest.SafeActions): final.
		var v struct{ Message string }
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if json.Unmarshal(raw, &v) != nil || v.Message == "" {
			v.Message = "the restored browser cannot enforce the fork's settings"
		}
		return refuse("a fork of this checkpoint cannot start: " + v.Message)
	}
	return fmt.Errorf("agent refused the rebind: HTTP %d", resp.StatusCode)
}

// Refusal is a create the runtime refused because it cannot enforce one of
// the session's settings. It is ErrStart and runtime.ErrUnsupported.
type Refusal struct{ Err error }

func (r Refusal) Error() string   { return r.Err.Error() }
func (r Refusal) Unwrap() []error { return []error{ErrStart, r.Err} }

// refusal is a refused create's reason as its session row keeps it, so
// every replica, and every replay of the create, gives the same answer.
type refusal string

func (r refusal) Error() string { return string(r) }
func (r refusal) Unwrap() error { return runtime.ErrUnsupported }
