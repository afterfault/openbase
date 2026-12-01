// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"testing"
)

func TestHeaderValue(t *testing.T) {
	if got := headerValue("yahoo: CAPTCHA\r\nX-Evil: 1", 100); got != "yahoo: CAPTCHA  X-Evil: 1" {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("é", 600) // 1200 bytes
	got := headerValue(long, 1023)
	if len(got) != 1022 || !strings.HasPrefix(long, got) {
		t.Fatalf("cut to %d bytes", len(got))
	}
}
