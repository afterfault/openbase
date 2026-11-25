package session

import (
	"context"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// observeLaunch turns on the agent's recorder: rrweb when the session records,
// console and network capture always, and the opt-in extras: wire timing, the
// stats timeline and a resource map (recorded, or served from a stored one).
func (s *Service) observeLaunch(r store.Session, cfg *contract.SessionConfig) {
	o := &contract.Observe{Recording: r.RecordSession, WireTiming: r.Observe.WireTiming, Stats: r.Observe.Stats}
	if mode := r.Observe.ResourceMapMode; mode != "" {
		m := &contract.ResourceMap{Mode: mode, MaxBytes: s.cfg.ResourceMapMaxBytes}
		if r.Observe.ResourceMapID != "" {
			m.ArchiveURL = s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/resource-map"
		}
		o.ResourceMap = m
	}
	cfg.Observe = o
}

// retain removes observability data, downloads and CDP logs of sessions that
// ended more than OPENBASE_RETENTION_DAYS ago.
func (s *Service) retain(ctx context.Context) error {
	if s.cfg.RetentionDays <= 0 {
		return nil
	}
	cutoff := time.Now().Add(-time.Duration(s.cfg.RetentionDays) * 24 * time.Hour)
	blobs, _, err := s.db.Expire(ctx, cutoff, 200)
	for _, id := range blobs {
		_ = s.blobs.Remove(ctx, id)
	}
	return err
}

// NudgeReplays wakes the replay worker, e.g. after MP4 downloads are requested.
func (s *Service) NudgeReplays() { s.nudgeReplays() }
