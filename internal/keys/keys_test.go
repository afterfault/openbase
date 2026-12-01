// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

const secret = "0123456789abcdef0123456789abcdef-test"

// memDB is an in-memory Store with the database's rules.
type memDB struct {
	mu        sync.Mutex
	providers map[string]store.KeyProvider
	keys      map[string][]store.ProjectKey
}

func newMemDB() *memDB {
	return &memDB{providers: map[string]store.KeyProvider{}, keys: map[string][]store.ProjectKey{}}
}

func (d *memDB) KeyProvider(_ context.Context, project string) (*store.KeyProvider, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.providers[project]
	if !ok {
		return nil, nil
	}
	return &p, nil
}

func (d *memDB) ProjectKey(_ context.Context, project string, version int) (store.ProjectKey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, k := range d.keys[project] {
		if k.Version == version {
			return k, nil
		}
	}
	return store.ProjectKey{}, contract.ErrNotFound
}

func (d *memDB) ProjectKeys(_ context.Context, project string) ([]store.ProjectKey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]store.ProjectKey(nil), d.keys[project]...), nil
}

func (d *memDB) AddProjectKey(_ context.Context, k store.ProjectKey, initial store.KeyProvider) (store.ProjectKey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.providers[k.ProjectID]; !ok {
		initial.ProjectID = k.ProjectID
		d.providers[k.ProjectID] = initial
	}
	if d.providers[k.ProjectID].KEKID != k.KEKID {
		return k, store.ErrKeysChanged
	}
	for _, have := range d.keys[k.ProjectID] {
		if have.Version == k.Version {
			return k, store.ErrKeysChanged
		}
	}
	k.CreatedAt = time.Now()
	d.keys[k.ProjectID] = append(d.keys[k.ProjectID], k)
	return k, nil
}

func (d *memDB) SwitchKeyProvider(_ context.Context, p store.KeyProvider, rewrapped []store.ProjectKey) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(rewrapped) != len(d.keys[p.ProjectID]) {
		return store.ErrKeysChanged
	}
	d.keys[p.ProjectID] = append([]store.ProjectKey(nil), rewrapped...)
	d.providers[p.ProjectID] = p
	return nil
}

// destroy is what starting a project's deletion does to its keys.
func (d *memDB) destroy(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.keys, project)
}

// memBlobs is an in-memory blob store.
type memBlobs struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (b *memBlobs) Put(_ context.Context, id string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string][]byte{}
	}
	b.m[id] = data
	return nil
}

