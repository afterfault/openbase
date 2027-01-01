// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"fmt"
	"strings"
	"testing"
)

// fileSpellings are ways to write a local-file or browser-internal URL that a
// URL parser reads as that scheme, each as raw JSON string content.
func fileSpellings() []string {
	var out []string
	for _, s := range []string{"file:///etc/passwd", "file://localhost/proc/self/environ", "file:/etc/hostname", "devtools://devtools/bundled/inspector.html"} {
		for i := 1; i < 4; i++ {
			out = append(out, s[:i]+"\t"+s[i:], s[:i]+`\n`+s[i:], s[:i]+fmt.Sprintf(`\u%04X`, s[i]-'a'+'A')+s[i+1:])
		}
		out = append(out, s, "  "+s, strings.ToUpper(s[:4])+s[4:], "view-source:"+s, " VIEW-SOURCE:view-source:"+s, "filesystem:"+s)
	}
	return out
}

func TestCDPFilterRefusesLocalFiles(t *testing.T) {
	methods := []string{"Page.navigate", "Target.createTarget", "Fetch.continueRequest", "Network.loadNetworkResource", `Page.n\u0061vigate`}
	for name, p := range policies() {
		f, err := NewCDPFilter(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, method := range methods {
			for _, u := range fileSpellings() {
				inner := `{"id":1,"method":"` + method + `","params":{"url":"` + u + `"}}`
				for _, m := range []string{inner, `{"id":2,"method":"Target.sendMessageToTarget","params":{"message":` + quote(inner) + `}}`} {
					if out, reply, ref := f.Message([]byte(m)); out != nil || reply == nil || ref == nil {
						t.Errorf("%s: %q forwarded", name, m)
					}
				}
			}
		}
		_, reply, ref := f.Message([]byte(`{"id":7,"method":"Page.navigate","params":{"url":"file:///etc/passwd"}}`))
		if ref == nil || ref.Rule != LocalFileRule || !strings.Contains(string(reply), "file: pages are not available") {
			t.Errorf("%s: refusal %+v %s", name, ref, reply)
		}
		for _, m := range []string{
			`{"id":3,"method":"Page.navigate","params":{"url":"https://a.test/file:///etc/passwd"}}`,
			`{"id":4,"method":"Page.navigate","params":{"url":"filex://a"}}`,
			`{"id":5,"method":"Runtime.evaluate","params":{"expression":"'file:///etc/passwd'"}}`,
			`{"id":6,"method":"Page.navigate","params":{"url":"about:blank"}}`,
		} {
			if out, reply, _ := f.Message([]byte(m)); string(out) != m || reply != nil {
				t.Errorf("%s: %s refused: %s", name, m, reply)
			}
		}
	}
}

func TestGuardsLocalFiles(t *testing.T) {
	if !GuardsLocalFiles() {
		t.Fatal("the CDP filter does not refuse file: navigation")
	}
}

func TestLocalFile(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "FILE:/etc/passwd", "file://localhost/etc/passwd", " \tfi\nle:///etc/passwd", "\x01file:///etc/passwd",
		"view-source:file:///etc/passwd", "View-Source: view-source:file:/etc/passwd", "filesystem:file:///temporary/x", "file:C:/Users/a",
		`C:\Users\a`, "c:/Users/a", "C|/Users/a", `view-source:C:\Users\a`, `\\host\share\a`, "//host/share/a"} {
		if !LocalFile(u) {
			t.Errorf("%q is not taken for a local file", u)
		}
	}
	for _, u := range []string{"", "a", "back", "reload", "about:blank", "https://a.test/file:///etc/passwd", "http://localhost:3000/?u=file:///x", "localhost:3000",
		"view-source:https://a.test/", "data:text/html,file:///x", "javascript:1", "chrome://version", "/etc/passwd", "files.test"} {
		if LocalFile(u) {
			t.Errorf("%q is taken for a local file", u)
		}
	}
}
