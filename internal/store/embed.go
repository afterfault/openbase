// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// EventVersion is the version of the activity event envelope.
const EventVersion = 1

// EventsKept is how many of a session's newest activity events are kept for
// viewers that resume a stream.
const EventsKept = 1000

// Event is one entry of a session's activity stream. Seq numbers a
// session's events from 1 without gaps.
type Event struct {
	V         int             `json:"v"`
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	Time      time.Time       `json:"time"`
	SessionID string          `json:"sessionId"`
	Data      json.RawMessage `json:"data"`
}

// AppendEvent adds an event to the session's stream and trims the stream to
// its newest EventsKept events.
func (s *Store) AppendEvent(ctx context.Context, session, typ string, data json.RawMessage) (Event, error) {
	e := Event{V: EventVersion, Type: typ, SessionID: session, Data: data}
	err := s.db.QueryRow(ctx, `WITH n AS (UPDATE sessions SET event_seq=event_seq+1 WHERE id=$1 RETURNING event_seq)
		INSERT INTO session_events(session_id,seq,type,data) SELECT $1,event_seq,$2,$3 FROM n RETURNING seq,at`,
		session, typ, data).Scan(&e.Seq, &e.Time)
	if err != nil {
		return e, missing(err)
	}
	if e.Seq > EventsKept && e.Seq%50 == 0 {
		_, err = s.db.Exec(ctx, "DELETE FROM session_events WHERE session_id=$1 AND seq<=$2", session, e.Seq-EventsKept)
	}
	return e, err
}

