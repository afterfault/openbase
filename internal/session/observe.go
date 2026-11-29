// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/afterfault/openbase/internal/store"
)

// observeLaunch turns on the agent's recorder: rrweb when the session records,
// console and network capture always, and the opt-in extras: wire timing, the
// stats timeline and a resource map (recorded, or served from a stored one).
func (s *Service) observeLaunch(r store.Session, cfg *contract.SessionConfig) {
	o := &contract.Observe{Recording: r.RecordSession, WireTiming: r.Observe.WireTiming, Stats: r.Observe.Stats}
	if mode := r.Observe.ResourceMapMode; mode != "" {
		m := &contract.ResourceMap{Mode: mode, MaxBytes: s.cfg.ResourceMapMaxBytes, KeepCredentials: r.Observe.KeepCredentials}
		// Request bodies are matched and recorded by a keyed digest
		// (resmap.ProjectKey), so a map's digests are useless without it.
		if key, err := resmap.ProjectKey(s.cfg.SecretKey, r.ProjectID); err == nil {
			m.BodyKey = hex.EncodeToString(key)
		}
		if r.Observe.ResourceMapID != "" {
			m.ArchiveURL = s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/resource-map"
		}
		o.ResourceMap = m
	}
	cfg.Observe = o
	cfg.Privacy = r.Observe.Privacy
	if sa := r.Observe.SafeActions; sa != nil {
		c := *sa
		cfg.SafeActions = &c
	}
}

// retain removes observability data, downloads and CDP logs of sessions that
// ended more than OPENBASE_RETENTION_DAYS ago.
func (s *Service) retain(ctx context.Context) error {
	if s.cfg.RetentionDays <= 0 {
		return nil
	}
	cutoff := time.Now().Add(-time.Duration(s.cfg.RetentionDays) * 24 * time.Hour)
	blobs, _, err := s.db.Expire(ctx, cutoff, 200)
	// Maps recorded from sessions hold the same data, so they follow the
	// same retention; uploaded maps stay until deleted.
	maps, mapErr := s.db.ExpireResourceMaps(ctx, cutoff, 200)
	for _, id := range append(blobs, maps...) {
		_ = s.blobs.Remove(ctx, id)
	}
	return errors.Join(err, mapErr)
}

// NudgeReplays wakes the replay worker, e.g. after MP4 downloads are requested.
func (s *Service) NudgeReplays() { s.nudgeReplays() }
