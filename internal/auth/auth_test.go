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
