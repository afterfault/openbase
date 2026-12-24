// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/jackc/pgx/v5"
)

// ErrNotOwner means another control-plane replica owns the live session, so
// this replica must not end it or remove its sandbox.
var ErrNotOwner = errors.New("session is owned by another control-plane replica")

// Channel is the notification channel for cross-replica session signals.
const Channel = "openbase_sessions"

func seconds(d time.Duration) float64 { return d.Seconds() }

// RegisterReplica records a running control-plane process. It reports false
// while another process with the same id holds a fresh heartbeat.
func (s *Store) RegisterReplica(ctx context.Context, id, nonce string, lease time.Duration) (bool, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO control_replicas(id,nonce) VALUES($1,$2)
		ON CONFLICT (id) DO UPDATE SET nonce=$2,started_at=now(),heartbeat_at=now()
		WHERE control_replicas.nonce=$2 OR control_replicas.heartbeat_at < now()-$3*interval '1 second'`, id, nonce, seconds(lease))
	return err == nil && tag.RowsAffected() == 1, err
}

// Heartbeat renews this process's replica row. False means the row was taken
// over or reaped: the replica must stop running sessions it thinks it owns.
func (s *Store) Heartbeat(ctx context.Context, id, nonce string) (bool, error) {
	tag, err := s.db.Exec(ctx, "UPDATE control_replicas SET heartbeat_at=now() WHERE id=$1 AND nonce=$2", id, nonce)
	return err == nil && tag.RowsAffected() == 1, err
}

// RemoveReplica hands this replica's sessions to the others on shutdown.
func (s *Store) RemoveReplica(ctx context.Context, id, nonce string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM control_replicas WHERE id=$1 AND nonce=$2", id, nonce).Scan(&n); err != nil || n == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE sessions SET owner=NULL WHERE owner=$1 AND status IN ('PENDING','RUNNING')", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM session_clients WHERE replica=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM control_replicas WHERE id=$1 AND nonce=$2", id, nonce)
		return err
	})
}

// ReapReplicas deletes long-dead replica rows and the client rows they held.
func (s *Store) ReapReplicas(ctx context.Context, lease time.Duration) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM control_replicas WHERE heartbeat_at < now()-$1*interval '1 second'", seconds(3*lease)); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM session_clients c WHERE NOT EXISTS (SELECT FROM control_replicas r WHERE r.id=c.replica)")
	return err
}

// Replica is a control-plane process as seen in Postgres.
type Replica struct {
	ID        string
	Heartbeat time.Time
	Alive     bool
}

// Replicas lists the registered replicas.
func (s *Store) Replicas(ctx context.Context, lease time.Duration) ([]Replica, error) {
	rows, err := s.db.Query(ctx, "SELECT id,heartbeat_at,heartbeat_at >= now()-$1*interval '1 second' FROM control_replicas ORDER BY id", seconds(lease))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Replica, error) {
		var v Replica
		err := r.Scan(&v.ID, &v.Heartbeat, &v.Alive)
		return v, err
	})
}

// Adopt takes ownership of live sessions with no owner, a dead owner or, when
// reclaimBefore is set, this replica as a stale owner of a session created
// before reclaimBefore. local lists the sessions the replica already runs.
func (s *Store) Adopt(ctx context.Context, me string, lease time.Duration, local []string, reclaimBefore time.Time) ([]Session, error) {
	if local == nil {
		local = []string{}
	}
	var before any // NULL: no reclaim
	if !reclaimBefore.IsZero() {
		before = reclaimBefore
	}
	rows, err := s.db.Query(ctx, `UPDATE sessions SET owner=$1 WHERE id IN (
		SELECT x.id FROM sessions x WHERE x.status IN ('PENDING','RUNNING') AND NOT (x.id = ANY($3))
		AND (x.owner IS NULL OR ($4::timestamptz IS NOT NULL AND x.owner=$1 AND x.created_at < $4) OR (x.owner<>$1 AND NOT EXISTS (
			SELECT FROM control_replicas r WHERE r.id=x.owner AND r.heartbeat_at >= now()-$2*interval '1 second')))
		ORDER BY x.created_at LIMIT 500 FOR UPDATE SKIP LOCKED) RETURNING `+sessionCols, me, seconds(lease), local, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Session, error) { return session(r) })
}

// FinishOwned ends a live session only while owner still owns it.
func (s *Store) FinishOwned(ctx context.Context, id, owner, status string, reason contract.FailureReason, detail string) (Session, error) {
	// A create refused for capacity gives up its idempotency key, as a
	// refusal at admission leaves none: its retry is a new create.
	r, err := s.finishMetered(ctx, `UPDATE sessions SET status=$2,ended_at=now(),updated_at=now(),failure_reason=$3,failure_detail=$4,egress=NULL,release_requested=false,
		idempotency_key=CASE WHEN $3='`+string(contract.FailureCapacity)+`' THEN NULL ELSE idempotency_key END
		WHERE id=$1 AND status NOT IN ('COMPLETED','TIMED_OUT','ERROR') AND coalesce(owner,'')=$5 RETURNING `+sessionCols, id, status, reason, detail, owner)
	if !errors.Is(err, contract.ErrNotFound) {
		return r, err
	}
	var live bool
	if e := s.db.QueryRow(ctx, "SELECT status IN ('PENDING','RUNNING') FROM sessions WHERE id=$1", id).Scan(&live); e == nil && live {
		return r, ErrNotOwner
	}
	return r, err
}

// RequestRelease asks a session's owner to release it.
func (s *Store) RequestRelease(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE sessions SET release_requested=true WHERE id=$1 AND status IN ('PENDING','RUNNING')", id)
	if err == nil {
		err = s.Notify(ctx, "release:"+id)
	}
	return err
}

// ReleaseRequests lists this replica's sessions with a pending release.
func (s *Store) ReleaseRequests(ctx context.Context, me string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT id FROM sessions WHERE owner=$1 AND release_requested AND status IN ('PENDING','RUNNING')", me)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Notify sends a cross-replica signal.
func (s *Store) Notify(ctx context.Context, payload string) error {
	_, err := s.db.Exec(ctx, "SELECT pg_notify($1,$2)", Channel, payload)
	return err
}

// Listen delivers signals on a dedicated connection until ctx ends or the
// connection fails; callers reconnect and resynchronise by polling.
func (s *Store) Listen(ctx context.Context, ready func(), fn func(string)) error {
	c, err := s.db.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := c.Hijack()
	defer conn.Close(context.Background()) //nolint:errcheck // dedicated listener connection
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	ready()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		fn(n.Payload)
	}
}

// AddClient records a client connected through a non-owner replica.
func (s *Store) AddClient(ctx context.Context, sessionID, conn, replica string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO session_clients(session_id,conn_id,replica) SELECT $1,$2,$3
		WHERE EXISTS (SELECT FROM sessions WHERE id=$1) ON CONFLICT DO NOTHING`, sessionID, conn, replica)
	return err
}

