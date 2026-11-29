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
		{"proxies left alone", `{"options":{"proxies":true}}`, `{"options":{"proxies":true}}`},
		{"egress fields kept", `{"options":{"egress":{"allowedDomains":["a.com"]}}}`, `{"options":{"egress":{"allowedDomains":["a.com"],"exit":"home"}}}`},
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
