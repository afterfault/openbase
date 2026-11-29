// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/netguard"
)

// VaultConfig names a customer's HashiCorp Vault transit key.
type VaultConfig struct {
	// Address is the Vault server's origin, e.g. https://vault.example.com:8200.
	Address string
	// Mount is the transit secrets engine's path, "transit" by default.
	Mount string
	// KeyName is the transit key that wraps the project's data keys.
	KeyName string
	// Namespace is the Vault Enterprise namespace, if any.
	Namespace string
	// Token is a Vault token whose policy allows encrypt and decrypt on the
	// key. It is never logged, returned or put in an error.
	Token string
}

// Errors a Vault transit call can end in; each is also ErrUnavailable.
var (
	// ErrVaultDenied is Vault's 403: the token is revoked, expired or lacks
	// permission on the key.
	ErrVaultDenied = errors.New("the Vault server denied the request")
	// ErrVaultKey is a key Vault cannot use: deleted, not a transit key, or
	// refusing the operation.
	ErrVaultKey = errors.New("the Vault server could not use the transit key")
	// ErrVaultUnreachable is a Vault server that did not answer properly.
	ErrVaultUnreachable = errors.New("the Vault server could not be reached")
	// ErrAddressDenied is a Vault address in a private, loopback, link-local
	// or other special range the operator has not allowed.
	ErrAddressDenied = errors.New("the Vault address is in a private, loopback, link-local or metadata range; the operator can allow it with OPENBASE_KMS_ALLOW")
)

