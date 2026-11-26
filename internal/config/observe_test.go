// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

// The observe cap must hold a whole record-mode map, and the project quotas
// must be in range.
func TestObserveLimits(t *testing.T) {
	t.Setenv("OPENBASE_DATABASE_URL", "postgres://openbase@127.0.0.1/openbase")
	t.Setenv("OPENBASE_SECRET_KEY", strings.Repeat("k", 32))
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{nil, ""},
		{map[string]string{"OPENBASE_RESOURCE_MAP_MAX_BYTES": "256m", "OPENBASE_OBSERVE_MAX_BYTES": "256m"}, "OPENBASE_OBSERVE_MAX_BYTES must be"},
		{map[string]string{"OPENBASE_RESOURCE_MAP_MAX_BYTES": "256m", "OPENBASE_OBSERVE_MAX_BYTES": "400m"}, ""},
		{map[string]string{"OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES": "1m"}, "OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES must be"},
		{map[string]string{"OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT": "0"}, "OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT must be"},
	} {
		t.Run(c.want, func(t *testing.T) {
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			cfg, err := Load()
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("%v: %v", c.env, err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("%v: error %v, want %q", c.env, err, c.want)
			case c.want == "" && (cfg.ResourceMapProjectMaxCount != 100 || cfg.ResourceMapProjectMaxBytes != 2<<30):
				t.Fatalf("project quotas %d, %d", cfg.ResourceMapProjectMaxCount, cfg.ResourceMapProjectMaxBytes)
			}
		})
	}
}
