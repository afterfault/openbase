// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"testing"
)

func TestWithDefaultExit(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"no arguments", ``, `{"options":{"egress":{"exit":"home"}}}`},
		{"other options kept", `{"name":"a","options":{"viewport":{"width":1280}}}`, `{"name":"a","options":{"egress":{"exit":"home"},"viewport":{"width":1280}}}`},
		{"own exit wins", `{"options":{"egress":{"exit":"office"}}}`, `{"options":{"egress":{"exit":"office"}}}`},
		{"options proxies left alone", `{"options":{"proxies":true}}`, `{"options":{"proxies":true}}`},
		{"top-level proxies left alone", `{"proxies":true}`, `{"proxies":true}`},
		{"top-level proxy list left alone", `{"proxies":[{"type":"built-in"}]}`, `{"proxies":[{"type":"built-in"}]}`},
		{"proxies false still gets the exit", `{"proxies":false}`, `{"options":{"egress":{"exit":"home"}},"proxies":false}`},
		{"empty proxy list still gets the exit", `{"options":{"proxies":[]}}`, `{"options":{"egress":{"exit":"home"},"proxies":[]}}`},
		{"egress fields kept", `{"options":{"egress":{"other":1}}}`, `{"options":{"egress":{"exit":"home","other":1}}}`},
		{"string options passed on for the server to refuse", `{"options":"allowedDomains=a.com"}`, `{"options":"allowedDomains=a.com"}`},
		{"string egress passed on", `{"options":{"egress":"office"}}`, `{"options":{"egress":"office"}}`},
	}
	for _, c := range cases {
		got, err := withDefaultExit(json.RawMessage(c.in), "home")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		b, _ := json.Marshal(got)
		if string(b) != c.want {
			t.Errorf("%s: got %s, want %s", c.name, b, c.want)
		}
	}
	if _, err := withDefaultExit(json.RawMessage(`[1]`), "home"); err == nil {
		t.Error("an array should be refused")
	}
}