// RemoveClient forgets a client recorded with AddClient.
func (s *Store) RemoveClient(ctx context.Context, sessionID, conn string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM session_clients WHERE session_id=$1 AND conn_id=$2", sessionID, conn)
	return err
}

// RemoteClients counts clients of the sessions held through live replicas.
func (s *Store) RemoteClients(ctx context.Context, ids []string, lease time.Duration) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT c.session_id,count(*) FROM session_clients c JOIN control_replicas r ON r.id=c.replica
		AND r.heartbeat_at >= now()-$2*interval '1 second' WHERE c.session_id = ANY($1) GROUP BY c.session_id`, ids, seconds(lease))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Lease acquires or renews a named lease for holder.
func (s *Store) Lease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO leader_leases(name,holder,expires_at) VALUES($1,$2,now()+$3*interval '1 second')
		ON CONFLICT (name) DO UPDATE SET holder=$2,expires_at=now()+$3*interval '1 second'
		WHERE leader_leases.holder=$2 OR leader_leases.expires_at < now()`, name, holder, seconds(ttl))
	return err == nil && tag.RowsAffected() == 1, err
}

// DropLease gives a lease up early.
func (s *Store) DropLease(ctx context.Context, name, holder string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM leader_leases WHERE name=$1 AND holder=$2", name, holder)
	return err
}

// SetStartPath records how a session's sandbox was obtained.
func (s *Store) SetStartPath(ctx context.Context, id, path string) error {
	_, err := s.db.Exec(ctx, "UPDATE sessions SET start_path=$2 WHERE id=$1", id, path)
	return err
}

// CountLive counts PENDING and RUNNING sessions in the installation.
func (s *Store) CountLive(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE status IN ('PENDING','RUNNING')").Scan(&n)
	return n, err
}
