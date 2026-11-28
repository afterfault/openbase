// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/secret"
)

// Format is the wire form of Signature-Agent.
type Format string

const (
	// FormatCloudflare sends Signature-Agent as a bare String and covers it
	// as "signature-agent", the form Cloudflare verifies today
	// (draft-meunier-http-message-signatures-directory-03).
	FormatCloudflare Format = "cloudflare"
	// FormatIETF sends Signature-Agent as a Dictionary keyed by the
	// signature label and covers that member, as
	// draft-ietf-webbotauth-httpsig-protocol-01 requires of signers.
	FormatIETF Format = "ietf"
)

// ParseFormat accepts "cloudflare" or "ietf"; "" is cloudflare.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case "", FormatCloudflare:
		return FormatCloudflare, nil
	case FormatIETF:
		return FormatIETF, nil
	}
	return "", errors.New("format must be cloudflare or ietf")
}

// Headers are the three request header values a signature adds.
type Headers struct {
	SignatureAgent, SignatureInput, Signature string
}

// RequestParams are one request signature's parameters. Created and
// Expires are Unix seconds; Nonce is the base64 nonce, "" for none.
type RequestParams struct {
	Label, Agent, KeyID, Nonce string
	Format                     Format
	Created, Expires           int64
}

// SignRequest signs a request to authority (its RFC 9421 @authority) with
// priv. It covers @authority and Signature-Agent, and carries created,
// keyid, alg, expires, nonce and the web-bot-auth tag, in the order the
// drafts' examples use.
func SignRequest(priv ed25519.PrivateKey, authority string, p RequestParams) (Headers, error) {
	var h Headers
	if p.Label == "" || p.KeyID == "" || p.Expires <= p.Created {
		return h, errors.New("a signature needs a label, a key ID and expires after created")
	}
	agent, err := sfString(p.Agent)
	if err != nil {
		return h, fmt.Errorf("signature agent: %w", err)
	}
	sa := component{name: "signature-agent"}
	switch p.Format {
	case FormatCloudflare:
		h.SignatureAgent = agent
	case FormatIETF:
		sa.key = p.Label
		h.SignatureAgent = p.Label + "=" + agent
	default:
		return h, errors.New("unknown signature format")
	}
	params := []param{{"created", p.Created}, {"keyid", p.KeyID}, {"alg", "ed25519"}, {"expires", p.Expires}}
	if p.Nonce != "" {
		params = append(params, param{"nonce", p.Nonce})
	}
	params = append(params, param{"tag", Tag})
	in := input{components: []component{{name: "@authority"}, sa}, params: params}
	base, list, err := signatureBase(in, []string{authority, agent})
	if err != nil {
		return h, err
	}
	sig := ed25519.Sign(priv, []byte(base))
	h.SignatureInput = p.Label + "=" + list
	h.Signature = p.Label + "=" + sfBytes(sig)
	return h, nil
}

// Authority is the RFC 9421 @authority of an http or https URL: the host in
// lowercase, with the port only when it is not the scheme's default.
func Authority(u *url.URL) (string, error) {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("URL has no host")
	}
	port := u.Port()
	switch {
	case port == "", u.Scheme == "http" && port == "80", u.Scheme == "https" && port == "443":
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	for i := 0; i < len(host); i++ {
		if host[i] <= 0x20 || host[i] > 0x7e {
			return "", errASCII
		}
	}
	return host, nil
}

// Signer signs requests with one key. TTL is how long each signature is
// valid; Rand and Now default to crypto/rand and the wall clock.
type Signer struct {
	// Key prints as [redacted] through fmt, JSON and slog.
	Key    secret.Value[ed25519.PrivateKey]
	KeyID  string
	Agent  string
	Format Format
	TTL    time.Duration
	Rand   io.Reader
	Now    func() time.Time
}

// DefaultTTL is a signature's lifetime: verifiers recommend about a minute.
const DefaultTTL = time.Minute

// Label is the signature label OpenBase signs under.
const Label = "sig1"

// Sign returns the headers that sign a request to u, with a fresh nonce.
func (s Signer) Sign(u *url.URL) (Headers, error) {
	authority, err := Authority(u)
	if err != nil {
		return Headers{}, err
	}
	r := s.Rand
	if r == nil {
		r = rand.Reader
	}
	nonce := make([]byte, NonceBytes)
	if _, err := io.ReadFull(r, nonce); err != nil {
		return Headers{}, err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	ttl := s.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	created := now().Unix()
	return SignRequest(s.Key.Reveal(), authority, RequestParams{Label: Label, Agent: s.Agent, KeyID: s.KeyID, Format: s.Format,
		Created: created, Expires: created + int64(ttl/time.Second), Nonce: base64.StdEncoding.EncodeToString(nonce)})
}

// CheckAgentURL validates a Signature-Agent URL: absolute https, ASCII,
// without credentials, query or fragment, at most 2048 bytes.
func CheckAgentURL(raw string) (*url.URL, error) {
	bad := errors.New("signatureAgent must be an absolute https URL without credentials, query or fragment")
	if raw == "" || len(raw) > 2048 {
		return nil, bad
	}
	if _, err := sfString(raw); err != nil {
		return nil, bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" {
		return nil, bad
	}
	if _, err := Authority(u); err != nil {
		return nil, bad
	}
	return u, nil
}
