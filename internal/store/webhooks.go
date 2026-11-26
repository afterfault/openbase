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

// Webhook is a project endpoint subscribed to event types.
type Webhook struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"projectId"`
	Endpoint   string    `json:"endpoint"`
	EventTypes []string  `json:"eventTypes"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	// OpenBase extras: deliveries stop while an endpoint is disabled.
	// Not part of the Browserbase shape; GET /v1/x/webhooks/{id}/deliveries
	// reports them.
	Enabled             bool   `json:"-"`
	ConsecutiveFailures int    `json:"-"`
	DisabledReason      string `json:"disabledReason,omitempty"`

	SealedSecret, SealedPrevious []byte     `json:"-"`
	PreviousUntil, RotatedAt     *time.Time `json:"-"`
}

const webhookCols = "id,project_id,endpoint,event_types,created_at,updated_at,enabled,consecutive_failures,disabled_reason,sealed_secret,sealed_previous,previous_until,rotated_at"

func scanWebhook(row pgx.Row) (Webhook, error) {
	var w Webhook
	err := row.Scan(&w.ID, &w.ProjectID, &w.Endpoint, &w.EventTypes, &w.CreatedAt, &w.UpdatedAt, &w.Enabled, &w.ConsecutiveFailures,
		&w.DisabledReason, &w.SealedSecret, &w.SealedPrevious, &w.PreviousUntil, &w.RotatedAt)
	return w, missing(err)
}

// ErrWebhookLimit means the project already has as many endpoints as allowed.
var ErrWebhookLimit = errors.New("webhook endpoint limit reached")

// ErrStaleClaim means a delivery's claim was lost (it lapsed and another
// sender took the delivery, or the endpoint was disabled), so the attempt's
// outcome was not recorded.
var ErrStaleClaim = errors.New("webhook delivery claim is no longer held")

// CreateWebhook adds an endpoint with its sealed signing secret, unless the
// project already has limit endpoints.
func (s *Store) CreateWebhook(ctx context.Context, project, endpoint string, types []string, sealed []byte, limit int) (Webhook, error) {
	var w Webhook
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT (SELECT count(*) FROM webhooks WHERE project_id=p.id) FROM projects p WHERE p.id=$1 FOR UPDATE", project).Scan(&n); err != nil {
			return missing(err)
		}
		if n >= limit {
			return ErrWebhookLimit
		}
		var err error
		w, err = scanWebhook(tx.QueryRow(ctx, "INSERT INTO webhooks(project_id,endpoint,event_types,sealed_secret) VALUES($1,$2,$3,$4) RETURNING "+webhookCols, project, endpoint, types, sealed))
		return err
	})
	return w, err
}

// GetWebhook returns one endpoint of the project.
func (s *Store) GetWebhook(ctx context.Context, project, id string) (Webhook, error) {
	return scanWebhook(s.db.QueryRow(ctx, "SELECT "+webhookCols+" FROM webhooks WHERE project_id=$1 AND id=$2", project, id))
}

// Webhooks pages a project's endpoints in creation order.
func (s *Store) Webhooks(ctx context.Context, project, cursor string, limit int) ([]Webhook, string, error) {
	if cursor != "" {
		if _, err := s.GetWebhook(ctx, project, cursor); err != nil {
			if errors.Is(err, contract.ErrNotFound) {
				return nil, "", ErrBadCursor
			}
			return nil, "", err
		}
	}
	rows, err := s.db.Query(ctx, "SELECT "+webhookCols+` FROM webhooks WHERE project_id=$1
		AND ($2='' OR (created_at,id) > (SELECT created_at,id FROM webhooks WHERE id=$2)) ORDER BY created_at,id LIMIT $3`, project, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	list := []Webhook{}
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, "", err
		}
		list = append(list, w)
	}
	if err := rows.Err(); err != nil || len(list) <= limit {
		return list, "", err
	}
	return list[:limit], list[limit-1].ID, nil
}

// resumeSpacing staggers the deliveries a re-enabled endpoint had paused, so
// a recovering endpoint is not hit with its whole backlog at once.
const resumeSpacing = 500 * time.Millisecond

