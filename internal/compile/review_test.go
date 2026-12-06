// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/redact"
)

// posting makes every action on one of sels send a state-changing call, as
// a "Delete account" button does.
func posting(sels ...string) func(p *fakePage, sel, _ string) {
	return func(p *fakePage, sel, v string) {
		for _, s := range sels {
			if s == sel {
				p.calls = append(p.calls, browser.Request{ID: "del", Method: "POST", URL: "https://shop.test/api/account/delete", Type: "Fetch", Status: 200})
				return
			}
		}
		answering(p, sel, v)
	}
}

// readOnlyFlow is the search flow through the page where the click only shows
// something (s3 "click button Search", no call to watch, not mutating),
// then the page's text is read.
func readOnlyFlow(t *testing.T) Manifest {
	m := uiManifest(t)
	m.Steps[2].Expect, m.Steps[2].Result = nil, false
	m.Steps = append(m.Steps, Step{ID: "s4", Action: ActExtract, Mode: ModeUI, Intent: "read the page", Format: "text", Result: true})
	m.Output = &Schema{Type: "string"}
	return m
}

// A repair must not turn a step that only reads into one that changes data:
// whatever finds the element again (a repairer, or a fallback locator), an
// action that sends a state-changing call fails the step, and nothing is
// promoted.
func TestRepairCannotWidenReadOnlyStep(t *testing.T) {
	const del = `role=button[name="Delete account"][exact]`
	for _, c := range []struct {
		name  string
		elems map[string]int
		fix   *fixer
		post  string
	}{
		{"repaired selector", map[string]int{del: 1}, &fixer{fix: Fix{Selector: del}}, del},
		{"fallback locator", map[string]int{`text="Search" >> nth=1`: 1}, nil, `text="Search" >> nth=1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := readOnlyFlow(t)
			if m.Steps[2].Mutating {
				t.Fatal("the search click is not meant to change data")
			}
			c.elems[`role=searchbox[name="Search products"][exact]`] = 1
			p := &fakePage{bodies: map[string]string{}, elems: c.elems, onAct: posting(c.post)}
			r := &Runner{Page: p, StepWait: 300 * time.Millisecond}
			if c.fix != nil {
				r.Repair = c.fix
			}
			out := r.Run(context.Background(), m, map[string]any{"searchProducts": "x"})
			if out.Err == nil || out.Repaired != nil {
				var sel string
				if out.Repaired != nil {
					sel = out.Repaired.Steps[2].Locator.Selector
				}
				t.Fatalf("a read-only step sent POST /api/account/delete and the run succeeded: err %v, promoted selector %q mutating=%v", out.Err, sel, out.Repaired != nil && out.Repaired.Steps[2].Mutating)
			}
		})
	}
}

// A repaired selector must find an element of the role the step was
// recorded on, and a role= selector must name the element.
func TestRepairKeepsRoleAndName(t *testing.T) {
	for _, sel := range []string{`role=link[name="Find"][exact]`, `role=button`, `[data-testid="find"]`} {
		m := readOnlyFlow(t)
		p := &fakePage{bodies: map[string]string{}, onAct: answering, roles: map[string]string{`[data-testid="find"]`: "link"}, elems: map[string]int{
			`role=searchbox[name="Search products"][exact]`: 1, sel: 1,
		}}
		out := (&Runner{Page: p, Repair: &fixer{fix: Fix{Selector: sel}}, StepWait: 300 * time.Millisecond}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
		if out.Err == nil {
			t.Errorf("%s: the button step was repaired with it (acts %q)", sel, p.acts)
		}
	}
}

// A click on a step that changes data is not done again after the click
// went out and then failed (a dialog blocked it, its navigation timed out).
func TestMutatingClickNotRetriedAfterActError(t *testing.T) {
	m := uiManifest(t)
	m.Steps[2].Mutating = true
	p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{
		`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Search"][exact]`: 1, `text="Search" >> nth=1`: 1,
	}, actErr: func(sel string) error {
		if strings.HasPrefix(sel, "role=button") {
			return errors.New("navigation did not finish: context deadline exceeded")
		}
		return nil
	}}
	out := (&Runner{Page: p, StepWait: 300 * time.Millisecond}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
	if clicks := strings.Count(strings.Join(p.acts, "\n"), "click "); out.Err == nil || clicks != 1 {
		t.Fatalf("err %v; clicked %d times: %q", out.Err, clicks, p.acts)
	}
}

// Query values that look like credentials never become defaults, and a
// value the run log masked is never sent as one.
func TestQuerySecretsGetNoDefault(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	steps[1].Input = raw(t, map[string]any{"url": "https://shop.test/reset?reset_token=abcd1234secret&token=" + redact.Mask + "&api_key=" + redact.Mask + "&sig=f00d&lang=en"})
	m, _, err := Compile(run, steps, "reset")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"resetToken", "token", "apiKey", "sig"} {
		p := m.Inputs.Properties[name]
		if p == nil {
			t.Errorf("%s is not an input: %s", name, raw(t, m.Inputs))
			continue
		}
		if p.Default != nil {
			t.Errorf("%s defaults to %v", name, p.Default)
		}
		if !strings.Contains(","+strings.Join(m.Inputs.Required, ",")+",", ","+name+",") {
			t.Errorf("%s is not required", name)
		}
	}
	if p := m.Inputs.Properties["lang"]; p == nil || p.Default != "en" {
		t.Errorf("lang lost its default: %s", raw(t, m.Inputs))
	}
	if ts := Playwright(m); strings.Contains(ts, "abcd1234secret") || strings.Contains(ts, "f00d") {
		t.Errorf("the program carries the secret:\n%s", ts)
	}
}

