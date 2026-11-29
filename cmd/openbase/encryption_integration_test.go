// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// transitFake is a stand-in for a customer's Vault transit key: it seals
// with a random handle per call, checks the token and the associated data,
// and can be revoked.
type transitFake struct {
	mu      sync.Mutex
	sealed  map[string][2]string // ciphertext -> plaintext, associated data
	revoked atomic.Bool
	calls   atomic.Int64
}

func (v *transitFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.calls.Add(1)
	if r.Header.Get("X-Vault-Token") != "s.customer-token" || v.revoked.Load() {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
		return
	}
	var in map[string]string
	_ = json.NewDecoder(r.Body).Decode(&in)
	v.mu.Lock()
	defer v.mu.Unlock()
	switch r.URL.Path {
	case "/v1/transit/encrypt/customer-key":
		c := "vault:v1:" + base64.StdEncoding.EncodeToString([]byte(uuid.NewString()))
		v.sealed[c] = [2]string{in["plaintext"], in["associated_data"]}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": c}})
	case "/v1/transit/decrypt/customer-key":
		p, ok := v.sealed[in["ciphertext"]]
		if !ok || p[1] != in["associated_data"] {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":["cipher: message authentication failed"]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"plaintext": p[0]}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestEncryptionAtRest drives /v1/x/encryption: stored data is sealed under
// the project's own key, a project moves its keys to its own Vault transit
// key, revoking that key makes the project's stored data unreadable at
// once, restoring it brings the data back, and rotation adds a version.
func TestEncryptionAtRest(t *testing.T) {
	vault := &transitFake{sealed: map[string][2]string{}}
	kms := httptest.NewServer(vault)
	defer kms.Close()
	t.Setenv("OPENBASE_KMS_ALLOW", "127.0.0.1/32")
	t.Setenv("OPENBASE_KMS_ALLOW_HTTP", "true")
	f := newStack(t)
	ctx := t.Context()

	type setting struct {
		Provider, KeyID string
		Vault           *struct{ Address, Mount, KeyName string }
		Keys            []struct {
			Version int
			KeyID   string
		}
	}
	var s setting
	f.json(ctx, "GET", "/v1/x/encryption", f.key, "").expect(t, 200, &s)
	if s.Provider != "local" {
		t.Fatalf("default provider %q", s.Provider)
	}

	// A recorded session: its recording is stored sealed.
	b := f.create(t, f.key, `{}`)
	c := dial(t, b.ConnectURL)
	sess := openPage(t, c)
	if _, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": "data:text/html,<title>sealed</title><p>Account page</p>"}, sess); msg != "" {
		t.Fatal(msg)
	}
	time.Sleep(3 * time.Second)
	_ = c.CloseNow()
	f.release(t, f.key, b.ID)
	recording := func() result { return f.json(ctx, "GET", "/v1/sessions/"+b.ID+"/recording", f.key, "") }
	waitFor(t, "the recording", 30*time.Second, func() bool {
		r := recording()
		return r.status == 200 && bytes.Contains(r.data, []byte("Account page"))
	})
	chunks, err := f.db.ObserveChunks(ctx, b.ID, "recording")
	if err != nil || len(chunks) == 0 {
		t.Fatalf("recording chunks: %v %v", chunks, err)
	}
	for _, id := range chunks {
		raw, err := os.ReadFile(filepath.Join(f.blobs, id)) // #nosec G304 -- the test's blob directory and a server UUID
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte("OBK1")) || bytes.Contains(raw, []byte("Account page")) {
			t.Fatalf("recording chunk %s is not sealed under the project's key", id)
		}
	}

	// Bad Vault settings are refused before anything changes.
	f.json(ctx, "PUT", "/v1/x/encryption", f.key, `{"provider":"vault","vault":{"address":"`+kms.URL+`","keyName":"customer-key","token":"wrong"}}`).expect(t, 424, nil)
	f.json(ctx, "PUT", "/v1/x/encryption", f.key, `{"provider":"vault","vault":{"address":"`+kms.URL+`","keyName":"","token":"s.customer-token"}}`).expect(t, 400, nil)
	f.json(ctx, "PUT", "/v1/x/encryption", f.key, `{"provider":"vault"}`).expect(t, 400, nil)
	f.json(ctx, "GET", "/v1/x/encryption", f.key, "").expect(t, 200, &s)
	if s.Provider != "local" {
		t.Fatalf("a refused setting changed the provider: %q", s.Provider)
	}

	// The project's keys move to its Vault key; the token is never shown.
	put := f.json(ctx, "PUT", "/v1/x/encryption", f.key, `{"provider":"vault","vault":{"address":"`+kms.URL+`","keyName":"customer-key","token":"s.customer-token"}}`)
	put.expect(t, 200, &s)
	if s.Provider != "vault" || s.Vault == nil || s.Vault.Mount != "transit" || len(s.Keys) == 0 || !strings.HasPrefix(s.Keys[0].KeyID, "vault:") {
		t.Fatalf("after switching to Vault: %+v", s)
	}
	if strings.Contains(string(put.data), "s.customer-token") {
		t.Fatal("the response shows the Vault token")
	}
	// Another project's setting is its own.
	var other setting
	f.json(ctx, "GET", "/v1/x/encryption", f.otherKey, "").expect(t, 200, &other)
	if other.Provider != "local" {
		t.Fatalf("another project's provider: %q", other.Provider)
	}
	r := recording()
	if r.status != 200 {
		t.Fatalf("recording under Vault: HTTP %d", r.status)
	}

	// The customer revokes the key: the project's stored data cannot be
	// read. Unwrapped data keys stay in memory for up to five minutes, so a
	// restarted control plane shows it without the wait.
	vault.revoked.Store(true)
	f.stop()
	f.start(t)
	if r := recording(); r.status != 424 {
		t.Fatalf("recording with the key revoked: HTTP %d %.200s", r.status, r.data)
	}
	if r := f.json(ctx, "GET", "/v1/x/encryption", f.key, ""); r.status != 200 {
		t.Fatalf("the setting is still readable: HTTP %d", r.status)
	}
	vault.revoked.Store(false)
	if r := recording(); r.status != 200 {
		t.Fatalf("recording with the key restored: HTTP %d", r.status)
	}

	// Rotation adds a version; older data stays readable.
	var rot struct{ Version int }
	f.json(ctx, "POST", "/v1/x/encryption/rotate", f.key, "").expect(t, 200, &rot)
	if rot.Version < 2 {
		t.Fatalf("rotated to version %d", rot.Version)
	}
	if r := recording(); r.status != 200 {
		t.Fatalf("recording after rotation: HTTP %d", r.status)
	}
	// And back to the installation's key.
	f.json(ctx, "PUT", "/v1/x/encryption", f.key, `{"provider":"local"}`).expect(t, 200, &s)
	if s.Provider != "local" {
		t.Fatalf("back to local: %+v", s)
	}
	vault.revoked.Store(true)
	if r := recording(); r.status != 200 {
		t.Fatalf("recording after leaving Vault: HTTP %d", r.status)
	}
}
