// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package login

import "testing"

func TestLocalLocale(t *testing.T) {
	for env, want := range map[string]string{"en_GB.UTF-8": "en-GB", "de_DE": "de-DE", "fr": "fr", "C.UTF-8": "", "POSIX": ""} {
		t.Setenv("LC_ALL", "")
		t.Setenv("LC_MESSAGES", "")
		t.Setenv("LANG", env)
		if got := localLocale(); got != want {
			t.Errorf("LANG=%s: %q, want %q", env, got, want)
		}
	}
}

func TestLocalZone(t *testing.T) {
	t.Setenv("TZ", "Europe/Berlin")
	if got := localZone(); got != "Europe/Berlin" {
		t.Fatalf("TZ=Europe/Berlin: %q", got)
	}
	t.Setenv("TZ", "Not/AZone")
	if got := localZone(); got != "" {
		t.Fatalf("invalid TZ became %q", got)
	}
}