// UpdateWebhook changes the endpoint URL and/or event types (nil keeps a field),
// and re-enables a disabled endpoint when enable is set. Re-enabling resumes
// the endpoint's paused deliveries, spaced resumeSpacing apart in the order
// their events happened.
func (s *Store) UpdateWebhook(ctx context.Context, project, id string, endpoint *string, types []string, enable bool) (Webhook, error) {
	var w Webhook
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		w, err = scanWebhook(tx.QueryRow(ctx, `UPDATE webhooks SET endpoint=coalesce($3,endpoint),event_types=coalesce($4,event_types),
			enabled=enabled OR $5, consecutive_failures=CASE WHEN $5 THEN 0 ELSE consecutive_failures END,
			disabled_reason=CASE WHEN $5 THEN '' ELSE disabled_reason END, updated_at=now()
			WHERE project_id=$1 AND id=$2 RETURNING `+webhookCols, project, id, endpoint, types, enable))
		if err != nil || !enable {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE webhook_deliveries d SET status='pending',claim_token=NULL,updated_at=now(),
			next_attempt_at=now()+(p.rn-1)*$2*interval '1 millisecond'
			FROM (SELECT id,row_number() OVER (ORDER BY created_at,id) rn FROM webhook_deliveries WHERE webhook_id=$1 AND status='paused') p
			WHERE d.id=p.id`, id, resumeSpacing.Milliseconds())
		return err
	})
	return w, err
}

// DeleteWebhook removes an endpoint and its delivery log.
func (s *Store) DeleteWebhook(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM webhooks WHERE project_id=$1 AND id=$2", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// RotateWebhook installs a new secret. The old one keeps signing until
// previousUntil, or stops at once when previousUntil is nil.
func (s *Store) RotateWebhook(ctx context.Context, project, id string, sealed []byte, previousUntil *time.Time) error {
	tag, err := s.db.Exec(ctx, `UPDATE webhooks SET sealed_previous=CASE WHEN $4::timestamptz IS NULL THEN NULL ELSE sealed_secret END,
		previous_until=$4, sealed_secret=$3, rotated_at=now(), updated_at=now() WHERE project_id=$1 AND id=$2`, project, id, sealed, previousUntil)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// Delivery is one event sent, or to be sent, to one endpoint.
type Delivery struct {
	ID          string          `json:"id"`
	WebhookID   string          `json:"webhookId"`
	EventID     string          `json:"eventId"`
	EventType   string          `json:"eventType"`
	Payload     json.RawMessage `json:"payload"`
	Status      string          `json:"status"`
	Attempts    int             `json:"attempts"`
	NextAttempt *time.Time      `json:"nextAttemptAt,omitempty"`
	LastStatus  *int            `json:"lastStatusCode,omitempty"`
	LastError   string          `json:"lastError,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	DeliveredAt *time.Time      `json:"deliveredAt,omitempty"`
}

const deliveryCols = "d.id,d.webhook_id,d.event_id,d.event_type,d.payload,d.status,d.attempts,CASE WHEN d.status='pending' THEN d.next_attempt_at END,d.last_status,d.last_error,d.created_at,d.updated_at,d.delivered_at"

func scanDelivery(row pgx.Row, extra ...any) (Delivery, error) {
	var d Delivery
	err := row.Scan(append([]any{&d.ID, &d.WebhookID, &d.EventID, &d.EventType, &d.Payload, &d.Status, &d.Attempts, &d.NextAttempt,
		&d.LastStatus, &d.LastError, &d.CreatedAt, &d.UpdatedAt, &d.DeliveredAt}, extra...)...)
	return d, missing(err)
}

// Enqueue records one event for every enabled endpoint of the project
// subscribed to its type, and returns how many deliveries it created.
func (s *Store) Enqueue(ctx context.Context, project, eventType, eventID string, payload []byte) (int64, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO webhook_deliveries(webhook_id,event_id,event_type,payload)
		SELECT id,$3,$2,$4 FROM webhooks WHERE project_id=$1 AND enabled AND $2=ANY(event_types)`, project, eventType, eventID, payload)
	return tag.RowsAffected(), err
}

// Due is a claimed delivery with what the sender needs. Attempts already
// counts the attempt the claim is for; ClaimToken ties its outcome to the claim.
type Due struct {
	Delivery
	ClaimToken                   string
	Endpoint                     string
	SealedSecret, SealedPrevious []byte
	PreviousUntil                *time.Time
}

// Claim says how many deliveries to claim and within which limits.
type Claim struct {
	N int
	// Lease is how long the claim lasts; a sender that dies loses it after
	// that and the delivery is claimed again.
	Lease time.Duration
	// PerEndpoint and PerProject cap the deliveries in flight to one
	// endpoint and for one project, counting live claims of every sender.
	PerEndpoint, PerProject int
	// MaxAttempts fails a delivery whose last attempt's sender died.
	MaxAttempts int
}

// ClaimDeliveries claims due deliveries of enabled endpoints, oldest first,
// keeping each endpoint and project under its in-flight limit. Claiming counts
// the attempt and issues a token that RecordAttempt or ReleaseClaim must
// present. Only enabled endpoints are scanned, through each one's own due
// index, so a disabled endpoint's backlog costs nothing. Two senders claiming
// at the same moment can each fill the same limit, so the limits are exact
// with one sender and approximate with several.
func (s *Store) ClaimDeliveries(ctx context.Context, c Claim) ([]Due, error) {
	if _, err := s.db.Exec(ctx, `UPDATE webhook_deliveries SET status='failed',claim_token=NULL,updated_at=now(),
		last_error=CASE WHEN last_error='' THEN 'the sender stopped during the last attempt' ELSE last_error END
		WHERE status='pending' AND claim_token IS NOT NULL AND next_attempt_at<=now() AND attempts>=$1`, c.MaxAttempts); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `WITH inflight AS (
			SELECT d.webhook_id,count(*) n FROM webhook_deliveries d
			WHERE d.status='pending' AND d.claim_token IS NOT NULL AND d.next_attempt_at>now() GROUP BY d.webhook_id),
		per_endpoint AS (
			SELECT d.id,d.next_attempt_at,w.project_id,
				coalesce(i.n,0)+row_number() OVER (PARTITION BY w.id ORDER BY d.next_attempt_at,d.id) AS rank
			FROM webhooks w
			CROSS JOIN LATERAL (SELECT x.id,x.next_attempt_at FROM webhook_deliveries x
				WHERE x.webhook_id=w.id AND x.status='pending' AND x.next_attempt_at<=now() ORDER BY x.next_attempt_at LIMIT $3) d
			LEFT JOIN inflight i ON i.webhook_id=w.id
			WHERE w.enabled),
		per_project AS (
			SELECT e.id,e.next_attempt_at,
				coalesce((SELECT sum(i.n) FROM inflight i JOIN webhooks w ON w.id=i.webhook_id WHERE w.project_id=e.project_id),0)
					+row_number() OVER (PARTITION BY e.project_id ORDER BY e.next_attempt_at,e.id) AS rank
			FROM per_endpoint e WHERE e.rank<=$3),
		pick AS (SELECT id FROM per_project WHERE rank<=$4 ORDER BY next_attempt_at,id LIMIT $1),
		c AS (UPDATE webhook_deliveries SET next_attempt_at=now()+$2*interval '1 millisecond',attempts=attempts+1,claim_token=gen_random_uuid()::text
			WHERE id IN (SELECT id FROM webhook_deliveries WHERE id IN (SELECT id FROM pick) AND status='pending' AND next_attempt_at<=now() FOR UPDATE SKIP LOCKED)
			RETURNING *)
		SELECT `+deliveryCols+`,d.claim_token,w.endpoint,w.sealed_secret,w.sealed_previous,w.previous_until FROM c d JOIN webhooks w ON w.id=d.webhook_id`,
		c.N, c.Lease.Milliseconds(), c.PerEndpoint, c.PerProject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Due
	for rows.Next() {
		var d Due
		d.Delivery, err = scanDelivery(rows, &d.ClaimToken, &d.Endpoint, &d.SealedSecret, &d.SealedPrevious, &d.PreviousUntil)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// ReleaseClaim gives a delivery back uncounted, for an attempt the sender
// abandoned because it is shutting down.
func (s *Store) ReleaseClaim(ctx context.Context, d Due) error {
	_, err := s.db.Exec(ctx, `UPDATE webhook_deliveries SET attempts=greatest(attempts-1,0),claim_token=NULL,next_attempt_at=now()
		WHERE id=$1 AND claim_token=$2 AND status='pending'`, d.ID, d.ClaimToken)
	return err
}

// ExpireDeliveries deletes delivered and failed deliveries last updated
// before now minus retention, in batches, and returns how many it deleted.
func (s *Store) ExpireDeliveries(ctx context.Context, retention time.Duration) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM webhook_deliveries WHERE id IN (SELECT id FROM webhook_deliveries
		WHERE status IN ('delivered','failed') AND updated_at<now()-$1*interval '1 millisecond' LIMIT 5000)`, retention.Milliseconds())
	return tag.RowsAffected(), err
}

