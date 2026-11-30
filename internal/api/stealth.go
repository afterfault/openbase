// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Session modes (browserSettings.mode).
const (
	// modePersonal is a person's own browsing: stealth by default.
	modePersonal = "personal"
	// modeAutomation is anything else: no stealth by default.
	modeAutomation = "automation"
)

var (
	localeTag = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,3}$`)
	zoneChars = regexp.MustCompile(`^[A-Za-z0-9_+\-/]+$`)
	country   = regexp.MustCompile(`^[A-Za-z]{2}$`)
)

// countryDefaults are the locale and timezone a stealth session reports
// when its proxy names only its exit country: the country's main language
// and its most populous zone.
var countryDefaults = map[string][2]string{
	"US": {"en-US", "America/New_York"}, "CA": {"en-CA", "America/Toronto"}, "MX": {"es-MX", "America/Mexico_City"},
	"BR": {"pt-BR", "America/Sao_Paulo"}, "AR": {"es-AR", "America/Argentina/Buenos_Aires"}, "GB": {"en-GB", "Europe/London"},
	"IE": {"en-IE", "Europe/Dublin"}, "FR": {"fr-FR", "Europe/Paris"}, "DE": {"de-DE", "Europe/Berlin"},
	"NL": {"nl-NL", "Europe/Amsterdam"}, "BE": {"nl-BE", "Europe/Brussels"}, "ES": {"es-ES", "Europe/Madrid"},
	"IT": {"it-IT", "Europe/Rome"}, "PT": {"pt-PT", "Europe/Lisbon"}, "CH": {"de-CH", "Europe/Zurich"},
	"AT": {"de-AT", "Europe/Vienna"}, "SE": {"sv-SE", "Europe/Stockholm"}, "NO": {"nb-NO", "Europe/Oslo"},
	"DK": {"da-DK", "Europe/Copenhagen"}, "FI": {"fi-FI", "Europe/Helsinki"}, "PL": {"pl-PL", "Europe/Warsaw"},
	"TR": {"tr-TR", "Europe/Istanbul"}, "IN": {"en-IN", "Asia/Kolkata"}, "JP": {"ja-JP", "Asia/Tokyo"},
	"KR": {"ko-KR", "Asia/Seoul"}, "SG": {"en-SG", "Asia/Singapore"}, "AU": {"en-AU", "Australia/Sydney"},
	"NZ": {"en-NZ", "Pacific/Auckland"}, "ZA": {"en-ZA", "Africa/Johannesburg"}, "AE": {"ar-AE", "Asia/Dubai"},
}

// proxyGeo is where an external proxy exits, as its owner states it.
type proxyGeo struct {
	Country, Timezone, Locale string
	// City and State are Browserbase's fields; they are accepted and unused.
	City, State string
}

// parseGeo validates an external proxy's geolocation and fills its
// locale and timezone from the country when they are not given.
func parseGeo(raw json.RawMessage) (*proxyGeo, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var g proxyGeo
	if raw[0] != '{' || json.Unmarshal(raw, &g) != nil {
		return nil, bad("proxies geolocation must be an object")
	}
	if g.Country != "" && !country.MatchString(g.Country) {
		return nil, bad("proxies geolocation.country must be an ISO 3166-1 alpha-2 code")
	}
	g.Country = strings.ToUpper(g.Country)
	if g.Locale != "" && !localeTag.MatchString(g.Locale) {
		return nil, bad("proxies geolocation.locale must be a BCP 47 tag such as de-DE")
	}
	if g.Timezone != "" && !validZone(g.Timezone) {
		return nil, bad("proxies geolocation.timezone must be an IANA zone such as Europe/Berlin")
	}
	if d, ok := countryDefaults[g.Country]; ok {
		if g.Locale == "" {
			g.Locale = d[0]
		}
		if g.Timezone == "" {
			g.Timezone = d[1]
		}
	}
	return &g, nil
}

// validZone accepts a zone name the tz database loads: Europe/Berlin, and
// also GMT, EST5EDT, Japan or Zulu. Only the characters zone names use are
// allowed, so a name cannot reach outside the database. "Local" is this
// server's own zone, not a name, so it is refused.
func validZone(z string) bool {
	if z == "" || len(z) > 64 || z == "Local" || !zoneChars.MatchString(z) || strings.Contains(z, "..") || strings.HasPrefix(z, "/") {
		return false
	}
	_, err := time.LoadLocation(z)
	return err == nil
}

// sessionGeo is the stated exit of the proxy a session's page traffic
// leaves through: its catch-all external proxy (no domainPattern), else
// its first external one. Nil when none states one.
func sessionGeo(raw json.RawMessage) *proxyGeo {
	var list []struct {
		Type, DomainPattern string
		Geolocation         json.RawMessage
	}
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var first *proxyGeo
	for _, p := range list {
		if p.Type != "external" {
			continue
		}
		g, err := parseGeo(p.Geolocation)
		if err != nil || g == nil {
			continue
		}
		if p.DomainPattern == "" {
			return g
		}
		if first == nil {
			first = g
		}
	}
	return first
}

// stealthSealKey seals a project's default proxies (they hold credentials).
func stealthSealKey(secret, project string) ([]byte, error) {
	return blob.DeriveKey(secret, "stealth proxies v1 "+project)
}

// stealthChoice is how a create request resolved stealth.
type stealthChoice struct {
	on       bool
	explicit bool
	// proxies are the project's default proxies, for a stealth session
	// that passes none.
	proxies json.RawMessage
	options *store.StealthOptions
}

// resolveStealth decides whether a new session runs in stealth
// (docs/stealth.md): browserSettings.stealth (or advancedStealth) when
// given; else the project's default, where "personal" means
// browserSettings.mode "personal" or a context marked personal. A stealth
// session does not sign with Web Bot Auth: asking for both is an error,
// and a session that asks for signing is not given stealth by default.
func (a *API) resolveStealth(ctx context.Context, p store.Project, v createRequest, in store.CreateParams) (stealthChoice, error) {
	b := v.BrowserSettings
	var c stealthChoice
	switch b.Mode {
	case "", modePersonal, modeAutomation:
	default:
		return c, bad("browserSettings.mode must be personal or automation")
	}
	settings, err := a.db.StealthSettings(ctx, p.ID)
	if err != nil {
		return c, err
	}
	var cx store.Context
	if in.ContextID != "" {
		// An unknown context is refused later with the usual 400; here it
		// just counts as not personal.
		if cx, err = a.db.Context(ctx, p.ID, in.ContextID); err != nil && !errors.Is(err, contract.ErrNotFound) {
			return c, err
		}
	}
	switch {
	case b.Stealth != nil:
		c.on, c.explicit = *b.Stealth, true
		if b.AdvancedStealth && !*b.Stealth {
			return c, bad("browserSettings.stealth false and advancedStealth true disagree")
		}
	case b.AdvancedStealth:
		c.on, c.explicit = true, true
	default:
		personal := b.Mode == modePersonal || (b.Mode == "" && cx.Personal)
		switch settings.DefaultMode {
		case store.StealthOn:
			c.on = b.Mode != modeAutomation
		case store.StealthPersonal:
			c.on = personal
		}
	}
	signs := in.BotAuth != nil
	if c.on && signs {
		if c.explicit {
			return c, bad("browserSettings.stealth and browserSettings.botAuth cannot both be on: a stealth session looks like the person's own browser, and a signed one identifies itself as an agent")
		}
		c.on = false
	}
	if !c.on {
		return c, nil
	}
	o := &store.StealthOptions{Locale: cx.Locale, Timezone: cx.Timezone}
	proxies := v.Proxies
	// Only a request that leaves proxies out gets the project's; proxies
	// false is an explicit "no proxy".
	if (len(proxies) == 0 || string(proxies) == "null") && len(settings.Proxies) > 0 {
		key, err := stealthSealKey(a.cfg.SecretKey, p.ID)
		if err != nil {
			return c, err
		}
		if proxies, err = blob.OpenBytes(key, settings.Proxies); err != nil {
			return c, err
		}
		c.proxies = proxies
	}
	if g := sessionGeo(proxies); g != nil {
		// What the proxy states replaces the profile's, field by field: a
		// proxy that names only its time zone keeps the person's locale.
		if g.Locale != "" {
			o.Locale = g.Locale
		}
		if g.Timezone != "" {
			o.Timezone = g.Timezone
		}
	}
	c.options = o
	return c, nil
}

type stealthSettingsView struct {
	DefaultMode string    `json:"defaultMode"`
	Proxies     []any     `json:"proxies"`
	CreatedAt   time.Time `json:"createdAt,omitzero"`
	UpdatedAt   time.Time `json:"updatedAt,omitzero"`
}

// view shows a project's stealth settings with proxy passwords removed.
func (a *API) stealthView(p string, v store.StealthSettings) (stealthSettingsView, error) {
	out := stealthSettingsView{DefaultMode: v.DefaultMode, Proxies: []any{}, CreatedAt: v.CreatedAt.UTC(), UpdatedAt: v.UpdatedAt.UTC()}
	if len(v.Proxies) == 0 {
		return out, nil
	}
	key, err := stealthSealKey(a.cfg.SecretKey, p)
	if err != nil {
		return out, err
	}
	raw, err := blob.OpenBytes(key, v.Proxies)
	if err != nil {
		return out, err
	}
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		return out, err
	}
	for _, e := range list {
		for k := range e {
			if strings.EqualFold(k, "password") {
				e[k] = "********"
			}
		}
		out.Proxies = append(out.Proxies, e)
	}
	return out, nil
}

func (a *API) stealthRoutes() map[string]endpoint {
	return map[string]endpoint{
		"GET /v1/x/stealth/settings":    a.getStealthSettings,
		"PUT /v1/x/stealth/settings":    a.putStealthSettings,
		"DELETE /v1/x/stealth/settings": a.deleteStealthSettings,
		// Challenges (challenges.go).
		"GET /v1/x/sessions/{id}/challenges": a.listChallenges,
	}
}

func (a *API) getStealthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	v, err := a.db.StealthSettings(r.Context(), p.ID)
	if err != nil {
		return err
	}
	out, err := a.stealthView(p.ID, v)
	if err != nil {
		return err
	}
	write(w, 200, out)
	return nil
}

func (a *API) putStealthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		DefaultMode string
		Proxies     json.RawMessage
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	s, err := stealthSettingsParams(a.cfg, p.ID, v.DefaultMode, v.Proxies)
	if err != nil {
		return err
	}
	saved, err := a.db.SetStealthSettings(r.Context(), p.ID, s)
	if err != nil {
		return err
	}
	out, err := a.stealthView(p.ID, saved)
	if err != nil {
		return err
	}
	write(w, 200, out)
	return nil
}

// stealthSettingsParams validates a project's stealth settings: the
// default mode, and default proxies in the create request's proxies form
// (external or none entries only: the operator's managed pool is already
// every session's to ask for).
func stealthSettingsParams(cfg config.Config, project, mode string, proxies json.RawMessage) (store.StealthSettings, error) {
	s := store.StealthSettings{DefaultMode: mode}
	switch mode {
	case "":
		s.DefaultMode = store.StealthPersonal
	case store.StealthPersonal, store.StealthOn, store.StealthOff:
	default:
		return s, bad("defaultMode must be personal, on or off")
	}
	if len(proxies) == 0 || string(proxies) == "null" || string(proxies) == "[]" {
		return s, nil
	}
	if proxies[0] != '[' {
		return s, bad("proxies must be a list of external proxies")
	}
	var list []struct{ Type string }
	if json.Unmarshal(proxies, &list) != nil {
		return s, bad("proxies must be a list of external proxies")
	}
	for _, e := range list {
		if e.Type != "external" && e.Type != "none" {
			return s, bad("project default proxies must be type external or none")
		}
	}
	if _, err := proxyRoutes(cfg, proxies); err != nil {
		return s, err
	}
	if cfg.EgressDisabled {
		return s, bad("proxies need the egress proxy, which this server disables")
	}
	key, err := stealthSealKey(cfg.SecretKey, project)
	if err != nil {
		return s, err
	}
	compact, err := json.Marshal(proxies)
	if err != nil {
		return s, bad("proxies must be a list of external proxies")
	}
	s.Proxies, err = blob.SealBytes(key, compact)
	return s, err
}

func (a *API) deleteStealthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteStealthSettings(r.Context(), p.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
