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

// CreateWebhook adds an endpoint with its sealed signing secret.
func (s *Store) CreateWebhook(ctx context.Context, project, endpoint string, types []string, sealed []byte) (Webhook, error) {
	return scanWebhook(s.db.QueryRow(ctx, "INSERT INTO webhooks(project_id,endpoint,event_types,sealed_secret) VALUES($1,$2,$3,$4) RETURNING "+webhookCols, project, endpoint, types, sealed))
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

// UpdateWebhook changes the endpoint URL and/or event types (nil keeps a field),
// and re-enables a disabled endpoint when enable is set.
func (s *Store) UpdateWebhook(ctx context.Context, project, id string, endpoint *string, types []string, enable bool) (Webhook, error) {
	return scanWebhook(s.db.QueryRow(ctx, `UPDATE webhooks SET endpoint=coalesce($3,endpoint),event_types=coalesce($4,event_types),
		enabled=enabled OR $5, consecutive_failures=CASE WHEN $5 THEN 0 ELSE consecutive_failures END,
		disabled_reason=CASE WHEN $5 THEN '' ELSE disabled_reason END, updated_at=now()
		WHERE project_id=$1 AND id=$2 RETURNING `+webhookCols, project, id, endpoint, types, enable))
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

// Due is a claimed delivery with what the sender needs.
type Due struct {
	Delivery
	Endpoint                     string
	SealedSecret, SealedPrevious []byte
	PreviousUntil                *time.Time
}

// ClaimDeliveries leases up to n due deliveries of enabled endpoints for lease,
// so a crashed sender's work comes back.
func (s *Store) ClaimDeliveries(ctx context.Context, n int, lease time.Duration) ([]Due, error) {
	rows, err := s.db.Query(ctx, `WITH c AS (UPDATE webhook_deliveries SET next_attempt_at=now()+$2*interval '1 millisecond'
		WHERE id IN (SELECT d.id FROM webhook_deliveries d JOIN webhooks w ON w.id=d.webhook_id
			WHERE d.status='pending' AND d.next_attempt_at<=now() AND w.enabled ORDER BY d.next_attempt_at LIMIT $1 FOR UPDATE OF d SKIP LOCKED)
		RETURNING *)
		SELECT `+deliveryCols+`,w.endpoint,w.sealed_secret,w.sealed_previous,w.previous_until FROM c d JOIN webhooks w ON w.id=d.webhook_id`, n, lease.Milliseconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Due
	for rows.Next() {
		var d Due
		d.Delivery, err = scanDelivery(rows, &d.Endpoint, &d.SealedSecret, &d.SealedPrevious, &d.PreviousUntil)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// Attempt is the outcome of one delivery attempt. A failed attempt with a nil
// Retry is the last one.
type Attempt struct {
	OK     bool
	Status *int
	Error  string
	Retry  *time.Time
}

// RecordAttempt stores an attempt and tracks the endpoint's consecutive
// failures, disabling it once they reach disableAfter.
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
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status=$2,attempts=attempts+1,next_attempt_at=$3,last_status=$4,last_error=$5,
			updated_at=now(),delivered_at=CASE WHEN $6 THEN now() END WHERE id=$1`, d.ID, status, next, a.Status, a.Error, a.OK); err != nil {
			return err
		}
		if a.OK {
			_, err := tx.Exec(ctx, "UPDATE webhooks SET consecutive_failures=0 WHERE id=$1", d.WebhookID)
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE webhooks SET consecutive_failures=consecutive_failures+1,
			enabled=enabled AND consecutive_failures+1<$2,
			disabled_reason=CASE WHEN enabled AND consecutive_failures+1>=$2 THEN 'disabled after repeated delivery failures' ELSE disabled_reason END,
			updated_at=now() WHERE id=$1`, d.WebhookID, disableAfter)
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
