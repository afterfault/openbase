package session

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// ErrProjectEnding means a forced project deletion could not end every
// session in time; the deletion stays started and a retry resumes it.
var ErrProjectEnding = errors.New("the project's sessions are still ending; retry the deletion")

// projectEndWait bounds how long a deletion waits for its sessions to end.
var projectEndWait = time.Minute

// DeleteProject deletes a project and everything it owns: sessions and their
// recordings, logs, downloads, stats and crash reports, contexts, extensions,
// resource maps, checkpoints, functions, secrets, webhooks and API keys. Its
// keys are revoked and admission stops before anything else. Live sessions
// refuse the deletion with store.ErrProjectBusy unless force is set; then
// they are released first, on whichever replica owns them, which ends their
// sandboxes. A repeat call resumes an unfinished deletion and succeeds once
// it is done. Each deletion is kept as an audit record and logged.
func (s *Service) DeleteProject(ctx context.Context, id string, force bool) (store.ProjectDeletion, error) {
	d, live, err := s.db.BeginProjectDeletion(ctx, id, force)
	if err != nil {
		return d, err
	}
	if d.FinishedAt != nil {
		return d, nil
	}
	s.logger.Info("audit: project deletion started", "project", id, "name", d.Name, "forced", d.Forced, "liveSessions", len(live))
	if err := s.endAll(ctx, id, live); err != nil {
		s.logger.Warn("project deletion: sessions did not end", "project", id, "error", err)
		return d, ErrProjectEnding
	}
	blobs, err := s.db.PurgeProject(ctx, id)
	if errors.Is(err, store.ErrProjectBusy) {
		return d, ErrProjectEnding
	}
	if err != nil {
		return d, err
	}
	for _, b := range blobs {
		if err := s.blobs.Remove(ctx, b); err != nil {
			s.logger.Warn("project deletion: blob not removed; a retry removes it", "project", id, "error", err)
			return d, err
		}
	}
	if d, err = s.db.FinishProjectDeletion(ctx, id); err != nil {
		return d, err
	}
	s.logger.Info("audit: project deleted", "project", id, "name", d.Name, "forced", d.Forced,
		"liveSessions", d.LiveSessions, "rows", d.RemovedRows, "blobs", len(blobs))
	return d, nil
}

// endAll releases sessions in parallel and waits for them to end.
func (s *Service) endAll(ctx context.Context, project string, ids []string) error {
	ctx, cancel := context.WithTimeout(ctx, projectEndWait)
	defer cancel()
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Release(ctx, project, id); err != nil {
				errs[i] = err
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
