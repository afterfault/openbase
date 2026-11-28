// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// WellKnownDirectory is the key directory's path when a Signature-Agent
// URL is an origin alone.
const WellKnownDirectory = "/.well-known/http-message-signatures-directory"

// Limits on a key directory.
const (
	maxDirectory     = 1 << 20
	maxDirectoryKeys = 100
)

// JWK is one Ed25519 key of a key directory (RFC 8037), with the optional
// validity window Web Bot Auth adds (Unix seconds).
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid,omitempty"`
	X   string `json:"x"`
	Nbf int64  `json:"nbf,omitempty"`
	Exp int64  `json:"exp,omitempty"`
}

// ParseJWK reads one Ed25519 public JWK. A kid, when present, must be the
// key's thumbprint.
func ParseJWK(data []byte) (string, Key, error) {
	var j JWK
	if err := json.Unmarshal(data, &j); err != nil {
		return "", Key{}, fmt.Errorf("key: %w", err)
	}
	return j.key()
}

func (j JWK) key() (string, Key, error) {
	if j.Kty != "OKP" || j.Crv != "Ed25519" {
		return "", Key{}, errors.New("key is not an Ed25519 (OKP) JWK")
	}
	pub, err := base64.RawURLEncoding.Strict().DecodeString(j.X)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "", Key{}, errors.New("key x is not a base64url Ed25519 public key")
	}
	kid := Thumbprint(pub)
	if j.Kid != "" && j.Kid != kid {
		return "", Key{}, fmt.Errorf("key kid %q is not its thumbprint %q", j.Kid, kid)
	}
	k := Key{Public: ed25519.PublicKey(pub)}
	if j.Nbf != 0 {
		k.NotBefore = time.Unix(j.Nbf, 0)
	}
	if j.Exp != 0 {
		k.Expires = time.Unix(j.Exp, 0)
	}
	return kid, k, nil
}

// ParseKeys reads a key directory (a JWK Set) or a single JWK. Keys that
// are not Ed25519 are skipped; a malformed Ed25519 key is an error.
func ParseKeys(data []byte) (KeySet, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, fmt.Errorf("key directory: %w", err)
	}
	if set.Keys == nil {
		kid, k, err := ParseJWK(data)
		if err != nil {
			return nil, err
		}
		return KeySet{kid: k}, nil
	}
	if len(set.Keys) > maxDirectoryKeys {
		return nil, fmt.Errorf("key directory lists more than %d keys", maxDirectoryKeys)
	}
	keys := KeySet{}
	for _, raw := range set.Keys {
		var j JWK
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("key directory: %w", err)
		}
		if j.Kty != "OKP" || j.Crv != "Ed25519" {
			continue
		}
		kid, k, err := j.key()
		if err != nil {
			return nil, err
		}
		keys[kid] = k
	}
	return keys, nil
}

// DirectoryURL is where the key directory of a Signature-Agent URL is: the
// URL itself, or the well-known path when it is an origin alone.
func DirectoryURL(signatureAgent string) (string, error) {
	u, err := url.Parse(signatureAgent)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("signature agent %q is not an http(s) URL", signatureAgent)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = WellKnownDirectory
	}
	return u.String(), nil
}

// FetchKeys gets the key directory of a Signature-Agent URL. It needs
// https unless allowHTTP, follows no redirects, waits 10 seconds at most
// and reads 1 MiB at most.
func FetchKeys(ctx context.Context, client *http.Client, signatureAgent string, allowHTTP bool) (KeySet, error) {
	dir, err := DirectoryURL(signatureAgent)
	if err != nil {
		return nil, err
	}
	if u, _ := url.Parse(dir); u.Scheme != "https" && !allowHTTP {
		return nil, fmt.Errorf("key directory %s is not https", dir)
	}
	if client == nil {
		client = &http.Client{}
	}
	c := *client
	c.Timeout = 10 * time.Second
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dir, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/http-message-signatures-directory+json, application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("key directory: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("key directory %s answered %d", dir, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDirectory+1))
	if err != nil {
		return nil, fmt.Errorf("key directory: %w", err)
	}
	if len(body) > maxDirectory {
		return nil, fmt.Errorf("key directory is larger than %d bytes", maxDirectory)
	}
	return ParseKeys(body)
}
