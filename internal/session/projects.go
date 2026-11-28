// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// ErrProjectEnding means a project deletion could not finish yet: its
// sessions or sandboxes did not end in time, or some of its files could not
// be removed. The deletion stays started and a repeat call resumes it.
var ErrProjectEnding = errors.New("the project's deletion has not finished (its sessions are still ending or its files could not all be removed); repeat the call to resume it")

// projectEndWait bounds how long a deletion waits for its sessions to end.
var projectEndWait = time.Minute

// sandboxWait bounds how long a deletion waits for the replicas that owned
// its sessions to remove their sandboxes before it removes them itself.
var sandboxWait = 30 * time.Second

// OnProjectDelete sets what a project deletion calls, after it has failed the
// project's function builds and invocations, to remove their job containers.
func (s *Service) OnProjectDelete(fn func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepJobs = fn
}

// DeleteProject deletes a project and everything it owns: sessions and their
// recordings, logs, downloads, stats and crash reports, contexts, extensions,
// resource maps, checkpoints, functions, secrets, webhooks and API keys. Its
// keys are revoked and nothing new can be added to it before anything else.
// Live sessions refuse the deletion with store.ErrProjectBusy unless force is
// set; then the project's function work is stopped and its sessions are
// released, on whichever replica owns them, and their sandboxes removed. The
// deletion runs to the end even if the caller goes away (stopping the server
// interrupts it); a repeat call resumes an unfinished deletion and succeeds
// once it is done. by names who asked, for the audit log, where every
// deletion, refusal and resumption is recorded.
func (s *Service) DeleteProject(ctx context.Context, id string, force bool, by string) (store.ProjectDeletion, error) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	d, live, err := s.db.BeginProjectDeletion(ctx, id, force)
	if errors.Is(err, store.ErrProjectBusy) || errors.Is(err, store.ErrDefaultProject) {
		s.logger.Warn("audit: project deletion refused", "project", id, "by", by, "forced", force, "reason", err.Error())
	}
	if err != nil || d.FinishedAt != nil {
		return d, err
	}
	event := "audit: project deletion started"
	if d.Resumed {
		event = "audit: project deletion resumed"
	}
	s.logger.Info(event, "project", id, "name", d.Name, "by", by, "forced", d.Forced, "liveSessions", len(live))
	if err := s.stopFunctions(ctx, id); err != nil {
		s.logger.Warn("project deletion: function work not stopped", "project", id, "error", err)
		return d, ErrProjectEnding
	}
	if err := s.endAll(ctx, id, live); err != nil {
		s.logger.Warn("project deletion: sessions did not end", "project", id, "error", err)
		return d, ErrProjectEnding
	}
	if err := s.awaitSandboxes(ctx, id); err != nil {
		s.logger.Warn("project deletion: sandboxes not removed", "project", id, "error", err)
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
			s.logger.Warn("project deletion: blob not removed; a repeat call removes it", "project", id, "error", err)
			return d, ErrProjectEnding
		}
	}
	if d, err = s.db.FinishProjectDeletion(ctx, id); err != nil {
		return d, err
	}
	s.logger.Info("audit: project deleted", "project", id, "name", d.Name, "by", by, "forced", d.Forced,
		"liveSessions", d.LiveSessions, "rows", d.RemovedRows, "blobs", len(blobs))
	return d, nil
}

// stopFunctions fails the project's unfinished function builds and
// invocations, so no lease keeps their job containers, then removes those
// containers rather than leaving them to the next reap.
func (s *Service) stopFunctions(ctx context.Context, id string) error {
	n, err := s.db.EndProjectFunctionWork(ctx, id)
	if err != nil || n == 0 {
		return err
	}
	s.mu.Lock()
	sweep := s.sweepJobs
	s.mu.Unlock()
	if sweep == nil {
		return nil
	}
	return sweep(ctx)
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

// awaitSandboxes waits until no sandbox of the project's sessions is left. A
// session released on another replica ends before that replica has removed
// its sandbox; one still there after sandboxWait is removed here. Once the
// session rows are purged no sweep would remove it (on Modal a sandbox whose
// session is unknown is never this control plane's), so a sandbox that cannot
// be removed fails the deletion and a repeat call tries again.
func (s *Service) awaitSandboxes(ctx context.Context, project string) error {
	deadline := time.Now().Add(sandboxWait)
	for {
		list, err := s.rt.List(ctx)
		if err != nil {
			return err
		}
		var ids []string
		for _, i := range list {
			if i.Pool == "" && i.SessionID != "" {
				ids = append(ids, i.SessionID)
			}
		}
		left := map[string]bool{}
		if len(ids) > 0 {
			own, err := s.db.ProjectSessions(ctx, project, ids)
			if err != nil {
				return err
			}
			for _, id := range own {
				left[id] = true
			}
		}
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			var errs []error
			for _, i := range list {
				if i.Pool == "" && left[i.SessionID] {
					errs = append(errs, s.rt.Remove(ctx, i.ID))
				}
			}
			return errors.Join(errs...)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
