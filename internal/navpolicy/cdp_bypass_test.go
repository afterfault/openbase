// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// policies covers every way a filter is built: no policy, rules the proxy
// enforces alone, a download cap alone, URL rules and a download block.
func policies() map[string]*contract.NavigationPolicy {
	layer := func(r contract.NavigationRules) *contract.NavigationPolicy {
		return &contract.NavigationPolicy{Layers: []contract.NavigationRules{r}}
	}
	return map[string]*contract.NavigationPolicy{
		"none":             nil,
		"domains":          layer(contract.NavigationRules{AllowedDomains: []string{"a.test"}}),
		"maxDownloadBytes": layer(contract.NavigationRules{MaxDownloadBytes: 1 << 20}),
		"urls":             layer(contract.NavigationRules{BlockedURLs: []string{"https://*.test/private*"}}),
		"block":            layer(contract.NavigationRules{Downloads: "block"}),
	}
}

// referencePage is an independent reading of a URL's scheme as the WHATWG
// URL parser does it: leading and trailing C0 controls and spaces trimmed,
// ASCII tab and newlines removed, scheme compared without case.
func referencePage(u string) bool {
	for {
		u = strings.TrimFunc(u, func(r rune) bool { return r >= 0 && r <= 0x20 })
		u = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(u)
		l := strings.ToLower(u)
		if strings.HasPrefix(l, "view-source:") {
			u = u[len("view-source:"):]
			continue
		}
		return strings.HasPrefix(l, "chrome:") || strings.HasPrefix(l, "chrome-untrusted:")
	}
}

