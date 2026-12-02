// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// brand is one entry of navigator.userAgentData's brand lists.
type brand struct {
	Brand   string `json:"brand"`
	Version string `json:"version"`
}

// chromeBrands are the brand lists Google Chrome of the given full version
// reports, generated the way Chromium's user_agent_utils does for a branded
// build: a GREASE brand, Chromium and Google Chrome, permuted by the major
// version. The shipped Chromium reports only the first two, which marks it
// as not Chrome. With full set, versions are full (fullVersionList).
func chromeBrands(major int, version string) []brand {
	chars := []string{" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"}
	greaseVersions := []string{"8", "99", "24"}
	grease := brand{"Not" + chars[major%len(chars)] + "A" + chars[(major+1)%len(chars)] + "Brand", greaseVersions[major%len(greaseVersions)]}
	if strings.Contains(version, ".") {
		grease.Version += ".0.0.0"
	}
	list := []brand{grease, {"Chromium", version}, {"Google Chrome", version}}
	orders := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	order := orders[major%len(orders)]
	out := make([]brand, 3)
	for i, at := range order {
		out[at] = list[i]
	}
	return out
}

var chromeVersion = regexp.MustCompile(`Chrome/((\d+)\.\d+\.\d+\.\d+)`)

// A stealth session presents as Google Chrome on Windows, the most common
// desktop: some sites refuse Chrome on Linux from a server's address (a
// Linux desktop is rare among people, common among bots) and let the same
// browser through as Windows. Chrome on Windows 11 still says "Windows NT
// 10.0" in its user agent; its client hints carry the real release.
const (
	windowsUserAgentPlatform = "Windows NT 10.0; Win64; x64"
	windowsPlatformVersion   = "19.0.0" // Windows 11 24H2
	windowsNavigatorPlatform = "Win32"
)

var userAgentPlatform = regexp.MustCompile(`^Mozilla/5\.0 \([^)]*\)`)

// windowsUserAgent is ua (Chromium's own, which names Linux) with Windows'
// platform token in place of Linux's.
func windowsUserAgent(ua string) string {
	return userAgentPlatform.ReplaceAllLiteralString(ua, "Mozilla/5.0 ("+windowsUserAgentPlatform+")")
}

// chromeMetadata is the userAgentMetadata (Emulation.setUserAgentOverride)
// of Google Chrome on Windows for the browser's product string
// ("Chrome/131.0.6778.85"): Chrome's brands and versions, on Windows 11.
func chromeMetadata(product string) (map[string]any, error) {
	m := chromeVersion.FindStringSubmatch(product)
	if m == nil {
		return nil, fmt.Errorf("unrecognized browser version %q", product)
	}
	major, _ := strconv.Atoi(m[2])
	return map[string]any{
		"brands":          chromeBrands(major, m[2]),
		"fullVersionList": chromeBrands(major, m[1]),
		"fullVersion":     m[1],
		"platform":        "Windows",
		"platformVersion": windowsPlatformVersion,
		"architecture":    "x86",
		"model":           "",
		"mobile":          false,
		"bitness":         "64",
		"wow64":           false,
		"formFactors":     []string{"Desktop"},
	}, nil
}

// applyChromeBrand makes every page and worker of the browser at endpoint
// report Google Chrome on Windows for a stealth session: the User-Agent
// header and navigator.userAgent, navigator.platform, and Chrome's brands
// and platform in navigator.userAgentData and the Sec-CH-UA headers. New targets are held until
// the override is set, so no script or request sees Chromium's brands.
func applyChromeBrand(ctx context.Context, endpoint string, v browserVersion) error {
	meta, err := chromeMetadata(v.Browser)
	if err != nil {
		return err
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	conn.SetReadLimit(64 << 20)
	b := &brander{ctx: ctx, override: map[string]any{"userAgent": windowsUserAgent(v.UserAgent), "platform": windowsNavigatorPlatform, "userAgentMetadata": meta}}
	b.mux = &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: b.event}
	go func() {
		_ = b.mux.read(ctx)
		_ = conn.CloseNow()
	}()
	if err := b.mux.call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		_ = conn.CloseNow()
		return err
	}
	return nil
}

type brander struct {
	mux      *cdpMux
	ctx      context.Context
	override map[string]any
}

func (b *brander) event(_, method string, params json.RawMessage) {
	if method != "Target.attachedToTarget" {
		return
	}
	var v struct {
		SessionID          string
		TargetInfo         struct{ TargetID, Type string }
		WaitingForDebugger bool
	}
	if json.Unmarshal(params, &v) == nil {
		go b.attach(v.SessionID, v.TargetInfo.TargetID, v.TargetInfo.Type, v.WaitingForDebugger)
	}
}

func (b *brander) attach(session, target, kind string, waiting bool) {
	switch kind {
	case "page", "iframe", "webview":
		_ = b.mux.call(b.ctx, session, "Emulation.setUserAgentOverride", b.override, nil)
	case "worker", "shared_worker", "service_worker":
		_ = b.mux.call(b.ctx, session, "Network.setUserAgentOverride", b.override, nil)
	}
	if interceptTypes[kind] {
		_ = b.mux.call(b.ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	}
	if waiting {
		_ = b.mux.call(b.ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
	if kind == "page" {
		b.hold(target)
	}
}

// hold sets the override again on a session of its own, attached to the
// page directly. Chromium keeps the user agent set on an auto-attached
// session for every later document, but navigator.platform only for the
// first: a cross-process navigation reverts it to Linux. Set on a directly
// attached session, it holds across navigations.
func (b *brander) hold(target string) {
	var r struct{ SessionID string }
	if err := b.mux.call(b.ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &r); err != nil || r.SessionID == "" {
		return
	}
	_ = b.mux.call(b.ctx, r.SessionID, "Emulation.setUserAgentOverride", b.override, nil)
}
