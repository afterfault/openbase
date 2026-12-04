// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func direct() dialFunc { return (&net.Dialer{}).DialContext }

// A lookup sent through a catch-all upstream proxy route leaves through
// that proxy, as the session's pages do.
func TestLookupExitThroughUpstreamRoute(t *testing.T) {
	geo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ip=203.0.113.9\nloc=JP\n")
	}))
	defer geo.Close()
	var tunneled atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		tunneled.Store(r.Host)
		up, err := net.Dial("tcp", geo.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(up, buf); _ = up.Close() }()
		_, _ = io.Copy(c, up)
		_ = c.Close()
	}))
	defer proxy.Close()
	e, err := newEgress(&contract.Egress{Stealth: true, Routes: []contract.ProxyRoute{{Server: proxy.URL, Trusted: true}}})
	if err != nil {
		t.Fatal(err)
	}
	dial, err := lookupDialer(e, "http://geo.example/cdn-cgi/trace")
	if err != nil {
		t.Fatal(err)
	}
	g, err := lookupExit(t.Context(), "http://geo.example/cdn-cgi/trace", dial)
	if err != nil || g.Country != "JP" || tunneled.Load() != "geo.example:80" {
		t.Fatalf("%+v %v (tunneled %v)", g, err, tunneled.Load())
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
		if g, err := lookupExit(t.Context(), u, direct()); err == nil {
			t.Errorf("%s: got %+v", name, g)
		}
		if time.Since(start) > geoTimeout+time.Second {
			t.Errorf("%s: took %v", name, time.Since(start))
		}
	}
}

func stealthGeo(locale, zone, geoURL string) contract.SessionConfig {
	return contract.SessionConfig{Locale: locale, Timezone: zone, Stealth: &contract.Stealth{GeoURL: geoURL}}
}

// Only a stealth session missing its locale or time zone looks its exit
// up; a failure sends the empty answer and warns.
func TestStartExitLookup(t *testing.T) {
	warn := func(string, ...any) {}
	for _, b := range []contract.SessionConfig{
		{},
		{Stealth: &contract.Stealth{}},
		stealthGeo("de-DE", "Europe/Berlin", "http://geo.example/"),
	} {
		if ch := startExitLookup(t.Context(), b, nil, warn); ch != nil {
			t.Errorf("%+v started a lookup", b)
		}
	}
	geo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "loc=BR\n")
	}))
	defer geo.Close()
	ch := startExitLookup(t.Context(), stealthGeo("de-DE", "", geo.URL+"/trace"), nil, warn)
	if g := <-ch; g.Country != "BR" {
		t.Fatalf("%+v", g)
	}
	var warned atomic.Bool
	dead := geo.URL
	geo.Close()
	ch = startExitLookup(t.Context(), stealthGeo("", "", dead+"/trace"), nil, func(string, ...any) { warned.Store(true) })
	if g := <-ch; g != (exitGeo{}) || !warned.Load() {
		t.Fatalf("a failed lookup sent %+v (warned %v)", g, warned.Load())
	}
}

// The exit lookup is the agent's request, not the session's: whatever the
// session's egress settings, it is never reported as the session's
// navigation violation, never recorded as an offline socket, and it is not
// made where the session's policy would refuse it or where per-domain
// proxy routes leave no single exit to ask about.
func TestExitLookupIsNotTheSessions(t *testing.T) {
	var hits atomic.Int32
	geo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "loc=IN\n")
	}))
	defer geo.Close()
	loopback := []string{"127.0.0.0/8"}
	for _, c := range []struct {
		name    string
		url     string
		eg      contract.Egress
		offline bool
		country string
		why     string
	}{
		{name: "no restriction", eg: contract.Egress{Stealth: true, Allow: loopback}, country: "IN"},
		{name: "allowedDomains", eg: contract.Egress{Stealth: true, Allow: loopback, AllowedDomains: []string{"example.com"}}, why: "allowedDomains"},
		{name: "navigation policy", eg: contract.Egress{Stealth: true, Allow: loopback, Navigation: &contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedDomains: []string{"127.0.0.1"}}}}}, why: "navigation policy"},
		{name: "blocked URL", url: "http://geo.example/cdn-cgi/trace", eg: contract.Egress{Stealth: true, Navigation: &contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedURLs: []string{"http://geo.example/cdn-cgi/*"}}}}}, why: "navigation policy"},
		{name: "per-domain proxy", eg: contract.Egress{Stealth: true, Allow: loopback, Routes: []contract.ProxyRoute{{Server: "http://203.0.113.5:3128", DomainPattern: "shop\\.example\\.de"}}}, why: "per domain"},
		{name: "offline", eg: contract.Egress{Stealth: true, Allow: loopback}, offline: true, why: "does not reach the network"},
		{name: "home exit not connected", url: "https://geo.example/cdn-cgi/trace", eg: contract.Egress{Stealth: true, Exit: "home"}, why: "unavailable"},
		{name: "private range", eg: contract.Egress{Stealth: true}, why: "not allowed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			hits.Store(0)
			eg := c.eg
			e, err := newEgress(&eg)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var reported []contract.NavigationViolation
			var sockets []string
			e.report = func(v contract.NavigationViolation) { mu.Lock(); reported = append(reported, v); mu.Unlock() }
			e.offline.Store(c.offline)
			e.onOffline = func(addr string) { mu.Lock(); sockets = append(sockets, addr); mu.Unlock() }
			u := c.url
			if u == "" {
				u = geo.URL + "/cdn-cgi/trace"
			}
			cfg := stealthGeo("", "", u)
			cfg.Egress = &eg
			// The proxy listens as in a session, though the lookup does not use it.
			if _, err := startEgress(t.Context(), cfg, e, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			var warning atomic.Value
			warning.Store("")
			g := <-startExitLookup(t.Context(), cfg, e, func(_ string, kv ...any) { warning.Store(fmt.Sprint(kv...)) })
			applyExitGeo(&cfg, g)
			mu.Lock()
			defer mu.Unlock()
			if len(reported) != 0 || len(sockets) != 0 {
				t.Errorf("the lookup was recorded as the session's: violations %+v, offline sockets %v", reported, sockets)
			}
			w := warning.Load().(string)
			if c.country != "" {
				if g.Country != c.country || cfg.Locale != "en-IN" || cfg.Timezone != "Asia/Kolkata" || hits.Load() != 1 || w != "" {
					t.Errorf("got %+v, %q %q, %d requests, warning %q", g, cfg.Locale, cfg.Timezone, hits.Load(), w)
				}
				return
			}
			if g != (exitGeo{}) || !strings.Contains(w, c.why) {
				t.Errorf("got %+v, warning %q; want none and a warning naming %q", g, w, c.why)
			}
			if hits.Load() != 0 {
				t.Errorf("the lookup reached the lookup server %d times", hits.Load())
			}
		})
	}
}