// Events returns up to limit of the session's events after seq, oldest
// first.
func (s *Store) Events(ctx context.Context, session string, after int64, limit int) ([]Event, error) {
	rows, err := s.db.Query(ctx, `SELECT seq,at,type,data FROM session_events WHERE session_id=$1 AND seq>$2
		ORDER BY seq LIMIT $3`, session, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Event
	for rows.Next() {
		e := Event{V: EventVersion, SessionID: session}
		if err := rows.Scan(&e.Seq, &e.Time, &e.Type, &e.Data); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

// EventState is what an open activity stream checks about its session.
type EventState struct {
	ProjectID     string
	LinkEpoch     int64
	Status        string
	ExpiresAt     time.Time
	Seq           int64
	FailureReason string
}

// EventState reads the session's link epoch, status, expiry and newest
// event number.
func (s *Store) EventState(ctx context.Context, session string) (EventState, error) {
	var st EventState
	err := s.db.QueryRow(ctx, "SELECT project_id,"+linkEpoch+",status,expires_at,event_seq,failure_reason FROM sessions WHERE id=$1", session).
		Scan(&st.ProjectID, &st.LinkEpoch, &st.Status, &st.ExpiresAt, &st.Seq, &st.FailureReason)
	return st, missing(err)
}

// MarkExpiring reports whether the caller is the first to see the running
// session's current expiry coming, so one session.expiring event is sent
// per expiry time.
func (s *Store) MarkExpiring(ctx context.Context, session string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET expiring_notified=expires_at WHERE id=$1 AND status='RUNNING'
		AND expiring_notified IS DISTINCT FROM expires_at`, session)
	return err == nil && tag.RowsAffected() == 1, err
}

// MarkEnded reports whether the caller is the first to see the session
// ended, so one session.ended event is sent.
func (s *Store) MarkEnded(ctx context.Context, session string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET ended_notified=true WHERE id=$1 AND NOT ended_notified
		AND status NOT IN ('PENDING','RUNNING')`, session)
	return err == nil && tag.RowsAffected() == 1, err
}

// Who holds a session's browser.
const (
	HolderAgent = "agent"
	HolderHuman = "human"
)

// Control says who holds a session's browser. A session starts with the
// agent holding it.
type Control struct {
	Holder string     `json:"holder"`
	By     string     `json:"by,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
}

// Control returns who holds the session's browser.
func (s *Store) Control(ctx context.Context, session string) (Control, error) {
	c := Control{Holder: HolderAgent}
	var since time.Time
	err := s.db.QueryRow(ctx, "SELECT holder,by_name,since FROM session_control WHERE session_id=$1", session).Scan(&c.Holder, &c.By, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.Since = &since
	return c, nil
}

// SetControl hands the session's browser to holder. changed is false when
// holder already had it.
func (s *Store) SetControl(ctx context.Context, session, holder, by string) (prev, cur Control, changed bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		prev, cur, changed = Control{Holder: HolderAgent}, Control{}, false
		var since time.Time
		err := tx.QueryRow(ctx, "SELECT holder,by_name,since FROM session_control WHERE session_id=$1 FOR UPDATE", session).Scan(&prev.Holder, &prev.By, &since)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// The row is created on the first change; lock the session so
			// two first changes do not race.
			if _, err := tx.Exec(ctx, "SELECT 1 FROM sessions WHERE id=$1 FOR UPDATE", session); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, "SELECT holder,by_name,since FROM session_control WHERE session_id=$1", session).Scan(&prev.Holder, &prev.By, &since)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				prev.Since = &since
			}
		case err != nil:
			return err
		default:
			prev.Since = &since
		}
		if prev.Holder == holder {
			cur = prev
			return nil
		}
		changed = true
		cur = Control{Holder: holder, By: by}
		var at time.Time
		if err := tx.QueryRow(ctx, `INSERT INTO session_control(session_id,holder,by_name) VALUES($1,$2,$3)
			ON CONFLICT (session_id) DO UPDATE SET holder=$2,by_name=$3,since=now() RETURNING since`, session, holder, by).Scan(&at); err != nil {
			return err
		}
		cur.Since = &at
		return nil
	})
	return prev, cur, changed, err
}

// Connected-account sign-in states.
const (
	ConnectPending   = "pending"
	ConnectSaving    = "saving"
	ConnectConnected = "connected"
	ConnectFailed    = "failed"
	ConnectCancelled = "cancelled"
)

// AccountConnect is one sign-in that saves a person's login into a context.
type AccountConnect struct {
	ID             string    `json:"connectId"`
	ProjectID      string    `json:"-"`
	SessionID      string    `json:"sessionId"`
	ContextID      string    `json:"contextId"`
	HandoffID      string    `json:"-"`
	URL            string    `json:"url"`
	CreatedContext bool      `json:"createdContext"`
	Status         string    `json:"status"`
	Error          string    `json:"error,omitempty"`
	Domains        []string  `json:"domains"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

const connectCols = "id,project_id,session_id,context_id,handoff_id,url,created_context,status,error,domains,created_at,updated_at"

func accountConnect(row pgx.Row) (AccountConnect, error) {
	var c AccountConnect
	err := row.Scan(&c.ID, &c.ProjectID, &c.SessionID, &c.ContextID, &c.HandoffID, &c.URL, &c.CreatedContext, &c.Status, &c.Error, &c.Domains, &c.CreatedAt, &c.UpdatedAt)
	return c, missing(err)
}

// CreateAccountConnect records a sign-in that has started.
func (s *Store) CreateAccountConnect(ctx context.Context, c AccountConnect) (AccountConnect, error) {
	return accountConnect(s.db.QueryRow(ctx, `INSERT INTO account_connects(project_id,session_id,context_id,handoff_id,url,created_context)
		VALUES($1,$2,$3,$4,$5,$6) RETURNING `+connectCols, c.ProjectID, c.SessionID, c.ContextID, c.HandoffID, c.URL, c.CreatedContext))
}

// AccountConnect returns one of the project's sign-ins.
func (s *Store) AccountConnect(ctx context.Context, project, id string) (AccountConnect, error) {
	return accountConnect(s.db.QueryRow(ctx, "SELECT "+connectCols+" FROM account_connects WHERE project_id=$1 AND id=$2", project, id))
}

// AccountConnectBySession returns the sign-in a session was started for.
func (s *Store) AccountConnectBySession(ctx context.Context, session string) (AccountConnect, error) {
	return accountConnect(s.db.QueryRow(ctx, "SELECT "+connectCols+" FROM account_connects WHERE session_id=$1 ORDER BY created_at DESC LIMIT 1", session))
}

// MoveAccountConnect moves a sign-in from one state to another. ok is false
// when it was no longer in from (another caller moved it first). domains
// nil keeps the stored ones.
func (s *Store) MoveAccountConnect(ctx context.Context, id, from, to, errText string, domains []string) (AccountConnect, bool, error) {
	c, err := accountConnect(s.db.QueryRow(ctx, `UPDATE account_connects SET status=$3,error=$4,domains=coalesce($5,domains),updated_at=now()
		WHERE id=$1 AND status=$2 RETURNING `+connectCols, id, from, to, errText, domains))
	if errors.Is(err, contract.ErrNotFound) {
		// Another caller moved it first (or it is gone).
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	return c, true, nil
}

// Account is a context a person signed in to through a connect, as the
// accounts list shows it: never cookie values, only the domains that hold
// sign-in cookies.
type Account struct {
	ContextID   string     `json:"contextId"`
	Name        *string    `json:"name,omitempty"`
	Domains     []string   `json:"domains"`
	ConnectedAt time.Time  `json:"connectedAt"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
	InUse       bool       `json:"inUse"`
}

// Accounts lists the project's connected accounts, most recently connected
// first.
func (s *Store) Accounts(ctx context.Context, project string) ([]Account, error) {
	rows, err := s.db.Query(ctx, `SELECT cx.id,cx.name,a.domains,a.updated_at,
		(SELECT max(x.created_at) FROM sessions x WHERE x.project_id=cx.project_id AND x.context_id=cx.id AND x.id<>a.session_id),
		`+leaseHeldOn("cx.id")+`
		FROM contexts cx JOIN LATERAL (SELECT domains,updated_at,session_id FROM account_connects k
			WHERE k.project_id=cx.project_id AND k.context_id=cx.id AND k.status='connected' ORDER BY updated_at DESC LIMIT 1) a ON true
		WHERE cx.project_id=$1 AND NOT cx.deleted ORDER BY a.updated_at DESC LIMIT 500`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Account{}
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ContextID, &a.Name, &a.Domains, &a.ConnectedAt, &a.LastUsedAt, &a.InUse); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// ForgetAccount removes the sign-in records of a context.
func (s *Store) ForgetAccount(ctx context.Context, project, contextID string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM account_connects WHERE project_id=$1 AND context_id=$2", project, contextID)
	return err
}

// IsAccount reports whether a sign-in connected the project's context.
func (s *Store) IsAccount(ctx context.Context, project, contextID string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM account_connects WHERE project_id=$1 AND context_id=$2 AND status='connected')`, project, contextID).Scan(&ok)
	return ok, err
}

// AccountConnectByID returns a sign-in for a request authorized by a link
// to its session.
func (s *Store) AccountConnectByID(ctx context.Context, id string) (AccountConnect, error) {
	return accountConnect(s.db.QueryRow(ctx, "SELECT "+connectCols+" FROM account_connects WHERE id=$1", id))
}

// ContextSaveState says whether a context holds a saved profile no live
// session is writing, and when it last changed.
func (s *Store) ContextSaveState(ctx context.Context, id string) (updated time.Time, saved, inUse bool, err error) {
	err = s.db.QueryRow(ctx, "SELECT updated_at,blob_id IS NOT NULL,"+leaseHeld+" FROM contexts WHERE id=$1 AND NOT deleted", id).Scan(&updated, &saved, &inUse)
	return updated, saved, inUse, missing(err)
}