// Text the site sent that looks like a placeholder stays text: it is sent
// back as it was, and never filled with a page value or an input.
func TestLiteralBracesInRecordedBody(t *testing.T) {
	note := "Hi {{fresh:cookie:csrftoken}} and {{who}} {{t1}}"
	r := browser.Request{Method: "POST", URL: "https://shop.test/api/search?q=laptop&x={{who}}", Type: "Fetch", MimeType: "application/json",
		ReqHeaders: map[string]string{"Content-Type": "application/json", "X-Note": "{{fresh:meta:csrf-token}}"},
		PostData:   `{"q":"laptop","note":"` + note + `","{{who}}":1}`}
	c := TemplateCall(r, []Typed{{ID: "t1", Value: "laptop"}}, nil, []byte(okBody))
	c.Response, c.Status, c.Mime = resultsShape, 200, "application/json"
	run, steps := searchRun(t, c)
	m, _, err := Compile(run, steps, "braces")
	if err != nil {
		t.Fatal(err)
	}
	var sent string
	var headers map[string]string
	p := &fakePage{values: []browser.PageValue{{Kind: "cookie", Name: "csrftoken", Value: "COOKIE-VALUE-123"}, {Kind: "meta", Name: "csrf-token", Value: "META-VALUE-456"}},
		fetch: func(_, u, body string) (int, string) { sent = u + " " + body; return 200, okBody }}
	p.onFetch = func(h map[string]string) { headers = h }
	out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"searchProducts": "desk"})
	if out.Err != nil {
		t.Fatalf("run: %v (manifest %s)", out.Err, raw(t, m.Steps))
	}
	if strings.Contains(sent, "COOKIE-VALUE") || !strings.Contains(sent, note) || !strings.Contains(sent, `"{{who}}":1`) || !strings.Contains(sent, "x={{who}}") {
		t.Fatalf("sent %s", sent)
	}
	if headers["x-note"] != "{{fresh:meta:csrf-token}}" {
		t.Fatalf("headers %v", headers)
	}
}

// Recorded strings survive templating and filling unchanged, whatever
// braces and pipes they hold.
func FuzzTemplateRoundTrip(f *testing.F) {
	for _, s := range []string{"{{who}}", "{{fresh:cookie:a}}", "{{t1}}", "{{t1|num}}", "{{{x}}}", "}}{{", "{{!}}", "a|b", "{{", "plain"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			return // JSON cannot carry it as it is
		}
		body, _ := json.Marshal(map[string]string{"v": s})
		r := browser.Request{Method: "POST", URL: "https://a.test/api", Type: "Fetch", MimeType: "application/json",
			ReqHeaders: map[string]string{"Content-Type": "application/json"}, PostData: string(body)}
		c := TemplateCall(r, nil, nil, nil)
		if c.Opaque != nil {
			return
		}
		got, err := expand(c.Body, nil, nil, "json")
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		var v map[string]string
		if err := json.Unmarshal([]byte(got), &v); err != nil {
			t.Fatalf("%q: %s: %v", s, got, err)
		}
		if v["v"] != s {
			t.Fatalf("%q came back as %q", s, v["v"])
		}
	})
}

