// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUserAgentParams(t *testing.T) {
	for _, c := range []struct {
		name, ua, navPlatform, want string // want: parts of the metadata JSON, "" for none
	}{
		{"chrome windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.6778.85 Safari/537.36", "Win32",
			`"brand":"Google Chrome","version":"131"|"brand":"Google Chrome","version":"131.0.6778.85"|"platform":"Windows"|"platformVersion":"10.0.0"|"mobile":false`},
		{"edge mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36 Edg/130.0.2849.68", "MacIntel",
			`"brand":"Microsoft Edge","version":"130"|"platform":"macOS"|"platformVersion":"10.15.7"`},
		{"chrome android", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36", "Linux armv81",
			`"platform":"Android"|"model":"Pixel 8"|"mobile":true|"platformVersion":"14"`},
		{"firefox", "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0", "Win32", ""},
		{"safari iphone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1", "iPhone", ""},
		{"a bot", "my-crawler/1.0", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := userAgentParams(c.ua)
			if p["userAgent"] != c.ua {
				t.Fatalf("userAgent %v", p["userAgent"])
			}
			if got, _ := p["platform"].(string); got != c.navPlatform {
				t.Fatalf("navigator.platform %q, want %q", got, c.navPlatform)
			}
			md, has := p["userAgentMetadata"]
			if c.want == "" {
				if has {
					t.Fatalf("client hints for a user agent that is not Chromium: %v", md)
				}
				return
			}
			b, _ := json.Marshal(md)
			for _, w := range strings.Split(c.want, "|") {
				if !strings.Contains(string(b), w) {
					t.Fatalf("%s not in %s", w, b)
				}
			}
		})
	}
	if p := userAgentParams(""); len(p) != 1 || p["userAgent"] != "" {
		t.Fatalf("reset: %v", p)
	}
}