// pageSpellings are ways to write a chrome: URL that a URL parser reads as
// the chrome: scheme, each as raw JSON string content.
func pageSpellings() []string {
	var out []string
	for _, s := range []string{"chrome://version", "chrome-untrusted://terminal/"} {
		for i := 1; i < 6; i++ {
			out = append(out,
				s[:i]+"\t"+s[i:], // raw TAB, LF and CR, unescaped
				s[:i]+"\n"+s[i:],
				s[:i]+"\r"+s[i:],
				s[:i]+"\t\n\r"+s[i:],
				s[:i]+`\t`+s[i:], // JSON escapes
				s[:i]+`\n\r`+s[i:],
				s[:i]+`\u0009`+s[i:],
				s[:i]+fmt.Sprintf(`\u%04x`, s[i])+s[i+1:],
				s[:i]+fmt.Sprintf(`\u%04X`, s[i]-'a'+'A')+s[i+1:])
		}
		out = append(out,
			"   "+s, "\x01\x1f "+s, `\u0000\u001f `+s, s+" \x01", "\t"+s, // leading and trailing controls and spaces
			strings.ToUpper(s), "ChRoMe"+s[6:],
			"view-source:"+s, " VIEW-SOURCE: view-source:\t"+s)
	}
	return out
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCDPFilterBrowserPageSpellings(t *testing.T) {
	methods := []string{"Page.navigate", "Target.createTarget", "Fetch.continueRequest", "PWA.launch", `Page.n\u0061vigate`}
	for name, p := range policies() {
		f, err := NewCDPFilter(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, method := range methods {
			for _, u := range pageSpellings() {
				inner := `{"id":1,"method":"` + method + `","params":{"url":"` + u + `"}}`
				for _, m := range []string{inner, `{"id":2,"method":"Target.sendMessageToTarget","params":{"message":` + quote(inner) + `}}`} {
					if out, reply, _ := f.Message([]byte(m)); out != nil || reply == nil {
						t.Errorf("%s: %q forwarded", name, m)
					}
				}
			}
		}
		for _, m := range []string{
			`{"id":3,"method":"Page.navigate","params":{"url":"https://a.test/chrome://x"}}`,
			`{"id":4,"method":"Page.navigate","params":{"url":"chromex://version"}}`,
			`{"id":5,"method":"Runtime.evaluate","params":{"expression":"'chrome://version'"}}`,
			`{"id":6,"method":"Page.navigate","params":{"url":"about:version"}}`,
		} {
			if out, reply, _ := f.Message([]byte(m)); string(out) != m || reply != nil {
				t.Errorf("%s: %s refused: %s", name, m, reply)
			}
		}
	}
}

func TestCDPFilterRefusesProtocolEscapes(t *testing.T) {
	for name, p := range policies() {
		f, err := NewCDPFilter(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{
			`{"id":1,"method":"Target.exposeDevToolsProtocol","params":{"targetId":"T","inheritPermissions":true}}`,
			`{"id":2,"method":"Target.expose\u0044evToolsProtocol","params":{"targetId":"T"}}`,
			`{"id":3,"method":"Target.openDevTools","params":{"targetId":"T"}}`,
			`{"id":4,"method":"Target.setRemoteLocations","params":{"locations":[{"host":"10.0.0.1","port":9222}]}}`,
			`{"id":5,"method":"Browser.executeBrowserCommand","params":{"commandId":"openTabSearch"}}`,
			`{"id":6,"method":"Extensions.loadUnpacked","params":{"path":"/tmp/x"}}`,
			`{"id":7,"method":"Target.createBrowserContext","params":{"proxyServer":"direct://"}}`,
			`{"id":8,"method":"Target.createBrowserContext","params":{"proxyBypassList":"*"}}`,
			`{"id":9,"method":"Target.sendMessageToTarget","params":{"message":"{\"id\":1,\"method\":\"Target.exposeDevToolsProtocol\",\"params\":{}}"}}`,
		} {
			if out, reply, ref := f.Message([]byte(m)); out != nil || reply == nil || ref == nil {
				t.Errorf("%s: %s forwarded", name, m)
			}
		}
		for _, m := range []string{
			`{"id":10,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true}}`,
			`{"id":11,"method":"Target.createBrowserContext","params":{"proxyServer":null}}`,
			`{"id":12,"method":"Browser.getVersion","params":null}`,
			`{"id":13,"method":"Browser.getVersion"}`,
		} {
			if out, reply, _ := f.Message([]byte(m)); string(out) != m || reply != nil {
				t.Errorf("%s: %s refused: %s", name, m, reply)
			}
		}
	}
}

func TestCDPFilterDownloadBehavior(t *testing.T) {
	pad := strings.Repeat(" ", 8<<10)
	for _, tc := range []struct {
		policy, msg, want, path string
	}{
		{"none", `{"id":1,"method":"Browser.setDownloadBehavior","params":{"behavior":"allow","downloadPath":"/x"}}`, "allow", "/x"},
		{"none", `{"id":1,` + pad + `"method":"Browser.setDownloadBehavior","params":{"behavior":"deny"}}`, "deny", ""},
		{"none", `{"id":1,"method":"Browser.s\u0065tDownloadBehavior","params":{"behavior":"default"}}`, "default", ""},
		{"none", `{"id":1,"method":"Target.sendMessageToTarget","params":{"message":"{\"method\":\"Page.setDownloadBehavior\",\"params\":{\"behavior\":\"deny\"}}"}}`, "deny", ""},
		{"none", `{"id":1,"method":"Browser.getVersion"}`, "", ""},
		{"maxDownloadBytes", `{"id":1,` + pad + `"method":"Browser.s\u0065tDownloadBehavior","params":{"behavior":"allow","downloadPath":"/elsewhere"}}`, "allow", "/managed"},
		{"maxDownloadBytes", `{"id":1,"method":"Browser.setDownloadBehavior","params":{"behavior":"allowAndName"}}`, "allowAndName", "/managed"},
		{"maxDownloadBytes", `{"id":1,"method":"Browser.setDownloadBehavior","params":{"behavior":"deny"}}`, "deny", ""},
		{"block", `{"id":1,"method":"Browser.s\u0065tDownloadBehavior","params":{"behavior":"allow","downloadPath":"/elsewhere"}}`, "deny", ""},
	} {
		f, err := NewCDPFilter(policies()[tc.policy])
		if err != nil {
			t.Fatal(err)
		}
		out, reply, _, got := f.WithDownloadDir("/managed").Inspect([]byte(tc.msg))
		if reply != nil || got != tc.want {
			t.Errorf("%s %.60q: behavior %q reply %s, want %q", tc.policy, tc.msg, got, reply, tc.want)
			continue
		}
		var m struct{ Params map[string]any }
		_ = json.Unmarshal(out, &m)
		if path, _ := m.Params["downloadPath"].(string); tc.want != "" && !strings.Contains(tc.msg, "sendMessageToTarget") && path != tc.path {
			t.Errorf("%s %.60q: downloadPath %q, want %q", tc.policy, tc.msg, path, tc.path)
		}
	}
}

// TestOversizeRefusesInspectedMethods feeds messages over the 32 MiB filter
// limit through the streaming check, the path wsrelay takes for them.
func TestOversizeRefusesInspectedMethods(t *testing.T) {
	f, err := NewCDPFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("p", 33<<20)
	feed := func(msg string) bool {
		check := f.Oversize()
		for len(msg) > 0 {
			n := min(len(msg), 1<<20)
			if !check([]byte(msg[:n])) {
				return false
			}
			msg = msg[n:]
		}
		return check(nil)
	}
	for _, m := range []string{
		`{"id":1,"method":"Target.exposeDevToolsProtocol","params":{"pad":"` + big + `"}}`,
		`{"id":1,"params":{"pad":"` + big + `"},"m\u0065thod":"Target.expose\u0044evToolsProtocol"}`,
		`{"id":1,"method":"Page.navigate","params":{"pad":"` + big + `","url":"https://a.test/"}}`,
		`{"id":1,"method":"Target.sendMessageToTarget","params":{"message":"{\"method\":\"Page.navigate\",\"params\":{\"url\":\"chr\\u006fme://version\"}}","pad":"` + big + `"}}`,
		`{"id":1,"method":"Browser.setDownloadBehavior","params":{"behavior":"allow","pad":"` + big + `"}}`,
		`{"id":1,"method":"Target.createBrowserContext","params":{"proxyServer":"direct://","pad":"` + big + `"}}`,
		"{\"id\":1,\"method\":\"Runtime.evaluate\",\"params\":{\"expression\":\"" + big + "\",\"url\":\"chr\tome://version\"}}",
		`{"id":1,"method":"Runtime.evaluate","method":"Runtime.evaluate","params":{"expression":"` + big + `"}}`,
	} {
		if feed(m) {
			t.Errorf("oversize message allowed: %.120q", strings.ReplaceAll(m, big, "<33 MiB>"))
		}
	}
	if !feed(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"` + big + `"}}`) {
		t.Error("oversize Runtime.evaluate refused")
	}
}

// FuzzCDPFilterBrowserPage checks that every URL an independent reading
// takes as a chrome: page is refused, however the JSON spells it.
func FuzzCDPFilterBrowserPage(f *testing.F) {
	for _, s := range pageSpellings() {
		f.Add(s)
	}
	f.Add("https://a.test/")
	f.Add("\x00chrome://x")
	filter, err := NewCDPFilter(nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, u string) {
		for _, msg := range [][]byte{
			[]byte(`{"id":1,"method":"Page.navigate","params":{"url":` + quote(u) + `}}`),
			[]byte(`{"id":1,"method":"Page.navigate","params":{"url":"` + u + `"}}`),
		} {
			var decoded struct{ Params struct{ URL string } }
			if json.Unmarshal(msg, &decoded) != nil {
				decoded.Params.URL = u // Go cannot read it: the filter must refuse it anyway
			}
			if !referencePage(decoded.Params.URL) && !referencePage(u) {
				continue
			}
			if out, _, _ := filter.Message(msg); out != nil {
				t.Fatalf("forwarded %q", msg)
			}
		}
	})
}
