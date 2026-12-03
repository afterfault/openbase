// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"slices"
	"strings"
	"testing"
)

func TestParseCookieFile(t *testing.T) {
	netscape := "# Netscape HTTP Cookie File\n\n.example.com\tTRUE\t/\tTRUE\t1999999999\tsid\tv1\n#HttpOnly_app.example.com\tFALSE\t/x\tFALSE\t0\th\tv2\r\nshort.example\tFALSE\t/\tFALSE\t0\tempty\n"
	st, err := parseCookieFile(netscape)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cookies) != 3 {
		t.Fatalf("netscape: %d cookies", len(st.Cookies))
	}
	c0, c1, c2 := st.Cookies[0], st.Cookies[1], st.Cookies[2]
	if c0.Domain != ".example.com" || !c0.Secure || c0.Expires != 1999999999 || c0.HTTPOnly {
		t.Fatalf("netscape line 1: %+v", c0)
	}
	if c1.Domain != "app.example.com" || !c1.HTTPOnly || c1.Path != "/x" || c1.Expires != 0 || c1.Value != "v2" {
		t.Fatalf("netscape #HttpOnly_: %+v", c1)
	}
	if c2.Name != "empty" || c2.Value != "" {
		t.Fatalf("netscape empty value: %+v", c2)
	}

	ext := `[{"domain":".example.com","hostOnly":false,"name":"a","value":"1","path":"/","expirationDate":1999999999.5,"sameSite":"no_restriction","secure":true,"session":false},
		{"domain":"www.example.com","hostOnly":true,"name":"b","value":"2","session":true,"sameSite":"lax"}]`
	st, err = parseCookieFile(ext)
	if err != nil {
		t.Fatal(err)
	}
	if a := st.Cookies[0]; a.Domain != ".example.com" || a.SameSite != "None" || a.Expires != 1999999999.5 || a.Path != "/" {
		t.Fatalf("extension export: %+v", a)
	}
	if b := st.Cookies[1]; b.Domain != "www.example.com" || b.Expires != 0 || b.SameSite != "Lax" || b.Path != "/" {
		t.Fatalf("extension host-only session cookie: %+v", b)
	}

	pw := `{"cookies":[{"name":"s","value":"3","domain":"example.com","path":"/","expires":-1,"httpOnly":true,"secure":false,"sameSite":"Strict"}],
		"origins":[{"origin":"https://example.com/","localStorage":[{"name":"k","value":"v"}]}]}`
	st, err = parseCookieFile("\ufeff" + pw)
	if err != nil {
		t.Fatal(err)
	}
	if c := st.Cookies[0]; c.Expires != 0 || c.SameSite != "Strict" || !c.HTTPOnly {
		t.Fatalf("playwright cookie: %+v", c)
	}
	if len(st.Origins) != 1 || st.Origins[0].Origin != "https://example.com" || st.Origins[0].LocalStorage[0] != [2]string{"k", "v"} {
		t.Fatalf("playwright origins: %+v", st.Origins)
	}

	for name, bad := range map[string]string{
		"bad JSON":       `[{"name":"x","value":"SECRET-1"`,
		"no domain":      `[{"name":"x","value":"SECRET-2"}]`,
		"bad expiry":     "example.com\tFALSE\t/\tFALSE\tsoon\tsid\tSECRET-3",
		"too few fields": "example.com\tFALSE\t/\tSECRET-4",
		"empty":          "# Netscape HTTP Cookie File\n",
	} {
		_, err := parseCookieFile(bad)
		if err == nil {
			t.Fatalf("%s: parsed", name)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("%s: the error quotes a value: %v", name, err)
		}
	}
}

func TestLimitDepth(t *testing.T) {
	snap := "@e1 main\n  @e2 heading \"Cards\"\n  - region\n    @e3 link \"Open\"\n      - text: deep\n  @e4 button \"Go\""
	if got := limitDepth(snap, 0); got != "@e1 main\n(5 deeper line(s) hidden by -d 0)" {
		t.Fatalf("-d 0:\n%s", got)
	}
	got := limitDepth(snap, 1)
	if !strings.Contains(got, "@e2 heading") || !strings.Contains(got, "@e4 button") || strings.Contains(got, "@e3") || !strings.Contains(got, "(2 deeper line(s) hidden by -d 1)") {
		t.Fatalf("-d 1:\n%s", got)
	}
	if got := limitDepth(snap, 5); got != snap {
		t.Fatalf("-d 5 changed the snapshot:\n%s", got)
	}
	if got := limitDepth("no nodes here", 0); got != "no nodes here" {
		t.Fatal(got)
	}
}

func TestSplitWords(t *testing.T) {
	for in, want := range map[string][]string{
		`fill #name 'Grace Hopper'`: {"fill", "#name", "Grace Hopper"},
		`js "a \"b\" c"`:            {"js", `a "b" c`},
		`type it\'s  ok`:            {"type", "it's", "ok"},
		`fill #x ''`:                {"fill", "#x", ""},
		"goto\texample.com":         {"goto", "example.com"},
		`js 'single \ keeps'`:       {"js", `single \ keeps`},
	} {
		got, err := splitWords(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`fill 'open`, `end\`} {
		if _, err := splitWords(bad); err == nil {
			t.Errorf("%s: split", bad)
		}
	}
}
