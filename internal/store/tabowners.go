// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// OwnerHuman is the owner of a tab a person works in. Agents and CDP
// clients own tabs as "agent:" followed by their client label.
const OwnerHuman = "human"

// TabOwner is who may drive one tab of a session. A tab with no row is
// unowned: anyone holding the session may drive it, as before ownership.
type TabOwner struct {
	PageID  string    `json:"pageId"`
	Owner   string    `json:"owner"`
	Private bool      `json:"private,omitempty"`
	By      string    `json:"by,omitempty"`
	Since   time.Time `json:"since"`
}

// TabOwnerChange is one audited change of a tab's owner. Owner "" is a
// release.
type TabOwnerChange struct {
	ID       int64     `json:"id"`
	PageID   string    `json:"pageId"`
	Previous string    `json:"previous"`
	Owner    string    `json:"owner"`
	Private  bool      `json:"private,omitempty"`
	By       string    `json:"by,omitempty"`
	Via      string    `json:"via"`
	Forced   bool      `json:"forced,omitempty"`
	At       time.Time `json:"at"`
}

// TabTransfer asks to give a tab to Owner ("" releases it). Expect, when
// set, is the owner the caller believes the tab has ("" for unowned): the
// transfer is refused with ErrTabOwnerChanged when it has another, so two
// callers racing for a tab cannot both win.
type TabTransfer struct {
	PageID  string
	Owner   string
	Private bool
	Expect  *string
	By      string
	Via     string
	Forced  bool
}

// ErrTabOwnerChanged is a transfer whose Expect no longer holds.
var ErrTabOwnerChanged = errors.New("the tab's owner changed")