func (b *memBlobs) Open(_ context.Context, id string) (io.ReadCloser, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, ok := b.m[id]
	if !ok {
		return nil, contract.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (b *memBlobs) Remove(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, id)
	return nil
}

func read(ctx context.Context, t *testing.T, b blob.Store, id string) ([]byte, error) {
	t.Helper()
	f, err := b.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// privateLine is long enough that random ciphertext never contains it: a
// short marker like "Jane" turns up in about one in twenty thousand sealed
// copies of private.
const privateLine = "Jane Doe, 1 Main Street, jane@example.com"

var private = bytes.Repeat([]byte(privateLine+"\n"), 5000)

func setup(t *testing.T, o Options) (*memDB, *memBlobs, *Manager, *Blobs) {
	t.Helper()
	db, raw := newMemDB(), &memBlobs{}
	m := New(secret, db, o)
	return db, raw, m, NewBlobs(raw, m)
}

func TestBlobsSealPerProject(t *testing.T) {
	db, raw, m, b := setup(t, Options{})
	ctx := t.Context()
	a, other := ForProject(ctx, "project-a"), ForProject(ctx, "project-b")
	if err := b.Put(a, "1", bytes.NewReader(private)); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(other, "2", bytes.NewReader(private)); err != nil {
		t.Fatal(err)
	}
	for id, data := range raw.m {
		if bytes.Contains(data, []byte(privateLine)) {
			t.Fatalf("blob %s is stored in the clear", id)
		}
	}
	if !bytes.HasPrefix(raw.m["1"], []byte("OBK1\x00\x00\x00\x01\x09project-a")) {
		t.Fatalf("header %q", raw.m["1"][:20])
	}
	got, err := read(ctx, t, b, "1")
	if err != nil || !bytes.Equal(got, private) {
		t.Fatalf("read back: %v", err)
	}
	if len(db.keys["project-a"]) != 1 || len(db.keys["project-b"]) != 1 || bytes.Equal(db.keys["project-a"][0].Wrapped, db.keys["project-b"][0].Wrapped) {
		t.Fatal("each project gets its own data key")
	}

	t.Run("a header changed to another project does not open", func(t *testing.T) {
		alt := bytes.Replace(raw.m["1"], []byte("project-a"), []byte("project-b"), 1)
		raw.m["x"] = alt
		if got, err := read(ctx, t, b, "x"); err == nil || bytes.Contains(got, []byte("Jane")) {
			t.Fatalf("opened under the other project's key: %v", err)
		}
	})
	t.Run("a wrapped key moved to another project does not unwrap", func(t *testing.T) {
		db2, _, m2, _ := setup(t, Options{})
		k := db.keys["project-a"][0]
		k.ProjectID = "project-c"
		db2.keys["project-c"] = []store.ProjectKey{k}
		if _, err := m2.dataKey(ctx, "project-c", 1); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("another secret cannot unwrap", func(t *testing.T) {
		m2 := New(secret+"-other", db, Options{})
		if _, err := read(ctx, t, NewBlobs(raw, m2), "1"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("crypto-shred", func(t *testing.T) {
		// The data key is cached; destroying it still takes effect at once.
		if _, err := read(ctx, t, b, "2"); err != nil {
			t.Fatal(err)
		}
		db.destroy("project-b")
		if _, err := read(ctx, t, b, "2"); !errors.Is(err, ErrDestroyed) {
			t.Fatalf("got %v", err)
		}
		if _, err := read(ctx, t, b, "1"); err != nil {
			t.Fatalf("another project's data went with it: %v", err)
		}
		_ = m
	})
	t.Run("rotation", func(t *testing.T) {
		v, err := m.Rotate(ctx, "project-a")
		if err != nil || v != 2 {
			t.Fatalf("rotate: %d %v", v, err)
		}
		if err := b.Put(a, "3", strings.NewReader("after rotation")); err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw.m["3"], []byte("OBK1\x00\x00\x00\x02")) {
			t.Fatal("new data is not sealed under the new version")
		}
		for _, id := range []string{"1", "3"} {
			if _, err := read(ctx, t, b, id); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
	})
	t.Run("truncated", func(t *testing.T) {
		raw.m["t"] = raw.m["1"][:len(raw.m["1"])-10]
		if _, err := read(ctx, t, b, "t"); !errors.Is(err, blob.ErrSealed) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestBlobsOutsideProjects(t *testing.T) {
	_, raw, _, b := setup(t, Options{})
	ctx := t.Context()
	if err := b.Put(ctx, "i", bytes.NewReader(private)); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw.m["i"], []byte("OBI1")) || bytes.Contains(raw.m["i"], []byte(privateLine)) {
		t.Fatal("an object outside projects is not sealed")
	}
	if got, err := read(ctx, t, b, "i"); err != nil || !bytes.Equal(got, private) {
		t.Fatalf("read back: %v", err)
	}
	// Objects with no header are refused, and served as they are only
	// with AllowUnsealed.
	_, _, _, migrating := setup(t, Options{AllowUnsealed: true})
	for _, old := range []string{"", "ab", "plain text from before", "OBS1 sealed by its owner"} {
		raw.m["old"] = []byte(old)
		if got, err := read(ctx, t, b, "old"); !errors.Is(err, ErrUnsealed) {
			t.Fatalf("%q: served without AllowUnsealed: %q %v", old, got, err)
		}
		migrating.inner = raw
		if got, err := read(ctx, t, migrating, "old"); err != nil || string(got) != old {
			t.Fatalf("%q: %q %v", old, got, err)
		}
	}
}

// TestObjectsAreBoundToProjectAndID checks that a sealed object opens only
// under its own id, and that a project's read refuses another project's
// object and an unencrypted one.
func TestObjectsAreBoundToProjectAndID(t *testing.T) {
	_, raw, _, b := setup(t, Options{})
	ctx := t.Context()
	a, other := ForProject(ctx, "project-a"), ForProject(ctx, "project-b")
	if err := b.Put(a, "a-obj", bytes.NewReader(private)); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(a, "a-obj2", strings.NewReader("other object")); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(other, "b-obj", bytes.NewReader([]byte("project b data"))); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(ctx, "i-obj", strings.NewReader("installation object")); err != nil {
		t.Fatal(err)
	}
	// Someone with write access to blob storage copies project A's object
	// over project B's object id; project B's request reads it.
	raw.m["b-obj"] = raw.m["a-obj"]
	if got, err := read(other, t, b, "b-obj"); !errors.Is(err, ErrOtherProject) || bytes.Contains(got, []byte("Jane")) {
		t.Errorf("project A's object opened under project B's id and context: %v", err)
	}
	// Read without a project context, the id binding still refuses it.
	if got, err := read(ctx, t, b, "b-obj"); !errors.Is(err, blob.ErrSealed) || bytes.Contains(got, []byte("Jane")) {
		t.Errorf("project A's object opened under another id: %v", err)
	}
	// Within one project, objects cannot be swapped either.
	raw.m["a-obj2"] = raw.m["a-obj"]
	if got, err := read(a, t, b, "a-obj2"); !errors.Is(err, blob.ErrSealed) || bytes.Contains(got, []byte("Jane")) {
		t.Errorf("an object opened under another id of its project: %v", err)
	}
	raw.m["i-obj2"] = raw.m["i-obj"]
	if _, err := read(ctx, t, b, "i-obj2"); !errors.Is(err, blob.ErrSealed) {
		t.Errorf("an installation object opened under another id: %v", err)
	}
	// Or replaces it with plain bytes.
	raw.m["b-obj"] = []byte("forged content, no header")
	if got, err := read(other, t, b, "b-obj"); !errors.Is(err, ErrUnsealed) {
		t.Errorf("an unsealed object was served for a project context: %q %v", got, err)
	}
	if got, err := read(a, t, b, "a-obj"); err != nil || !bytes.Equal(got, private) {
		t.Errorf("the original no longer opens: %v", err)
	}
}

// transit is a fake Vault transit engine.
type transit struct {
	mu      sync.Mutex
	token   string
	mount   string
	key     string
	denied  bool
	sealed  map[string][2][]byte // ciphertext -> plaintext, associated data
	calls   int
	headers http.Header
}

func (v *transit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	v.headers = r.Header.Clone()
	if v.denied || r.Header.Get("X-Vault-Token") != v.token {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"errors":["permission denied"]}`)
		return
	}
	var in struct {
		Plaintext, Ciphertext, AssociatedData string
	}
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	in.Plaintext, in.Ciphertext, in.AssociatedData = body["plaintext"], body["ciphertext"], body["associated_data"]
	aad, _ := base64.StdEncoding.DecodeString(in.AssociatedData)
	switch r.URL.Path {
	case "/v1/" + v.mount + "/encrypt/" + v.key:
		plain, _ := base64.StdEncoding.DecodeString(in.Plaintext)
		id := make([]byte, 16)
		_, _ = rand.Read(id)
		ct := "vault:v1:" + hex.EncodeToString(id)
		v.sealed[ct] = [2][]byte{plain, aad}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": ct}})
	case "/v1/" + v.mount + "/decrypt/" + v.key:
		s, ok := v.sealed[in.Ciphertext]
		if !ok || !bytes.Equal(s[1], aad) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"errors":["cipher: message authentication failed"]}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"plaintext": base64.StdEncoding.EncodeToString(s[0])}})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"errors":["no handler for route"]}`)
	}
}

func TestVaultTransit(t *testing.T) {
	const token = "hvs.test-token-never-shown"
	v := &transit{token: token, mount: "secrets/transit", key: "openbase", sealed: map[string][2][]byte{}}
	srv := httptest.NewServer(v)
	defer srv.Close()
	db, raw, m, b := setup(t, Options{AllowHTTP: true, Allow: []string{"127.0.0.0/8"}})
	ctx := t.Context()
	a := ForProject(ctx, "project-a")
	// Data sealed under the local key before the switch stays readable.
	if err := b.Put(a, "before", bytes.NewReader(private)); err != nil {
		t.Fatal(err)
	}
	cfg := VaultConfig{Address: srv.URL, Mount: "/secrets/transit/", KeyName: "openbase", Namespace: "team/prod", Token: token}
	if err := m.UseVault(ctx, "project-a", cfg); err != nil {
		t.Fatal(err)
	}
	if v.headers.Get("X-Vault-Namespace") != "team/prod" {
		t.Fatal("the namespace was not sent")
	}
	if k := db.keys["project-a"][0]; !bytes.HasPrefix(k.Wrapped, []byte("vault:v1:")) || !strings.HasPrefix(k.KEKID, "vault:") {
		t.Fatalf("the data key was not rewrapped by Vault: %s", k.KEKID)
	}
	if p := db.providers["project-a"]; bytes.Contains(p.SealedToken, []byte(token)) {
		t.Fatal("the Vault token is stored in the clear")
	}
	if err := b.Put(a, "after", strings.NewReader("sealed under a Vault-wrapped key")); err != nil {
		t.Fatal(err)
	}
	m.Forget("project-a")
	for _, id := range []string{"before", "after"} {
		if _, err := read(ctx, t, b, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	s, err := m.Describe(ctx, "project-a")
	if err != nil || s.Provider != Vault || s.Vault.Mount != "secrets/transit" || len(s.Keys) != 1 {
		t.Fatalf("describe: %+v %v", s, err)
	}
	if out, _ := json.Marshal(s); bytes.Contains(out, []byte(token)) {
		t.Fatal("the setting shows the token")
	}

	t.Run("revoked", func(t *testing.T) {
		v.mu.Lock()
		v.denied = true
		v.mu.Unlock()
		defer func() { v.mu.Lock(); v.denied = false; v.mu.Unlock() }()
		m.Forget("project-a")
		_, err := read(ctx, t, b, "after")
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("got %v", err)
		}
		if strings.Contains(err.Error(), token) {
			t.Fatal("the error shows the token")
		}
		if err := b.Put(ForProject(ctx, "project-a"), "new", strings.NewReader("x")); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("a write under a revoked key: %v", err)
		}
	})
	t.Run("a key that does not work is refused before switching", func(t *testing.T) {
		bad := cfg
		bad.KeyName = "missing"
		if err := m.UseVault(ctx, "project-a", bad); !errors.Is(err, ErrVaultKey) {
			t.Fatalf("got %v", err)
		}
		bad = cfg
		bad.Token = "hvs.wrong"
		if err := m.UseVault(ctx, "project-a", bad); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("got %v", err)
		}
		if db.providers["project-a"].KEKID != s.KeyID {
			t.Fatal("a failed switch changed the setting")
		}
	})
	t.Run("back to local", func(t *testing.T) {
		if err := m.UseLocal(ctx, "project-a"); err != nil {
			t.Fatal(err)
		}
		v.mu.Lock()
		v.denied = true
		v.mu.Unlock()
		m.Forget("project-a")
		if _, err := read(ctx, t, b, "after"); err != nil {
			t.Fatalf("local no longer needs Vault: %v", err)
		}
	})
	t.Run("private addresses need OPENBASE_KMS_ALLOW", func(t *testing.T) {
		_, _, strict, _ := setup(t, Options{AllowHTTP: true})
		if err := strict.UseVault(ctx, "project-z", cfg); !errors.Is(err, ErrAddressDenied) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("settings are checked", func(t *testing.T) {
		for _, c := range []VaultConfig{
			{Address: "ftp://vault", KeyName: "k", Token: "t"},
			{Address: srv.URL + "/v1/x", KeyName: "k", Token: "t"},
			{Address: srv.URL, KeyName: "../k", Token: "t"},
			{Address: srv.URL, Mount: "a/../b c", KeyName: "k", Token: "t"},
			{Address: srv.URL, KeyName: "k", Token: ""},
			{Address: srv.URL, KeyName: "k", Token: "a\nb"},
		} {
			if err := m.UseVault(ctx, "project-y", c); !errors.Is(err, ErrInvalid) {
				t.Fatalf("%+v: %v", c, err)
			}
		}
		if _, err := CheckVault(VaultConfig{Address: "http://vault.example.com", KeyName: "k", Token: "t"}, false); err == nil {
			t.Fatal("http without OPENBASE_KMS_ALLOW_HTTP")
		}
	})
	_ = raw
}
