// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"fmt"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func compile(t *testing.T, c contract.SafeActions) *Policy {
	t.Helper()
	p, err := Compile(&c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClassify(t *testing.T) {
	p := compile(t, contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{
		{Action: "allow", URL: "*://analytics.test/*"},
		{Action: "hold", Methods: []string{"get"}, URL: "*://mail.test/unsubscribe*"},
		{Action: "block", Methods: []string{"DELETE"}},
	}})
	for _, c := range []struct {
		method, url string
		want        Verdict
		rule        string
	}{
		{"GET", "https://shop.test/cart", Allow, ""},
		{"HEAD", "https://shop.test/", Allow, ""},
		{"OPTIONS", "https://shop.test/api", Allow, ""},
		{"POST", "https://shop.test/checkout", Hold, ""},
		{"put", "https://shop.test/cart/1", Hold, ""},
		{"PATCH", "https://shop.test/cart/1", Hold, ""},
		{"PROPFIND", "https://shop.test/dav", Hold, ""},
		{"POST", "https://analytics.test/collect", Allow, "rules[0]"},
		{"GET", "https://mail.test/unsubscribe?list=1", Hold, "rules[1]"},
		{"GET", "https://mail.test/inbox", Allow, ""},
		{"DELETE", "https://mail.test/m/1", Block, "rules[2]"},
		{"POST", "data:text/plain,x", Allow, ""},
		{"POST", "blob:https://shop.test/1", Allow, ""},
	} {
		v, rule := p.Classify(c.method, c.url)
		if v != c.want || rule != c.rule {
			t.Errorf("%s %s = %v %q, want %v %q", c.method, c.url, v, rule, c.want, c.rule)
		}
	}
	var none *Policy
	if v, _ := none.Classify("POST", "https://x.test/"); v != Allow {
		t.Fatal("nil policy must allow")
	}
}

func TestBlockMode(t *testing.T) {
	p := compile(t, contract.SafeActions{Mode: "block", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}, URL: "https://ok.test/*"}}})
	if v, _ := p.Classify("POST", "https://shop.test/x"); v != Block {
		t.Fatalf("block mode held instead of blocking: %v", v)
	}
	if v, _ := p.Classify("POST", "https://ok.test/x"); v != Allow {
		t.Fatalf("allow rule ignored in block mode: %v", v)
	}
	if v, _ := p.Classify("GET", "https://shop.test/x"); v != Allow {
		t.Fatal("GET blocked")
	}
}

func TestNormalize(t *testing.T) {
	n, err := Normalize(&contract.SafeActions{Mode: "HOLD"})
	if err != nil || n.TimeoutMS != DefaultTimeout.Milliseconds() || n.OnTimeout != "reject" || n.Mode != "hold" {
		t.Fatalf("defaults: %+v %v", n, err)
	}
	if n, err := Normalize(&contract.SafeActions{Mode: "off"}); n != nil || err != nil {
		t.Fatalf("off: %+v %v", n, err)
	}
	if n, err := Normalize(nil); n != nil || err != nil {
		t.Fatal("nil")
	}
	many := make([]contract.SafeRule, MaxRules+1)
	for i := range many {
		many[i] = contract.SafeRule{Action: "allow", Methods: []string{"POST"}}
	}
	for _, c := range []struct {
		in   contract.SafeActions
		want string
	}{
		{contract.SafeActions{Mode: "maybe"}, ".mode must be off, hold or block"},
		{contract.SafeActions{Mode: "off", TimeoutMS: 5000}, ".mode must be hold or block"},
		{contract.SafeActions{Mode: "hold", TimeoutMS: 10}, ".timeoutMs must be between"},
		{contract.SafeActions{Mode: "hold", TimeoutMS: 3600001}, ".timeoutMs must be between"},
		{contract.SafeActions{Mode: "hold", OnTimeout: "later"}, ".onTimeout must be reject or approve"},
		{contract.SafeActions{Mode: "hold", Rules: many}, ".rules accepts at most 100"},
		{contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "maybe", URL: "*://a.test/*"}}}, ".rules[0].action"},
		{contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow"}}}, ".rules[0] needs methods"},
		{contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"PO ST"}}}}, "is not an HTTP method"},
		{contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "ftp://a.test/"}}}, ".rules[0].url scheme must be"},
	} {
		_, err := Normalize(&c.in)
		if err == nil || !strings.HasPrefix(err.Error(), "browserSettings.safeActions") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: err %v, want %q", c.in, err, c.want)
		}
	}
}

