// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCredentialDomainsAndFormat(t *testing.T) {
	key, err := NewAPIKey()
	if err != nil || !regexp.MustCompile("^ob_live_[a-zA-Z0-9]{32}$").MatchString(key) {
		t.Fatal("invalid generated key")
	}
	s := NewSigner(strings.Repeat("s", 32))
	id, err := s.VerifySigningKey(s.SigningKey("session"))
	if err != nil || id != "session" {
		t.Fatal("signing key did not round trip")
	}
	if _, err = s.VerifySigningKey(s.SigningKey("session") + "x"); err == nil {
		t.Fatal("invalid MAC accepted")
	}
	if s.VerifyAgent("session", s.SigningKey("session")) || s.VerifyAgent("other", s.AgentToken("session")) {
		t.Fatal("credential accepted in wrong scope")
	}
}
func TestGraderTokenScope(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	token := s.GraderToken("run-1")
	if !s.VerifyGrader("run-1", token) {
		t.Fatal("grader token did not verify")
	}
	if s.VerifyGrader("run-2", token) || s.VerifyGrader("run-1", token+"0") || s.VerifyGrader("run-1", "") {
		t.Fatal("grader token accepted for the wrong run or altered")
	}
	if token == s.AgentToken("run-1") || token == s.MediaToken("run-1", 0, 1) || s.VerifyAgent("run-1", token) {
		t.Fatal("grader token shares a domain with another credential")
	}
	if NewSigner(strings.Repeat("t", 32)).VerifyGrader("run-1", token) {
		t.Fatal("grader token accepted under another secret")
	}
}

func TestArtifactTokenExpires(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour).Unix()
	token := s.ArtifactToken("a1", exp)
	if !s.VerifyArtifact("a1", token, exp, now) || !s.VerifyArtifact("a1", token, exp, now.Add(time.Hour)) {
		t.Fatal("artifact token did not verify before its expiry")
	}
	if s.VerifyArtifact("a1", token, exp, now.Add(time.Hour+time.Second)) {
		t.Fatal("artifact token accepted after it expired")
	}
	if s.VerifyArtifact("a1", token, exp+86400, now) || s.VerifyArtifact("a2", token, exp, now) || s.VerifyArtifact("", token, exp, now) {
		t.Fatal("artifact token accepted with a moved expiry or for another artifact")
	}
	if token == s.GraderToken("a1") {
		t.Fatal("artifact token shares a domain with the grader token")
	}
}

func TestLiveTokenCarriesItsLifetime(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	now := time.Unix(1_700_000_000, 0)
	exp, until := now.Add(time.Minute).Unix(), now.Add(time.Hour).Unix()
	tok := s.LiveTokenUntil("a", 0, exp, until, LivePerson)
	g, ok := s.VerifyLiveGrant("a", tok, 0, now)
	if !ok || !g.Control || g.Expires != exp || g.Until != until {
		t.Fatalf("grant %+v ok %v", g, ok)
	}
	// The lifetime is signed: moving it out invalidates the token.
	parts := strings.Split(tok, ".")
	parts[2] = strconv.FormatInt(until+86400, 10)
	if _, ok := s.VerifyLiveGrant("a", strings.Join(parts, "."), 0, now); ok {
		t.Fatal("a token with a longer lifetime verified")
	}
	// A plain LiveToken cannot be renewed past its expiry.
	if g, ok := s.VerifyLiveGrant("a", s.LiveToken("a", 0, exp, LiveView), 0, now); !ok || g.Until != exp {
		t.Fatalf("plain token grant %+v ok %v", g, ok)
	}
	// An expiry past the lifetime is never signed.
	if g, _ := s.VerifyLiveGrant("a", s.LiveTokenUntil("a", 0, until, exp, LiveView), 0, now); g.Until != until {
		t.Fatalf("lifetime before expiry: %+v", g)
	}
	// The three-part tokens of earlier versions no longer open a view.
	old := exp
	legacy := strconv.FormatInt(old, 10) + ".c." + strings.Repeat("0", 64)
	if _, ok := s.VerifyLiveGrant("a", legacy, 0, now); ok {
		t.Fatal("a three-part token verified")
	}
}

