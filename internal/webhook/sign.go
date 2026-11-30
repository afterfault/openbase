// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package webhook signs, queues and delivers project webhook events.
//
// Signatures follow Standard Webhooks, as Browserbase does: each request
// carries webhook-id, webhook-timestamp and webhook-signature headers, and the
// signature is "v1," + base64(HMAC-SHA256(secret, id + "." + timestamp + "." + body))
// with the secret shown to the user as "whsec_" + base64(secret bytes).
package webhook

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SecretPrefix starts every signing secret.
const SecretPrefix = "whsec_"

// Errors from Verify.
var (
	ErrMissingHeaders = errors.New("webhook headers are missing")
	ErrTimestamp      = errors.New("webhook timestamp is outside the tolerance")
	ErrSignature      = errors.New("no webhook signature matches")
)

// NewSecret returns a fresh signing secret.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return SecretPrefix + base64.StdEncoding.EncodeToString(b), nil
}

func secretBytes(secret string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, SecretPrefix))
	if err != nil || len(b) == 0 {
		return nil, errors.New("invalid webhook secret")
	}
	return b, nil
}

// Sign returns the "v1,<base64>" signature of one message.
func Sign(secret, id string, timestamp int64, body []byte) (string, error) {
	key, err := secretBytes(secret)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id + "." + strconv.FormatInt(timestamp, 10) + "."))
	m.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil)), nil
}

// Verify checks a received webhook against a secret, rejecting timestamps
// further than tolerance from now so a captured request cannot be replayed
// later. Receivers should also drop webhook-id values they have seen.
func Verify(secret string, h http.Header, body []byte, tolerance time.Duration, now time.Time) error {
	id, ts, sigs := h.Get("webhook-id"), h.Get("webhook-timestamp"), h.Get("webhook-signature")
	if id == "" || ts == "" || sigs == "" {
		return ErrMissingHeaders
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return ErrTimestamp
	}
	if d := now.Sub(time.Unix(n, 0)); d > tolerance || d < -tolerance {
		return ErrTimestamp
	}
	want, err := Sign(secret, id, n, body)
	if err != nil {
		return err
	}
	for _, s := range strings.Fields(sigs) {
		if hmac.Equal([]byte(s), []byte(want)) {
			return nil
		}
	}
	return ErrSignature
}

// Event types. The functions.* names are Browserbase's; the session, recording
// and run events are OpenBase additions.
const (
	BuildRunning        = "functions.builds.running"
	BuildCompleted      = "functions.builds.completed"
	BuildFailed         = "functions.builds.failed"
	InvocationPending   = "functions.invocations.pending"
	InvocationRunning   = "functions.invocations.running"
	InvocationCompleted = "functions.invocations.completed"
	InvocationFailed    = "functions.invocations.failed"
	SessionCreated      = "session.created"
	SessionStarted      = "session.started"
	SessionEnded        = "session.ended"
	RecordingReady      = "recording.ready"
	RunCompleted        = "run.completed"
	ActionHeld          = "session.action.held"
	ActionDecided       = "session.action.decided"
	ChallengeDetected   = "session.challenge.detected"
	ChallengeResolved   = "session.challenge.resolved"
)

var types = map[string]string{
	BuildRunning: BuildRunning, BuildCompleted: BuildCompleted, BuildFailed: BuildFailed,
	InvocationPending: InvocationPending, InvocationRunning: InvocationRunning, InvocationCompleted: InvocationCompleted, InvocationFailed: InvocationFailed,
	SessionCreated: SessionCreated, SessionStarted: SessionStarted, SessionEnded: SessionEnded, RecordingReady: RecordingReady, RunCompleted: RunCompleted,
	ActionHeld: ActionHeld, ActionDecided: ActionDecided,
	ChallengeDetected: ChallengeDetected, ChallengeResolved: ChallengeResolved,
	// Singular alias of the Browserbase name.
	"function.invocation.completed": InvocationCompleted,
}

// Normalize returns the canonical name of an event type, or "" when unknown.
func Normalize(t string) string { return types[t] }
