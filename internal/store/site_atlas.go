// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/contract"
)

// AtlasEntry is one thing the site atlas knows about an origin.
type AtlasEntry struct {
	Origin     string          `json:"origin"`
	Kind       string          `json:"kind"`
	Key        string          `json:"key"`
	Data       json.RawMessage `json:"data"`
	Source     string          `json:"source"`
	SessionID  string          `json:"sessionId,omitempty"`
	Confidence float64         `json:"confidence"`
	Hits       int             `json:"hits"`
	Misses     int             `json:"misses"`
	FirstSeen  time.Time       `json:"firstSeen"`
	VerifiedAt time.Time       `json:"verifiedAt"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	// Shared is true for an entry another project of the same owner learned
	// and shares.
	Shared bool `json:"shared"`
}

// AtlasWrite is a new observation of an entry.
type AtlasWrite struct {
	Origin, Kind, Key string
	Data              any
	Source            string
	SessionID         string
	// Confidence is the floor for the entry after this write: a new entry
	// starts at it, a known one rises towards 0.95 by a third of the gap
	// each time it is seen again and never drops below it.
	Confidence float64
}

// Size bounds of the atlas.
const (
	maxAtlasPerKind = 100      // entries per project, origin and kind; least recently verified go first
	maxAtlasData    = 40 << 10 // bytes of data per entry
)

// RecordAtlas adds or re-verifies an entry.
func (s *Store) RecordAtlas(ctx context.Context, project string, w AtlasWrite) error {
	if !atlas.ValidKind(w.Kind) || w.Origin == "" || w.Key == "" || len(w.Key) > 300 {
		return errors.New("store: bad atlas entry")
	}
	data, err := json.Marshal(w.Data)
	if err != nil {
		return err
	}
	if len(data) > maxAtlasData {
		return errors.New("store: atlas entry too large")
	}
	conf := min(max(w.Confidence, 0.05), 1)
	ttl := atlas.TTL(w.Kind)
	_, err = s.db.Exec(ctx, `INSERT INTO site_atlas (project_id,origin,kind,key,data,source,session_id,confidence,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,now()+$9::bigint*interval '1 millisecond')
		ON CONFLICT (project_id,origin,kind,key) DO UPDATE SET
			data=EXCLUDED.data, hits=site_atlas.hits+1, verified_at=now(), expires_at=EXCLUDED.expires_at,
			session_id=EXCLUDED.session_id,
			source=CASE WHEN `+rank("EXCLUDED.source")+` >= `+rank("site_atlas.source")+` THEN EXCLUDED.source ELSE site_atlas.source END,
			confidence=GREATEST(EXCLUDED.confidence, LEAST(0.95, site_atlas.confidence + (1-site_atlas.confidence)/3))`,
		project, w.Origin, w.Kind, w.Key, data, w.Source, w.SessionID, conf, ttl.Milliseconds())
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `DELETE FROM site_atlas WHERE project_id=$1 AND origin=$2 AND kind=$3 AND key IN
		(SELECT key FROM site_atlas WHERE project_id=$1 AND origin=$2 AND kind=$3 ORDER BY verified_at DESC OFFSET $4)`,
		project, w.Origin, w.Kind, maxAtlasPerKind)
	return err
}

func rank(col string) string {
	return "(CASE " + col + " WHEN 'registered' THEN 3 WHEN 'used' THEN 2 ELSE 1 END)"
}

// MissAtlas records that an entry was looked for where it was learned and
// was not there: its confidence halves, and below 0.2 it is deleted.
func (s *Store) MissAtlas(ctx context.Context, project, origin, kind, key string) error {
	_, err := s.db.Exec(ctx, `UPDATE site_atlas SET misses=misses+1, confidence=confidence/2
		WHERE project_id=$1 AND origin=$2 AND kind=$3 AND key=$4`, project, origin, kind, key)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `DELETE FROM site_atlas WHERE project_id=$1 AND origin=$2 AND kind=$3 AND key=$4 AND confidence<0.2`,
		project, origin, kind, key)
	return err
}

const atlasCols = "a.origin,a.kind,a.key,a.data,a.source,a.session_id,a.confidence,a.hits,a.misses,a.first_seen,a.verified_at,a.expires_at"

func scanAtlas(rows pgx.Rows, me string) ([]AtlasEntry, error) {
	defer rows.Close()
	var out []AtlasEntry
	for rows.Next() {
		var e AtlasEntry
		var project string
		var conf float32
		if err := rows.Scan(&e.Origin, &e.Kind, &e.Key, &e.Data, &e.Source, &e.SessionID, &conf, &e.Hits, &e.Misses,
			&e.FirstSeen, &e.VerifiedAt, &e.ExpiresAt, &project); err != nil {
			return nil, err
		}
		e.Confidence = float64(conf)
		if project != me {
			e.Shared, e.SessionID = true, ""
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SiteAtlas lists the unexpired entries for an origin: the project's own,
// and, when the project is in a share group, those of the other projects in
// the group that the project does not have itself. kind "" lists every
// kind. Own entries come first, then by kind and confidence.
func (s *Store) SiteAtlas(ctx context.Context, project, origin, kind string) ([]AtlasEntry, error) {
	rows, err := s.db.Query(ctx, `SELECT `+atlasCols+`,a.project_id FROM site_atlas a
		WHERE a.origin=$2 AND a.expires_at>now() AND ($3='' OR a.kind=$3) AND (a.project_id=$1 OR a.project_id IN (
			SELECT o.project_id FROM site_atlas_sharing o JOIN site_atlas_sharing me
				ON me.project_id=$1 AND me.share_group<>'' AND o.share_group=me.share_group AND o.project_id<>$1))
		ORDER BY (a.project_id=$1) DESC, a.kind, a.confidence DESC, a.hits DESC LIMIT 1000`, project, origin, kind)
	if err != nil {
		return nil, err
	}
	all, err := scanAtlas(rows, project)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := all[:0]
	for _, e := range all {
		k := e.Kind + "\x00" + e.Key
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	return out, nil
}

// AtlasEntryFor reads one of the project's own entries, expired or not.
func (s *Store) AtlasEntryFor(ctx context.Context, project, origin, kind, key string) (AtlasEntry, error) {
	rows, err := s.db.Query(ctx, `SELECT `+atlasCols+`,a.project_id FROM site_atlas a
		WHERE a.project_id=$1 AND a.origin=$2 AND a.kind=$3 AND a.key=$4`, project, origin, kind, key)
	if err != nil {
		return AtlasEntry{}, err
	}
	list, err := scanAtlas(rows, project)
	if err != nil {
		return AtlasEntry{}, err
	}
	if len(list) == 0 {
		return AtlasEntry{}, contract.ErrNotFound
	}
	return list[0], nil
}

// AtlasOrigin is an origin the atlas knows, with its entry counts by kind.
type AtlasOrigin struct {
	Origin     string         `json:"origin"`
	Entries    map[string]int `json:"entries"`
	VerifiedAt time.Time      `json:"verifiedAt"`
}

// AtlasOrigins lists the origins the project's own atlas knows, most
// recently verified first, at most 500.
func (s *Store) AtlasOrigins(ctx context.Context, project string) ([]AtlasOrigin, error) {
	rows, err := s.db.Query(ctx, `SELECT origin,kind,count(*),max(verified_at) FROM site_atlas
		WHERE project_id=$1 AND expires_at>now() GROUP BY origin,kind`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[string]*AtlasOrigin{}
	var order []*AtlasOrigin
	for rows.Next() {
		var origin, kind string
		var n int
		var at time.Time
		if err := rows.Scan(&origin, &kind, &n, &at); err != nil {
			return nil, err
		}
		o := by[origin]
		if o == nil {
			o = &AtlasOrigin{Origin: origin, Entries: map[string]int{}}
			by[origin] = o
			order = append(order, o)
		}
		o.Entries[kind] = n
		if at.After(o.VerifiedAt) {
			o.VerifiedAt = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]AtlasOrigin, 0, len(order))
	for _, o := range order {
		out = append(out, *o)
	}
	sortOrigins(out)
	if len(out) > 500 {
		out = out[:500]
	}
	return out, nil
}

func sortOrigins(list []AtlasOrigin) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].VerifiedAt.After(list[j-1].VerifiedAt); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// ForgetAtlas deletes the project's entries for an origin; kind and key
// narrow it when set. It returns how many went.
func (s *Store) ForgetAtlas(ctx context.Context, project, origin, kind, key string) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM site_atlas WHERE project_id=$1 AND origin=$2 AND ($3='' OR kind=$3) AND ($4='' OR key=$4)`,
		project, origin, kind, key)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// SiteAtlasShareGroup reads a project's atlas share group; "" is none.
