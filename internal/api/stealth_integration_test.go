// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/store"
)

func stealthCreate(t *testing.T, raw string) createRequest {
	t.Helper()
	var v createRequest
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Stealth is on for personal sessions (mode personal, or a personal
// context) and off for others unless asked for; an explicit choice wins;
// the project's default changes what "unless asked" means.
func TestResolveStealth(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	personal, err := db.CreateContext(ctx, p.ID, nil, store.ContextOptions{Personal: true, Locale: "fr-FR", Timezone: "Europe/Paris"})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := db.CreateContext(ctx, p.ID, nil, store.ContextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		mode, body, context string
		want                bool
	}{
		{"personal", `{}`, "", false},
		{"personal", `{"browserSettings":{"mode":"personal"}}`, "", true},
		{"personal", `{}`, personal.ID, true},
		{"personal", `{}`, plain.ID, false},
		{"personal", `{"browserSettings":{"mode":"automation"}}`, personal.ID, false},
		{"personal", `{"browserSettings":{"stealth":false}}`, personal.ID, false},
		{"personal", `{"browserSettings":{"stealth":true}}`, "", true},
		{"personal", `{"browserSettings":{"advancedStealth":true}}`, "", true},
		{"on", `{}`, "", true},
		{"on", `{"browserSettings":{"mode":"automation"}}`, "", false},
		{"on", `{"browserSettings":{"stealth":false}}`, "", false},
		{"off", `{}`, personal.ID, false},
		{"off", `{"browserSettings":{"mode":"personal"}}`, "", false},
		{"off", `{"browserSettings":{"stealth":true}}`, "", true},
	}
	for _, c := range cases {
		if _, err := db.SetStealthSettings(ctx, p.ID, store.StealthSettings{DefaultMode: c.mode}); err != nil {
			t.Fatal(err)
		}
		got, err := a.resolveStealth(ctx, p, stealthCreate(t, c.body), store.CreateParams{ContextID: c.context})
		if err != nil {
			t.Fatalf("%s %s: %v", c.mode, c.body, err)
		}
		if got.on != c.want || (got.options != nil) != c.want {
			t.Errorf("default %s, %s, context %q: stealth %v, want %v", c.mode, c.body, c.context, got.on, c.want)
		}
		if got.on && c.context == personal.ID && (got.options.Locale != "fr-FR" || got.options.Timezone != "Europe/Paris") {
			t.Errorf("personal context locale not used: %+v", got.options)
		}
	}
	if err := db.DeleteStealthSettings(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resolveStealth(ctx, p, stealthCreate(t, `{"browserSettings":{"stealth":false,"advancedStealth":true}}`), store.CreateParams{}); err == nil {
		t.Error("stealth false with advancedStealth true accepted")
	}
	if _, err := a.resolveStealth(ctx, p, stealthCreate(t, `{"browserSettings":{"mode":"robot"}}`), store.CreateParams{}); err == nil {
		t.Error("unknown mode accepted")
	}
}

// A stealth session does not sign as an agent: asking for both is an
// error, and signing turns default stealth off.
func TestStealthAndBotAuth(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	personal, err := db.CreateContext(ctx, p.ID, nil, store.ContextOptions{Personal: true})
	if err != nil {
		t.Fatal(err)
	}
	signing := store.CreateParams{BotAuth: &store.BotAuthOptions{All: true}}
	if _, err := a.resolveStealth(ctx, p, stealthCreate(t, `{"browserSettings":{"stealth":true}}`), signing); err == nil || !strings.Contains(err.Error(), "botAuth") {
		t.Fatalf("stealth with signing accepted: %v", err)
	}
	signing.ContextID = personal.ID
	got, err := a.resolveStealth(ctx, p, stealthCreate(t, `{}`), signing)
	if err != nil || got.on {
		t.Fatalf("a signing session got default stealth: %+v, %v", got, err)
	}
}

// A stealth session with no proxies leaves through the project's default
// ones and takes its locale from their stated exit; its own proxies win.
func TestStealthProjectProxies(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	proxies := `[{"type":"external","server":"http://p.example:3128","username":"u","password":"secret","geolocation":{"country":"DE"}}]`
	w := httptest.NewRecorder()
	if err := a.putStealthSettings(w, httptest.NewRequest("PUT", "/v1/x/stealth/settings", strings.NewReader(`{"defaultMode":"on","proxies":`+proxies+`}`)), p); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), "p.example") {
		t.Fatalf("settings view: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	if err := a.getStealthSettings(w, httptest.NewRequest("GET", "/v1/x/stealth/settings", nil), p); err != nil || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("get: %v %s", err, w.Body)
	}
	got, err := a.resolveStealth(ctx, p, stealthCreate(t, `{}`), store.CreateParams{})
	if err != nil || !got.on || !strings.Contains(string(got.proxies), "secret") || got.options.Timezone != "Europe/Berlin" || got.options.Locale != "de-DE" {
		t.Fatalf("project proxies not used: %+v %s, %v", got, got.proxies, err)
	}
	got, err = a.resolveStealth(ctx, p, stealthCreate(t, `{"proxies":[{"type":"external","server":"q.example:1","geolocation":{"country":"JP"}}]}`), store.CreateParams{})
	if err != nil || got.proxies != nil || got.options.Timezone != "Asia/Tokyo" {
		t.Fatalf("session proxies must win: %+v, %v", got, err)
	}
	if err := a.deleteStealthSettings(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/", nil), p); err != nil {
		t.Fatal(err)
	}
	if s, err := db.StealthSettings(ctx, p.ID); err != nil || s.DefaultMode != "personal" || s.Proxies != nil {
		t.Fatalf("after delete: %+v, %v", s, err)
	}
}

func TestCreatePersonalContext(t *testing.T) {
	a, db, p := botAuthAPI(t)
	w := httptest.NewRecorder()
	if err := a.createContext(w, httptest.NewRequest("POST", "/v1/contexts", strings.NewReader(`{"personal":true,"locale":"en-GB","timezone":"Europe/London"}`)), p); err != nil {
		t.Fatal(err)
	}
	var v struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	c, err := db.Context(t.Context(), p.ID, v.ID)
	if err != nil || !c.Personal || c.Locale != "en-GB" || c.Timezone != "Europe/London" {
		t.Fatalf("context %+v, %v", c, err)
	}
	for _, raw := range []string{`{"timezone":"Nowhere/Land"}`, `{"locale":"x"}`} {
		if err := a.createContext(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/contexts", strings.NewReader(raw)), p); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

// loginContext creates a context through POST /v1/contexts, with the
// body openbase login sends, and returns its ID.
func loginContext(t *testing.T, a *API, p store.Project, raw string) (string, error) {
	t.Helper()
	w := httptest.NewRecorder()
	if err := a.createContext(w, httptest.NewRequest("POST", "/v1/contexts", strings.NewReader(raw)), p); err != nil {
		return "", err
	}
	var v struct{ ID string }
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.ID == "" {
		t.Fatalf("create context: %d %s", w.Code, w.Body)
	}
	return v.ID, nil
}

// openbase verify sends mode automation, so a check that starts from a
// login saved by openbase login (a personal context) never runs in stealth.
func TestVerifySessionWithPersonalLoginIsNotStealth(t *testing.T) {
	a, _, p := botAuthAPI(t)
	id, err := loginContext(t, a, p, `{"name":"app.example.com","personal":true,"locale":"en-US","timezone":"Asia/Kolkata"}`)
	if err != nil {
		t.Fatal(err)
	}
	cx := `"context":{"id":"` + id + `","persist":false}`
	for body, want := range map[string]bool{
		// internal/verify's sessionBody (TestSessionBody there pins it).
		`{"timeout":1800,"browserSettings":{"mode":"automation","recordSession":true,` + cx + `}}`: false,
		// Without the mode the saved login makes it personal.
		`{"timeout":1800,"browserSettings":{"recordSession":true,` + cx + `}}`: true,
	} {
		in, err := a.sessionParams(t.Context(), p, stealthCreate(t, body))
		if err != nil {
			t.Fatal(err)
		}
		if (in.Observe.Stealth != nil) != want {
			t.Errorf("%s: stealth %+v, want on=%v", body, in.Observe.Stealth, want)
		}
	}
}

// proxies false is an explicit "no proxy": the project's default proxies
// are not used for it, only when proxies is left out or null.
func TestProxiesFalseIsNotReplacedByProjectProxies(t *testing.T) {
	a, _, p := botAuthAPI(t)
	w := httptest.NewRecorder()
	if err := a.putStealthSettings(w, httptest.NewRequest("PUT", "/v1/x/stealth/settings", strings.NewReader(`{"defaultMode":"on","proxies":[{"type":"external","server":"http://p.example:3128","username":"u","password":"pw"}]}`)), p); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]bool{`{"proxies":false}`: false, `{"proxies":null}`: true, `{}`: true} {
		got, err := a.resolveStealth(t.Context(), p, stealthCreate(t, body), store.CreateParams{})
		if err != nil || !got.on {
			t.Fatalf("%s: %+v, %v", body, got, err)
		}
		if (got.proxies != nil) != want {
			t.Errorf("%s: project proxies used = %v, want %v", body, got.proxies != nil, want)
		}
	}
}

// A proxy's stated exit replaces the person's locale and time zone field
// by field: one that names only its time zone keeps the person's locale.
func TestProxyGeoOverridesEachField(t *testing.T) {
	a, db, p := botAuthAPI(t)
	cx, err := db.CreateContext(t.Context(), p.ID, nil, store.ContextOptions{Personal: true, Locale: "fr-FR", Timezone: "Europe/Paris"})
	if err != nil {
		t.Fatal(err)
	}
	for geo, want := range map[string][2]string{
		`{"timezone":"Europe/Berlin"}`: {"fr-FR", "Europe/Berlin"},
		`{"locale":"de-DE"}`:           {"de-DE", "Europe/Paris"},
		`{"country":"JP"}`:             {"ja-JP", "Asia/Tokyo"},
		`{"city":"Lyon"}`:              {"fr-FR", "Europe/Paris"},
	} {
		body := `{"browserSettings":{"context":{"id":"` + cx.ID + `"}},"proxies":[{"type":"external","server":"http://p.example:3128","geolocation":` + geo + `}]}`
		got, err := a.resolveStealth(t.Context(), p, stealthCreate(t, body), store.CreateParams{ContextID: cx.ID})
		if err != nil || !got.on {
			t.Fatalf("%s: %+v, %v", geo, got, err)
		}
		if got.options.Locale != want[0] || got.options.Timezone != want[1] {
			t.Errorf("geolocation %s: %s %s, want %s %s", geo, got.options.Locale, got.options.Timezone, want[0], want[1])
		}
	}
}

// openbase login sends this machine's zone, which may have no slash.
func TestLoginContextWithSlashlessZone(t *testing.T) {
	a, _, p := botAuthAPI(t)
	for i, z := range []string{"GMT", "EST5EDT", "Japan", "Zulu", "Etc/UTC"} {
		if _, err := loginContext(t, a, p, fmt.Sprintf(`{"name":"zone-%d","personal":true,"timezone":%q}`, i, z)); err != nil {
			t.Errorf("timezone %q: %v", z, err)
		}
	}
	for i, z := range []string{"Local", "../../etc/passwd", "Not/AZone"} {
		if _, err := loginContext(t, a, p, fmt.Sprintf(`{"name":"bad-%d","timezone":%q}`, i, z)); err == nil {
			t.Errorf("timezone %q accepted", z)
		}
	}
}

// MCP session_create goes through the same create helper as POST
// /v1/sessions: the personal-context default, explicit stealth, human
// input, and the 400s.
func TestMCPCreateSharesStealth(t *testing.T) {
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	cx, err := db.CreateContext(ctx, p.ID, nil, store.ContextOptions{Personal: true, Locale: "fr-FR", Timezone: "Europe/Paris"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := a.sessionParams(ctx, p, stealthCreate(t, `{"browserSettings":{"context":{"id":"`+cx.ID+`"}}}`))
	if err != nil || in.Observe.Stealth == nil || in.Observe.Stealth.Locale != "fr-FR" {
		t.Fatalf("personal context: %+v, %v", in.Observe.Stealth, err)
	}
	in, err = a.sessionParams(ctx, p, stealthCreate(t, `{"browserSettings":{"stealth":true,"humanInput":true}}`))
	if err != nil || in.Observe.Stealth == nil || !in.Observe.HumanInput {
		t.Fatalf("stealth and humanInput: %+v %v, %v", in.Observe.Stealth, in.Observe.HumanInput, err)
	}
	for _, raw := range []string{`{"browserSettings":{"solveCaptchas":true}}`, `{"browserSettings":{"mode":"robot"}}`} {
		_, err := a.CreateSession(ctx, p, json.RawMessage(raw), "", "")
		var pr problem
		if !errors.As(err, &pr) || pr.code != 400 {
			t.Errorf("MCP create %s: %v, want 400", raw, err)
		}
	}
}