// Attempt is the outcome of one delivery attempt. A failed attempt with a nil
// Retry is the last one.
type Attempt struct {
	OK     bool
	Status *int
	Error  string
	Retry  *time.Time
}

// RecordAttempt stores an attempt made under the claim d holds; it returns
// ErrStaleClaim, and changes nothing, if that claim was lost. It tracks the
// endpoint's consecutive failed deliveries (a delivery fails when its last
// attempt does) and disables the endpoint once they reach disableAfter,
// pausing its pending deliveries.
func (s *Store) RecordAttempt(ctx context.Context, d Due, a Attempt, disableAfter int) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		status := "pending"
		switch {
		case a.OK:
			status = "delivered"
		case a.Retry == nil:
			status = "failed"
		}
		next := time.Now()
		if a.Retry != nil {
			next = *a.Retry
		}
		tag, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status=$2,next_attempt_at=$3,last_status=$4,last_error=$5,claim_token=NULL,
			updated_at=now(),delivered_at=CASE WHEN $6 THEN now() END WHERE id=$1 AND claim_token=$7 AND status='pending'`,
			d.ID, status, next, a.Status, a.Error, a.OK, d.ClaimToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStaleClaim
		}
		switch status {
		case "delivered":
			_, err := tx.Exec(ctx, "UPDATE webhooks SET consecutive_failures=0 WHERE id=$1 AND consecutive_failures<>0", d.WebhookID)
			return err
		case "pending":
			return nil // a retry is due; the delivery has not failed yet
		}
		var disabled bool
		if err := tx.QueryRow(ctx, `UPDATE webhooks SET consecutive_failures=consecutive_failures+1,
			enabled=enabled AND consecutive_failures+1<$2,
			disabled_reason=CASE WHEN enabled AND consecutive_failures+1>=$2 THEN 'disabled after repeated delivery failures' ELSE disabled_reason END,
			updated_at=now() WHERE id=$1 RETURNING NOT enabled`, d.WebhookID, disableAfter).Scan(&disabled); err != nil {
			return missing(err)
		}
		if disabled {
			_, err = tx.Exec(ctx, "UPDATE webhook_deliveries SET status='paused',claim_token=NULL,updated_at=now() WHERE webhook_id=$1 AND status='pending'", d.WebhookID)
		}
		return err
	})
}

// Deliveries pages an endpoint's delivery log, newest first.
func (s *Store) Deliveries(ctx context.Context, project, webhook string, limit int) ([]Delivery, error) {
	rows, err := s.db.Query(ctx, "SELECT "+deliveryCols+` FROM webhook_deliveries d JOIN webhooks w ON w.id=d.webhook_id
		WHERE w.project_id=$1 AND d.webhook_id=$2 ORDER BY d.created_at DESC,d.id DESC LIMIT $3`, project, webhook, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Delivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// Redeliver queues a fresh delivery of a logged event with the same event id.
func (s *Store) Redeliver(ctx context.Context, project, webhook, delivery string) (Delivery, error) {
	return scanDelivery(s.db.QueryRow(ctx, `WITH n AS (INSERT INTO webhook_deliveries(webhook_id,event_id,event_type,payload)
		SELECT d.webhook_id,d.event_id,d.event_type,d.payload FROM webhook_deliveries d JOIN webhooks w ON w.id=d.webhook_id
		WHERE w.project_id=$1 AND d.webhook_id=$2 AND d.id=$3 RETURNING *) SELECT `+deliveryCols+" FROM n d", project, webhook, delivery))
}