func (s *Store) SiteAtlasShareGroup(ctx context.Context, project string) (string, error) {
	var group string
	err := s.db.QueryRow(ctx, "SELECT share_group FROM site_atlas_sharing WHERE project_id=$1", project).Scan(&group)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return group, err
}

// SetSiteAtlasShareGroup puts a project in an atlas share group, or in none
// with "".
func (s *Store) SetSiteAtlasShareGroup(ctx context.Context, project, group string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO site_atlas_sharing (project_id,share_group) VALUES ($1,$2)
		ON CONFLICT (project_id) DO UPDATE SET share_group=EXCLUDED.share_group, updated_at=now()`, project, group)
	return err
}

// ExpireSiteAtlas deletes entries past their expiry, and with retention set,
// entries not verified within it. It returns how many went.
func (s *Store) ExpireSiteAtlas(ctx context.Context, retention time.Duration) (int64, error) {
	ms := int64(0)
	if retention > 0 {
		ms = retention.Milliseconds()
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM site_atlas WHERE expires_at<now() OR ($1::bigint>0 AND verified_at<now()-$1::bigint*interval '1 millisecond')`, ms)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ErrOlderSkill refuses a skill registration older than the one kept.
var ErrOlderSkill = errors.New("a newer version of this skill is registered")

// SiteSkill is a compiled micro-skill registration (atlas.Skill).
type SiteSkill = atlas.Skill

