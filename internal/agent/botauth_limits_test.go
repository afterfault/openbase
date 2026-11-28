// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/botauth"
)

// Continuing a request with headers replaces all of them, and CDP reports a
// header value that is not UTF-8 (a page's Latin-1 byte 0xE9) as "". Signing
// such a request would blank the header, so it goes unsigned, unchanged.
func TestBotSignerLeavesHeadersCDPCannotCarry(t *testing.T) {
	s := testSigner(t, false, "a.test")
	for name, have := range map[string]map[string]string{
		"blanked by CDP": {"Accept": "*/*", "X-T": ""},
		"latin-1 byte":   {"Accept": "*/*", "X-T": "\xe9"},
		"utf-8":          {"X-T": "caf\u00e9"},
		"control byte":   {"X-T": "a\x01b"},
	} {
		if got := s.headers("https://a.test/", have); got != nil {
			t.Errorf("%s: signed and rewrote the headers to %v", name, got)
		}
	}
	if n := s.skipped.Load(); n != 4 {
		t.Errorf("skipped %d, want 4", n)
	}
	if got := s.headers("https://a.test/", map[string]string{"Accept": "*/*", "User-Agent": "Mozilla/5.0 (X11)\tx"}); got == nil {
		t.Error("plain ASCII headers were not signed")
	}
}

// docs/web-bot-auth.md promises a revoked key stops signing within 15 s.
// That has to hold when the control plane cannot be reached too: a key not
// confirmed in the last 15 s does not sign, refresh or no refresh.
func TestBotSignerStopsUnconfirmedKeyWithin15s(t *testing.T) {
	s := testSigner(t, false, "a.test")
	now := time.Now()
	s.now = func() time.Time { return now }
	k := testKey(t, 3)
	var fail bool
	s.fetch = func(context.Context) (*botauth.Signer, error) {
		if fail {
			return nil, errors.New("control plane unreachable")
		}
		return k, nil
	}
	s.refresh(context.Background())
	signs := func() bool { return s.headers("https://a.test/", map[string]string{"Accept": "*/*"}) != nil }
	if !signs() {
		t.Fatal("a confirmed key does not sign")
	}
	fail = true
	for _, step := range []time.Duration{5 * time.Second, 5 * time.Second, 4 * time.Second} {
		now = now.Add(step)
		s.refresh(context.Background())
	}
	if !signs() {
		t.Fatal("the key stopped signing before 15 s")
	}
	now = now.Add(2 * time.Second) // 16 s since the last confirmation
	if signs() {
		t.Fatal("a key unconfirmed for 16 s still signs")
	}
	s.refresh(context.Background())
	if signs() {
		t.Fatal("a failed refresh revived the key")
	}
	fail = false
	s.refresh(context.Background())
	if !signs() {
		t.Fatal("the key did not sign again once the control plane answered")
	}
}
