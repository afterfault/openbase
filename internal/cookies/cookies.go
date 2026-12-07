// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package cookies reads one site's cookies from a local Chrome profile for
// openbase login --import-from chrome. It is experimental and off by default.
//
// Cookie values are secrets. They are held in Value, which never prints or
// marshals its contents, and leave this package only through Params, which
// builds the CDP command that writes them into an OpenBase context.
package cookies

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1" //nolint:gosec // Chrome derives its cookie key with PBKDF2-SHA1
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/internal/hostmatch"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	_ "modernc.org/sqlite" // the database/sql driver for Chrome's cookie store
)

// Value is a cookie value that cannot be printed, logged or marshalled by
// accident.
type Value struct{ v string }

const redacted = "[redacted]"

// String prints the placeholder, never the value.
func (Value) String() string { return redacted }

// GoString prints the placeholder for %#v.
func (Value) GoString() string { return redacted }

// Format prints the placeholder for every verb.
func (Value) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalJSON encodes the placeholder.
func (Value) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// MarshalText encodes the placeholder.
func (Value) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Len is the length of the value in bytes.
func (v Value) Len() int { return len(v.v) }

// Cookie is one cookie of the profile.
type Cookie struct {
	// Domain is Chrome's host key: "example.com" for a host-only cookie and
	// ".example.com" for one sent to subdomains too.
	Domain, Name, Path string
	Value              Value
	Secure, HTTPOnly   bool
	// SameSite is "", "None", "Lax" or "Strict".
	SameSite string
	// Expires is zero for a session cookie.
	Expires time.Time
}

// HostOnly reports a cookie that is sent to its exact host only.
func (c Cookie) HostOnly() bool { return !strings.HasPrefix(c.Domain, ".") }

// Domain validates the domain a user asked to import: a registrable domain or
// one of its subdomains, never an IP address or a public suffix. An
// internationalised name is returned in its ASCII (punycode) form, the form
// Chrome stores in host_key.
func Domain(d string) (string, error) {
	d = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(d), "."), ".")
	if d == "" || strings.ContainsAny(d, "/:*?#@ \\[]") || strings.Contains(d, "..") {
		return "", errors.New("--domain takes a host name such as example.com")
	}
	if net.ParseIP(d) == nil {
		ascii, err := idna.Lookup.ToASCII(d)
		if err != nil {
			return "", errors.New("--domain takes a host name such as example.com")
		}
		d = ascii
	}
	d = strings.ToLower(d)
	if net.ParseIP(d) != nil {
		return "", errors.New("--domain must be a domain name, not an IP address")
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(d); err != nil {
		return "", fmt.Errorf("--domain %s is a public suffix; name the site's own domain", d)
	}
	return d, nil
}

// Matches reports whether a cookie with Chrome host key hostKey belongs to
// domain or one of its subdomains. A cookie for a parent domain (.com, or
// example.com when importing app.example.com) does not match.
func Matches(hostKey, domain string) bool {
	return hostmatch.Under(strings.TrimPrefix(hostKey, "."), domain)
}

// Decrypter turns an encrypted_value into the plaintext cookie value.
type Decrypter interface {
	Decrypt(encrypted []byte) ([]byte, error)
}

// errValue never carries the value or its ciphertext.
var errValue = errors.New("a cookie value could not be decrypted")

// CBC is Chrome's Linux and macOS scheme: "v10" or "v11", then AES-128-CBC
// with a PBKDF2-SHA1 key and an IV of 16 spaces.
type CBC struct {
	// V10 and V11 return the password behind each version; V11 may be nil.
	V10, V11   func() ([]byte, error)
	Iterations int
	keys       map[string][]byte
}

// LinuxV10Password is the fixed password Chrome on Linux uses without a keyring.
var LinuxV10Password = []byte("peanuts")

func (c *CBC) key(version string) ([]byte, error) {
	if k := c.keys[version]; k != nil {
		return k, nil
	}
	src := c.V10
	if version == "v11" {
		src = c.V11
	}
	if src == nil {
		return nil, fmt.Errorf("cookies encrypted as %s need a keyring this platform does not provide", version)
	}
	pw, err := src()
	if err != nil {
		return nil, err
	}
	k, err := pbkdf2.Key(sha1.New, string(pw), []byte("saltysalt"), c.Iterations, 16)
	if err != nil {
		return nil, err
	}
	if c.keys == nil {
		c.keys = map[string][]byte{}
	}
	c.keys[version] = k
	return k, nil
}