// RegisterSiteSkill records a compiled skill for an origin, after
// atlas.CheckSkill. A lower version than the one kept is refused with
// ErrOlderSkill; the same version re-verifies it.
func (s *Store) RegisterSiteSkill(ctx context.Context, project, origin string, sk SiteSkill, session string) error {
	if err := atlas.CheckSkill(origin, sk); err != nil {
		return err
	}
	if old, err := s.AtlasEntryFor(ctx, project, origin, atlas.KindSkill, sk.Name); err == nil {
		var o atlas.Skill
		if json.Unmarshal(old.Data, &o) == nil && o.Version > sk.Version {
			return ErrOlderSkill
		}
	} else if !errors.Is(err, contract.ErrNotFound) {
		return err
	}
	return s.RecordAtlas(ctx, project, AtlasWrite{Origin: origin, Kind: atlas.KindSkill, Key: sk.Name, Data: sk,
		Source: atlas.SourceRegistered, SessionID: session, Confidence: 0.9})
}

// VerifySiteSkill records the outcome of running a registered skill: a run
// that worked re-verifies it at 0.95 confidence, one that failed counts as a
// miss.
func (s *Store) VerifySiteSkill(ctx context.Context, project, origin, name string, ok bool) error {
	if !ok {
		if _, err := s.AtlasEntryFor(ctx, project, origin, atlas.KindSkill, name); err != nil {
			return err
		}
		return s.MissAtlas(ctx, project, origin, atlas.KindSkill, name)
	}
	tag, err := s.db.Exec(ctx, `UPDATE site_atlas SET confidence=GREATEST(confidence,0.95), hits=hits+1, verified_at=now(),
		expires_at=now()+$5::bigint*interval '1 millisecond' WHERE project_id=$1 AND origin=$2 AND kind=$3 AND key=$4`,
		project, origin, atlas.KindSkill, name, atlas.TTL(atlas.KindSkill).Milliseconds())
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}
