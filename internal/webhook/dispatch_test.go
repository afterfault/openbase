// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/store"
)

type recorded struct {
	attempts []store.Attempt
	released []string
	mu       sync.Mutex
}

func (r *recorded) release(_ context.Context, d store.Due) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = append(r.released, d.ID)
	return nil
}

func (r *recorded) record(_ context.Context, _ store.Due, a store.Attempt, _ int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts = append(r.attempts, a)
	return nil
}

func dispatcher(t *testing.T, allow []string) (*Dispatcher, *recorded) {
	t.Helper()
	g, err := netguard.New(allow)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{SecretKey: strings.Repeat("k", 32)}
	cfg.WebhookAllowHTTP = true
	cfg.WebhookRetryBase = 30 * time.Second
	cfg.WebhookMaxAttempts = 3
	cfg.WebhookDisableAfter = 5
	d, err := New(cfg, nil, g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := &recorded{}
	d.record, d.release = r.record, r.release
	return d, r
}

// localURL rewrites an httptest URL to a host name, which CheckEndpoint
// requires; the guard still resolves and checks it on every dial.
func localURL(t *testing.T, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = "localhost:" + u.Port()
	return u.String()
}

func TestDeliverRetriesWithBackoffThenGivesUp(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var headers []http.Header
	codes := []int{500, 503, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies, headers = append(bodies, string(b)), append(headers, r.Header.Clone())
		code := codes[0]
		codes = codes[1:]
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer srv.Close()
	d, rec := dispatcher(t, []string{"127.0.0.0/8", "::1/128"})
	now := time.Unix(1_800_000_000, 0)
	d.now = func() time.Time { return now }
	secret, _ := NewSecret()
	sealed, err := d.SealSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	due := store.Due{Endpoint: localURL(t, srv.URL), SealedSecret: sealed}
	due.ID, due.EventID, due.Payload = "d1", "evt_1", []byte(`{"type":"session.created"}`)

	// A claim counts its attempt, so Attempts is 1 on the first try.
	due.Attempts = 1
	d.deliver(context.Background(), due) // attempt 1: 500, retry after base
	due.Attempts = 2
	d.deliver(context.Background(), due) // attempt 2: 503, retry after 2x base
	due.Attempts = 3
	d.deliver(context.Background(), due) // attempt 3: 200

	if len(rec.attempts) != 3 {
		t.Fatalf("recorded %d attempts", len(rec.attempts))
	}
	a1, a2, a3 := rec.attempts[0], rec.attempts[1], rec.attempts[2]
	if a1.OK || a1.Retry == nil || !a1.Retry.Equal(now.Add(30*time.Second)) || *a1.Status != 500 {
		t.Fatalf("attempt 1 = %+v", a1)
	}
	if a2.OK || a2.Retry == nil || !a2.Retry.Equal(now.Add(60*time.Second)) || *a2.Status != 503 {
		t.Fatalf("attempt 2 = %+v", a2)
	}
	if !a3.OK || a3.Retry != nil || *a3.Status != 200 {
		t.Fatalf("attempt 3 = %+v", a3)
	}
	for i, h := range headers {
		if err := Verify(secret, h, []byte(bodies[i]), 5*time.Minute, now); err != nil {
			t.Fatalf("delivery %d does not verify: %v", i, err)
		}
		if h.Get("webhook-id") != "evt_1" {
			t.Fatalf("webhook-id = %q", h.Get("webhook-id"))
		}
	}

	// The last allowed attempt fails without a retry: the delivery is final.
	codes = []int{500}
	due.Attempts = 3
	rec.attempts = nil
	d.deliver(context.Background(), due)
	if a := rec.attempts[0]; a.OK || a.Retry != nil {
		t.Fatalf("final attempt = %+v, want failed with no retry", a)
	}
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	d, _ := dispatcher(t, nil)
	for attempt, want := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 30: 24 * time.Hour} {
		if got := d.backoff(attempt); got != want {
			t.Errorf("backoff(%d) = %s, want %s", attempt, got, want)
		}
	}
}

func TestDeliverRefusesPrivateAddresses(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	d, rec := dispatcher(t, nil) // loopback stays denied
	secret, _ := NewSecret()
	sealed, _ := d.SealSecret(secret)
	due := store.Due{Endpoint: localURL(t, srv.URL), SealedSecret: sealed}
	due.EventID, due.Payload = "evt_2", []byte("{}")
	d.deliver(context.Background(), due)
	if hit {
		t.Fatal("the guard let a delivery reach a loopback address")
	}
	if a := rec.attempts[0]; a.OK || a.Error != "endpoint address is not allowed" || a.Retry == nil {
		t.Fatalf("attempt = %+v", a)
	}
	for _, raw := range []string{"https://user:pw@example.com/", "ftp://example.com/", "https://example.com/#x"} {
		if CheckEndpoint(raw, true) == nil {
			t.Errorf("CheckEndpoint accepted %s", raw)
		}
	}
}

func TestRotationSignsWithBothSecrets(t *testing.T) {
	var got http.Header
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, body = r.Header.Clone(), nil
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	d, _ := dispatcher(t, []string{"127.0.0.0/8", "::1/128"})
	oldSecret, _ := NewSecret()
	newSecret, _ := NewSecret()
	so, _ := d.SealSecret(oldSecret)
	sn, _ := d.SealSecret(newSecret)
	until := time.Now().Add(time.Hour)
	due := store.Due{Endpoint: localURL(t, srv.URL), SealedSecret: sn, SealedPrevious: so, PreviousUntil: &until}
	due.EventID, due.Payload = "evt_3", []byte("{}")
	if a := d.attempt(context.Background(), due); !a.OK {
		t.Fatalf("attempt = %+v", a)
	}
	for _, s := range []string{oldSecret, newSecret} {
		if err := Verify(s, got, body, time.Minute, time.Now()); err != nil {
			t.Fatalf("signature does not verify with one of the secrets: %v", err)
		}
	}
	past := time.Now().Add(-time.Second)
	due.PreviousUntil = &past
	d.attempt(context.Background(), due)
	if Verify(oldSecret, got, body, time.Minute, time.Now()) == nil {
		t.Fatal("the expired previous secret still signs")
	}
}

// An attempt cut short by shutdown is not a failure: the claim is released
// uncounted and nothing is recorded against the endpoint.
func TestDeliverReleasesClaimOnShutdown(t *testing.T) {
	started, stop := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	d, rec := dispatcher(t, []string{"127.0.0.0/8", "::1/128"})
	secret, _ := NewSecret()
	sealed, err := d.SealSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	due := store.Due{Endpoint: localURL(t, srv.URL), SealedSecret: sealed}
	due.ID, due.EventID, due.Payload, due.Attempts = "d1", "evt_1", []byte("{}"), 1
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	d.deliver(ctx, due)
	if len(rec.attempts) != 0 || len(rec.released) != 1 || rec.released[0] != "d1" {
		t.Fatalf("attempts %+v released %v, want only a release", rec.attempts, rec.released)
	}
}