// Decrypt implements Decrypter.
func (c *CBC) Decrypt(v []byte) ([]byte, error) {
	if len(v) < 3+aes.BlockSize || (string(v[:3]) != "v10" && string(v[:3]) != "v11") {
		return nil, errValue
	}
	k, err := c.key(string(v[:3]))
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	data := v[3:]
	if len(data)%aes.BlockSize != 0 {
		return nil, errValue
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(b, bytes.Repeat([]byte{' '}, aes.BlockSize)).CryptBlocks(out, data)
	n := int(out[len(out)-1])
	if n == 0 || n > aes.BlockSize || n > len(out) || !bytes.Equal(out[len(out)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
		return nil, errValue
	}
	return out[:len(out)-n], nil
}

// EncryptCBC is the inverse of CBC.Decrypt for the v10 key, for tests and fixtures.
func EncryptCBC(password []byte, iterations int, plain []byte) ([]byte, error) {
	k, err := pbkdf2.Key(sha1.New, string(password), []byte("saltysalt"), iterations, 16)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	n := aes.BlockSize - len(plain)%aes.BlockSize
	data := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(n)}, n)...)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(b, bytes.Repeat([]byte{' '}, aes.BlockSize)).CryptBlocks(out, data)
	return append([]byte("v10"), out...), nil
}

// GCM is Chrome's Windows scheme: "v10", a 12-byte nonce, then AES-256-GCM
// with the key from Local State. "v20" values use app-bound encryption,
// which only Chrome itself can undo.
type GCM struct{ Key []byte }

// ErrAppBound reports Chrome's app-bound (v20) cookie encryption.
var ErrAppBound = errors.New("this browser encrypts cookies with app-bound encryption (v20), which other programs cannot read; " +
	"use openbase login without --import-from and sign in once in the live view instead")

