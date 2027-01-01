// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func TestOAuthSettings(t *testing.T) {
	for _, c := range []struct{ public, on, redirects, wrong string }{
		{"http://192.0.2.1:8080", "", "nonsense", ""}, // off by default
		{"https://ob.example.com", "on", " https://a.example/cb , https://b.example/cb?x=1", ""},
		{"http://127.0.0.1:8080", "on", "", ""},
		{"http://192.0.2.1:8080", "on", "", "https"},
		{"https://example.com/openbase", "on", "", "without a path"},
		{"https://ob.example.com", "yes", "", "on or off"},
		{"https://ob.example.com", "on", "http://a.example/cb", "exact https URL"},
		{"https://ob.example.com", "on", "https://*.example/cb", "exact https URL"},
	} {
		t.Setenv("OPENBASE_OAUTH", c.on)
		t.Setenv("OPENBASE_OAUTH_REDIRECTS", c.redirects)
		cfg := Config{PublicURL: c.public}
		err := oauthSettings(&cfg)
		if (err == nil) != (c.wrong == "") || (err != nil && !strings.Contains(err.Error(), c.wrong)) {
			t.Errorf("%+v: %v", c, err)
		}
		if err == nil && cfg.OAuth != (c.on == "on") {
			t.Errorf("%+v: OAuth = %v", c, cfg.OAuth)
		}
	}
}
