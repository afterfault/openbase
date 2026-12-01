// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

// Sessions get networks of their own and a firewall unless the operator
// turns either off; anything else is a typo and must not start.
func TestSessionIsolationSettings(t *testing.T) {
	t.Setenv("OPENBASE_DATABASE_URL", "postgres://openbase@127.0.0.1/openbase")
	t.Setenv("OPENBASE_SECRET_KEY", strings.Repeat("k", 32))
	for _, c := range []struct {
		networks, firewall string
		shared, off        bool
		want               string
	}{
		{"", "", false, false, ""},
		{"per-session", "on", false, false, ""},
		{"shared", "off", true, true, ""},
		{"one", "", false, false, "OPENBASE_SESSION_NETWORKS"},
		{"", "no", false, false, "OPENBASE_SESSION_FIREWALL"},
	} {
		t.Run(c.networks+"/"+c.firewall, func(t *testing.T) {
			t.Setenv("OPENBASE_SESSION_NETWORKS", c.networks)
			t.Setenv("OPENBASE_SESSION_FIREWALL", c.firewall)
			cfg, err := Load()
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("error %v, want %q", err, c.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.SharedSessionNetwork != c.shared || cfg.SessionFirewallOff != c.off {
				t.Fatalf("shared %v firewall off %v", cfg.SharedSessionNetwork, cfg.SessionFirewallOff)
			}
		})
	}
}