func TestBodyForm(t *testing.T) {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	b := Body(h, true, []byte("item=kettle&qty=2&password=hunter2&card=4242+4242+4242+4242&note=call+5551234&cvv=123"))
	got := map[string]string{}
	for _, f := range b.Fields {
		got[f.Name] = f.Value
	}
	if b.Kind != "form" || got["item"] != "kettle" || got["qty"] != "2" || got["note"] != "call 5551234" {
		t.Fatalf("fields %+v", b.Fields)
	}
	for _, k := range []string{"password", "card", "cvv"} {
		if got[k] != "[redacted]" {
			t.Errorf("%s not masked: %q", k, got[k])
		}
	}
	if strings.Contains(strings.Join(fieldValues(b), " "), "hunter2") {
		t.Fatal("password leaked")
	}
}

func fieldValues(b *contract.ActionBody) []string {
	var out []string
	for _, f := range b.Fields {
		out = append(out, f.Name+"="+f.Value)
	}
	return out
}

func TestBodyJSONAndMultipart(t *testing.T) {
	b := Body(map[string]string{"content-type": "application/json; charset=utf-8"}, true,
		[]byte(`{"to":"bob@mail.test","subject":"Hi","auth":{"token":"abc"},"items":[{"sku":"k1","n":2}],"pan":"4111111111111111"}`))
	vals := strings.Join(fieldValues(b), " ")
	if b.Kind != "json" || !strings.Contains(vals, "to=bob@mail.test") || !strings.Contains(vals, "items[0].sku=k1") ||
		!strings.Contains(vals, "auth=[redacted]") || strings.Contains(vals, "abc") || strings.Contains(vals, "4111") {
		t.Fatalf("json preview %s", vals)
	}
	mp := "--XX\r\nContent-Disposition: form-data; name=\"to\"\r\n\r\nann@mail.test\r\n--XX\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.pdf\"\r\nContent-Type: application/pdf\r\n\r\n%PDF-1\r\n--XX\r\nContent-Disposition: form-data; name=\"pwd\"\r\n\r\nsecret\r\n--XX--\r\n"
	b = Body(map[string]string{"Content-Type": "multipart/form-data; boundary=XX"}, true, []byte(mp))
	vals = strings.Join(fieldValues(b), " ")
	if b.Kind != "multipart" || !strings.Contains(vals, "to=ann@mail.test") || !strings.Contains(vals, `file=file "a.pdf" (6 bytes)`) || strings.Contains(vals, "secret") {
		t.Fatalf("multipart preview %s", vals)
	}
}

func TestBodyOther(t *testing.T) {
	if b := Body(nil, false, nil); b != nil {
		t.Fatal("no body must give nil")
	}
	b := Body(map[string]string{"Content-Length": "9000000"}, true, nil)
	if b.Kind != "unavailable" || b.Bytes != 9000000 {
		t.Fatalf("%+v", b)
	}
	b = Body(map[string]string{"Content-Type": "text/plain"}, true, []byte("pay 4242-4242-4242-4242 now "+strings.Repeat("x", 600)))
	if b.Kind != "text" || !b.Truncated || strings.Contains(b.Text, "4242") || !strings.Contains(b.Text, "pay [redacted] now") {
		t.Fatalf("%+v", b)
	}
	b = Body(map[string]string{"Content-Type": "application/octet-stream"}, true, []byte{0, 1, 2})
	if b.Kind != "binary" || b.Bytes != 3 || b.Text != "" {
		t.Fatalf("%+v", b)
	}
	// Not a card: fails Luhn, too short.
	if card("4242424242424241") || card("123456789012") || !card("4242 4242 4242 4242") {
		t.Fatal("luhn")
	}
}

func TestBodyLimits(t *testing.T) {
	var parts []string
	for i := 0; i < 80; i++ {
		parts = append(parts, "f"+strings.Repeat("x", i%3)+"="+strings.Repeat("v", 300))
	}
	b := Body(map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, true, []byte(strings.Join(parts, "&")))
	if !b.Truncated || len(b.Fields) > maxFields || used(b) > maxPreviewSum+maxValue*2+16 {
		t.Fatalf("fields %d used %d truncated %v", len(b.Fields), used(b), b.Truncated)
	}
}

