// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package atlas

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Shop.Example.com/a?b=1#c": "https://shop.example.com",
		"http://example.com:80/":           "http://example.com",
		"https://example.com:8443/x":       "https://example.com:8443",
		"http://10.0.0.1:3000":             "http://10.0.0.1:3000",
		"http://[::1]:8080/":               "http://[::1]:8080",
	} {
		if got, ok := Origin(raw); !ok || got != want {
			t.Errorf("%s: %q %v, want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"file:///etc/passwd", "data:text/html,x", "about:blank", "https://user:pw@example.com/", "javascript:alert(1)"} {
		if got, ok := Origin(raw); ok {
			t.Errorf("%s gave %q", raw, got)
		}
	}
}

func TestPathTemplate(t *testing.T) {
	for in, want := range map[string]string{
		"/":                "/",
		"/api/items/12345": "/api/items/{id}",
		"/users/550e8400-e29b-41d4-a716-446655440000/orders": "/users/{id}/orders",
		"/u/alice@example.com/profile":                       "/u/{id}/profile",
		"/u/alice%40example.com/profile":                     "/u/{id}/profile",
		"/reset/9f86d081884c7d659a2feaa0c55ad015":            "/reset/{id}",
		"/s/a1B2c3D4e5F6g7H8/x":                              "/s/{id}/x",
		"/search":                                            "/search",
		"/p/hello%20world":                                   "/p/{x}",
		"/v2/products":                                       "/v2/products",
	} {
		if got, ok := PathTemplate(in); !ok || got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// Nothing the atlas keeps can carry a secret, a cookie or personal data:
// every way in drops or templates such values.
func TestNoSecretsOrPersonalData(t *testing.T) {
	secrets := []string{"alice@example.com", "4111111111111111", "+1 (415) 555-0100", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig",
		"sk-live-abcdef0123456789", "ghp_aaaaBBBBccccDDDD1111", "9f86d081884c7d659a2feaa0c55ad015", "sessionid=Zx9Qp2Lm8Rt4Vb6Nc1Kd"}
	for _, s := range secrets {
		if !Sensitive(s) {
			t.Errorf("Sensitive(%q) = false", s)
		}
		if Ident(s) {
			t.Errorf("Ident(%q) = true", s)
		}
	}
	for _, s := range []string{"q", "email", "password", "search", "login-form", "user_name", "next"} {
		if Sensitive(s) || !Ident(s) {
			t.Errorf("plain name %q refused", s)
		}
	}

	// An element whose id and name carry personal data gets no locator.
	if l := Locator(&Element{Tag: "input", ID: "alice@example.com", Name: "tok_a1B2c3D4e5F6g7H8i9J0k1L2"}); l != "" {
		t.Fatalf("locator from personal data: %q", l)
	}
	// Attribute values with CSS syntax are not used.
	if l := Locator(&Element{Tag: "input", ID: `x"],body[a="`, Name: "q"}); l != `input[name="q"]` {
		t.Fatalf("locator: %q", l)
	}
	// Endpoints keep query names, never values, nor header values.
	e, ok := NewEndpoint("get", "https://shop.test/api/users/alice@example.com/orders?token=s3cr3tvalue123&page=2&alice@example.com=1",
		200, "application/json; charset=utf-8", map[string]string{"Authorization": "Bearer abc.def.ghi", "Cookie": "sid=Zx9Qp2Lm8Rt4"})
	if !ok {
		t.Fatal("endpoint refused")
	}
	b, _ := json.Marshal(e)
	for _, s := range []string{"alice", "s3cr3t", "abc.def", "Zx9Qp", "sid=", "Bearer"} {
		if strings.Contains(string(b), s) {
			t.Fatalf("endpoint kept %q: %s", s, b)
		}
	}
	if e.Path != "/api/users/{id}/orders" || e.Auth != "bearer" || strings.Join(e.Query, ",") != "page,token" || e.Mime != "application/json" {
		t.Fatalf("endpoint: %+v", e)
	}
	// A response shape hashes keys and types, never values.
	a, _ := Shape([]byte(`{"user":{"email":"alice@example.com","id":1},"items":[{"sku":"A"},{"sku":"B"}]}`))
	b2, _ := Shape([]byte(`{"items":[{"sku":"Z"}],"user":{"id":7,"email":"bob@example.org"}}`))
	c, _ := Shape([]byte(`{"items":[{"sku":1}],"user":{"id":7,"email":"bob@example.org"}}`))
	if a != b2 || a == c || len(a) != 16 {
		t.Fatalf("shape: %s %s %s", a, b2, c)
	}
}

func TestFoundAffordance(t *testing.T) {
	f := Found{Type: "login", El: &Element{Tag: "form"}, Parts: map[string]*Element{
		"user":     {Tag: "input", Type: "email", Name: "email"},
		"password": {Tag: "input", Type: "password", ID: "pw"},
		"submit":   {Tag: "button", Type: "submit"},
		"form":     {Tag: "form"},
	}, Action: "https://site.test/account/login", Method: "post", Active: true}
	key, a, ok := f.Affordance("/account/login")
	if !ok || key != "login:input#pw" || a.Parts["user"] != `input[name="email"]` || a.Parts["submit"] != `button[type="submit"]` ||
		a.Action != "/account/login" || a.Method != "POST" || a.Confirmed != SourceUsed || a.Page != "/account/login" {
		t.Fatalf("%s %+v %v", key, a, ok)
	}
	if _, _, ok := (Found{Type: "evil", El: &Element{Tag: "input", Name: "q"}}).Affordance("/"); ok {
		t.Fatal("unknown type kept")
	}
	if _, _, ok := (Found{Type: "search", El: &Element{Tag: "div", Name: "q"}}).Affordance("/"); ok {
		t.Fatal("untrusted tag kept")
	}
}

func TestLimitMerge(t *testing.T) {
	l := Limit{Status: "429"}.Merge(2, 300)
	if l.Count != 1 || l.SafePaceMs != 2000 {
		t.Fatalf("%+v", l)
	}
	l = l.Merge(0, 1500)
	if l.Count != 2 || l.GapMs != 300 || l.SafePaceMs != 2000 {
		t.Fatalf("%+v", l)
	}
	if l = (Limit{}).Merge(99999, 0); l.SafePaceMs != 60000 || l.RetryAfterSec != 3600 {
		t.Fatalf("cap: %+v", l)
	}
}

func TestCheckSkill(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	good := Skill{Name: "login", Ref: "cmp_01:login.v1", Version: 1, Params: []string{"email", "password"}, Hash: hash,
		Program: json.RawMessage(`{"steps":[{"action":"fill","selector":"input[type=password]","value":"{{password}}"},{"action":"fill","selector":"input[name=email]","text":"{{ email }}"},{"action":"click","selector":"button[type=submit]"}]}`)}
	if err := CheckSkill("https://shop.test", good); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Skill){
		"literal password": func(s *Skill) { s.Program = json.RawMessage(`{"steps":[{"action":"fill","password":"hunter2"}]}`) },
		"email in value": func(s *Skill) {
			s.Program = json.RawMessage(`{"steps":[{"action":"fill","value":"alice@example.com"}]}`)
		},
		"token in value": func(s *Skill) {
			s.Program = json.RawMessage(`{"headers":{"x":"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0"}}`)
		},
		"cookie literal": func(s *Skill) { s.Program = json.RawMessage(`{"cookie":"sid=abc"}`) },
		"bad name":       func(s *Skill) { s.Name = "Login Now" },
		"bad hash":       func(s *Skill) { s.Hash = "xyz" },
		"bad param":      func(s *Skill) { s.Params = []string{"a b"} },
		"version 0":      func(s *Skill) { s.Version = 0 },
		"not json":       func(s *Skill) { s.Program = json.RawMessage(`{`) },
		"too big":        func(s *Skill) { s.Program = json.RawMessage(`"` + strings.Repeat("a", MaxProgram) + `"`) },
	} {
		s := good
		mut(&s)
		if err := CheckSkill("https://shop.test", s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := CheckSkill("https://shop.test/path", good); err == nil {
		t.Error("origin with a path accepted")
	}
}