var (
	vaultName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	vaultPath = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}(/[A-Za-z0-9_.-]{1,64}){0,7}$`)
)

// vaultTimeout bounds one Vault call.
const vaultTimeout = 10 * time.Second

func vaultClient(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	t := &http.Transport{DialContext: dial, Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: vaultTimeout, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	return &http.Client{Transport: t, Timeout: vaultTimeout + 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// CheckVault validates and normalises a Vault setting. Its errors name the
// field at fault and never the token.
func CheckVault(c VaultConfig, allowHTTP bool) (VaultConfig, error) {
	u, err := url.Parse(strings.TrimSpace(c.Address))
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "":
		return c, errors.New("address must be a URL such as https://vault.example.com:8200")
	case u.Scheme == "http" && !allowHTTP:
		return c, errors.New("address must use https; the operator can allow http with OPENBASE_KMS_ALLOW_HTTP")
	case u.Scheme != "https" && u.Scheme != "http":
		return c, errors.New("address must use https")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/"):
		return c, errors.New("address must be the Vault server's origin alone, without a path, credentials or query")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return c, errors.New("address has an invalid port")
		}
	}
	c.Address = u.Scheme + "://" + u.Host
	if c.Mount = strings.Trim(c.Mount, "/"); c.Mount == "" {
		c.Mount = "transit"
	}
	if !vaultPath.MatchString(c.Mount) {
		return c, errors.New("mount must be a Vault path such as transit")
	}
	if !vaultName.MatchString(c.KeyName) {
		return c, errors.New("keyName must be 1 to 128 letters, digits, '.', '_' or '-'")
	}
	if c.Namespace = strings.Trim(c.Namespace, "/"); c.Namespace != "" && !vaultPath.MatchString(c.Namespace) {
		return c, errors.New("namespace must be a Vault namespace path such as team/prod")
	}
	if len(c.Token) == 0 || len(c.Token) > 2048 {
		return c, errors.New("token must be a Vault token")
	}
	for _, r := range c.Token {
		if r <= ' ' || r > '~' {
			return c, errors.New("token must be a Vault token")
		}
	}
	return c, nil
}

// VaultID is the identity of a Vault transit key.
func VaultID(c VaultConfig) string {
	id := "vault:" + c.Address + "/v1/" + c.Mount + "/keys/" + c.KeyName
	if c.Namespace != "" {
		id += "?namespace=" + c.Namespace
	}
	return id
}

// vaultProvider wraps data keys with a Vault transit key.
type vaultProvider struct {
	c      VaultConfig
	client *http.Client
}

func newVault(c VaultConfig, allowHTTP bool, client *http.Client) (*vaultProvider, error) {
	c, err := CheckVault(c, allowHTTP)
	if err != nil {
		return nil, fmt.Errorf("%w: the stored Vault setting is invalid: %s", ErrUnavailable, err.Error())
	}
	return &vaultProvider{c: c, client: client}, nil
}

func (v *vaultProvider) ID() string { return VaultID(v.c) }

func (v *vaultProvider) Wrap(ctx context.Context, plaintext, aad []byte) ([]byte, error) {
	var out struct {
		Ciphertext string `json:"ciphertext"`
	}
	if err := v.call(ctx, "encrypt", map[string]string{"plaintext": base64.StdEncoding.EncodeToString(plaintext),
		"associated_data": base64.StdEncoding.EncodeToString(aad)}, &out); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(out.Ciphertext, "vault:v") || len(out.Ciphertext) > 8192 {
		return nil, v.fail(ErrVaultUnreachable, "the encrypt response carried no transit ciphertext")
	}
	return []byte(out.Ciphertext), nil
}

func (v *vaultProvider) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	if !bytes.HasPrefix(wrapped, []byte("vault:v")) {
		return nil, v.fail(ErrVaultKey, "the wrapped data key is not a transit ciphertext")
	}
	var out struct {
		Plaintext string `json:"plaintext"`
	}
	if err := v.call(ctx, "decrypt", map[string]string{"ciphertext": string(wrapped),
		"associated_data": base64.StdEncoding.EncodeToString(aad)}, &out); err != nil {
		return nil, err
	}
	plain, err := base64.StdEncoding.DecodeString(out.Plaintext)
	if err != nil {
		return nil, v.fail(ErrVaultUnreachable, "the decrypt response carried no plaintext")
	}
	return plain, nil
}

// where names the key in errors.
func (v *vaultProvider) where() string {
	s := "transit key " + strconv.Quote(v.c.KeyName) + " at " + v.c.Address
	if v.c.Mount != "transit" {
		s += " (mount " + v.c.Mount + ")"
	}
	return s
}

func (v *vaultProvider) fail(kind error, detail string) error {
	return fmt.Errorf("%w: %w for %s: %s", ErrUnavailable, kind, v.where(), v.scrub(detail))
}

// scrub keeps an error detail short, printable and free of the token.
func (v *vaultProvider) scrub(s string) string {
	if v.c.Token != "" {
		s = strings.ReplaceAll(s, v.c.Token, "[token]")
	}
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

func (v *vaultProvider) call(ctx context.Context, op string, body map[string]string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, vaultTimeout)
	defer cancel()
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	target := v.c.Address + "/v1/" + v.c.Mount + "/" + op + "/" + url.PathEscape(v.c.KeyName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return v.fail(ErrVaultUnreachable, "the request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vault-Token", v.c.Token)
	req.Header.Set("X-Vault-Request", "true")
	if v.c.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.c.Namespace)
	}
	resp, err := v.client.Do(req) // #nosec G704 -- the dialer refuses private ranges (netguard), redirects are disabled.
	if err != nil {
		if errors.Is(err, netguard.ErrDenied) {
			return fmt.Errorf("%w: %w", ErrUnavailable, ErrAddressDenied)
		}
		var op *net.OpError
		detail := "no answer"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			detail = "no answer within " + vaultTimeout.String()
		case errors.As(err, &op):
			detail = op.Err.Error()
		}
		return v.fail(ErrVaultUnreachable, detail)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return v.fail(ErrVaultUnreachable, "the response could not be read")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(data, &e)
		detail := "HTTP " + strconv.Itoa(resp.StatusCode)
		if len(e.Errors) > 0 {
			detail += ": " + strings.Join(e.Errors, "; ")
		}
		switch resp.StatusCode {
		case http.StatusForbidden, http.StatusUnauthorized:
			return v.fail(ErrVaultDenied, detail+" (the token may be revoked or expired, or its policy may not allow "+op+" on the key)")
		case http.StatusBadRequest, http.StatusNotFound:
			return v.fail(ErrVaultKey, detail)
		}
		return v.fail(ErrVaultUnreachable, detail)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, out) != nil {
		return v.fail(ErrVaultUnreachable, "the response was not a Vault transit answer")
	}
	return nil
}
