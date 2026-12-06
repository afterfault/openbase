// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
	"time"
)

func TestSearchProviderSettings(t *testing.T) {
	for _, k := range []string{"OPENBASE_SEARCH_PROVIDER", "OPENBASE_SEARCH_API_KEY", "EXA_API_KEY", "BRAVE_API_KEY", "SEARCH1API_KEY"} {
		t.Setenv(k, "")
	}
	var c Config
	if err := platformSettings(&c); err != nil || c.SearchProvider != "" || c.SearchProbeInterval != 30*time.Minute {
		t.Fatalf("defaults: %v %+v", err, c.Platform)
	}
	t.Setenv("OPENBASE_SEARCH_PROVIDER", "Exa")
	t.Setenv("EXA_API_KEY", "from-exa")
	if err := platformSettings(&c); err != nil || c.SearchProvider != "exa" || c.SearchAPIKey != "from-exa" {
		t.Fatalf("vendor key: %v %q %q", err, c.SearchProvider, c.SearchAPIKey)
	}
	t.Setenv("OPENBASE_SEARCH_API_KEY", "from-openbase")
	if err := platformSettings(&c); err != nil || c.SearchAPIKey != "from-openbase" {
		t.Fatalf("OPENBASE_SEARCH_API_KEY wins: %v %q", err, c.SearchAPIKey)
	}
	t.Setenv("OPENBASE_SEARCH_PROVIDER", "search1api")
	t.Setenv("OPENBASE_SEARCH_API_KEY", "")
	t.Setenv("SEARCH1API_KEY", "from-search1api")
	if err := platformSettings(&c); err != nil || c.SearchProvider != "search1api" || c.SearchAPIKey != "from-search1api" {
		t.Fatalf("search1api key: %v %q %q", err, c.SearchProvider, c.SearchAPIKey)
	}
	t.Setenv("OPENBASE_SEARCH_PROVIDER", "brave")
	t.Setenv("OPENBASE_SEARCH_API_KEY", "")
	if err := platformSettings(&c); err == nil || !strings.Contains(err.Error(), "BRAVE_API_KEY") {
		t.Fatalf("missing key: %v", err)
	}
	t.Setenv("OPENBASE_SEARCH_PROVIDER", "google")
	if err := platformSettings(&c); err == nil {
		t.Fatal("unknown provider accepted")
	}
}