func TestHeaders(t *testing.T) {
	h, _ := Headers(map[string]string{"Cookie": "sid=1", "Authorization": "Bearer x", "X-Csrf-Token": "t", "Content-Type": "application/json",
		"Referer": "https://shop.test/cart?token=abc&page=2"})
	got := map[string]string{}
	for _, x := range h {
		got[x.Name] = x.Value
	}
	if got["Cookie"] != "[redacted]" || got["Authorization"] != "[redacted]" || got["X-Csrf-Token"] != "[redacted]" || got["Content-Type"] != "application/json" {
		t.Fatalf("%v", got)
	}
	if strings.Contains(got["Referer"], "abc") {
		t.Fatalf("referer token leaked: %s", got["Referer"])
	}
	if h[0].Name != "Authorization" {
		t.Fatalf("not sorted: %v", h)
	}
}

func TestSummary(t *testing.T) {
	a := contract.Action{Method: "POST", URL: "https://shop.test/checkout?x=1", Host: "shop.test", ResourceType: "Document",
		Body:    &contract.ActionBody{Kind: "form", Fields: []contract.ActionField{{Name: "item"}, {Name: "qty"}, {Name: "card_number", Masked: true}}},
		Element: `button "Place order"`}
	want := `Submits a form to shop.test/checkout with item, qty and card_number (redacted), from button "Place order".`
	if got := Summary(a); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := Summary(contract.Action{Method: "POST", URL: "https://a.test/b", ResourceType: "Ping", Rule: "rules[3]"}); got != "Sends a beacon to a.test/b. Matched rules[3]." {
		t.Fatal(got)
	}
	fields := make([]contract.ActionField, 7)
	for i := range fields {
		fields[i].Name = string(rune('a' + i))
	}
	got := Summary(contract.Action{Method: "PUT", URL: "https://a.test/x", ResourceType: "Fetch", Body: &contract.ActionBody{Fields: fields}})
	if got != "Sends an update (PUT) to a.test/x with a, b, c, d and e and 2 more fields." {
		t.Fatal(got)
	}
	if got := Summary(contract.Action{Method: "DELETE", URL: "https://a.test/m/1", ResourceType: "XHR"}); got != "Sends a DELETE request to a.test/m/1." {
		t.Fatal(got)
	}
	// Same input, same sentence.
	if again := a; Summary(again) != Summary(a) {
		t.Fatal("not deterministic")
	}
}

// Rules match what Chromium sends, not only the spelling in the rule: a hold
// rule must not be dodged by case, a trailing dot, escapes, dot segments,
// the default port or userinfo, and an allow rule must not widen to
// look-alike hosts.
func TestClassifyCanonicalURLs(t *testing.T) {
	p := compile(t, contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{
		{Action: "hold", Methods: []string{"GET"}, URL: "*://mail.test/unsubscribe*"},
		{Action: "allow", URL: "https://analytics.test/*"},
		{Action: "allow", URL: "https://pixel.test:443/*"},
	}})
	for _, u := range []string{
		"https://MAIL.TEST/unsubscribe", "https://mail.test./unsubscribe", "https://mail.test:443/unsubscribe",
		"https://mail.test/%75nsubscribe", "https://mail.test/x/../unsubscribe", "https://user:pw@mail.test/unsubscribe",
		"http://mail.test/unsubscribe?list=1",
	} {
		if v, _ := p.Classify("GET", u); v != Hold {
			t.Errorf("GET %s = %v, want hold", u, v)
		}
	}
	for _, u := range []string{
		"https://analytics.test.evil.test/collect", "https://evilanalytics.test/collect", "http://analytics.test/collect",
		"https://pixel.test:8443/collect",
	} {
		if v, _ := p.Classify("POST", u); v != Hold {
			t.Errorf("POST %s = %v, want hold (allow rule too broad)", u, v)
		}
	}
	if v, _ := p.Classify("POST", "https://ANALYTICS.test./collect"); v != Allow {
		t.Errorf("allow rule missed a case/dot variant: %v", v)
	}
	// As documented: a pattern without a port matches every port of its
	// host; naming one restricts it.
	if v, _ := p.Classify("POST", "https://analytics.test:8443/collect"); v != Allow {
		t.Errorf("portless pattern = %v on another port, docs say allow", v)
	}
	if v, _ := p.Classify("POST", "https://pixel.test/collect"); v != Allow {
		t.Errorf("default port not the same as :443: %v", v)
	}
	// A URL Go cannot parse is held, never allowed.
	if v, _ := p.Classify("POST", "https://analytics.test/%zz"); v != Hold {
		t.Errorf("unparsable URL = %v, want hold", v)
	}
}

