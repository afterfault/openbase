// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"time"
)

// Overrides are what a connection's tabs send in place of the browser's
// own: extra request headers and a user agent. They apply to every tab of
// the connection, including tabs opened later.
type Overrides struct {
	// Headers are added to every request the tabs make.
	Headers map[string]string
	// UserAgent replaces the user agent ("" keeps the browser's own). The
	// User-Agent header, navigator.userAgent, navigator.platform and, for
	// a Chromium user agent, the client hints (Sec-CH-UA headers and
	// navigator.userAgentData) all follow it.
	UserAgent string
}

// SetOverrides sets the connection's overrides and applies them to its
// open tabs; tabs it attaches later get them as they are enabled.
func (b *Browser) SetOverrides(ctx context.Context, o Overrides) error {
	o.Headers = maps.Clone(o.Headers)
	b.mu.Lock()
	b.overrides = o
	tabs := append([]*Tab(nil), b.tabs...)
	b.mu.Unlock()
	for _, t := range tabs {
		if err := b.applyOverrides(ctx, t, o); err != nil {
			return err
		}
	}
	return nil
}

// applyOverrides sends a tab its headers and user agent. Empty overrides
// clear what an earlier call set.
func (b *Browser) applyOverrides(ctx context.Context, tab *Tab, o Overrides) error {
	headers := map[string]string{}
	maps.Copy(headers, o.Headers)
	if err := b.call(ctx, tab, "Network.setExtraHTTPHeaders", map[string]any{"headers": headers}, nil); err != nil {
		return err
	}
	return b.call(ctx, tab, "Emulation.setUserAgentOverride", userAgentParams(o.UserAgent), nil)
}

// overridesFor is what enable applies to a tab it enables: nothing when
// the connection never set overrides, so other connections' tabs see no
// extra calls.
func (b *Browser) overridesFor() (Overrides, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.overrides, len(b.overrides.Headers) > 0 || b.overrides.UserAgent != ""
}

var (
	chromeVersion = regexp.MustCompile(`\bChrom(?:e|ium)/(\d+)((?:\.\d+)*)`)
	edgeVersion   = regexp.MustCompile(`\bEdg(?:A|iOS)?/(\d+)((?:\.\d+)*)`)
	operaVersion  = regexp.MustCompile(`\bOPR/(\d+)((?:\.\d+)*)`)
	windowsNT     = regexp.MustCompile(`Windows NT (\d+\.\d+)`)
	macVersion    = regexp.MustCompile(`Mac OS X (\d+(?:[._]\d+)*)`)
	androidModel  = regexp.MustCompile(`Android (\d+(?:\.\d+)*)(?:; ([^;)]+))?`)
)

// userAgentParams are the Emulation.setUserAgentOverride parameters for a
// user agent: the string, the navigator.platform that goes with it and,
// when it names a Chromium browser, client hints that match it. Without
// metadata Chrome sends no client hints, as browsers that are not Chromium
// do not. An empty user agent removes the override.
func userAgentParams(ua string) map[string]any {
	p := map[string]any{"userAgent": ua}
	if ua == "" {
		return p
	}
	platform, navPlatform, version, arch, bitness := "", "", "", "", ""
	mobile := strings.Contains(ua, "Mobile")
	model := ""
	switch {
	case strings.Contains(ua, "iPhone"):
		navPlatform = "iPhone"
	case strings.Contains(ua, "iPad"):
		navPlatform = "iPad"
	case strings.Contains(ua, "Android"):
		platform, navPlatform = "Android", "Linux armv81"
		if m := androidModel.FindStringSubmatch(ua); m != nil {
			version = m[1]
			model = strings.TrimSpace(m[2])
			if i := strings.Index(model, " Build/"); i >= 0 {
				model = model[:i]
			}
			if model == "K" {
				model = "" // a reduced user agent names no model
			}
		}
	case strings.Contains(ua, "Windows"):
		platform, navPlatform, arch, bitness = "Windows", "Win32", "x86", "64"
		if m := windowsNT.FindStringSubmatch(ua); m != nil {
			version = m[1] + ".0"
			if m[1] == "10.0" {
				version = "10.0.0"
			}
		}
	case strings.Contains(ua, "Macintosh") || strings.Contains(ua, "Mac OS X"):
		platform, navPlatform, arch, bitness = "macOS", "MacIntel", "x86", "64"
		if m := macVersion.FindStringSubmatch(ua); m != nil {
			version = strings.ReplaceAll(m[1], "_", ".")
		}
	case strings.Contains(ua, "CrOS"):
		platform, navPlatform, arch, bitness = "Chrome OS", "Linux x86_64", "x86", "64"
	case strings.Contains(ua, "Linux"):
		platform, navPlatform, arch, bitness = "Linux", "Linux x86_64", "x86", "64"
	}
	if navPlatform != "" {
		p["platform"] = navPlatform
	}
	chrome := chromeVersion.FindStringSubmatch(ua)
	if chrome == nil || platform == "" || strings.Contains(ua, "Firefox/") {
		return p
	}
	type brand struct {
		Brand   string `json:"brand"`
		Version string `json:"version"`
	}
	brands := []brand{{"Not_A Brand", "99"}, {"Chromium", chrome[1]}}
	full := []brand{{"Not_A Brand", "99.0.0.0"}, {"Chromium", chrome[1] + chrome[2]}}
	switch {
	case edgeVersion.MatchString(ua):
		m := edgeVersion.FindStringSubmatch(ua)
		brands = append(brands, brand{"Microsoft Edge", m[1]})
		full = append(full, brand{"Microsoft Edge", m[1] + m[2]})
	case operaVersion.MatchString(ua):
		m := operaVersion.FindStringSubmatch(ua)
		brands = append(brands, brand{"Opera", m[1]})
		full = append(full, brand{"Opera", m[1] + m[2]})
	case !strings.Contains(ua, "Chromium/"):
		brands = append(brands, brand{"Google Chrome", chrome[1]})
		full = append(full, brand{"Google Chrome", chrome[1] + chrome[2]})
	}
	p["userAgentMetadata"] = map[string]any{
		"brands": brands, "fullVersionList": full, "fullVersion": chrome[1] + chrome[2],
		"platform": platform, "platformVersion": version, "architecture": arch, "bitness": bitness,
		"model": model, "mobile": mobile, "wow64": false,
	}
	return p
}

// CallOn runs fn, a JavaScript function source, with an element of a tab
// as this, and decodes what it returns into out. A selector that matches
// only hidden elements still resolves, after wait (DefaultWait when zero).
func (b *Browser) CallOn(ctx context.Context, tabID string, t Target, wait time.Duration, fn string, args []any, out *json.RawMessage) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	if wait > 0 {
		t.Wait = wait
	}
	return b.retry(ctx, tab, t, func(t Target) error {
		id, err := b.node(ctx, tab, t)
		if err != nil {
			return err
		}
		if err := b.callOn(ctx, tab, id, fn, args, out); err != nil {
			return staleError(t, err)
		}
		return nil
	})
}
