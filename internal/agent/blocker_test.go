// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestWriteBlocker(t *testing.T) {
	work := t.TempDir()
	dir, err := writeBlocker(work, []string{"image", "font"})
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version     int      `json:"manifest_version"`
		Permissions []string `json:"permissions"`
		DNR         struct {
			Resources []struct {
				Path    string `json:"path"`
				Enabled bool   `json:"enabled"`
			} `json:"rule_resources"`
		} `json:"declarative_net_request"`
	}
	readJSONFile(t, filepath.Join(dir, "manifest.json"), &manifest)
	if manifest.Version != 3 || !slices.Equal(manifest.Permissions, []string{"declarativeNetRequest"}) ||
		len(manifest.DNR.Resources) != 1 || manifest.DNR.Resources[0].Path != "rules.json" || !manifest.DNR.Resources[0].Enabled {
		t.Fatalf("manifest: %+v", manifest)
	}
	var rules []struct {
		Action    struct{ Type string } `json:"action"`
		Condition struct {
			ResourceTypes []string `json:"resourceTypes"`
		} `json:"condition"`
	}
	readJSONFile(t, filepath.Join(dir, "rules.json"), &rules)
	if len(rules) != 1 || rules[0].Action.Type != "block" || !slices.Equal(rules[0].Condition.ResourceTypes, []string{"image", "font"}) {
		t.Fatalf("rules: %+v", rules)
	}
	if _, err := writeBlocker(work, []string{"script"}); err == nil {
		t.Fatal("blocking scripts must be refused")
	}
}

func TestFlagsLoadBlockerWithUserExtension(t *testing.T) {
	var cfg config.Agent
	cfg.Browser.Viewport.Width, cfg.Browser.Viewport.Height = 1280, 720
	args := flags(cfg, "/p", []string{"/w/ext-1", "/w/openbase-block-resources"})
	want := "--load-extension=/w/ext-1,/w/openbase-block-resources"
	if !slices.Contains(args, want) || !slices.Contains(args, "--disable-extensions-except=/w/ext-1,/w/openbase-block-resources") {
		t.Fatalf("flags: %v", args)
	}
}

func readJSONFile(t *testing.T, path string, dst any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}
