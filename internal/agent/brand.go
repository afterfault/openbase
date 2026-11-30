// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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

// chromeMetadata is the userAgentMetadata (Emulation.setUserAgentOverride)
// of Google Chrome on Linux for the browser's product string
// ("Chrome/131.0.6778.85"): everything as Chromium reports it, with
// Chrome's brands.
func chromeMetadata(product, kernel string) (map[string]any, error) {
	m := chromeVersion.FindStringSubmatch(product)
	if m == nil {
		return nil, fmt.Errorf("unrecognized browser version %q", product)
	}
	major, _ := strconv.Atoi(m[2])
	return map[string]any{
		"brands":          chromeBrands(major, m[2]),
		"fullVersionList": chromeBrands(major, m[1]),
		"fullVersion":     m[1],
		"platform":        "Linux",
		"platformVersion": kernel,
		"architecture":    "x86",
		"model":           "",
		"mobile":          false,
		"bitness":         "64",
		"wow64":           false,
		"formFactors":     []string{"Desktop"},
	}, nil
}

// kernelVersion is the platform version Chrome on Linux reports: the
// kernel release's first three numbers.
func kernelVersion() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	m := regexp.MustCompile(`^\d+(\.\d+){0,2}`).FindString(strings.TrimSpace(string(b)))
	for strings.Count(m, ".") < 2 && m != "" {
		m += ".0"
	}
	return m
}

// applyChromeBrand makes every page and worker of the browser at endpoint
// report Google Chrome's brands (navigator.userAgentData and the
// Sec-CH-UA headers) for a stealth session. New targets are held until
// the override is set, so no script or request sees Chromium's brands.
func applyChromeBrand(ctx context.Context, endpoint string, v browserVersion) error {
	meta, err := chromeMetadata(v.Browser, kernelVersion())
	if err != nil {
		return err
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	conn.SetReadLimit(64 << 20)
	b := &brander{ctx: ctx, override: map[string]any{"userAgent": v.UserAgent, "userAgentMetadata": meta}}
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
		TargetInfo         struct{ Type string }
		WaitingForDebugger bool
	}
	if json.Unmarshal(params, &v) == nil {
		go b.attach(v.SessionID, v.TargetInfo.Type, v.WaitingForDebugger)
	}
}

func (b *brander) attach(session, kind string, waiting bool) {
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
}
