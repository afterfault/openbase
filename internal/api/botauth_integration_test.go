// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

const botAuthTestAgent = "https://bots.example.com/.well-known/http-message-signatures-directory"

func botAuthAPI(t *testing.T) (*API, *store.Store, store.Project) {
	t.Helper()
	db, _ := storetest.Postgres(t)
	key, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Bootstrap(t.Context(), auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(t.Context(), auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	return &API{cfg: config.Config{SecretKey: "0123456789abcdef0123456789abcdef-botauth-test"}, db: db}, db, p
}

// createKey runs POST /v1/x/botauth/keys.
func createKey(t *testing.T, a *API, p store.Project, body string) botAuthKeyView {
	t.Helper()
	w := httptest.NewRecorder()
	if err := a.createBotAuthKey(w, httptest.NewRequest("POST", "/v1/x/botauth/keys", strings.NewReader(body)), p); err != nil {
		t.Fatal(err)
	}
	var v botAuthKeyView
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	return v
}

// A key created beside published ones must not sign before verifiers'
// cached directories (max-age 1 h) list it, the same rule as rotation. The
// project's first key, with nothing to take over from, signs at once.
func TestBotAuthCreateWaitsForCachedDirectories(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	first := createKey(t, a, p, "{}")
	if first.Status != "active" {
		t.Fatalf("first key %s", first.Status)
	}
	second := createKey(t, a, p, "{}")
	if second.Status != "pending" || second.ActivatesAt.Before(time.Now().Add(botAuthDirectoryMaxAge-time.Minute)) {
		t.Fatalf("a key created beside a published one is %s from %s", second.Status, second.ActivatesAt)
	}
	keys, err := db.BotAuthKeys(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := store.SigningKey(keys, "", time.Now()); !ok || k.ID != first.ID {
		t.Fatalf("signing with %s, want %s", k.ID, first.ID)
	}
	// An explicit activateAfterSeconds still applies.
	if now := createKey(t, a, p, `{"activateAfterSeconds":0}`); now.Status != "active" {
		t.Fatalf("activateAfterSeconds 0: %s", now.Status)
	}

	// Two first keys created at once: one signs, the other waits.
	a2, _, p2 := botAuthAPI(t)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		seen []string
	)
	for range 2 {
		wg.Go(func() {
			v := createKey(t, a2, p2, "{}")
			mu.Lock()
			seen = append(seen, v.Status)
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"active", "pending"}) {
		t.Errorf("concurrent first keys: %v", seen)
	}
}

// A session may only sign for a project that publishes a directory, and
// its Signature-Agent must point at the host that directory is served for.
func TestBotAuthSessionNeedsTheProjectsDirectory(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	createKey(t, a, p, "{}")
	_, err := a.botAuthParams(ctx, p.ID, json.RawMessage(`{"enabled":true,"signatureAgent":"https://bots.example.com","scope":["a.test"]}`))
	if err == nil || !strings.Contains(err.Error(), "settings") {
		t.Fatalf("a project without a directory signs: %v", err)
	}
	if _, err := db.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: botAuthTestAgent, Format: "cloudflare", Hosts: []string{"a.test"}}); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"https://other.example.net", "https://bots.example.com.evil.test/", "https://bots.example.com:8443/", "https://sub.bots.example.com/"} {
		_, err := a.botAuthParams(ctx, p.ID, json.RawMessage(`{"enabled":true,"signatureAgent":"`+agent+`"}`))
		if err == nil || !strings.Contains(err.Error(), "bots.example.com") {
			t.Errorf("signatureAgent %s accepted: %v", agent, err)
		}
	}
	for agent, want := range map[string]string{
		"":                                   botAuthTestAgent,
		"https://BOTS.example.com/directory": "https://BOTS.example.com/directory", // hosts compare case-blind
		"https://bots.example.com:443/d":     "",
	} {
		raw := `{"enabled":true}`
		if agent != "" {
			raw = `{"enabled":true,"signatureAgent":"` + agent + `"}`
		}
		o, err := a.botAuthParams(ctx, p.ID, json.RawMessage(raw))
		if err != nil {
			t.Errorf("signatureAgent %q refused: %v", agent, err)
			continue
		}
		if want != "" && o.SignatureAgent != want {
			t.Errorf("signatureAgent %q became %q, want %q", agent, o.SignatureAgent, want)
		}
	}
}

// The directory is signed once per change of what it lists, not on every
// fetch, and its Content-Digest always matches the body served.
func TestBotAuthDirectoryIsSignedOncePerKeySet(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	if _, err := db.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: botAuthTestAgent, Format: "cloudflare", Hosts: []string{"a.test"}}); err != nil {
		t.Fatal(err)
	}
	k1 := createKey(t, a, p, "{}")
	digest := func(b []byte) string {
		sum := sha256.Sum256(b)
		return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
	}
	now := time.Now()
	b1, h1, err := a.directory(ctx, p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if h1.ContentDigest != digest(b1) || h1.Signature == "" {
		t.Fatalf("directory headers %+v", h1)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			b, h, err := a.directory(ctx, p.ID, now.Add(time.Duration(i+1)*time.Second))
			if err != nil || !bytes.Equal(b, b1) || h != h1 {
				t.Errorf("fetch %d re-signed the directory: %v %+v", i, err, h)
			}
		})
	}
	wg.Wait()

	// A new key changes the listing, so it is signed again, at once.
	k2 := createKey(t, a, p, `{"activateAfterSeconds":0}`)
	b2, h2, err := a.directory(ctx, p.ID, now.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b2), k2.ID) || h2.SignatureInput == h1.SignatureInput || h2.ContentDigest != digest(b2) {
		t.Fatalf("after adding %s: %s %+v", k2.ID, b2, h2)
	}
	// So does a revocation.
	if _, err := db.RevokeBotAuthKey(ctx, p.ID, k1.ID); err != nil {
		t.Fatal(err)
	}
	b3, h3, err := a.directory(ctx, p.ID, now.Add(21*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b3), k1.ID) || h3.ContentDigest != digest(b3) {
		t.Fatalf("after revoking %s: %s %+v", k1.ID, b3, h3)
	}
	// And a new Signature-Agent authority.
	if _, err := db.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: "https://agent.example.org/d", Format: "cloudflare", Hosts: []string{"a.test"}}); err != nil {
		t.Fatal(err)
	}
	_, h4, err := a.directory(ctx, p.ID, now.Add(22*time.Second))
	if err != nil || h4.SignatureInput == h3.SignatureInput {
		t.Fatalf("after changing the agent: %v %+v", err, h4)
	}
	// An unchanged directory is signed again once it is max-age old.
	_, h5, err := a.directory(ctx, p.ID, now.Add(22*time.Second+botAuthDirectoryMaxAge))
	if err != nil || h5.SignatureInput == h4.SignatureInput {
		t.Fatalf("a max-age old signature was served again: %v", err)
	}
}
