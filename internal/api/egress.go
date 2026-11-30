// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strings"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/upstream"
)

// egressParams reads proxies, browserSettings.allowedDomains,
// browserSettings.ignoreCertificateErrors, browserSettings.diet and the
// effective navigation policy. It returns nil when none is set.
func egressParams(cfg config.Config, proxies json.RawMessage, domains []string, ignoreCerts bool, nav *contract.NavigationPolicy, diet string) (*contract.Egress, error) {
	e := &contract.Egress{IgnoreCertificateErrors: ignoreCerts, Navigation: nav}
	set := ignoreCerts || nav != nil
	switch diet {
	case "", "off":
	case "agent", "strict":
		e.Diet, set = diet, true
	default:
		return nil, bad("browserSettings.diet must be off, agent or strict")
	}
	if len(domains) > 0 {
		if len(domains) > 100 {
			return nil, bad("browserSettings.allowedDomains accepts at most 100 domains")
		}
		for _, d := range domains {
			// The proxy matches canonical names (hostmatch.Canonical), so IDN and
			// odd IP spellings are stored in that form.
			r, err := hostmatch.ParseRule(strings.TrimPrefix(strings.TrimSpace(d), "*."), hostmatch.Options{BareCoversSubdomains: true})
			if errors.Is(err, hostmatch.ErrPublicSuffix) {
				return nil, bad(fmt.Sprintf("browserSettings.allowedDomains entry %q allows every site under a public suffix; list the sites instead", d))
			}
			if err != nil || strings.Contains(r.String(), ":") {
				return nil, bad("browserSettings.allowedDomains entries must be host names such as example.com")
			}
			e.AllowedDomains = append(e.AllowedDomains, r.String())
		}
		set = true
	}
	routes, err := proxyRoutes(cfg, proxies)
	if err != nil {
		return nil, err
	}
	if len(routes) > 0 {
		e.Routes, set = routes, true
	}
	if !set {
		return nil, nil
	}
	if cfg.EgressDisabled {
		if nav != nil {
			return nil, bad("navigation policies need the egress proxy, which this server disables")
		}
		return nil, bad("proxies, allowedDomains, ignoreCertificateErrors and diet need the egress proxy, which this server disables")
	}
	return e, nil
}

func proxyRoutes(cfg config.Config, raw json.RawMessage) ([]contract.ProxyRoute, error) {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "false" {
		return nil, nil
	}
	pool := func(pattern string) (contract.ProxyRoute, error) {
		if len(cfg.ProxyPool) == 0 {
			return contract.ProxyRoute{}, bad("managed proxies need OPENBASE_PROXY_POOL on this server; pass type external proxies instead")
		}
		u, _ := url.Parse(cfg.ProxyPool[rand.IntN(len(cfg.ProxyPool))]) // #nosec G404 -- load spreading, not security.
		r := contract.ProxyRoute{DomainPattern: pattern, Trusted: true}
		if u.User != nil {
			r.Username = u.User.Username()
			r.Password, _ = u.User.Password()
			u.User = nil
		}
		r.Server = u.String()
		return r, nil
	}
	if string(raw) == "true" {
		r, err := pool("")
		return []contract.ProxyRoute{r}, err
	}
	var list []struct {
		Type, Server, Username, Password, DomainPattern string
		ProxyID                                         *string
		Geolocation                                     json.RawMessage
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, bad("proxies must be a boolean or an array of proxy configurations")
	}
	if len(list) > 20 {
		return nil, bad("proxies accepts at most 20 entries")
	}
	routes := make([]contract.ProxyRoute, 0, len(list))
	for _, p := range list {
		if p.DomainPattern != "" {
			if len(p.DomainPattern) > 500 {
				return nil, bad("proxies domainPattern is too long")
			}
			if _, err := regexp.Compile("^(?:" + p.DomainPattern + ")$"); err != nil {
				return nil, bad("proxies domainPattern is not a valid regular expression")
			}
		}
		switch p.Type {
		case "browserbase":
			if p.ProxyID != nil || len(p.Geolocation) > 0 {
				return nil, unsupported("proxies geolocation and proxyId")
			}
			r, err := pool(p.DomainPattern)
			if err != nil {
				return nil, err
			}
			routes = append(routes, r)
		case "external":
			server := p.Server
			if !strings.Contains(server, "://") {
				server = "http://" + server
			}
			u, err := url.Parse(server)
			if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
				!upstream.Supported(u.Scheme) {
				return nil, bad("external proxy server must be host:port or an http, https or socks5 URL without credentials")
			}
			u.Path = ""
			// Geolocation states where the proxy exits; a stealth session
			// takes its timezone and locale from it (sessionGeo).
			if _, err := parseGeo(p.Geolocation); err != nil {
				return nil, err
			}
			if p.ProxyID != nil {
				return nil, unsupported("proxies proxyId")
			}
			if len(p.Username) > 255 || len(p.Password) > 255 {
				return nil, bad("proxy credentials are too long")
			}
			routes = append(routes, contract.ProxyRoute{Server: u.String(), Username: p.Username, Password: p.Password, DomainPattern: p.DomainPattern})
		case "none":
			routes = append(routes, contract.ProxyRoute{DomainPattern: p.DomainPattern})
		default:
			return nil, bad("proxies type must be browserbase, external or none")
		}
	}
	return routes, nil
}
