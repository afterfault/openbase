// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "testing"

func TestCookieImportNeedsTLSOrLoopback(t *testing.T) {
	for _, ok := range []string{"https://browser.example.com", "http://127.0.0.1:8080", "http://localhost:18800", "http://[::1]:80", "http://127.9.9.9"} {
		if err := secureForCookies(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://browser.example.com", "http://10.0.0.5:8080", "http://localhost.example.com", "http://127.0.0.1.nip.io", "ws://127.0.0.1", "ftp://localhost"} {
		if err := secureForCookies(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
