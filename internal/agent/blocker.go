// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// blockable are the declarativeNetRequest resource types a session may block.
var blockable = []string{"image", "font", "media", "stylesheet"}

// writeBlocker writes an unpacked Manifest V3 extension whose single static
// declarativeNetRequest rule blocks the given resource types in every tab.
// Chromium applies the rule itself, so blocked requests never reach the
// network and cost the agent nothing per request. It returns the directory.
func writeBlocker(work string, types []string) (string, error) {
	for _, t := range types {
		if !slices.Contains(blockable, t) {
			return "", errors.New("unknown resource type to block")
		}
	}
	dir := filepath.Join(work, "openbase-block-resources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	manifest := map[string]any{
		"manifest_version": 3,
		"name":             "OpenBase resource blocking",
		"version":          "1.0",
		"description":      "Blocks the resource types set in browserSettings.blockResources.",
		"permissions":      []string{"declarativeNetRequest"},
		"declarative_net_request": map[string]any{
			"rule_resources": []map[string]any{{"id": "block", "enabled": true, "path": "rules.json"}},
		},
	}
	rules := []map[string]any{{
		"id": 1, "priority": 1,
		"action":    map[string]string{"type": "block"},
		"condition": map[string]any{"resourceTypes": types},
	}}
	for name, v := range map[string]any{"manifest.json": manifest, "rules.json": rules} {
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		if err := safefile.WriteSecret(filepath.Join(dir, name), data); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// cdpResourceTypes maps blockable declarativeNetRequest types to the CDP
// Network.ResourceType values the Fetch domain matches.
var cdpResourceTypes = map[string]string{"image": "Image", "font": "Font", "media": "Media", "stylesheet": "Stylesheet"}

// offRecordBlocker blocks resource types in browser contexts made with
// Target.createBrowserContext (Playwright's browser.newContext(), Puppeteer's
// createBrowserContext). Extensions do not run in those off-the-record
// contexts, so the declarativeNetRequest rule cannot reach them; this pauses
// only requests of the blocked types there, with the Fetch domain, and fails
// them as BlockedByClient. The default context keeps the extension, which costs
// no CDP traffic per request.
type offRecordBlocker struct {
	mux      *cdpMux
	ctx      context.Context
	patterns []map[string]string
	mu       sync.Mutex
	offline  map[string]bool // browserContextId -> made by createBrowserContext
}

// applyOffRecordBlocking starts blocking types in off-the-record contexts on
// the browser at cdpEndpoint until ctx ends. It returns once new targets are
// held for it.
func applyOffRecordBlocking(ctx context.Context, cdpEndpoint string, types []string) error {
	b := &offRecordBlocker{ctx: ctx, offline: map[string]bool{}}
	for _, t := range types {
		rt, ok := cdpResourceTypes[t]
		if !ok {
			return errors.New("unknown resource type to block")
		}
		b.patterns = append(b.patterns, map[string]string{"urlPattern": "*", "resourceType": rt, "requestStage": "Request"})
	}
	conn, err := wsrelay.Dial(ctx, cdpEndpoint, "", nil)
	if err != nil {
		return fmt.Errorf("resource blocking: %w", err)
	}
	conn.SetReadLimit(64 << 20)
	b.mux = &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: b.event}
	go func() {
		_ = b.mux.read(ctx)
		_ = conn.CloseNow()
	}()
	if err := b.mux.call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		_ = conn.CloseNow()
		return fmt.Errorf("resource blocking: %w", err)
	}
	return nil
}

func (b *offRecordBlocker) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var v struct {
			SessionID  string
			TargetInfo struct {
				Type             string
				BrowserContextID string
			}
			WaitingForDebugger bool
		}
		if json.Unmarshal(params, &v) == nil {
			go b.attach(v.SessionID, v.TargetInfo.Type, v.TargetInfo.BrowserContextID, v.WaitingForDebugger)
		}
	case "Fetch.requestPaused":
		var v struct{ RequestID string }
		if json.Unmarshal(params, &v) == nil {
			go func() {
				_ = b.mux.call(b.ctx, session, "Fetch.failRequest", map[string]any{"requestId": v.RequestID, "errorReason": "BlockedByClient"}, nil)
			}()
		}
	}
}

// madeByClient reports whether id is a context made with createBrowserContext.
// Target.getBrowserContexts lists exactly those, never the default context.
func (b *offRecordBlocker) madeByClient(id string) bool {
	if id == "" {
		return false
	}
	b.mu.Lock()
	known, seen := b.offline[id]
	b.mu.Unlock()
	if seen {
		return known
	}
	var out struct{ BrowserContextIDs []string }
	if err := b.mux.call(b.ctx, "", "Target.getBrowserContexts", nil, &out); err != nil {
		return true // unsure: blocking a default-context target costs only time
	}
	made := slices.Contains(out.BrowserContextIDs, id)
	b.mu.Lock()
	b.offline[id] = made
	b.mu.Unlock()
	return made
}

func (b *offRecordBlocker) attach(session, kind, browserContext string, waiting bool) {
	if interceptTypes[kind] && b.madeByClient(browserContext) {
		if err := b.mux.call(b.ctx, session, "Fetch.enable", map[string]any{"patterns": b.patterns}, nil); err == nil {
			_ = b.mux.call(b.ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
		}
	}
	if waiting {
		_ = b.mux.call(b.ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
}