// TabOwners lists a session's owned tabs.
func (s *Store) TabOwners(ctx context.Context, session string) ([]TabOwner, error) {
	rows, err := s.db.Query(ctx, "SELECT page_id,owner,private,by_name,since FROM tab_owners WHERE session_id=$1 ORDER BY since, page_id", session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []TabOwner
	for rows.Next() {
		var o TabOwner
		if err := rows.Scan(&o.PageID, &o.Owner, &o.Private, &o.By, &o.Since); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

// SetTabOwner changes one tab's owner and logs the change, in one
// transaction that holds the session row, so transfers of a session's tabs
// are serialized. allow, when set, sees the current owner (nil for
// unowned) under that lock and can refuse the transfer. It returns the
// owner before and after (nil for unowned) and whether anything changed.
// allow may mark the transfer Forced, which the log records.
func (s *Store) SetTabOwner(ctx context.Context, session string, t *TabTransfer, allow func(cur *TabOwner, t *TabTransfer) error) (prev, cur *TabOwner, changed bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, "SELECT id FROM sessions WHERE id=$1 FOR UPDATE", session).Scan(&id); err != nil {
			return missing(err)
		}
		var o TabOwner
		err := tx.QueryRow(ctx, "SELECT page_id,owner,private,by_name,since FROM tab_owners WHERE session_id=$1 AND page_id=$2", session, t.PageID).
			Scan(&o.PageID, &o.Owner, &o.Private, &o.By, &o.Since)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			prev = nil
		case err != nil:
			return err
		default:
			prev = &o
		}
		if t.Expect != nil {
			have := ""
			if prev != nil {
				have = prev.Owner
			}
			if have != *t.Expect {
				cur = prev
				return ErrTabOwnerChanged
			}
		}
		if allow != nil {
			if err := allow(prev, t); err != nil {
				cur = prev
				return err
			}
		}
		if t.Owner == "" {
			if prev == nil {
				return nil
			}
			if _, err := tx.Exec(ctx, "DELETE FROM tab_owners WHERE session_id=$1 AND page_id=$2", session, t.PageID); err != nil {
				return err
			}
			cur = nil
		} else {
			if prev != nil && prev.Owner == t.Owner && prev.Private == t.Private {
				cur = prev
				return nil
			}
			var n TabOwner
			err := tx.QueryRow(ctx, `INSERT INTO tab_owners(session_id,page_id,owner,private,by_name) VALUES($1,$2,$3,$4,$5)
				ON CONFLICT (session_id,page_id) DO UPDATE SET owner=excluded.owner, private=excluded.private, by_name=excluded.by_name, since=now()
				RETURNING page_id,owner,private,by_name,since`, session, t.PageID, t.Owner, t.Private, t.By).
				Scan(&n.PageID, &n.Owner, &n.Private, &n.By, &n.Since)
			if err != nil {
				return err
			}
			cur = &n
		}
		previous := ""
		if prev != nil {
			previous = prev.Owner
		}
		changed = true
		_, err = tx.Exec(ctx, `INSERT INTO tab_owner_log(session_id,page_id,previous,owner,private,by_name,via,forced)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, session, t.PageID, previous, t.Owner, t.Private, t.By, t.Via, t.Forced)
		return err
	})
	return prev, cur, changed, err
}

// PruneTabOwners releases the owned tabs of a session that are no longer
// open, logging each with via "closed", and returns what it released. seen
// is the owners as read before the list of open tabs (live) was taken: only
// a row of seen whose tab is not in live, and that has not changed since
// it was read, is released. A tab opened and claimed after seen was read
// is not in live yet, and keeps its owner. It holds the session row, as
// SetTabOwner does. A closed tab never comes back under the same id, so a
// reopened page starts unowned.
func (s *Store) PruneTabOwners(ctx context.Context, session string, seen []TabOwner, live []string) ([]TabOwner, error) {
	var pages []string
	var since []time.Time
	for _, o := range seen {
		if !slices.Contains(live, o.PageID) {
			pages, since = append(pages, o.PageID), append(since, o.Since)
		}
	}
	if len(pages) == 0 {
		return nil, nil
	}
	var gone []TabOwner
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, "SELECT id FROM sessions WHERE id=$1 FOR UPDATE", session).Scan(&id); err != nil {
			return missing(err)
		}
		rows, err := tx.Query(ctx, `DELETE FROM tab_owners t USING unnest($2::text[], $3::timestamptz[]) AS g(page_id, since)
			WHERE t.session_id=$1 AND t.page_id=g.page_id AND t.since=g.since
			RETURNING t.page_id,t.owner,t.private,t.by_name,t.since`, session, pages, since)
		if err != nil {
			return err
		}
		for rows.Next() {
			var o TabOwner
			if err := rows.Scan(&o.PageID, &o.Owner, &o.Private, &o.By, &o.Since); err != nil {
				rows.Close()
				return err
			}
			gone = append(gone, o)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, o := range gone {
			if _, err := tx.Exec(ctx, `INSERT INTO tab_owner_log(session_id,page_id,previous,owner,via) VALUES($1,$2,$3,'','closed')`,
				session, o.PageID, o.Owner); err != nil {
				return err
			}
		}
		return nil
	})
	slices.SortFunc(gone, func(a, b TabOwner) int { return a.Since.Compare(b.Since) })
	return gone, err
}

// TabOwnerLog returns up to limit of a session's newest ownership changes,
// oldest first.
func (s *Store) TabOwnerLog(ctx context.Context, session string, limit int) ([]TabOwnerChange, error) {
	rows, err := s.db.Query(ctx, `SELECT id,page_id,previous,owner,private,by_name,via,forced,at FROM
		(SELECT * FROM tab_owner_log WHERE session_id=$1 ORDER BY id DESC LIMIT $2) l ORDER BY id`, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []TabOwnerChange
	for rows.Next() {
		var c TabOwnerChange
		if err := rows.Scan(&c.ID, &c.PageID, &c.Previous, &c.Owner, &c.Private, &c.By, &c.Via, &c.Forced, &c.At); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// Annotation is an element a person pointed at in the live view. Data is
// the inspection (docs/tab-ownership.md lists its fields).
type Annotation struct {
	ID        int64           `json:"id"`
	PageID    string          `json:"pageId"`
	By        string          `json:"by,omitempty"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"createdAt"`
}

// AnnotationsKept is how many of a session's newest annotations are kept.
const AnnotationsKept = 200

// AddAnnotation stores an annotation and trims the session's to its newest
// AnnotationsKept.
func (s *Store) AddAnnotation(ctx context.Context, session string, a Annotation) (Annotation, error) {
	err := s.db.QueryRow(ctx, `INSERT INTO tab_annotations(session_id,page_id,by_name,data) VALUES($1,$2,$3,$4) RETURNING id,created_at`,
		session, a.PageID, a.By, a.Data).Scan(&a.ID, &a.CreatedAt)
	if err != nil {
		return a, missing(err)
	}
	_, err = s.db.Exec(ctx, `DELETE FROM tab_annotations WHERE session_id=$1 AND id <= (SELECT id FROM tab_annotations
		WHERE session_id=$1 ORDER BY id DESC OFFSET $2 LIMIT 1)`, session, AnnotationsKept)
	return a, err
}

// LatestAnnotation returns the id of a session's newest annotation, 0 when
// it has none.
func (s *Store) LatestAnnotation(ctx context.Context, session string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, "SELECT coalesce(max(id),0) FROM tab_annotations WHERE session_id=$1", session).Scan(&id)
	return id, err
}

// Annotations returns up to limit of a session's annotations after id,
// oldest first.
func (s *Store) Annotations(ctx context.Context, session string, after int64, limit int) ([]Annotation, error) {
	rows, err := s.db.Query(ctx, `SELECT id,page_id,by_name,data,created_at FROM tab_annotations WHERE session_id=$1 AND id>$2
		ORDER BY id LIMIT $3`, session, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Annotation
	for rows.Next() {
		var a Annotation
		if err := rows.Scan(&a.ID, &a.PageID, &a.By, &a.Data, &a.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}
