// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"maps"
	"strings"
	"testing"
)

func TestParseLabels(t *testing.T) {
	for _, c := range []struct {
		in   string
		want map[string]string
	}{
		{"", nil},
		{" , ", nil},
		{"openbase.test-run=123-1-integration", map[string]string{"openbase.test-run": "123-1-integration"}},
		{"team=search, empty=", map[string]string{"team": "search", "empty": ""}},
		{"a=b=c", map[string]string{"a": "b=c"}},
	} {
		got, err := ParseLabels(c.in)
		if err != nil || !maps.Equal(got, c.want) {
			t.Errorf("ParseLabels(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"novalue", "=v", "Upper=v", "-a=v", "a-=v", "a b=v", "a=1,a=2", "a=" + strings.Repeat("x", 257), "a=x\ty", strings.Repeat("k", 129) + "=v"} {
		if got, err := ParseLabels(in); err == nil {
			t.Errorf("ParseLabels(%q) = %v, want an error", in, got)
		}
	}
}

func TestLoadSessionLabels(t *testing.T) {
	baseEnv(t)
	t.Setenv("OPENBASE_SESSION_LABELS", "openbase.test-run=9-1-integration")
	c, err := Load()
	if err != nil || c.SessionLabels["openbase.test-run"] != "9-1-integration" {
		t.Fatalf("got %v, %v", c.SessionLabels, err)
	}
	t.Setenv("OPENBASE_SESSION_LABELS", "Bad=1")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPENBASE_SESSION_LABELS") {
		t.Fatalf("want an OPENBASE_SESSION_LABELS error, got %v", err)
	}
}