// Review of PR #30: the approver sees what is approved.
func TestPreviewCountsWhatItLeavesOut(t *testing.T) {
	var parts []string
	for i := 0; i < 60; i++ {
		parts = append(parts, fmt.Sprintf("f%02d=v", i))
	}
	b := Body(map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, true, []byte(strings.Join(parts, "&")))
	if len(b.Fields) != maxFields || b.FieldsOmitted != 10 || !b.Truncated {
		t.Fatalf("fields %d omitted %d", len(b.Fields), b.FieldsOmitted)
	}
	if s := Summary(contract.Action{Method: "POST", URL: "https://shop.test/x", Body: b}); !strings.Contains(s, "and 55 more fields") {
		t.Fatalf("summary %q", s)
	}
	h := map[string]string{}
	for i := 0; i < maxHeaders+3; i++ {
		h[fmt.Sprintf("X-H%02d", i)] = "v"
	}
	if list, omitted := Headers(h); len(list) != maxHeaders || omitted != 3 {
		t.Fatalf("headers %d omitted %d", len(list), omitted)
	}
	j := Body(map[string]string{"Content-Type": "application/json"}, true, []byte(`{"a":1}{"amount":9}`))
	if j.Kind != "json" || !j.TrailingData {
		t.Fatalf("trailing json %+v", j)
	}
	if j := Body(map[string]string{"Content-Type": "application/json"}, true, []byte(`{"a":1} `)); j.TrailingData {
		t.Fatalf("whitespace flagged %+v", j)
	}
	if f := Body(map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, true, []byte("a=1;amount=9")); !f.TrailingData {
		t.Fatalf("semicolon form %+v", f)
	}
}

func TestMethodOverride(t *testing.T) {
	p := compile(t, contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}, URL: "https://shop.test/analytics"}}})
	for _, c := range []struct {
		method, url string
		h           map[string]string
		want        Verdict
		warn        bool
	}{
		{"GET", "https://shop.test/a", nil, Allow, false},
		{"GET", "https://shop.test/a", map[string]string{"x-http-method-override": "delete"}, Hold, true},
		{"GET", "https://shop.test/a", map[string]string{"X-Method-Override": "PUT"}, Hold, true},
		{"GET", "https://shop.test/a?_method=DELETE", nil, Hold, true},
		{"POST", "https://shop.test/analytics", map[string]string{"X-HTTP-Method": "DELETE"}, Hold, true},
		{"POST", "https://shop.test/analytics", map[string]string{"X-HTTP-Method": "POST"}, Allow, false},
		{"GET", "https://shop.test/a", map[string]string{"X-HTTP-Method-Override": "HEAD"}, Allow, true},
	} {
		v, _, w := p.ClassifyRequest(c.method, c.url, c.h)
		if v != c.want || (len(w) > 0) != c.warn {
			t.Errorf("%s %s %v: %v %v", c.method, c.url, c.h, v, w)
		}
	}
	s := Summary(contract.Action{Method: "GET", URL: "https://shop.test/a", Warnings: []string{"asks the site to treat it as DELETE (method override)"}})
	if !strings.Contains(s, "treat it as DELETE") {
		t.Fatalf("summary %q", s)
	}
}

func TestHoldsSafeMethods(t *testing.T) {
	for rules, want := range map[string]bool{
		"":                   false,
		"allow GET":          false,
		"hold POST":          false,
		"hold GET":           true,
		"block HEAD":         true,
		"hold any":           true,
		"allow any,hold PUT": false,
	} {
		var c contract.SafeActions
		c.Mode = "hold"
		for _, r := range strings.Split(rules, ",") {
			if r == "" {
				continue
			}
			action, method, _ := strings.Cut(r, " ")
			rule := contract.SafeRule{Action: action, URL: "https://shop.test/*"}
			if method != "any" {
				rule.Methods = []string{method}
			}
			c.Rules = append(c.Rules, rule)
		}
		if got := compile(t, c).HoldsSafeMethods(); got != want {
			t.Errorf("%q: %v", rules, got)
		}
	}
	var none *Policy
	if none.HoldsSafeMethods() {
		t.Fatal("nil policy")
	}
}
