// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestBrowserBinary(t *testing.T) {
	b := contract.SessionConfig{}
	if bin, err := browserBinary("", &b); err != nil || bin != "chromium" || b.Headless {
		t.Fatalf("default image: %q %v headless=%v", bin, err, b.Headless)
	}
	if bin, err := browserBinary(contract.BrowserFlavorHeadlessShell, &b); err != nil || bin != "chromium-headless-shell" || !b.Headless {
		t.Fatalf("headless-shell: %q %v headless=%v", bin, err, b.Headless)
	}
	blocked := contract.SessionConfig{BlockResources: []string{"image"}}
	if _, err := browserBinary(contract.BrowserFlavorHeadlessShell, &blocked); err == nil || !strings.Contains(err.Error(), "blockResources is not supported") {
		t.Fatalf("headless-shell accepted blockResources: %v", err)
	}
	if _, err := browserBinary("", &blocked); err != nil {
		t.Fatalf("default image refused blockResources: %v", err)
	}
}
