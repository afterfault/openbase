// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/netguard"
	updial "github.com/afterfault/openbase/internal/upstream"
)

// geoTimeout bounds the exit lookup; a session whose lookup fails keeps
// the defaults (en-US, UTC).
const geoTimeout = 4 * time.Second

var (
	countryCode = regexp.MustCompile(`^[A-Za-z]{2}$`)
	zoneName    = regexp.MustCompile(`^[A-Za-z0-9_+\-/]{1,64}$`)
)

// exitGeo is where a session's traffic leaves from.
type exitGeo struct {
	Country, Zone string
}

// dialFunc opens a connection to addr (host:port).
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// lookupExit asks lookupURL where connections that dial opens come from.
func lookupExit(ctx context.Context, lookupURL string, dial dialFunc) (exitGeo, error) {
	tr := &http.Transport{Proxy: nil, DialContext: dial, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, geoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lookupURL, nil)
	if err != nil {
		return exitGeo{}, err
	}
	req.Header.Set("Accept", "application/json, text/plain")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return exitGeo{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return exitGeo{}, errors.New("exit lookup answered " + resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return exitGeo{}, err
	}
	g := parseExitGeo(body)
	if g.Country == "" {
		return exitGeo{}, errors.New("exit lookup named no country")
	}
	return g, nil
}

// parseExitGeo reads a lookup's answer: Cloudflare's trace format, a
// "loc=DE" line, or a JSON object with a country code (country,
// country_code or countryCode) and optionally a time zone (timezone or
// time_zone). What it cannot read, or that is not a two-letter code or a
// zone name, is left empty.
func parseExitGeo(body []byte) exitGeo {
	var g exitGeo
	if t := bytes.TrimSpace(body); len(t) > 0 && t[0] == '{' {
		var v map[string]any
		if json.Unmarshal(t, &v) != nil {
			return g
		}
		for _, k := range []string{"country_code", "countryCode", "country"} {
			if s, ok := v[k].(string); ok && countryCode.MatchString(s) {
				g.Country = strings.ToUpper(s)
				break
			}
		}
		for _, k := range []string{"timezone", "time_zone"} {
			if s, ok := v[k].(string); ok && validExitZone(s) {
				g.Zone = s
				break
			}
		}
		return g
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "loc="); ok && countryCode.MatchString(v) {
			g.Country = strings.ToUpper(v)
		}
	}
	return g
}

// validExitZone accepts a zone name the tz database has (not "Local",
// which is this machine's zone).
func validExitZone(z string) bool {
	if z == "Local" || !zoneName.MatchString(z) || strings.Contains(z, "..") || strings.HasPrefix(z, "/") {
		return false
	}
	_, err := time.LoadLocation(z)
	return err == nil
}

// applyExitGeo fills the locale and time zone b was not given from where
// the session leaves: the country's (contract.CountryDefaults), with the
// lookup's own zone preferred, being more precise in a country with several.
func applyExitGeo(b *contract.SessionConfig, g exitGeo) {
	locale, zone, ok := contract.CountryDefaults(g.Country)
	if b.Locale == "" && ok {
		b.Locale = locale
	}
	if b.Timezone == "" {
		switch {
		case g.Zone != "":
			b.Timezone = g.Zone
		case ok:
			b.Timezone = zone
		}
	}
}

// errLookupSkipped is an exit lookup the agent did not make, and why.
type errLookupSkipped struct{ why string }

func (e *errLookupSkipped) Error() string { return "exit lookup skipped: " + e.why }

// lookupDialer is how the exit lookup reaches lookupURL: the way the
// session's own traffic would leave (its upstream proxy or home exit, or
// directly), so the lookup sees the address sites see. e is the session's
// egress proxy; nil means the session's traffic leaves directly.
//
// The lookup is the agent's request, not the session's: it is not sent
// through the proxy's listener and nothing it does is reported as the
// session's navigation violation. It is not made at all (errLookupSkipped)
// where the session's policy would refuse it (offline, allowedDomains,
// navigation policy) or where no single exit stands for the session (proxy
// routes chosen per domain).
func lookupDialer(e *egress, lookupURL string) (dialFunc, error) {
	if e == nil {
		d := &net.Dialer{Timeout: geoTimeout}
		return d.DialContext, nil
	}
	rules := e.rules.Load()
	if e.offline.Load() {
		return nil, &errLookupSkipped{"the session does not reach the network"}
	}
	u, err := url.Parse(lookupURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, &errLookupSkipped{"invalid lookup URL"}
	}
	host, herr := navpolicy.Host(u.Hostname())
	_, p, serr := net.SplitHostPort(hostPort(u))
	port, perr := strconv.Atoi(p)
	if herr != nil || serr != nil || perr != nil {
		return nil, &errLookupSkipped{"invalid lookup URL"}
	}
	if !rules.domainAllowed(host) {
		return nil, &errLookupSkipped{"the session's allowedDomains do not include the lookup host"}
	}
	d := rules.nav.Host(host)
	if u.Scheme == "https" {
		d = rules.nav.Tunnel(host, port)
	} else if rules.nav.URLRules() {
		if pu, err := navpolicy.ParseURL(u.String()); err != nil {
			d = navpolicy.Decision{Kind: contract.ViolationURL, Rule: "invalid URL"}
		} else if ud := rules.nav.URL(pu); !ud.Allowed() {
			d = ud
		}
	}
	if !d.Allowed() {
		return nil, &errLookupSkipped{"the session's navigation policy refuses the lookup host"}
	}
	if rules.exit == "" {
		for _, r := range rules.routes {
			if r.pattern != nil {
				return nil, &errLookupSkipped{"the session's proxies are chosen per domain, so no one exit stands for it"}
			}
		}
	}
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		h, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if rules.exit != "" {
			if ip, err := netip.ParseAddr(h); err == nil {
				for _, p := range netguard.Ranges {
					if p.Contains(ip.Unmap()) {
						return nil, errDenied
					}
				}
			}
			if e.exitUp == nil {
				return nil, errors.New("home exit " + rules.exit + " is unavailable in this session")
			}
			return e.exitUp.Dial(ctx, addr)
		}
		r := rules.match(h)
		if r.server == nil {
			return e.dialChecked(ctx, addr)
		}
		up, err := updial.New(r.server, upstreamNetwork{e: e, trusted: r.trusted})
		if err != nil {
			return nil, err
		}
		return up.DialContext(ctx, addr)
	}, nil
}

// startExitLookup looks up the session's exit (lookupExit, through
// lookupDialer) in the background when b is a stealth session that needs it,
// and returns where its answer arrives (nil when there is no lookup). It
// sends exitGeo{} when the lookup fails or is skipped.
func startExitLookup(ctx context.Context, b contract.SessionConfig, e *egress, warn func(string, ...any)) <-chan exitGeo {
	if b.Stealth == nil || b.Stealth.GeoURL == "" || (b.Locale != "" && b.Timezone != "") {
		return nil
	}
	out := make(chan exitGeo, 1)
	go func() {
		dial, err := lookupDialer(e, b.Stealth.GeoURL)
		var g exitGeo
		if err == nil {
			g, err = lookupExit(ctx, b.Stealth.GeoURL, dial)
		}
		if err != nil {
			// The error can name the lookup host; it holds no secret.
			warn("stealth exit lookup failed; the session keeps the default locale and time zone (pass locale and timezone to set them)", "error", err.Error())
		}
		out <- g
	}()
	return out
}
