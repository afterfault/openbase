// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package auth handles control-plane credentials. Only digests are persisted.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// NewAPIKey generates 32 unbiased random base62 characters.
func NewAPIKey() (string, error) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	result := make([]byte, 0, 32)
	var buf [40]byte
	for len(result) < 32 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("generate key: %w", err)
		}
		for _, b := range buf {
			if b < 248 {
				result = append(result, alphabet[int(b)%62])
				if len(result) == 32 {
					break
				}
			}
		}
	}
	return "ob_live_" + string(result), nil
}

// Digest hashes a plaintext API key for lookup.
func Digest(key string) []byte { h := sha256.Sum256([]byte(key)); return h[:] }

// Signer derives distinct gateway and agent credentials.
type Signer struct{ secret []byte }

// NewSigner constructs a signer from the operator's secret.
func NewSigner(secret string) Signer { return Signer{[]byte(secret)} }

func (s Signer) mac(prefix, id string) []byte {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(prefix + id))
	return m.Sum(nil)
}

// SigningKey returns the recomputable gateway credential.
func (s Signer) SigningKey(id string) string {
	b64 := base64.RawURLEncoding
	return b64.EncodeToString([]byte(id)) + "." + b64.EncodeToString(s.mac("signing:", id))
}

// VerifySigningKey authenticates the canonical encoding and its MAC.
func (s Signer) VerifySigningKey(key string) (string, error) {
	idPart, _, ok := strings.Cut(key, ".")
	if !ok || len(idPart) > 128 {
		return "", contract.ErrUnauthorized
	}
	id, err := base64.RawURLEncoding.DecodeString(idPart)
	if err != nil || len(id) == 0 || !hmac.Equal([]byte(s.SigningKey(string(id))), []byte(key)) {
		return "", contract.ErrUnauthorized
	}
	return string(id), nil
}

// AgentToken returns the session-scoped internal bearer token.
func (s Signer) AgentToken(id string) string { return hex.EncodeToString(s.mac("agent:", id)) }

// VerifyAgent checks a bearer credential in constant time.
func (s Signer) VerifyAgent(id, token string) bool {
	return hmac.Equal([]byte(s.AgentToken(id)), []byte(token))
}

// ReplayToken signs a session's replay segment and MP4 download URLs.
func (s Signer) ReplayToken(id string) string { return hex.EncodeToString(s.mac("replay:", id)) }

// GraderToken lets an external grader post verdicts for one run without an
// API key.
func (s Signer) GraderToken(runID string) string { return hex.EncodeToString(s.mac("grader:", runID)) }

// VerifyGrader checks a grader token for a run in constant time.
func (s Signer) VerifyGrader(runID, token string) bool {
	return runID != "" && hmac.Equal([]byte(s.GraderToken(runID)), []byte(token))
}

// ArtifactToken signs a download link for one stored MCP artifact that is
// valid until expires (Unix seconds).
func (s Signer) ArtifactToken(id string, expires int64) string {
	return hex.EncodeToString(s.mac("artifact:", id+"|"+strconv.FormatInt(expires, 10)))
}

// VerifyArtifact checks an artifact download token in constant time and
// refuses it once now is past its expiry.
func (s Signer) VerifyArtifact(id, token string, expires int64, now time.Time) bool {
	return id != "" && now.Unix() <= expires && hmac.Equal([]byte(s.ArtifactToken(id, expires)), []byte(token))
}
