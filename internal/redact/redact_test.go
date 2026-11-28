// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package redact

import "testing"

func TestURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.test/p?q=1&token=abc&X-Amz-Signature=s": "https://a.test/p?q=1&token=%5Bredacted%5D&X-Amz-Signature=%5Bredacted%5D",
		"https://u:p@a.test/":                              "https://%5Bredacted%5D@a.test/",
		"https://a.test/p?q=1":                             "https://a.test/p?q=1",
	} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
	for _, h := range []string{"Cookie", "Set-Cookie", "Authorization", "X-Session-Id"} {
		if !Header(h) {
			t.Errorf("%s not masked", h)
		}
	}
	if Header("Content-Type") {
		t.Error("Content-Type masked")
	}
}
