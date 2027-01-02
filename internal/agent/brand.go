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
	"sync"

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
// and platform in navigator.userAgentData and the Sec-CH-UA headers. It
// also runs script (identityScript) in every frame and worker before their
// own scripts. New targets are held until both are set, so no script or
// request sees Chromium's brands or the container's GPU.
func applyChromeBrand(ctx context.Context, endpoint string, v browserVersion, script string) error {
	meta, err := chromeMetadata(v.Browser)
	if err != nil {
		return err
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	conn.SetReadLimit(64 << 20)
	b := &brander{ctx: ctx, script: script, override: map[string]any{"userAgent": windowsUserAgent(v.UserAgent), "platform": windowsNavigatorPlatform, "userAgentMetadata": meta}}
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
	script   string
	// held are the pages hold has attached to directly.
	held sync.Map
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
	if kind == "page" {
		if _, held := b.held.Load(target); held {
			// hold's own session (its attachToTarget announces it too): hold
			// sets the override itself, and this page already has the rest.
			return
		}
	}
	switch kind {
	case "page", "iframe", "webview":
		_ = b.mux.call(b.ctx, session, "Emulation.setUserAgentOverride", b.override, nil)
		if b.script != "" {
			// Chromium runs the scripts a session adds only while the
			// session has the Page domain enabled. A target that already runs gets the script in its current
			// document too (runImmediately). One waiting for the debugger has
			// no document yet, and does not answer runImmediately until it
			// runs: its first document gets the script as every later one.
			_ = b.mux.call(b.ctx, session, "Page.enable", nil, nil)
			_ = b.mux.call(b.ctx, session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": b.script, "runImmediately": !waiting}, nil)
		}
	case "service_worker":
		// A service worker being installed has no script loaded yet, and
		// answers Network commands only once it runs: waiting for the reply
		// before letting it run would hang navigator.serviceWorker.register
		// for good. Posted in order, each takes effect before its script.
		_ = b.mux.post(b.ctx, session, "Network.setUserAgentOverride", b.override)
		if b.script != "" {
			_ = b.mux.post(b.ctx, session, "Runtime.evaluate", map[string]any{"expression": b.script, "silent": true})
		}
		if waiting {
			_ = b.mux.post(b.ctx, session, "Runtime.runIfWaitingForDebugger", nil)
		}
		return
	case "worker", "shared_worker":
		_ = b.mux.call(b.ctx, session, "Network.setUserAgentOverride", b.override, nil)
		if b.script != "" {
			// The worker waits for the debugger before its own script: this
			// runs first in its global scope.
			_ = b.mux.call(b.ctx, session, "Runtime.evaluate", map[string]any{"expression": b.script, "silent": true}, nil)
		}
	}
	if interceptTypes[kind] {
		_ = b.mux.call(b.ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	}
	if waiting {
		_ = b.mux.call(b.ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
	if kind == "page" {
		if _, held := b.held.LoadOrStore(target, true); !held {
			b.hold(target)
		}
	}
}

// hold sets the override, and adds the identity script, again on a
// session of its own, attached to the page directly. Chromium keeps the
// user agent set on an auto-attached session for every later document, but
// navigator.platform and the scripts to run in new documents only until a
// cross-process navigation. Set on a directly attached session, they hold
// across most navigations; navigator.platform can still revert, so the
// identity script sets it as well. (The script runs once in a document it
// is added to twice: it finds its earlier copy.)
func (b *brander) hold(target string) {
	var r struct{ SessionID string }
	if err := b.mux.call(b.ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &r); err != nil || r.SessionID == "" {
		return
	}
	_ = b.mux.call(b.ctx, r.SessionID, "Emulation.setUserAgentOverride", b.override, nil)
	if b.script != "" {
		_ = b.mux.call(b.ctx, r.SessionID, "Page.enable", nil, nil)
		_ = b.mux.call(b.ctx, r.SessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": b.script}, nil)
	}
}
