// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

func TestExitParam(t *testing.T) {
	name := func(s string) *struct{ Exit string } { return &struct{ Exit string }{Exit: s} }
	e, err := exitParam(config.Config{}, nil, name("home"))
	if err != nil || e == nil || e.Exit != "home" {
		t.Fatalf("%+v %v", e, err)
	}
	if e, err := exitParam(config.Config{EgressDisabled: true}, nil, name("none")); e != nil || err != nil {
		t.Fatalf("exit none asks for no exit: %v %v", e, err)
	}
	if e, err := exitParam(config.Config{}, nil, nil); e != nil || err != nil {
		t.Fatalf("no exit: %+v %v", e, err)
	}
	nav := &contract.Egress{AllowedDomains: []string{"example.com"}}
	if e, err := exitParam(config.Config{}, nav, name("home")); err != nil || e.Exit != "home" || len(e.AllowedDomains) != 1 {
		t.Fatalf("with allowed domains: %+v %v", e, err)
	}
	for _, c := range []struct {
		cfg  config.Config
		e    *contract.Egress
		name string
		want string
	}{
		{config.Config{}, nil, "Home", "lowercase"},
		{config.Config{}, nil, "-x", "lowercase"},
		{config.Config{}, nil, strings.Repeat("a", 64), "lowercase"},
		{config.Config{EgressDisabled: true}, nil, "home", "disables"},
		{config.Config{}, &contract.Egress{Routes: []contract.ProxyRoute{{Server: "http://p:1"}}}, "home", "cannot be combined with proxies"},
	} {
		if _, err := exitParam(c.cfg, c.e, name(c.name)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.name, err, c.want)
		}
	}
}
