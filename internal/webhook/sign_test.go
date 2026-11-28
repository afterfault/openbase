// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func headers(t *testing.T, secret, id string, ts int64, body []byte) http.Header {
	t.Helper()
	sig, err := Sign(secret, id, ts, body)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("webhook-id", id)
	h.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	h.Set("webhook-signature", sig)
	return h
}

func TestSignKnownVector(t *testing.T) {
	// The Standard Webhooks reference vector.
	got, err := Sign("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, []byte(`{"test": 2432232314}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Fatalf("Sign = %s, want %s", got, want)
	}
}

func TestVerify(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSecret()
	now := time.Now()
	body := []byte(`{"type":"session.created"}`)
	h := headers(t, secret, "evt_1", now.Unix(), body)
	if err := Verify(secret, h, body, 5*time.Minute, now); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := Verify(other, h, body, 5*time.Minute, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("wrong secret: %v", err)
	}
	if err := Verify(secret, h, []byte(`{"type":"session.ended"}`), 5*time.Minute, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("tampered body: %v", err)
	}
	old := headers(t, secret, "evt_1", now.Add(-10*time.Minute).Unix(), body)
	if err := Verify(secret, old, body, 5*time.Minute, now); !errors.Is(err, ErrTimestamp) {
		t.Fatalf("replayed timestamp: %v", err)
	}
	// During a rotation the header carries both signatures.
	rotated := headers(t, other, "evt_2", now.Unix(), body)
	sig, _ := Sign(secret, "evt_2", now.Unix(), body)
	rotated.Set("webhook-signature", rotated.Get("webhook-signature")+" "+sig)
	if err := Verify(secret, rotated, body, 5*time.Minute, now); err != nil {
		t.Fatalf("dual signature rejected: %v", err)
	}
	if err := Verify(secret, http.Header{}, body, time.Minute, now); !errors.Is(err, ErrMissingHeaders) {
		t.Fatalf("missing headers: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	if Normalize("function.invocation.completed") != InvocationCompleted || Normalize("session.ended") != SessionEnded || Normalize("nope") != "" {
		t.Fatal("unexpected normalization")
	}
}
