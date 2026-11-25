package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/store"
)

// Dispatcher queues events in Postgres and delivers them with retries. The
// outbox survives restarts: a delivery leased by a process that died is
// picked up again when its lease ends.
type Dispatcher struct {
	db     *store.Store
	cfg    config.Platform
	key    []byte
	client *http.Client
	logger *slog.Logger
	wake   chan struct{}
	now    func() time.Time
	// record stores an attempt's outcome (the store; a fake in unit tests).
	record func(context.Context, store.Due, store.Attempt, int) error
}

const lease = 2 * time.Minute

// New builds a dispatcher whose deliveries obey the egress address policy.
func New(cfg config.Config, db *store.Store, guard *netguard.Guard, logger *slog.Logger) (*Dispatcher, error) {
	key, err := blob.DeriveKey(cfg.SecretKey, "webhooks v1")
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DialContext: guard.DialContext, Proxy: nil, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	d := &Dispatcher{db: db, cfg: cfg.Platform, key: key, client: client, logger: logger, wake: make(chan struct{}, 1), now: time.Now}
	if db != nil {
		d.record = db.RecordAttempt
	}
	return d, nil
}

// SealSecret encrypts a signing secret for storage.
func (d *Dispatcher) SealSecret(secret string) ([]byte, error) {
	return blob.SealBytes(d.key, []byte(secret))
}

func (d *Dispatcher) open(sealed []byte) (string, error) {
	b, err := blob.OpenBytes(d.key, sealed)
	return string(b), err
}

// Event is the JSON body of every delivery.
type Event struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	ProjectID string    `json:"projectId"`
	Data      any       `json:"data"`
}

// Emit queues an event for the project's subscribed endpoints. It never
// blocks a caller for long and logs instead of failing: an event must not
// break the action that caused it.
func (d *Dispatcher) Emit(ctx context.Context, project, eventType string, data any) {
	e := Event{ID: "evt_" + strings.ReplaceAll(uuid.NewString(), "-", ""), Type: eventType, Timestamp: d.now().UTC(), ProjectID: project, Data: data}
	body, err := json.Marshal(e)
	if err != nil {
		d.logger.Error("webhook event is not serializable", "type", eventType)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	n, err := d.db.Enqueue(ctx, project, eventType, e.ID, body)
	if err != nil {
		d.logger.Warn("webhook event was not queued", "type", eventType, "project_id", project)
		return
	}
	if n > 0 {
		d.Wake()
	}
}

// Wake makes the sender look for due deliveries now.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run delivers due events until ctx ends.
func (d *Dispatcher) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		batch, err := d.db.ClaimDeliveries(ctx, 16, lease)
		if err != nil && ctx.Err() == nil {
			d.logger.Warn("webhook outbox unavailable", "error", err.Error())
		}
		done := make(chan struct{}, len(batch))
		for _, due := range batch {
			go func() { d.deliver(ctx, due); done <- struct{}{} }()
		}
		for range batch {
			<-done
		}
		if len(batch) == 16 {
			continue
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-d.wake:
		}
	}
}

// backoff is the wait after the given failed attempt: base, 2x base, 4x base...
func (d *Dispatcher) backoff(attempt int) time.Duration {
	wait := d.cfg.WebhookRetryBase
	for i := 1; i < attempt && wait < 24*time.Hour; i++ {
		wait *= 2
	}
	return min(wait, 24*time.Hour)
}

func (d *Dispatcher) deliver(ctx context.Context, due store.Due) {
	a := d.attempt(ctx, due)
	if !a.OK && due.Attempts+1 < d.cfg.WebhookMaxAttempts {
		next := d.now().Add(d.backoff(due.Attempts + 1))
		a.Retry = &next
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := d.record(write, due, a, d.cfg.WebhookDisableAfter); err != nil {
		d.logger.Warn("webhook attempt was not recorded", "delivery_id", due.ID)
	}
}

func (d *Dispatcher) attempt(ctx context.Context, due store.Due) store.Attempt {
	secret, err := d.open(due.SealedSecret)
	if err != nil {
		return store.Attempt{Error: "signing secret is unreadable"}
	}
	ts := d.now().Unix()
	sig, err := Sign(secret, due.EventID, ts, due.Payload)
	if err != nil {
		return store.Attempt{Error: "signing secret is invalid"}
	}
	if due.SealedPrevious != nil && due.PreviousUntil != nil && due.PreviousUntil.After(d.now()) {
		if old, err := d.open(due.SealedPrevious); err == nil {
			if s, err := Sign(old, due.EventID, ts, due.Payload); err == nil {
				sig += " " + s
			}
		}
	}
	if err := CheckEndpoint(due.Endpoint, d.cfg.WebhookAllowHTTP); err != nil {
		return store.Attempt{Error: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, due.Endpoint, bytes.NewReader(due.Payload))
	if err != nil {
		return store.Attempt{Error: "invalid endpoint"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "OpenBase-Webhooks/1")
	req.Header.Set("webhook-id", due.EventID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("webhook-signature", sig)
	resp, err := d.client.Do(req) // #nosec G704 -- every dial goes through the egress address guard.
	if err != nil {
		msg := "request failed"
		switch {
		case errors.Is(err, netguard.ErrDenied):
			msg = "endpoint address is not allowed"
		case errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Timeout"):
			msg = "endpoint timed out"
		}
		return store.Attempt{Error: msg}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	code := resp.StatusCode
	if code >= 200 && code < 300 {
		return store.Attempt{OK: true, Status: &code}
	}
	return store.Attempt{Status: &code, Error: "endpoint returned HTTP " + strconv.Itoa(code)}
}

// CheckEndpoint validates a webhook URL: https (or http when allowed), a host
// name or IP literal, no credentials, at most 2048 characters. Addresses are
// checked against the egress policy on every dial, not here.
func CheckEndpoint(raw string, allowHTTP bool) error {
	return checkEndpoint(raw, allowHTTP)
}
