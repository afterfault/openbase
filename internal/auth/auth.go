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

// LiveToken signs a live-view link for one session: it opens a view until
// expires (Unix seconds) while the session's link epoch is epoch. A control
// link may send input; a view link may only watch.
func (s Signer) LiveToken(id string, epoch, expires int64, control bool) string {
	mode := "v"
	if control {
		mode = "c"
	}
	exp := strconv.FormatInt(expires, 10)
	return exp + "." + mode + "." + hex.EncodeToString(s.mac("live:", id+"|"+strconv.FormatInt(epoch, 10)+"|"+exp+"|"+mode))
}

// VerifyLive checks a live-view token for a session in constant time and
// says whether it may send input. It refuses the token once now is past its
// expiry or the session's links were revoked (a newer epoch).
func (s Signer) VerifyLive(id, token string, epoch int64, now time.Time) (control, ok bool) {
	exp, rest, ok1 := strings.Cut(token, ".")
	mode, _, ok2 := strings.Cut(rest, ".")
	expires, err := strconv.ParseInt(exp, 10, 64)
	if !ok1 || !ok2 || err != nil || (mode != "v" && mode != "c") || id == "" || now.Unix() > expires {
		return false, false
	}
	if !hmac.Equal([]byte(s.LiveToken(id, epoch, expires, mode == "c")), []byte(token)) {
		return false, false
	}
	return mode == "c", true
}

// MediaToken signs a session's recording segment and MP4 download URLs
// until expires (Unix seconds), for the session's link epoch.
func (s Signer) MediaToken(id string, epoch, expires int64) string {
	return hex.EncodeToString(s.mac("media:", id+"|"+strconv.FormatInt(epoch, 10)+"|"+strconv.FormatInt(expires, 10)))
}

// VerifyMedia checks a media token in constant time and refuses it once now
// is past its expiry or the session's links were revoked.
func (s Signer) VerifyMedia(id, token string, epoch, expires int64, now time.Time) bool {
	return id != "" && now.Unix() <= expires && hmac.Equal([]byte(s.MediaToken(id, epoch, expires)), []byte(token))
}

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
