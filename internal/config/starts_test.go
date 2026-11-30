// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"
	"time"
)

func TestSessionStartSettings(t *testing.T) {
	baseEnv(t)
	for _, k := range []string{"OPENBASE_SESSION_START_TIMEOUT", "OPENBASE_SESSION_START_TIMEOUT_MAX", "OPENBASE_SESSION_START_ATTEMPTS", "OPENBASE_WARM_POOLS", "OPENBASE_WARM_POOL_SIZE"} {
		t.Setenv(k, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Starts.Attempts != 2 || c.Starts.TimeoutMax != 4*c.StartTimeout {
		t.Fatalf("defaults: %+v (start timeout %s)", c.Starts, c.StartTimeout)
	}
	t.Setenv("OPENBASE_SESSION_START_TIMEOUT", "20s")
	t.Setenv("OPENBASE_SESSION_START_TIMEOUT_MAX", "1m")
	t.Setenv("OPENBASE_SESSION_START_ATTEMPTS", "3")
	if c, err = Load(); err != nil || c.Starts.Attempts != 3 || c.Starts.TimeoutMax != time.Minute {
		t.Fatalf("set: %+v %v", c.Starts, err)
	}
	for k, v := range map[string]string{"OPENBASE_SESSION_START_ATTEMPTS": "0", "OPENBASE_SESSION_START_TIMEOUT_MAX": "10s"} {
		t.Setenv(k, v)
		if _, err := Load(); err == nil {
			t.Errorf("%s=%s loaded", k, v)
		}
		t.Setenv("OPENBASE_SESSION_START_ATTEMPTS", "3")
		t.Setenv("OPENBASE_SESSION_START_TIMEOUT_MAX", "1m")
	}
	// The stack turns its pool off with 0.
	t.Setenv("OPENBASE_WARM_POOL_SIZE", "0")
	if _, err := Load(); err != nil {
		t.Fatalf("pool size 0: %v", err)
	}
}

func TestStartTimeoutGrowsWithLoad(t *testing.T) {
	c := Config{StartTimeout: 30 * time.Second, Starts: Starts{TimeoutMax: 2 * time.Minute}}
	for _, tc := range []struct {
		load float64
		want time.Duration
	}{{0, 30 * time.Second}, {0.9, 30 * time.Second}, {1, 30 * time.Second}, {2, time.Minute}, {3.5, 105 * time.Second}, {12, 2 * time.Minute}} {
		if got := c.StartTimeoutUnder(tc.load); got != tc.want {
			t.Errorf("load %.1f: %s, want %s", tc.load, got, tc.want)
		}
	}
	c.Starts.TimeoutMax = 0
	if got := c.StartTimeoutUnder(8); got != 30*time.Second {
		t.Errorf("no maximum: %s", got)
	}
	if c.StartTimeoutLimit() != 30*time.Second {
		t.Errorf("limit %s", c.StartTimeoutLimit())
	}
}