// An agent link sends input but never acts as the person, and its scope is
// signed: it cannot be edited into a person link.
func TestAgentLinkIsNotAPerson(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	now := time.Unix(1_700_000_000, 0)
	exp := now.Add(15 * time.Minute).Unix()
	agent, person, view := s.LiveToken("a", 0, exp, LiveAgent), s.LiveToken("a", 0, exp, LivePerson), s.LiveToken("a", 0, exp, LiveView)
	for name, tc := range map[string]struct {
		token           string
		control, person bool
	}{"agent": {agent, true, false}, "person": {person, true, true}, "view": {view, false, false}} {
		g, ok := s.VerifyLiveGrant("a", tc.token, 0, now)
		if !ok || g.Control != tc.control || g.Person != tc.person || byte(g.Scope) != tc.token[strings.Index(tc.token, ".")+1] {
			t.Errorf("%s: grant %+v ok %v", name, g, ok)
		}
	}
	for name, forged := range map[string]string{
		"agent made person": strings.Replace(agent, ".a.", ".c.", 1),
		"view made agent":   strings.Replace(view, ".v.", ".a.", 1),
		"unknown scope":     strings.Replace(agent, ".a.", ".p.", 1),
		"two-letter scope":  strings.Replace(agent, ".a.", ".ac.", 1),
	} {
		if _, ok := s.VerifyLiveGrant("a", forged, 0, now); ok {
			t.Errorf("%s: forged token verified", name)
		}
	}
	// A scope that is not one of the three signs a watch-only link.
	if g, ok := s.VerifyLiveGrant("a", s.LiveToken("a", 0, exp, LiveScope('x')), 0, now); !ok || g.Control || g.Person {
		t.Fatalf("unknown scope signed %+v", g)
	}
}

func TestLiveAndMediaTokens(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	now := time.Unix(1_700_000_000, 0)
	exp := now.Add(15 * time.Minute).Unix()
	view, ctl := s.LiveToken("a", 0, exp, LiveView), s.LiveToken("a", 0, exp, LivePerson)
	if g, ok := s.VerifyLiveGrant("a", view, 0, now); !ok || g.Control {
		t.Fatal("view token does not verify as view-only")
	}
	if g, ok := s.VerifyLiveGrant("a", ctl, 0, now); !ok || !g.Control {
		t.Fatal("control token does not verify as control")
	}
	upgraded := strings.Replace(view, ".v.", ".c.", 1)
	longer := strings.Replace(view, strconv.FormatInt(exp, 10), strconv.FormatInt(exp+86400, 10), 1)
	for name, tc := range map[string]struct {
		id, token string
		epoch     int64
		at        time.Time
	}{
		"other session": {"b", view, 0, now}, "revoked": {"a", view, 1, now}, "expired": {"a", view, 0, now.Add(16 * time.Minute)},
		"view made control": {"a", upgraded, 0, now}, "expiry extended": {"a", longer, 0, now}, "empty": {"a", "", 0, now},
		"signing key": {"a", s.SigningKey("a"), 0, now}, "media token": {"a", s.MediaToken("a", 0, exp), 0, now},
	} {
		if _, ok := s.VerifyLiveGrant(tc.id, tc.token, tc.epoch, tc.at); ok {
			t.Errorf("%s: live token accepted", name)
		}
	}
	m := s.MediaToken("a", 0, exp)
	if !s.VerifyMedia("a", m, 0, exp, now) {
		t.Fatal("media token does not verify")
	}
	if s.VerifyMedia("b", m, 0, exp, now) || s.VerifyMedia("a", m, 1, exp, now) || s.VerifyMedia("a", m, 0, exp+3600, now) ||
		s.VerifyMedia("a", m, 0, exp, now.Add(time.Hour)) || s.VerifyMedia("a", ctl, 0, exp, now) {
		t.Fatal("media token accepted for another session, epoch, expiry or time")
	}
}

// A view grant steers only its own MCP connection, only until it expires,
// and its expiry cannot be moved.
func TestViewGrantScope(t *testing.T) {
	s := NewSigner(strings.Repeat("s", 32))
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour).Unix()
	g := s.ViewGrant("conn-1", exp)
	if !s.VerifyViewGrant("conn-1", g, now) || !s.VerifyViewGrant("conn-1", g, now.Add(time.Hour)) {
		t.Fatal("view grant did not verify before its expiry")
	}
	if s.VerifyViewGrant("conn-1", g, now.Add(time.Hour+time.Second)) {
		t.Fatal("view grant accepted after it expired")
	}
	_, mac, _ := strings.Cut(g, ".")
	for _, bad := range []string{"", ".", mac, strconv.FormatInt(exp+86400, 10) + "." + mac, "x." + mac, g + "0", strings.ToUpper(g)} {
		if s.VerifyViewGrant("conn-1", bad, now) {
			t.Fatalf("view grant %q accepted", bad)
		}
	}
	if s.VerifyViewGrant("conn-2", g, now) || s.VerifyViewGrant("", g, now) {
		t.Fatal("view grant accepted for another connection")
	}
	if NewSigner(strings.Repeat("t", 32)).VerifyViewGrant("conn-1", g, now) {
		t.Fatal("view grant accepted under another secret")
	}
	if mac == s.ArtifactToken("conn-1", exp) {
		t.Fatal("view grant shares a domain with the artifact token")
	}
}
