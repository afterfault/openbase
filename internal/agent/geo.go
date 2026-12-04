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
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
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

// lookupExit asks lookupURL where requests sent through proxy (the
// session's egress proxy, "http://127.0.0.1:port"; empty: direct) come
// from. Going through the session's own egress, it sees the address sites
// see: the session's upstream proxy or exit included.
func lookupExit(ctx context.Context, lookupURL, proxy string) (exitGeo, error) {
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return exitGeo{}, err
		}
		tr.Proxy = http.ProxyURL(u)
	}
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

// startExitLookup looks up the session's exit (lookupExit) in the
// background when b is a stealth session that needs it, and returns where
// its answer arrives (nil when there is no lookup). It sends exitGeo{} when
// the lookup fails.
func startExitLookup(ctx context.Context, b contract.SessionConfig, extra []string, warn func(string, ...any)) <-chan exitGeo {
	if b.Stealth == nil || b.Stealth.GeoURL == "" || (b.Locale != "" && b.Timezone != "") {
		return nil
	}
	proxy := ""
	for _, f := range extra {
		if v, ok := strings.CutPrefix(f, "--proxy-server="); ok {
			proxy = v
		}
	}
	out := make(chan exitGeo, 1)
	go func() {
		g, err := lookupExit(ctx, b.Stealth.GeoURL, proxy)
		if err != nil {
			// The error can name the lookup host; it holds no secret.
			warn("stealth exit lookup failed; the session keeps the default locale and time zone", "error", err.Error())
		}
		out <- g
	}()
	return out
}
