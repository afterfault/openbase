// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

const testSecret = "0123456789abcdef0123456789abcdef-secret"

func seal(t *testing.T, e *contract.Egress) []byte {
	t.Helper()
	key, err := blob.DeriveKey(testSecret, "egress v1")
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(e)
	r, err := blob.Seal(key, bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	return b
}

func TestEgressLaunchNavigation(t *testing.T) {
	nav := &contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedDomains: []string{"a.test"}}}}
	s := &Service{cfg: config.Config{SecretKey: testSecret, InternalURL: "http://control:8080", EgressAllow: []string{"10.0.0.0/8"}}, signer: auth.NewSigner(testSecret)}
	r := store.Session{ID: "s1", Status: store.Running, Egress: seal(t, &contract.Egress{Navigation: nav, Allow: []string{"0.0.0.0/0"}})}
	var cfg contract.SessionConfig
	if err := s.egressLaunch(r, &cfg); err != nil {
		t.Fatal(err)
	}
	e := cfg.Egress
	if e == nil || e.Navigation == nil || e.Navigation.Layers[0].BlockedDomains[0] != "a.test" ||
		e.ViolationsURL != "http://control:8080/internal/v1/sessions/s1/navigation-violations" {
		t.Fatalf("egress %+v", e)
	}
	// Only the operator opens private ranges, whatever the blob says.
	if len(e.Allow) != 1 || e.Allow[0] != "10.0.0.0/8" {
		t.Fatalf("allow %v", e.Allow)
	}
	target, err := s.target(r, nil)
	if err != nil || target.Navigation == nil {
		t.Fatalf("target %+v %v", target, err)
	}
	// A blob that does not open keeps both the browser and clients out.
	bad := r
	bad.Egress = append([]byte(nil), r.Egress...)
	bad.Egress[len(bad.Egress)-1] ^= 1
	if err := s.egressLaunch(bad, &cfg); err == nil {
		t.Fatal("corrupt egress settings launched")
	}
	if _, err := s.target(bad, nil); err == nil {
		t.Fatal("gateway target issued without the policy")
	}
	// Without the proxy a policy cannot be enforced: the session does not start.
	s.cfg.EgressDisabled = true
	cfg = contract.SessionConfig{}
	if err := s.egressLaunch(r, &cfg); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("policy launched without the proxy: %v", err)
	}
	plain := store.Session{ID: "s2", Egress: seal(t, &contract.Egress{})}
	if err := s.egressLaunch(plain, &cfg); err != nil || cfg.Egress != nil {
		t.Fatalf("plain session without the proxy: %v %+v", err, cfg.Egress)
	}
}
