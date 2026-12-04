// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func TestParseExitGeo(t *testing.T) {
	for _, c := range []struct {
		body string
		want exitGeo
	}{
		{"fl=12f\nh=www.cloudflare.com\nip=203.0.113.7\nts=1.2\nloc=DE\ntls=TLSv1.3\n", exitGeo{Country: "DE"}},
		{"loc=in", exitGeo{Country: "IN"}},
		{`{"ip":"203.0.113.7","country_code":"JP","timezone":"Asia/Tokyo"}`, exitGeo{"JP", "Asia/Tokyo"}},
		{`{"countryCode":"us","time_zone":"America/Chicago"}`, exitGeo{"US", "America/Chicago"}},
		{` {"country":"FR"}`, exitGeo{Country: "FR"}},
		// What is not a country code or a zone name is dropped.
		{"loc=DEU\n", exitGeo{}},
		{"loc=XX;rm -rf\n", exitGeo{}},
		{`{"country":"United States","timezone":"../../etc/passwd"}`, exitGeo{}},
		{`{"country_code":"GB","timezone":"Local"}`, exitGeo{Country: "GB"}},
		{`{"country_code":"GB","timezone":"/etc/localtime"}`, exitGeo{Country: "GB"}},
		{`{"country_code":"GB","timezone":"Mars/Olympus_Mons"}`, exitGeo{Country: "GB"}},
		{`{"country_code":"GB","timezone":"` + strings.Repeat("A", 100) + `"}`, exitGeo{Country: "GB"}},
		{`{"country_code":7,"timezone":["Europe/Paris"]}`, exitGeo{}},
		{`{"country_code":"DE"`, exitGeo{}},
		{"<html>blocked</html>", exitGeo{}},
		{"", exitGeo{}},
	} {
		if got := parseExitGeo([]byte(c.body)); got != c.want {
			t.Errorf("%.60q: got %+v, want %+v", c.body, got, c.want)
		}
	}
}

// The exit's country fills only what the session was not given.
func TestApplyExitGeo(t *testing.T) {
	for _, c := range []struct {
		given            contract.SessionConfig
		geo              exitGeo
		locale, timezone string
	}{
		{contract.SessionConfig{}, exitGeo{Country: "DE"}, "de-DE", "Europe/Berlin"},
		{contract.SessionConfig{}, exitGeo{"US", "America/Denver"}, "en-US", "America/Denver"},
		{contract.SessionConfig{Locale: "fr-FR"}, exitGeo{Country: "DE"}, "fr-FR", "Europe/Berlin"},
		{contract.SessionConfig{Timezone: "Asia/Tokyo"}, exitGeo{"DE", "Europe/Berlin"}, "de-DE", "Asia/Tokyo"},
		{contract.SessionConfig{}, exitGeo{Country: "ZZ"}, "", ""},
		{contract.SessionConfig{}, exitGeo{"ZZ", "Pacific/Fiji"}, "", "Pacific/Fiji"},
		{contract.SessionConfig{}, exitGeo{}, "", ""},
	} {
		b := c.given
		applyExitGeo(&b, c.geo)
		if b.Locale != c.locale || b.Timezone != c.timezone {
			t.Errorf("%+v + %+v: got %q %q, want %q %q", c.given, c.geo, b.Locale, b.Timezone, c.locale, c.timezone)
		}
	}
}

// The lookup goes through the session's egress proxy, so it sees the
// address sites see.
func TestLookupExitThroughProxy(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A forward proxy receives the absolute URL.
		if r.URL.Host != "geo.example" || r.URL.Path != "/cdn-cgi/trace" {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusBadGateway)
			return
		}
		proxied.Add(1)
		_, _ = io.WriteString(w, "ip=203.0.113.9\nloc=JP\n")
	}))
	defer proxy.Close()
	g, err := lookupExit(t.Context(), "http://geo.example/cdn-cgi/trace", proxy.URL)
	if err != nil || g.Country != "JP" || proxied.Load() != 1 {
		t.Fatalf("%+v %v (%d through the proxy)", g, err, proxied.Load())
	}
}

func TestLookupExitFailures(t *testing.T) {
	answer := func(status int, body string, delay time.Duration) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	for name, u := range map[string]string{
		"error status": answer(http.StatusForbidden, "loc=DE", 0),
		"no country":   answer(http.StatusOK, "<html>hello</html>", 0),
		"huge":         answer(http.StatusOK, strings.Repeat("x", 128<<10)+"\nloc=DE\n", 0),
		"slow":         answer(http.StatusOK, "loc=DE", geoTimeout+2*time.Second),
	} {
		start := time.Now()
		if g, err := lookupExit(t.Context(), u, ""); err == nil {
			t.Errorf("%s: got %+v", name, g)
		}
		if time.Since(start) > geoTimeout+time.Second {
			t.Errorf("%s: took %v", name, time.Since(start))
		}
	}
	if _, err := lookupExit(t.Context(), "http://127.0.0.1:1/", "http://%zz"); err == nil {
		t.Error("a bad proxy URL was accepted")
	}
}

// Only a stealth session missing its locale or time zone looks its exit
// up, through the --proxy-server the agent was given; a failure sends the
// empty answer.
func TestStartExitLookup(t *testing.T) {
	warn := func(string, ...any) {}
	stealth := func(locale, zone, geoURL string) contract.SessionConfig {
		return contract.SessionConfig{Locale: locale, Timezone: zone, Stealth: &contract.Stealth{GeoURL: geoURL}}
	}
	for _, b := range []contract.SessionConfig{
		{},
		{Stealth: &contract.Stealth{}},
		stealth("de-DE", "Europe/Berlin", "http://geo.example/"),
	} {
		if ch := startExitLookup(t.Context(), b, nil, warn); ch != nil {
			t.Errorf("%+v started a lookup", b)
		}
	}
	var via atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		via.Store(r.URL.String())
		_, _ = io.WriteString(w, "loc=BR\n")
	}))
	defer proxy.Close()
	ch := startExitLookup(t.Context(), stealth("de-DE", "", "http://geo.example/trace"), []string{"--proxy-server=" + proxy.URL, "--other"}, warn)
	if g := <-ch; g.Country != "BR" || via.Load() != "http://geo.example/trace" {
		t.Fatalf("%+v via %v", g, via.Load())
	}
	var warned atomic.Bool
	dead, _ := url.Parse(proxy.URL)
	proxy.Close()
	ch = startExitLookup(t.Context(), stealth("", "", "http://geo.example/trace"), []string{"--proxy-server=" + dead.String()}, func(string, ...any) { warned.Store(true) })
	if g := <-ch; g != (exitGeo{}) || !warned.Load() {
		t.Fatalf("a failed lookup sent %+v (warned %v)", g, warned.Load())
	}
}
