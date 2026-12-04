// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// Headless Chrome names itself HeadlessChrome in its User-Agent header,
// navigator.userAgent and, in Google Chrome's builds, its client hints
// brands. Bot defences refuse that name outright (an edge's 403 "Access
// Denied", a refused HTTP/2 stream, a CAPTCHA or an "update your browser"
// page) on sites that let the same person's Chrome in. A local browser acts
// for the person running it, so a headless one sends what the same browser
// sends with a window: its own user agent and client hints with "Chrome" in
// place of "HeadlessChrome", from the first request of every page, frame
// and worker. Nothing else changes: the platform, versions and languages
// stay the machine's own.

// personUA is ua as the same browser sends it with a window. ok is false
// when ua does not name HeadlessChrome.
func personUA(ua string) (string, bool) {
	if !strings.Contains(ua, "HeadlessChrome/") {
		return ua, false
	}
	return strings.ReplaceAll(ua, "HeadlessChrome/", "Chrome/"), true
}

// personBrands renames a HeadlessChrome brand in a client hints brand list
// (brands or fullVersionList) to Google Chrome, the brand of the build that
// says it.
func personBrands(list []map[string]any) []map[string]any {
	for _, b := range list {
		if b["brand"] == "HeadlessChrome" {
			b["brand"] = "Google Chrome"
		}
	}
	return list
}

// clientHints reads the high-entropy client hints, the user agent metadata
// of Emulation.setUserAgentOverride, in a page.
const clientHints = `navigator.userAgentData.getHighEntropyValues(["architecture", "bitness", "formFactors", "fullVersionList", "model", "platformVersion", "wow64"])`

var (
	hintsCacheMu sync.Mutex
	hintsCache   = map[string]map[string]any{}
)

