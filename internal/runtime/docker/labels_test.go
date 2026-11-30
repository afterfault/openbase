// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"maps"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestWithLabels(t *testing.T) {
	own := map[string]string{managed: "true", sessionLabel: "s1"}
	if got := (&Driver{}).withLabels(own); !maps.Equal(got, own) {
		t.Fatalf("no extra labels: got %v", got)
	}
	d := &Driver{cfg: config.Config{SessionLabels: map[string]string{"openbase.test-run": "7-1-integration", managed: "false"}}}
	got := d.withLabels(own)
	want := map[string]string{managed: "true", sessionLabel: "s1", "openbase.test-run": "7-1-integration"}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v (the driver's own labels win)", got, want)
	}
	if own["openbase.test-run"] != "" {
		t.Fatal("withLabels changed the map it was given")
	}
}
