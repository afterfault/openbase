// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func modalEnv(t *testing.T) {
	t.Helper()
	baseEnv(t)
	for k, v := range map[string]string{
		"OPENBASE_RUNTIME": "modal", "OPENBASE_MODAL_IMAGE": "im-x", "OPENBASE_MODAL_INBOUND_CIDRS": "203.0.113.7/32",
		"OPENBASE_INTERNAL_URL": "https://control.example.com", "OPENBASE_MODAL_IDLE_TIMEOUT": "", "OPENBASE_MODAL_MAX_LIFETIME": "",
		"OPENBASE_MODAL_INBOUND_ALLOW_BROAD": "",
	} {
		t.Setenv(k, v)
	}
}

func TestModalTimeoutsAreWholeSeconds(t *testing.T) {
	modalEnv(t)
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	// Modal rejects anything but whole seconds at create time, so these
	// would start a server whose every create fails.
	for k, v := range map[string]string{"OPENBASE_MODAL_IDLE_TIMEOUT": "90500ms", "OPENBASE_MODAL_MAX_LIFETIME": "15m0.5s"} {
		modalEnv(t)
		t.Setenv(k, v)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "whole number of seconds") {
			t.Errorf("%s=%s: %v", k, v, err)
		}
	}
}

func TestModalRefusesBroadInbound(t *testing.T) {
	for _, cidrs := range []string{"0.0.0.0/0", "::/0", "203.0.113.7/32,10.0.0.0/8", "2001:db8::/32"} {
		modalEnv(t)
		t.Setenv("OPENBASE_MODAL_INBOUND_CIDRS", cidrs)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPENBASE_MODAL_INBOUND_ALLOW_BROAD") {
			t.Errorf("%s: %v", cidrs, err)
		}
		t.Setenv("OPENBASE_MODAL_INBOUND_ALLOW_BROAD", "true")
		if c, err := Load(); err != nil || !c.Modal.InboundAllowBroad {
			t.Errorf("%s with the explicit flag: %v", cidrs, err)
		}
	}
	modalEnv(t)
	t.Setenv("OPENBASE_MODAL_INBOUND_CIDRS", "203.0.113.0/24,2001:db8::/48")
	if _, err := Load(); err != nil {
		t.Errorf("narrow prefixes refused: %v", err)
	}
}
