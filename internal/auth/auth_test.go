package auth

import (
	"regexp"
	"strings"
	"testing"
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
	if token == s.AgentToken("run-1") || token == s.ReplayToken("run-1") || s.VerifyAgent("run-1", token) {
		t.Fatal("grader token shares a domain with another credential")
	}
	if NewSigner(strings.Repeat("t", 32)).VerifyGrader("run-1", token) {
		t.Fatal("grader token accepted under another secret")
	}
}
