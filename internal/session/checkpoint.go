package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Experimental checkpoint/fork. A checkpoint is a memory snapshot of a
// running session's sandbox (Modal only, OPENBASE_MODAL_SNAPSHOTS). Taking
// one ends the session: Modal terminates a sandbox it snapshots. Forks are
// new sessions whose sandboxes are restored from the snapshot, with the
// browser's memory, tabs, cookies and storage as they were.
var (
	// ErrCheckpointsOff means the server does not offer checkpoints.
	ErrCheckpointsOff = errors.New("checkpoints are not enabled on this server (Modal runtime with OPENBASE_MODAL_SNAPSHOTS=true)")
	// ErrCheckpointExpired means the memory snapshot is past Modal's retention.
	ErrCheckpointExpired = errors.New("the checkpoint's memory snapshot has expired")
	// ErrForkCount is a fork count outside 1 to MaxForks.
	ErrForkCount = fmt.Errorf("count must be 1 to %d", MaxForks)
	// ErrCheckpointBusy means the session is being checkpointed, released or
	// is run by another replica.
	ErrCheckpointBusy = errors.New("the session cannot be checkpointed right now")
)

const (
	// CheckpointTTL is how long Modal keeps a memory snapshot.
	CheckpointTTL = 7 * 24 * time.Hour
	// PersistTTL is how long the checkpoint's filesystem snapshot is kept.
	PersistTTL = 30 * 24 * time.Hour
	// MaxForks bounds one fork request; project concurrency still applies.
	MaxForks = 50
)

// forkSource is what a fork's start needs: the snapshot and the token the
// restored agent still answers to.
type forkSource struct {
	snapshot, source string
}

// forkState holds starts in flight; it lives beside the Service's fields so
// the zero Service works.
type forkState struct {
	starts  sync.Map // session ID to forkSource
	refused sync.Map // session ID to the runtime's refusal of its settings
}

func (s *Service) checkpointer() (runtime.Checkpointer, bool) {
	cp, ok := s.rt.(runtime.Checkpointer)
	return cp, ok && s.cfg.Runtime == config.RuntimeModal && s.cfg.Modal.Snapshots
}

// CheckpointsEnabled reports whether the experimental endpoints work here.
func (s *Service) CheckpointsEnabled() bool {
	_, ok := s.checkpointer()
	return ok
}

func refuse(why string) error { return fmt.Errorf("%w: %s", runtime.ErrUnsupported, why) }

// Checkpoint snapshots a running session this replica runs and ends it.
func (s *Service) Checkpoint(ctx context.Context, project, id string) (store.Checkpoint, error) {
	cp, ok := s.checkpointer()
	if !ok {
		return store.Checkpoint{}, ErrCheckpointsOff
	}
	r, err := s.db.Get(ctx, project, id)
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
	resume := func() {
		s.mu.Lock()
		l.checkpointing, l.inspect = false, true
		signal(l)
		s.mu.Unlock()
	}
	c := store.Checkpoint{ID: "ckpt_" + uuid.NewString(), ProjectID: project, SessionID: id}
	// The filesystem copy first: it keeps the profile on disk for 30 days
	// and leaves the sandbox running. It is best effort.
	if im, err := cp.Persist(ctx, l.sandbox, PersistTTL); err == nil {
		until := time.Now().Add(PersistTTL)
		c.ImageID, c.ImageExpiresAt = im, &until
	} else {
		s.logger.Warn("checkpoint filesystem snapshot failed; memory snapshot only", "session_id", id, "error", err.Error())
	}
	snap, err := cp.Checkpoint(ctx, l.sandbox)
	if err != nil {
		resume()
		return store.Checkpoint{}, fmt.Errorf("checkpoint: %w", err)
	}
	c.SnapshotID, c.ExpiresAt = snap, time.Now().Add(CheckpointTTL)
	saved, err := s.db.AddCheckpoint(context.WithoutCancel(ctx), c)
	// The sandbox is gone either way: the session ends as completed.
	s.mu.Lock()
	l.release, l.endDetail = true, "checkpointed"
	signal(l)
	s.mu.Unlock()
	if err != nil {
		return store.Checkpoint{}, err
	}
	s.emit(project, "session.checkpointed", map[string]any{"sessionId": id, "checkpointId": saved.ID})
	return saved, nil
}

// Fork starts n sessions from a checkpoint with the settings in p. It
// returns the sessions that started and, when some did not, the first error.
func (s *Service) Fork(ctx context.Context, project, checkpoint string, n int, p store.CreateParams) ([]store.Session, error) {
	if _, ok := s.checkpointer(); !ok {
		return nil, ErrCheckpointsOff
	}
	if n < 1 || n > MaxForks {
		return nil, ErrForkCount
	}
	c, err := s.db.GetCheckpoint(ctx, project, checkpoint)
	if err != nil {
		return nil, err
	}
	if !time.Now().Before(c.ExpiresAt) {
		return nil, ErrCheckpointExpired
	}
	if len(p.Egress) > 0 || p.ContextID != "" || p.RecordSession || p.FunctionBridge {
		return nil, refuse("a fork keeps its checkpoint's browser; proxy, navigation, context and recording settings cannot be applied to it")
	}
	out := make([]store.Session, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			q := p
			q.ID, q.IdempotencyKey = uuid.NewString(), ""
			s.fork.starts.Store(q.ID, forkSource{snapshot: c.SnapshotID, source: c.SessionID})
			defer s.fork.starts.Delete(q.ID)
			out[i], errs[i] = s.Create(ctx, q)
			if out[i].ID != "" {
				if err := s.db.AddFork(context.WithoutCancel(ctx), c.ID, out[i].ID); err != nil {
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
	body, err := json.Marshal(req)
	if err != nil {
		return i, err
	}
	// The restored agent answers to its source's token. Its tunnel can take
	// a few seconds to pass requests, so the rebind retries until the start
	// deadline; a lost reply is recognised by the new token working.
	var last error
	for {
		if last = s.rebind(ctx, i.AgentURL, s.signer.AgentToken(f.source), body); last == nil {
			return i, nil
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
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent refused the rebind: HTTP %d", resp.StatusCode)
	}
	return nil
}

// Refusal is a create the runtime refused because it cannot enforce one of
// the session's settings. It is ErrStart and runtime.ErrUnsupported.
type Refusal struct{ Err error }

func (r Refusal) Error() string   { return r.Err.Error() }
func (r Refusal) Unwrap() []error { return []error{ErrStart, r.Err} }
