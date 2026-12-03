// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package cookies

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Site is one site's cookies in a profile, counted without reading a value.
type Site struct {
	Domain  string
	Cookies int
	// Unreadable counts the cookies no other program can decrypt, and Why
	// says why.
	Unreadable int
	Why        string
}

// Census counts the profile's unexpired, unpartitioned cookies per site
// without decrypting any. With domains, it counts those domains (and their
// subdomains), one row each, in the order given; without, every
// registrable domain the profile has cookies for, most cookies first.
func Census(ctx context.Context, profile string, domains []string) ([]Site, error) {
	conn, _, done, err := openDB(profile)
	if err != nil {
		return nil, err
	}
	defer done()
	rows, err := cookieRows(ctx, conn, "host_key,expires_utc,substr(encrypted_value,1,3)")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	sites := map[string]*Site{}
	for _, d := range domains {
		sites[d] = &Site{Domain: d}
	}
	now := time.Now()
	for rows.Next() {
		var host string
		var expires int64
		var prefix []byte
		if err := rows.Scan(&host, &expires, &prefix); err != nil {
			return nil, errors.New("unexpected Chrome cookie database row")
		}
		if expires != 0 && chromeTime(expires).Before(now) {
			continue
		}
		key := ""
		if len(domains) > 0 {
			for _, d := range domains {
				if Matches(host, d) {
					key = d
					break
				}
			}
		} else if etld1, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimPrefix(host, ".")); err == nil {
			key = etld1
		}
		if key == "" {
			continue
		}
		s := sites[key]
		if s == nil {
			s = &Site{Domain: key}
			sites[key] = s
		}
		s.Cookies++
		if string(prefix) == "v20" {
			s.Unreadable++
			s.Why = Unreadable(prefix)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Site, 0, len(sites))
	for _, s := range sites {
		out = append(out, *s)
	}
	if len(domains) > 0 {
		sort.Slice(out, func(i, j int) bool {
			return slices.Index(domains, out[i].Domain) < slices.Index(domains, out[j].Domain)
		})
	} else {
		sort.Slice(out, func(i, j int) bool {
			if out[i].Cookies != out[j].Cookies {
				return out[i].Cookies > out[j].Cookies
			}
			return out[i].Domain < out[j].Domain
		})
	}
	return out, nil
}

// ReadSites returns the profile's unexpired cookies for each domain and its
// subdomains. A value that cannot be decrypted is skipped and counted by
// reason in skipped, so one app-bound cookie does not stop the rest.
func ReadSites(ctx context.Context, src Source, domains []string) (list []Cookie, skipped map[string]int, err error) {
	if src.Browser != "chrome" && src.Browser != "chromium" && src.Browser != "edge" {
		return nil, nil, errors.New("cookie import supports chrome, edge and chromium")
	}
	d, err := keyring(ctx, src)
	if err != nil {
		return nil, nil, err
	}
	return readDB(ctx, src.Profile, func(host string) bool {
		for _, dom := range domains {
			if Matches(host, dom) {
				return true
			}
		}
		return false
	}, d, true)
}
