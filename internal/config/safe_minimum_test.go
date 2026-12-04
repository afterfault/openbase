// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func TestSafeActionsMinimumSetting(t *testing.T) {
	if m, err := safeActionsMinimum(" "); m != nil || err != nil {
		t.Fatalf("empty: %+v, %v", m, err)
	}
	m, err := safeActionsMinimum(`{"mode":"HOLD","allowMcpApprove":true}`)
	if err != nil || m.Mode != "hold" || !m.AllowMCPApprove || m.AllowOnTimeoutApprove {
		t.Fatalf("valid: %+v, %v", m, err)
	}
	for raw, want := range map[string]string{
		`{"mode":"hold","allowMcpAprove":true}`: "OPENBASE_SAFE_ACTIONS_MINIMUM must be one JSON object",
		`{"mode":"hold"} {}`:                    "OPENBASE_SAFE_ACTIONS_MINIMUM must be one JSON object",
		`hold`:                                  "OPENBASE_SAFE_ACTIONS_MINIMUM must be one JSON object",
		`{"mode":"sometimes"}`:                  "OPENBASE_SAFE_ACTIONS_MINIMUM: minimum.mode",
		`{}`:                                    "OPENBASE_SAFE_ACTIONS_MINIMUM: minimum.mode",
	} {
		if _, err := safeActionsMinimum(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
}