// presentAsChrome makes the headless browser on m send its windowed
// identity (personUA) to every target, or does nothing when it already
// does. It reads the browser's client hints (browserHints), then
// attaches the daemon's own connection to every target, holding each new
// one until the override is set.
func presentAsChrome(ctx context.Context, m *cdpMux) error {
	raw, err := m.call(ctx, "Browser.getVersion", nil)
	if err != nil {
		return err
	}
	var v struct {
		UserAgent string `json:"userAgent"`
		Revision  string `json:"revision"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	ua, ok := personUA(v.UserAgent)
	if !ok {
		return nil
	}
	cacheKey := v.UserAgent + "\x00" + v.Revision
	hintsCacheMu.Lock()
	meta := hintsCache[cacheKey]
	hintsCacheMu.Unlock()
	if meta == nil {
		meta, err = browserHints(ctx, m)
		if err != nil {
			return err
		}
		hintsCacheMu.Lock()
		hintsCache[cacheKey] = meta
		hintsCacheMu.Unlock()
	}
	p := &presenter{m: m, own: map[string]bool{}, override: map[string]any{"userAgent": ua, "userAgentMetadata": meta}}
	m.setOwn(p.event)
	_, err = m.call(ctx, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true})
	return err
}

// browserHints reads the browser's client hints, with HeadlessChrome brands
// renamed. Pages read them only in a secure context, which the start page
// (about:blank) is not: they are read in a version page (chrome://version)
// opened in a browser context of its own and closed again.
func browserHints(ctx context.Context, m *cdpMux) (map[string]any, error) {
	raw, err := m.call(ctx, "Target.createBrowserContext", map[string]any{"disposeOnDetach": true})
	if err != nil {
		return nil, err
	}
	var bc struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := json.Unmarshal(raw, &bc); err != nil || bc.BrowserContextID == "" {
		return nil, errors.New("the browser gave no browser context")
	}
	defer func() {
		_, _ = m.call(ctx, "Target.disposeBrowserContext", map[string]any{"browserContextId": bc.BrowserContextID})
	}()
	raw, err = m.call(ctx, "Target.createTarget", map[string]any{"url": "chrome://version/", "browserContextId": bc.BrowserContextID})
	if err != nil {
		return nil, err
	}
	var t struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &t); err != nil || t.TargetID == "" {
		return nil, errors.New("the browser gave no version page")
	}
	raw, err = m.call(ctx, "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true})
	if err != nil {
		return nil, err
	}
	var a struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.SessionID == "" {
		return nil, errors.New("the browser gave no session for its version page")
	}
	// The page is secure once its own document has replaced the initial
	// about:blank.
	for {
		raw, err = m.callOn(ctx, a.SessionID, "Runtime.evaluate", map[string]any{"expression": "isSecureContext && navigator.userAgentData !== undefined", "returnByValue": true})
		if err != nil {
			return nil, err
		}
		var ready struct {
			Result struct {
				Value bool `json:"value"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &ready) == nil && ready.Result.Value {
			break
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("the version page did not load")
		case <-time.After(15 * time.Millisecond):
		}
	}
	raw, err = m.callOn(ctx, a.SessionID, "Runtime.evaluate", map[string]any{"expression": clientHints, "awaitPromise": true, "returnByValue": true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			Value struct {
				Brands          []map[string]any `json:"brands"`
				FullVersionList []map[string]any `json:"fullVersionList"`
				Platform        string           `json:"platform"`
				PlatformVersion string           `json:"platformVersion"`
				Architecture    string           `json:"architecture"`
				Model           string           `json:"model"`
				Mobile          bool             `json:"mobile"`
				Bitness         string           `json:"bitness"`
				Wow64           bool             `json:"wow64"`
				FormFactors     []string         `json:"formFactors"`
			} `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	h := r.Result.Value
	if len(r.ExceptionDetails) > 0 || len(h.Brands) == 0 {
		return nil, errors.New("the version page has no client hints")
	}
	meta := map[string]any{
		"brands":          personBrands(h.Brands),
		"fullVersionList": personBrands(h.FullVersionList),
		"platform":        h.Platform,
		"platformVersion": h.PlatformVersion,
		"architecture":    h.Architecture,
		"model":           h.Model,
		"mobile":          h.Mobile,
		"bitness":         h.Bitness,
		"wow64":           h.Wow64,
	}
	if h.FormFactors != nil {
		meta["formFactors"] = h.FormFactors
	}
	return meta, nil
}

// presenter sets the override on every target the daemon's connection is
// attached to.
type presenter struct {
	m        *cdpMux
	override map[string]any
	mu       sync.Mutex
	own      map[string]bool // the sessions the daemon's auto-attach made
}

// autoAttachTypes are the targets whose own frames and workers are attached
// too: a cross-site frame and a worker are targets of their own.
var autoAttachTypes = map[string]bool{"page": true, "iframe": true, "webview": true, "worker": true, "shared_worker": true, "service_worker": true}

// presentWait bounds each command that sets up one target.
const presentWait = 10 * time.Second

func (p *presenter) event(session, method string, params json.RawMessage) {
	var v struct {
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			Type string `json:"type"`
		} `json:"targetInfo"`
		WaitingForDebugger bool `json:"waitingForDebugger"`
	}
	if (method != "Target.attachedToTarget" && method != "Target.detachedFromTarget") || json.Unmarshal(params, &v) != nil || v.SessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if session != "" && !p.own[session] {
		return // a session of a client that has gone
	}
	if method == "Target.detachedFromTarget" {
		delete(p.own, v.SessionID)
		return
	}
	p.own[v.SessionID] = true
	go p.attached(v.SessionID, v.TargetInfo.Type, v.WaitingForDebugger)
}

func (p *presenter) attached(session, kind string, waiting bool) {
	ctx, cancel := context.WithTimeout(context.Background(), presentWait)
	defer cancel()
	switch kind {
	case "page", "iframe", "webview":
		_, _ = p.m.callOn(ctx, session, "Emulation.setUserAgentOverride", p.override)
	case "worker", "shared_worker", "service_worker":
		_, _ = p.m.callOn(ctx, session, "Network.setUserAgentOverride", p.override)
	}
	if autoAttachTypes[kind] {
		_, _ = p.m.callOn(ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true})
	}
	if waiting {
		_, _ = p.m.callOn(ctx, session, "Runtime.runIfWaitingForDebugger", nil)
	}
}
