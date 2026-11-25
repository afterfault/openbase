package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return "", err
		}
	}
	return dir, nil
}
