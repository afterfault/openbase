// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

// Stealth sessions look up their exit at Cloudflare's trace page unless
// the operator names another lookup or turns it off.
func TestStealthGeoURL(t *testing.T) {
	t.Setenv("OPENBASE_DATABASE_URL", "postgres://openbase@127.0.0.1/openbase")
	t.Setenv("OPENBASE_SECRET_KEY", strings.Repeat("k", 32))
	for _, c := range []struct{ value, want, err string }{
		{"", DefaultStealthGeoURL, ""},
		{"off", "", ""},
		{"https://geo.internal.example/json", "https://geo.internal.example/json", ""},
		{"http://10.0.0.5:8080/trace", "http://10.0.0.5:8080/trace", ""},
		{"ftp://geo.example/", "", "OPENBASE_STEALTH_GEO_URL"},
		{"file:///etc/passwd", "", "OPENBASE_STEALTH_GEO_URL"},
		{"https://user:pass@geo.example/", "", "OPENBASE_STEALTH_GEO_URL"},
		{"geo.example/trace", "", "OPENBASE_STEALTH_GEO_URL"},
		{"https://", "", "OPENBASE_STEALTH_GEO_URL"},
		{"OFF", "", "OPENBASE_STEALTH_GEO_URL"},
	} {
		t.Run(c.value, func(t *testing.T) {
			if c.value != "" {
				t.Setenv("OPENBASE_STEALTH_GEO_URL", c.value)
			}
			cfg, err := Load()
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || cfg.StealthGeoURL != c.want {
				t.Fatalf("got %q %v, want %q", cfg.StealthGeoURL, err, c.want)
			}
		})
	}
}
