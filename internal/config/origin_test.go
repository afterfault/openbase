// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import "testing"

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://App.Example.com":       "https://app.example.com",
		"https://app.example.com:443/":  "https://app.example.com",
		"http://127.0.0.1:8080":         "http://127.0.0.1:8080",
		"http://localhost:80":           "http://localhost",
		"https://[::1]:8443":            "https://[::1]:8443",
		"https://embed.example.com:444": "https://embed.example.com:444",
	} {
		if got, err := Origin(in); err != nil || got != want {
			t.Errorf("Origin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "*", "app.example.com", "ftp://app.example.com", "https://u:p@app.example.com",
		"https://app.example.com/path", "https://app.example.com/?q=1", "https://app.example.com/#x", "https://", "null"} {
		if got, err := Origin(in); err == nil {
			t.Errorf("Origin(%q) = %q, want an error", in, got)
		}
	}
}

func TestLiveAllowedOrigins(t *testing.T) {
	t.Setenv("OPENBASE_DATABASE_URL", "postgres://localhost/openbase")
	t.Setenv("OPENBASE_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("OPENBASE_LIVE_ALLOWED_ORIGINS", " https://Embed.example.com , http://localhost:3000 ")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.LiveOrigins) != 2 || c.LiveOrigins[0] != "https://embed.example.com" || c.LiveOrigins[1] != "http://localhost:3000" {
		t.Fatalf("LiveOrigins = %q", c.LiveOrigins)
	}
	t.Setenv("OPENBASE_LIVE_ALLOWED_ORIGINS", "https://ok.example.com,*")
	if _, err := Load(); err == nil {
		t.Fatal("accepted a wildcard origin")
	}
}
