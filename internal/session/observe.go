package session

import (
	"context"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// observeLaunch turns on the agent's recorder: rrweb when the session records,
// console and network capture always.
func (s *Service) observeLaunch(r store.Session, cfg *contract.SessionConfig) {
	cfg.Observe = &contract.Observe{Recording: r.RecordSession}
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
