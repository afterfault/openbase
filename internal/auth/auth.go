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
func NewAPIKey() (string, error) { return newToken("ob_live_") }

// Prefixes of the credentials the assistant sign-in issues. An access token
// works at /mcp only.
const (
	OAuthCodePrefix    = "ob_code_"
	OAuthAccessPrefix  = "ob_access_"
	OAuthRefreshPrefix = "ob_refresh_"
)

// NewOAuthToken generates a credential with one of the OAuth prefixes.
func NewOAuthToken(prefix string) (string, error) { return newToken(prefix) }

func newToken(prefix string) (string, error) {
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
	return prefix + string(result), nil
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

// OAuthClientID signs a client registration (its JSON), which travels in
// the client_id instead of being stored.
func (s Signer) OAuthClientID(registration []byte) string {
	b64 := base64.RawURLEncoding
	p := b64.EncodeToString(registration)
	return p + "." + b64.EncodeToString(s.mac("oauth-client:", p))
}

// VerifyOAuthClientID returns the registration in a client_id this server
// signed.
func (s Signer) VerifyOAuthClientID(id string) ([]byte, bool) {
	p, _, ok := strings.Cut(id, ".")
	if !ok {
		return nil, false
	}
	registration, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil || !hmac.Equal([]byte(s.OAuthClientID(registration)), []byte(id)) {
		return nil, false
	}
	return registration, true
}

// LiveScope is what a live-view token allows. It is signed into the token,
// so a holder cannot widen it.
type LiveScope byte

const (
	// LiveView only watches.
	LiveView LiveScope = 'v'
	// LiveAgent watches and sends input, but never acts as the person: it
	// cannot take control as a person, answer passkey requests or approve
	// held actions. It is the scope of links minted for the agent, such as
	// the MCP live_view tool's, which the agent itself can open.
	LiveAgent LiveScope = 'a'
	// LivePerson is a control link minted for a person (an embed token, the
	// API's debug links): input, and acting as the person in control.
	LivePerson LiveScope = 'c'
)

// LiveToken signs a live-view link for one session that cannot be renewed
// past its expiry: LiveTokenUntil with until = expires.
func (s Signer) LiveToken(id string, epoch, expires int64, scope LiveScope) string {
	return s.LiveTokenUntil(id, epoch, expires, expires, scope)
}

// LiveTokenUntil signs a live-view link for one session: it opens a view
// until expires (Unix seconds) while the session's link epoch is epoch. until
// is the latest expiry a renewal of the token may get, so renewing never
// outlives the lifetime the token was minted with. scope says what the link
// may do; an unknown scope signs a watch-only link.
func (s Signer) LiveTokenUntil(id string, epoch, expires, until int64, scope LiveScope) string {
	if scope != LiveAgent && scope != LivePerson {
		scope = LiveView
	}
	mode := string(rune(scope))
	until = max(until, expires)
	exp, capped := strconv.FormatInt(expires, 10), strconv.FormatInt(until, 10)
	return exp + "." + mode + "." + capped + "." +
		hex.EncodeToString(s.mac("live:", id+"|"+strconv.FormatInt(epoch, 10)+"|"+exp+"|"+mode+"|"+capped))
}

// LiveGrant is what a verified live-view token allows.
type LiveGrant struct {
	// Scope is the token's scope.
	Scope LiveScope
	// Control: the token may send input (LiveAgent or LivePerson).
	Control bool
	// Person: the token may act as the person in control (LivePerson).
	Person bool
	// Expires is when the token stops working; Until is the latest expiry a
	// renewal may give (Unix seconds).
	Expires, Until int64
}

// VerifyLiveGrant checks a live-view token for a session in constant time.
// It refuses the token once now is past its expiry or the session's links
// were revoked (a newer epoch). It is the only verifier of live tokens: a
// handler that acts for the person checks the grant's Person, not Control
// (an agent's live_view link has Control too).
func (s Signer) VerifyLiveGrant(id, token string, epoch int64, now time.Time) (LiveGrant, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 4 || id == "" || len(parts[1]) != 1 {
		return LiveGrant{}, false
	}
	scope := LiveScope(parts[1][0])
	if scope != LiveView && scope != LiveAgent && scope != LivePerson {
		return LiveGrant{}, false
	}
	expires, err1 := strconv.ParseInt(parts[0], 10, 64)
	until, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || until < expires || now.Unix() > expires {
		return LiveGrant{}, false
	}
	if !hmac.Equal([]byte(s.LiveTokenUntil(id, epoch, expires, until, scope)), []byte(token)) {
		return LiveGrant{}, false
	}
	return LiveGrant{Scope: scope, Control: scope != LiveView, Person: scope == LivePerson, Expires: expires, Until: until}, true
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

// ViewGrant signs the grant an MCP Apps view of one MCP connection sends
// with the calls that steer a session as a person (take or give back
// control, input, pointing), valid until expires (Unix seconds). It travels
// in result metadata, which hosts give the view and not the model.
func (s Signer) ViewGrant(conn string, expires int64) string {
	e := strconv.FormatInt(expires, 10)
	return e + "." + hex.EncodeToString(s.mac("view:", conn+"|"+e))
}

// VerifyViewGrant checks a view grant for conn in constant time and refuses
// it once now is past its expiry.
func (s Signer) VerifyViewGrant(conn, grant string, now time.Time) bool {
	e, _, ok := strings.Cut(grant, ".")
	expires, err := strconv.ParseInt(e, 10, 64)
	return ok && err == nil && conn != "" && now.Unix() <= expires && hmac.Equal([]byte(s.ViewGrant(conn, expires)), []byte(grant))
}

// VerifyArtifact checks an artifact download token in constant time and
// refuses it once now is past its expiry.
func (s Signer) VerifyArtifact(id, token string, expires int64, now time.Time) bool {
	return id != "" && now.Unix() <= expires && hmac.Equal([]byte(s.ArtifactToken(id, expires)), []byte(token))
}