// Decrypt implements Decrypter.
func (g GCM) Decrypt(v []byte) ([]byte, error) {
	if len(v) >= 3 && string(v[:3]) == "v20" {
		return nil, ErrAppBound
	}
	if len(v) < 3+12+16 || string(v[:3]) != "v10" {
		return nil, errValue
	}
	b, err := aes.NewCipher(g.Key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	out, err := a.Open(nil, v[3:15], v[15:], nil)
	if err != nil {
		return nil, errValue
	}
	return out, nil
}

// Browsers are the browsers whose profiles cookie import reads: the name
// --from takes, and the name people know the browser by.
var Browsers = map[string]string{"chrome": "Chrome", "edge": "Edge", "brave": "Brave", "chromium": "Chromium"}

// browserOrder is the order Installed lists them in.
var browserOrder = []string{"chrome", "edge", "brave", "chromium"}

// Installed lists the browsers of Browsers whose Default profile on this
// machine has a cookie database, in a fixed order.
func Installed() []string {
	var out []string
	for _, b := range browserOrder {
		p, err := DefaultProfile(b)
		if err != nil {
			continue
		}
		if _, err := cookieFile(p); err == nil {
			out = append(out, b)
		}
	}
	return out
}

// Source is a Chrome profile directory and how to decrypt it.
type Source struct {
	// Browser is a key of Browsers.
	Browser string
	// Profile is the profile directory, such as .../Google/Chrome/Default.
	Profile string
}

// DefaultProfile is the Default profile of the browser on this machine.
func DefaultProfile(browser string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return defaultProfile(home, browser)
}

// cookieFile finds the profile's cookie database (Network/Cookies since Chrome 96).
func cookieFile(profile string) (string, error) {
	for _, p := range []string{filepath.Join(profile, "Network", "Cookies"), filepath.Join(profile, "Cookies")} {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("no Chrome cookie database in %s; pass --profile with the profile directory", profile)
}

// Read returns the profile's unexpired cookies for domain and its subdomains.
func Read(ctx context.Context, src Source, domain string) ([]Cookie, error) {
	if _, ok := Browsers[src.Browser]; !ok {
		return nil, errors.New("--import-from supports chrome, edge, brave and chromium")
	}
	d, err := keyring(ctx, src)
	if err != nil {
		return nil, err
	}
	return ReadFile(ctx, src.Profile, domain, d)
}

// ReadFile reads the cookie database in profile with a given Decrypter.
func ReadFile(ctx context.Context, profile, domain string, d Decrypter) ([]Cookie, error) {
	domain, err := Domain(domain)
	if err != nil {
		return nil, err
	}
	list, _, err := readDB(ctx, profile, func(host string) bool { return Matches(host, domain) }, d, false)
	return list, err
}

// openDB opens a private copy of the profile's cookie database (Chrome holds
// the database open) and returns it with its schema version and a cleanup.
func openDB(profile string) (*sql.DB, int, func(), error) {
	db, err := cookieFile(profile)
	if err != nil {
		return nil, 0, nil, err
	}
	tmp, err := os.MkdirTemp("", "openbase-cookies-*")
	if err != nil {
		return nil, 0, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	copied := filepath.Join(tmp, "Cookies")
	for _, suffix := range []string{"", "-wal", "-journal"} {
		if err := copyFile(db+suffix, copied+suffix); err != nil && (suffix == "" || !errors.Is(err, fs.ErrNotExist)) {
			cleanup()
			return nil, 0, nil, fmt.Errorf("%w: %w", ErrLocked, err)
		}
	}
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(copied)+"?mode=ro")
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	meta := 0
	var mv string
	if err := conn.QueryRowContext(context.Background(), "SELECT value FROM meta WHERE key='version'").Scan(&mv); err == nil {
		meta, _ = strconv.Atoi(mv)
	}
	return conn, meta, func() { _ = conn.Close(); cleanup() }, nil
}

// ErrLocked means the cookie database could not be copied: on Windows the
// browser keeps it locked while it runs.
var ErrLocked = errors.New("could not copy the cookie database (on Windows the browser keeps it locked while it runs)")

// cookieRows selects the unpartitioned cookies. Partitioned (CHIPS) cookies
// belong to one top-level site; written back as plain cookies they would be
// sent everywhere, so they are left out. Databases from before
// partitioning have no top_frame_site_key column.
func cookieRows(ctx context.Context, conn *sql.DB, columns string) (*sql.Rows, error) {
	rows, err := conn.QueryContext(ctx, "SELECT "+columns+" FROM cookies WHERE top_frame_site_key = ''") //nolint:gosec // columns come from this package's callers, never from input
	if err != nil {
		rows, err = conn.QueryContext(ctx, "SELECT "+columns+" FROM cookies") //nolint:gosec // as above
	}
	if err != nil {
		return nil, fmt.Errorf("unexpected Chrome cookie database: %w", err)
	}
	return rows, nil
}

// readDB reads the unexpired cookies whose host key match accepts. Strict,
// a value that cannot be decrypted fails the read; lenient, it is skipped
// and counted by reason.
func readDB(ctx context.Context, profile string, match func(string) bool, d Decrypter, lenient bool) ([]Cookie, map[string]int, error) {
	conn, meta, done, err := openDB(profile)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	rows, err := cookieRows(ctx, conn, "host_key,name,value,encrypted_value,path,expires_utc,is_secure,is_httponly,samesite")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	now := time.Now()
	var out []Cookie
	skipped := map[string]int{}
	for rows.Next() {
		var c Cookie
		var plain string
		var enc []byte
		var expires int64
		var secure, httpOnly, sameSite int
		if err := rows.Scan(&c.Domain, &c.Name, &plain, &enc, &c.Path, &expires, &secure, &httpOnly, &sameSite); err != nil {
			return nil, nil, errors.New("unexpected Chrome cookie database row")
		}
		if !match(c.Domain) {
			continue
		}
		if expires != 0 {
			c.Expires = chromeTime(expires)
			if c.Expires.Before(now) {
				continue
			}
		}
		value, err := decryptValue(c.Domain, []byte(plain), enc, meta, d)
		if err != nil {
			if lenient {
				skipped[Unreadable(enc)]++
				continue
			}
			return nil, nil, fmt.Errorf("cookie %s on %s: %w", c.Name, c.Domain, err)
		}
		c.Value = Value{string(value)}
		c.Secure, c.HTTPOnly = secure != 0, httpOnly != 0
		c.SameSite = map[int]string{0: "None", 1: "Lax", 2: "Strict"}[sameSite]
		out = append(out, c)
	}
	return out, skipped, rows.Err()
}

// decryptValue returns a cookie's plaintext value.
func decryptValue(host string, plain, enc []byte, meta int, d Decrypter) ([]byte, error) {
	if len(enc) == 0 {
		return plain, nil
	}
	value, err := d.Decrypt(enc)
	if err != nil {
		return nil, err
	}
	// Since database version 24 the plaintext starts with SHA-256(host_key),
	// which binds the value to its domain.
	if meta >= 24 {
		h := sha256.Sum256([]byte(host))
		if len(value) < len(h) || !bytes.Equal(value[:len(h)], h[:]) {
			return nil, errValue
		}
		value = value[len(h):]
	}
	return value, nil
}

// Unreadable says why a value encrypted as enc may not be readable by
// another program, or "could not be decrypted" when nothing is known.
func Unreadable(enc []byte) string {
	if len(enc) >= 3 && string(enc[:3]) == "v20" {
		return "app-bound encryption (v20)"
	}
	return "could not be decrypted"
}

// chromeTime converts microseconds since 1601-01-01 UTC.
func chromeTime(us int64) time.Time {
	return time.Unix(us/1e6-11644473600, (us%1e6)*1e3).UTC()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // the profile the user named
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := safefile.CreateFile(dst, 0o600) // our own temp directory
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Params builds the cookies argument of CDP Storage.setCookies. Host-only
// cookies are set through a URL so they stay host-only.
func Params(list []Cookie) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		p := map[string]any{"name": c.Name, "value": c.Value.v, "path": c.Path, "secure": c.Secure, "httpOnly": c.HTTPOnly}
		if c.HostOnly() {
			scheme := "http"
			if c.Secure {
				scheme = "https"
			}
			p["url"] = scheme + "://" + c.Domain + c.Path
		} else {
			p["domain"] = c.Domain
		}
		if c.SameSite != "" {
			p["sameSite"] = c.SameSite
		}
		if !c.Expires.IsZero() {
			p["expires"] = float64(c.Expires.UnixNano()) / 1e9
		}
		out = append(out, p)
	}
	return out
}
