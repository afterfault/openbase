// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package logins

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/browser"
)

// memStore is a secret store in memory.
type memStore struct {
	key  string
	fail error
}

func (m *memStore) get() ([]byte, error) {
	if m.fail != nil {
		return nil, m.fail
	}
	if m.key == "" {
		return nil, errNoKey
	}
	return decodeKey(m.key)
}

func (m *memStore) set(k []byte) error {
	if m.fail != nil {
		return m.fail
	}
	m.key = encodeKey(k)
	return nil
}

// useStore makes s the secret store for the rest of the test.
func useStore(t *testing.T, s keyStore) {
	t.Helper()
	reset := func(s keyStore) {
		keyMu.Lock()
		store, key, keyErr, keyTried = s, nil, nil, false
		keyMu.Unlock()
	}
	old := store
	reset(s)
	t.Cleanup(func() { reset(old) })
}

// Tests never touch the real keyring.
func TestMain(m *testing.M) {
	store = &memStore{}
	os.Exit(m.Run())
}

const secretValue = "s3cr3t-cookie-value"

func save(t *testing.T, dir string) {
	t.Helper()
	after := browser.State{Cookies: []browser.StateCookie{{Name: "sid", Value: secretValue, Domain: ".example.com", Path: "/"}}}
	if changed, err := Update(dir, "work", browser.State{}, after); err != nil || !changed {
		t.Fatalf("update: %v %v", changed, err)
	}
}

func TestSavedLoginsAreEncrypted(t *testing.T) {
	ks := &memStore{}
	useStore(t, ks)
	dir := t.TempDir()
	save(t, dir)
	if ks.key == "" {
		t.Fatal("no key was put in the store")
	}
	raw, err := os.ReadFile(Path(dir, "work"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, aesMagic) || bytes.Contains(raw, []byte(secretValue)) || bytes.Contains(raw, []byte("example.com")) {
		t.Fatalf("the file is not encrypted: %q", raw)
	}
	if Plain() != "" {
		t.Fatalf("Plain with a store: %q", Plain())
	}
	st, err := Load(dir, "work")
	if err != nil || len(st.Cookies) != 1 || st.Cookies[0].Value != secretValue {
		t.Fatalf("load: %+v %v", st, err)
	}
	// Another process (a new daemon) reads it with the stored key.
	useStore(t, ks)
	if st, err := Load(dir, "work"); err != nil || len(st.Cookies) != 1 {
		t.Fatalf("load in a new process: %+v %v", st, err)
	}
	// Another machine's key cannot.
	useStore(t, &memStore{})
	if _, err := Load(dir, "work"); err == nil || !strings.Contains(err.Error(), "cannot be decrypted") {
		t.Fatalf("load with another key: %v", err)
	}
	// Nor can a machine whose keyring is gone.
	useStore(t, nil)
	if _, err := Load(dir, "work"); err == nil || !strings.Contains(err.Error(), "keyring") {
		t.Fatalf("load with no keyring: %v", err)
	}
}

func TestSavedLoginsWithoutAKeyringArePlain(t *testing.T) {
	for name, s := range map[string]keyStore{"none": nil, "failing": &memStore{fail: errors.New("no D-Bus session")}} {
		t.Run(name, func(t *testing.T) {
			useStore(t, s)
			dir := t.TempDir()
			save(t, dir)
			raw, err := os.ReadFile(Path(dir, "work"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(raw, []byte("{")) || !bytes.Contains(raw, []byte(secretValue)) {
				t.Fatalf("want plain JSON: %q", raw)
			}
			fi, _ := os.Stat(Path(dir, "work"))
			if fi.Mode().Perm() != 0o600 {
				t.Fatalf("mode %v", fi.Mode().Perm())
			}
			if why := Plain(); !strings.Contains(why, "plain JSON") {
				t.Fatalf("Plain: %q", why)
			}
			if st, err := Load(dir, "work"); err != nil || len(st.Cookies) != 1 {
				t.Fatalf("load: %+v %v", st, err)
			}
			// A keyring that turns up later encrypts the next save and still
			// reads the plain file.
			useStore(t, &memStore{})
			if st, err := Load(dir, "work"); err != nil || len(st.Cookies) != 1 {
				t.Fatalf("load the plain file with a keyring: %+v %v", st, err)
			}
		})
	}
}

func TestLoginsFolderIsTightened(t *testing.T) {
	useStore(t, &memStore{})
	dir := t.TempDir()
	logins := filepath.Join(dir, "logins")
	if err := os.Mkdir(logins, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logins, 0o755); err != nil { // past the umask
		t.Fatal(err)
	}
	save(t, dir)
	fi, err := os.Stat(logins)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("logins folder mode %v, want 0700", fi.Mode().Perm())
	}
}

// shareMachineKey makes every process of a test encrypt with one key, as
// processes on one machine do, without the real keyring.
func shareMachineKey(t *testing.T) {
	t.Helper()
	useStore(t, &memStore{key: encodeKey([]byte("0123456789abcdef0123456789abcdef"))})
}