// A repair's selector is one selector of a durable kind.
func TestValidSelectorOneSelector(t *testing.T) {
	for _, s := range []string{`button, a[href="/account/delete"]`, `[data-testid="a"],[data-testid="b"]`, `button >> nth=2`, `div > a[href="/x"]`, `role=button`, `a[href="/x"] a[href="/y"]`} {
		if ValidSelector(s) == nil {
			t.Errorf("%q accepted", s)
		}
	}
	for _, s := range []string{`role=button[name="Save, then close"][exact]`, `text="a, b"`, `input[placeholder="Search"]`, `[data-testid="go"] >> nth=1`, `label="E-mail"`, `a[href="/a,b"]`} {
		if err := ValidSelector(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// Only finite decimals are numbers: "Infinity" typed or in a query stays
// text, and NaN is never written bare into a JSON body.
func TestNonFiniteNumbersAreText(t *testing.T) {
	for _, v := range []string{"infinity", "Infinity", "NaN", "-inf", "1e999", "0x10", "1_000"} {
		if k := KindOf(v); k == "number" {
			t.Errorf("KindOf(%q) = number", v)
		}
	}
	run, steps := searchRun(t, searchCall())
	steps[1].Input = raw(t, map[string]any{"url": "https://shop.test/?q=infinity&n=nan"})
	m, _, err := Compile(run, steps, "inf")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(m); err != nil {
		t.Fatalf("the manifest cannot be stored: %v", err)
	} else if !strings.Contains(string(b), `"default":"infinity"`) {
		t.Fatalf("inputs %s", raw(t, m.Inputs))
	}
	for _, v := range []any{"NaN", "Infinity", "-Infinity", "1e999"} {
		if out, err := expand(`{"n":{{n|num}}}`, map[string]any{"n": v}, nil, "json"); err == nil {
			t.Errorf("%v went bare into a JSON body: %s", v, out)
		}
	}
}

// The exported program does what the server does when a call fails: it
// does the step through the page (waiting for the call that answers it),
// except after a call that changes data may have reached the site; and
// text the site sent with braces stays text.
func TestPlaywrightFallbacks(t *testing.T) {
	r := browser.Request{Method: "POST", URL: "https://shop.test/api/search", Type: "Fetch", MimeType: "application/json",
		ReqHeaders: map[string]string{"Content-Type": "application/json"}, PostData: `{"q":"laptop","note":"{{x}}"}`}
	c := TemplateCall(r, []Typed{{ID: "t1", Value: "laptop"}}, nil, []byte(okBody))
	c.Response, c.Status, c.Mime = resultsShape, 200, "application/json"
	run, steps := searchRun(t, c)
	m, _, err := Compile(run, steps, "pw")
	if err != nil {
		t.Fatal(err)
	}
	ts := Playwright(m)
	for _, want := range []string{"through the page", "page.waitForResponse", `"{{"`, "changes data on the site", "not done again through the page"} {
		if !strings.Contains(ts, want) {
			t.Errorf("no %q in:\n%s", want, ts)
		}
	}
	if strings.Contains(ts, "{{!}}") {
		t.Errorf("the escape leaked into the program:\n%s", ts)
	}
}

// What a run recorded without compile capture keeps of a call: its
// method, address and field types, never a value.
func TestShapeCallKeepsNoValues(t *testing.T) {
	r := browser.Request{Method: "POST", URL: "https://clinic.test/api/patients/lookup?ssn=123-45-6789&dob=1980-02-03#frag", Type: "Fetch",
		MimeType: "application/json", ReqHeaders: map[string]string{"Content-Type": "application/json", "X-Patient": "Jane Roe", "Authorization": "Bearer abc.def"},
		PostData: `{"name":"Jane Roe","diagnosis":"type 2 diabetes","age":43,"contact":{"email":"jane@example.com"}}`}
	c := ShapeCall(r)
	raw, _ := json.Marshal(c)
	for _, v := range []string{"123-45-6789", "1980", "Jane", "diabetes", "43", "jane@example.com", "Bearer", "frag", "ssn"} {
		if strings.Contains(string(raw), v) {
			t.Errorf("the shape keeps %q: %s", v, raw)
		}
	}
	for _, v := range []string{"/api/patients/lookup", "diagnosis", "email", NoCapture} {
		if !strings.Contains(string(raw), v) {
			t.Errorf("the shape lost %q: %s", v, raw)
		}
	}
}

// A function's name cannot look like another function's id.
func TestCompileRefusesIDLikeName(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	if _, _, err := Compile(run, steps, "cfn_0123456789abcdef"); err == nil {
		t.Fatal("a name like an id was accepted")
	}
}

// What a repair command answers is not echoed into the run's error: the
// tenant reads it, and the command may have read files.
func TestRepairErrorsDoNotEchoSelector(t *testing.T) {
	const leak = `role=button[name="SECRET-FILE-CONTENTS"][exact]`
	m := uiManifest(t)
	p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{`role=searchbox[name="Search products"][exact]`: 1}}
	out := (&Runner{Page: p, Repair: &fixer{fix: Fix{Selector: leak}}}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
	if out.Err == nil || strings.Contains(out.Err.Error(), "SECRET-FILE-CONTENTS") {
		t.Fatalf("err %v", out.Err)
	}
}

// TestPrivacyDocSaysCaptureIsOptIn keeps docs/privacy.md's promise next to
// the code that keeps it (ShapeCall, and capture's compile flag): a run
// records the page's call values only when it asks to.
func TestPrivacyDocSaysCaptureIsOptIn(t *testing.T) {
	doc, err := os.ReadFile("../../docs/privacy.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(doc)), " ")
	for _, promise := range []string{
		"only when the agent asks for it with `run_start compile=true`",
		"never a query, header or body value",
		"Under `strict` nothing is recorded for compiling, with or without `compile=true`",
	} {
		if !strings.Contains(text, promise) {
			t.Errorf("docs/privacy.md no longer says %q", promise)
		}
	}
}
