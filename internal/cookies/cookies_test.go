// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package cookies

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDomain(t *testing.T) {
	for in, want := range map[string]string{"example.com": "example.com", ".Example.COM.": "example.com", "app.example.co.uk": "app.example.co.uk",
		"bücher.example": "xn--bcher-kva.example", "BÜCHER.example": "xn--bcher-kva.example", "ｅｘａｍｐｌｅ.com": "example.com"} {
		if got, err := Domain(in); err != nil || got != want {
			t.Errorf("Domain(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "com", "co.uk", "github.io", "127.0.0.1", "::1", "*.example.com", "example.com/x", "user@example.com", "a..com", "example.com:443", "exa_mple.com\u0000", "ex ample.com", "xn--a.com", "例え"} {
		if _, err := Domain(bad); err == nil {
			t.Errorf("Domain accepted %q", bad)
		}
	}
}

func TestMatches(t *testing.T) {
	for host, want := range map[string]bool{
		"example.com": true, ".example.com": true, "sub.example.com": true, ".a.b.example.com": true,
		"badexample.com": false, "example.com.evil.net": false, ".com": false, "other.org": false, "xample.com": false,
	} {
		if Matches(host, "example.com") != want {
			t.Errorf("Matches(%q) = %v", host, !want)
		}
	}
	// Importing a subdomain never takes the parent's cookies.
	if Matches(".example.com", "app.example.com") || !Matches("x.app.example.com", "app.example.com") {
		t.Error("subdomain scoping")
	}
}

type row struct {
	host, name, value, path string
	expires                 time.Time
	secure, httpOnly        bool
	sameSite                int
	plain                   bool
	partition               string
}

const unixTo1601 = 11644473600

// profile writes a Chrome-shaped cookie database whose values are encrypted
// with the Linux v10 scheme; meta selects the schema version.
func profile(t *testing.T, meta int, rows []row, tamper bool) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "Network"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "Network", "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR)",
		"CREATE TABLE cookies(creation_utc INTEGER NOT NULL, host_key TEXT NOT NULL, top_frame_site_key TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, value TEXT NOT NULL, encrypted_value BLOB NOT NULL, path TEXT NOT NULL, expires_utc INTEGER NOT NULL, is_secure INTEGER NOT NULL, is_httponly INTEGER NOT NULL, samesite INTEGER NOT NULL DEFAULT -1)",
		fmt.Sprintf("INSERT INTO meta VALUES('version','%d')", meta),
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range rows {
		var exp int64
		if !r.expires.IsZero() {
			exp = (r.expires.Unix() + unixTo1601) * 1e6
		}
		plain, enc := "", []byte{}
		if r.plain {
			plain = r.value
		} else {
			v := []byte(r.value)
			if meta >= 24 {
				h := sha256.Sum256([]byte(r.host))
				if tamper {
					h = sha256.Sum256([]byte("other.example"))
				}
				v = append(h[:], v...)
			}
			if enc, err = EncryptCBC(LinuxV10Password, 1, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO cookies(creation_utc,host_key,top_frame_site_key,name,value,encrypted_value,path,expires_utc,is_secure,is_httponly,samesite) VALUES(1,?,?,?,?,?,?,?,?,?,?)",
			r.host, r.partition, r.name, plain, enc, r.path, exp, r.secure, r.httpOnly, r.sameSite); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func linux() Decrypter {
	return &CBC{Iterations: 1, V10: func() ([]byte, error) { return LinuxV10Password, nil }}
}

func TestReadScopesToTheDomain(t *testing.T) {
	future := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	rows := []row{
		{host: ".example.com", name: "sid", value: "secret-root", path: "/", expires: future, secure: true, httpOnly: true, sameSite: 1},
		{host: "example.com", name: "host", value: "secret-host", path: "/app", secure: true, sameSite: -1},
		{host: "sub.example.com", name: "sub", value: "secret-sub", path: "/", expires: future, sameSite: 2},
		{host: "legacy.example.com", name: "plain", value: "secret-plain", path: "/", plain: true, sameSite: 0, secure: true},
		{host: ".badexample.com", name: "x", value: "leak-1", path: "/", expires: future},
		{host: "example.com.evil.net", name: "x", value: "leak-2", path: "/", expires: future},
		{host: ".com", name: "x", value: "leak-3", path: "/", expires: future},
		{host: "other.org", name: "x", value: "leak-4", path: "/", expires: future},
		{host: ".example.com", name: "old", value: "leak-expired", path: "/", expires: time.Now().Add(-time.Hour)},
		{host: "example.com", name: "chips", value: "leak-partitioned", path: "/", expires: future, secure: true, partition: "https://embedder.net"},
	}
	for _, meta := range []int{18, 24} {
		got, err := ReadFile(t.Context(), profile(t, meta, rows, false), "Example.com", linux())
		if err != nil {
			t.Fatalf("meta %d: %v", meta, err)
		}
		byName := map[string]Cookie{}
		for _, c := range got {
			if !Matches(c.Domain, "example.com") || strings.HasPrefix(c.Value.v, "leak") {
				t.Fatalf("meta %d: imported %s from %s", meta, c.Name, c.Domain)
			}
			byName[c.Name] = c
		}
		if len(got) != 4 {
			t.Fatalf("meta %d: got %d cookies, want 4", meta, len(got))
		}
		sid := byName["sid"]
		if sid.Value.v != "secret-root" || !sid.Secure || !sid.HTTPOnly || sid.SameSite != "Lax" || !sid.Expires.Equal(future) || sid.HostOnly() {
			t.Fatalf("meta %d: sid = %+v (%s)", meta, sid, sid.Value.v)
		}
		if h := byName["host"]; h.Value.v != "secret-host" || !h.HostOnly() || !h.Expires.IsZero() || h.SameSite != "" {
			t.Fatalf("meta %d: host-only session cookie = %+v", meta, h)
		}
		if byName["plain"].Value.v != "secret-plain" || byName["sub"].SameSite != "Strict" {
			t.Fatalf("meta %d: plain or sub cookie wrong", meta)
		}
		params := Params(got)
		for _, p := range params {
			switch p["name"] {
			case "host":
				if p["url"] != "https://example.com/app" || p["domain"] != nil || p["expires"] != nil {
					t.Fatalf("host-only params %v", p)
				}
			case "sid":
				if p["domain"] != ".example.com" || p["url"] != nil || p["sameSite"] != "Lax" || p["expires"] != float64(future.Unix()) {
					t.Fatalf("domain cookie params %v", p)
				}
			}
		}
	}
	// Importing a subdomain leaves the parent's cookies behind.
	got, err := ReadFile(t.Context(), profile(t, 24, rows, false), "sub.example.com", linux())
	if err != nil || len(got) != 1 || got[0].Name != "sub" {
		t.Fatalf("subdomain import: %d cookies, %v", len(got), err)
	}
}

func TestReadRejectsValuesBoundToAnotherDomain(t *testing.T) {
	dir := profile(t, 24, []row{{host: ".example.com", name: "sid", value: "secret-moved", path: "/", sameSite: -1}}, true)
	_, err := ReadFile(t.Context(), dir, "example.com", linux())
	if err == nil || strings.Contains(err.Error(), "secret-moved") {
		t.Fatalf("a value bound to another host key was accepted or leaked: %v", err)
	}
}

func TestReadFailures(t *testing.T) {
	if _, err := ReadFile(t.Context(), t.TempDir(), "example.com", linux()); err == nil || !strings.Contains(err.Error(), "no Chrome cookie database") {
		t.Fatalf("missing database: %v", err)
	}
	dir := profile(t, 24, []row{{host: ".example.com", name: "sid", value: "secret-v", path: "/"}}, false)
	wrong := &CBC{Iterations: 1, V10: func() ([]byte, error) { return []byte("not-peanuts"), nil }}
	if _, err := ReadFile(t.Context(), dir, "example.com", wrong); err == nil || strings.Contains(err.Error(), "secret-v") {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := ReadFile(t.Context(), dir, "com", linux()); err == nil {
		t.Fatal("read cookies for a public suffix")
	}
	if _, err := Read(t.Context(), Source{Browser: "firefox", Profile: dir}, "example.com"); err == nil {
		t.Fatal("accepted an unsupported browser")
	}
}

func TestValueNeverPrints(t *testing.T) {
	c := Cookie{Domain: ".example.com", Name: "sid", Path: "/", Value: Value{"hunter2-secret"}}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s %q %x", c, c, c, c.Value, c.Value, c.Value), string(b), c.Value.String(),
		fmt.Errorf("wrapped: %v", c).Error()} {
		if strings.Contains(s, "hunter2") || strings.Contains(s, fmt.Sprintf("%x", "hunter2")) {
			t.Fatalf("cookie value printed: %s", s)
		}
	}
	if c.Value.Len() != len("hunter2-secret") {
		t.Fatal("Len")
	}
}

func TestGCM(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	b, _ := aes.NewCipher(key)
	a, _ := cipher.NewGCM(b)
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	v := append(append([]byte("v10"), nonce...), a.Seal(nil, nonce, []byte("value"), nil)...)
	if got, err := (GCM{Key: key}).Decrypt(v); err != nil || string(got) != "value" {
		t.Fatalf("GCM decrypt: %q %v", got, err)
	}
	v[len(v)-1] ^= 1
	if _, err := (GCM{Key: key}).Decrypt(v); err == nil {
		t.Fatal("accepted a tampered value")
	}
	if _, err := (GCM{Key: key}).Decrypt([]byte("v20xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")); !errors.Is(err, ErrAppBound) {
		t.Fatalf("v20: %v", err)
	}
}
