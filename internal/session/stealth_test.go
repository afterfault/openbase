// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A stealth session given no locale or time zone looks up its exit; one
// given both, or an automation session, does not.
func TestStealthLaunchGeoURL(t *testing.T) {
	const geo = "https://www.cloudflare.com/cdn-cgi/trace"
	for _, c := range []struct {
		options *store.StealthOptions
		cfg     contract.SessionConfig
		want    string
	}{
		{&store.StealthOptions{}, contract.SessionConfig{}, geo},
		{&store.StealthOptions{Locale: "de-DE"}, contract.SessionConfig{}, geo},
		{&store.StealthOptions{Timezone: "Europe/Berlin"}, contract.SessionConfig{Locale: "de-DE"}, ""},
		{&store.StealthOptions{Locale: "de-DE", Timezone: "Europe/Berlin"}, contract.SessionConfig{}, ""},
	} {
		var r store.Session
		r.Viewport = contract.Viewport{Width: 1280, Height: 720}
		r.Observe.Stealth = c.options
		cfg := c.cfg
		stealthLaunch(r, &cfg, geo)
		if cfg.Stealth == nil || cfg.Stealth.GeoURL != c.want {
			t.Errorf("%+v %+v: stealth %+v, want geo %q", c.options, c.cfg, cfg.Stealth, c.want)
		}
	}
	var r store.Session
	cfg := contract.SessionConfig{}
	stealthLaunch(r, &cfg, geo)
	if cfg.Stealth != nil {
		t.Fatalf("an automation session got %+v", cfg.Stealth)
	}
}
