// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestParseGeo(t *testing.T) {
	g, err := parseGeo(json.RawMessage(`{"country":"de","city":"Berlin"}`))
	if err != nil || g.Country != "DE" || g.Locale != "de-DE" || g.Timezone != "Europe/Berlin" {
		t.Fatalf("country DE: %+v, %v", g, err)
	}
	g, err = parseGeo(json.RawMessage(`{"country":"US","timezone":"America/Los_Angeles"}`))
	if err != nil || g.Locale != "en-US" || g.Timezone != "America/Los_Angeles" {
		t.Fatalf("stated zone must win over the country's: %+v, %v", g, err)
	}
	if g, err := parseGeo(nil); g != nil || err != nil {
		t.Fatal("no geolocation must mean none")
	}
	for _, raw := range []string{`"DE"`, `{"country":"Germany"}`, `{"timezone":"Mars/Olympus"}`, `{"timezone":"../../etc/passwd"}`, `{"locale":"de_DE.UTF-8"}`} {
		if _, err := parseGeo(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted geolocation %s", raw)
		}
	}
}

// The catch-all external proxy's exit is the session's; a domain-scoped
// one counts only when no catch-all states one.
func TestSessionGeo(t *testing.T) {
	g := sessionGeo(json.RawMessage(`[{"type":"external","server":"a:1","domainPattern":"x[.]com","geolocation":{"country":"FR"}},{"type":"external","server":"b:1","geolocation":{"country":"JP"}}]`))
	if g == nil || g.Timezone != "Asia/Tokyo" {
		t.Fatalf("catch-all geo = %+v", g)
	}
	g = sessionGeo(json.RawMessage(`[{"type":"external","server":"a:1","domainPattern":"x[.]com","geolocation":{"country":"FR"}}]`))
	if g == nil || g.Locale != "fr-FR" {
		t.Fatalf("scoped geo = %+v", g)
	}
	if sessionGeo(json.RawMessage(`true`)) != nil || sessionGeo(json.RawMessage(`[{"type":"external","server":"a:1"}]`)) != nil {
		t.Fatal("a proxy without geolocation stated one")
	}
}

func TestExternalProxyGeolocation(t *testing.T) {
	if _, err := egressParams(config.Config{}, json.RawMessage(`[{"type":"external","server":"socks5://p.example:1080","username":"u","password":"p","geolocation":{"country":"GB"}}]`), nil, false, nil, ""); err != nil {
		t.Fatalf("external proxy geolocation refused: %v", err)
	}
	if _, err := egressParams(config.Config{}, json.RawMessage(`[{"type":"external","server":"p.example:1080","geolocation":{"country":"Narnia"}}]`), nil, false, nil, ""); err == nil {
		t.Fatal("invalid geolocation accepted")
	}
}

func TestStealthSettingsParams(t *testing.T) {
	cfg := config.Config{SecretKey: "0123456789abcdef0123456789abcdef-stealth"}
	s, err := stealthSettingsParams(cfg, "p1", "", nil)
	if err != nil || s.DefaultMode != "personal" || s.Proxies != nil {
		t.Fatalf("defaults: %+v, %v", s, err)
	}
	s, err = stealthSettingsParams(cfg, "p1", "on", json.RawMessage(`[{"type":"external","server":"http://p.example:3128","username":"u","password":"secret"}]`))
	if err != nil || len(s.Proxies) == 0 {
		t.Fatalf("proxies: %+v, %v", s, err)
	}
	if json.Valid(s.Proxies) {
		t.Fatal("project proxies are stored unsealed")
	}
	for mode, raw := range map[string]string{"sometimes": "", "on": `[{"type":"browserbase"}]`, "off": `{"type":"external"}`} {
		if _, err := stealthSettingsParams(cfg, "p1", mode, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted mode %s proxies %s", mode, raw)
		}
	}
}

// Zone names the tz database loads, with or without a slash, are accepted;
// names that are not zones or could reach outside the database are not.
func TestValidZone(t *testing.T) {
	for _, z := range []string{"Europe/Berlin", "America/Argentina/Buenos_Aires", "UTC", "Etc/GMT+5", "GMT", "EST5EDT", "Japan", "Singapore", "Zulu"} {
		if !validZone(z) {
			t.Errorf("validZone(%q) = false", z)
		}
	}
	for _, z := range []string{"", "Local", "Not/AZone", "../../etc/passwd", "/etc/localtime", "Europe/../Berlin", "Europe/Berlin\n", "UTC;x", "Europe/" + strings.Repeat("x", 64)} {
		if validZone(z) {
			t.Errorf("validZone(%q) = true", z)
		}
	}
}

// OpenBase does not solve CAPTCHAs: the challenge routes only list them,
// and solveCaptchas is refused (TestUnsupportedCreateOptions).
func TestChallengeRoutesOnlyList(t *testing.T) {
	for route := range (&API{}).stealthRoutes() {
		if strings.Contains(route, "challenges") && route != "GET /v1/x/sessions/{id}/challenges" {
			t.Errorf("unexpected challenge route %s", route)
		}
	}
}
