// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/store"
)

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func searchbox() Target {
	return Target{Element: browser.Element{Role: "searchbox", Name: "Search products", Tag: "input", Label: "Search products", ID: "q-8f3a9c2b1d7e",
		Candidates: []browser.Candidate{
			{Kind: "role", Selector: `role=searchbox[name="Search products"][exact]`, Count: 1, Index: 0},
			{Kind: "label", Selector: `label="Search products"`, Count: 1, Index: 0},
			{Kind: "id", Selector: `[id="q-8f3a9c2b1d7e"]`, Count: 1, Index: 0},
		}}, Typed: "t1", Kind: "text"}
}

func button(name string) Target {
	return Target{Element: browser.Element{Role: "button", Name: name, Tag: "button", Text: name, Candidates: []browser.Candidate{
		{Kind: "role", Selector: `role=button[name="` + name + `"][exact]`, Count: 1, Index: 0},
		{Kind: "text", Selector: `text="` + name + `"`, Count: 2, Index: 1},
	}}}
}

// searchRun is a recorded run: open the shop, type a query, press Search;
// the page calls GET /api/search and shows the results.
func searchRun(t *testing.T, call Call) (store.Run, []store.Step) {
	run := store.Run{ID: "run_1", Task: "Search the shop for a product"}
	steps := []store.Step{
		{Seq: 1, Kind: "tool", Name: "session_create", Input: raw(t, map[string]any{})},
		{Seq: 2, Kind: "tool", Name: "navigate", Input: raw(t, map[string]any{"url": "https://shop.test/?utm_source=x&lang=en"}),
			Output: raw(t, map[string]any{"capture": Capture{Nav: true}})},
		{Seq: 3, Kind: "tool", Name: "snapshot", Input: raw(t, map[string]any{})},
		{Seq: 4, Kind: "tool", Name: "type", Input: raw(t, map[string]any{"ref": "e3", "text": "laptop"}),
			Output: raw(t, map[string]any{"capture": Capture{Targets: []Target{searchbox()}}})},
		{Seq: 5, Kind: "tool", Name: "click", Input: raw(t, map[string]any{"ref": "e4"}),
			Output: raw(t, map[string]any{"capture": Capture{Targets: []Target{button("Search")}, Calls: []Call{call}}})},
		{Seq: 6, Kind: "tool", Name: "extract", Input: raw(t, map[string]any{"format": "text"})},
	}
	return run, steps
}

var resultsShape = Infer(map[string]any{"total": 2.0, "items": []any{map[string]any{"name": "A", "price": 10.5}}})

func searchCall() Call {
	return Call{Method: "GET", URL: "https://shop.test/api/search?q={{t1}}&page=1", Type: "Fetch", Status: 200, Mime: "application/json",
		Headers: map[string]string{"accept": "application/json"}, Response: resultsShape}
}

func TestCompileMakesProtocolStepWithInputsAndOutput(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	m, warn, err := Compile(run, steps, "")
	if err != nil {
		t.Fatal(err, warn)
	}
	if !NameRe.MatchString(m.Name) {
		t.Fatalf("name %q", m.Name)
	}
	if m.Origin != "https://shop.test" || m.SourceRun != "run_1" || m.Format != Format {
		t.Fatalf("manifest header %+v", m)
	}
	in := m.Inputs.Properties["searchProducts"]
	if in == nil || in.Type != "string" || !strings.Contains(strings.Join(m.Inputs.Required, ","), "searchProducts") {
		t.Fatalf("inputs %s", raw(t, m.Inputs))
	}
	if p := m.Inputs.Properties["lang"]; p == nil || p.Default != "en" {
		t.Fatalf("query input lang %s", raw(t, m.Inputs))
	}
	if _, ok := m.Inputs.Properties["utmSource"]; ok {
		t.Fatal("tracking parameter became an input")
	}
	if len(m.Steps) != 2 || m.Steps[0].Action != ActGoto || m.Steps[1].Action != ActFetch || m.Steps[1].Mode != ModeProtocol {
		t.Fatalf("steps %s", raw(t, m.Steps))
	}
	f := m.Steps[1]
	if f.Request.URL != "https://shop.test/api/search?q={{searchProducts}}&page=1" || !f.Result || f.Mutating {
		t.Fatalf("fetch step %s", raw(t, f))
	}
	if len(f.Fallback) != 2 || f.Fallback[0].Action != ActType || f.Fallback[1].Action != ActClick || f.Fallback[1].Expect == nil {
		t.Fatalf("fallback %s", raw(t, f.Fallback))
	}
	if loc := f.Fallback[0].Locator; loc.Selector != `role=searchbox[name="Search products"][exact]` || len(loc.Fallbacks) != 1 {
		t.Fatalf("locator %s (the generated id must not be used)", raw(t, loc))
	}
	if loc := f.Fallback[1].Locator; len(loc.Fallbacks) != 1 || loc.Fallbacks[0].Selector != `text="Search" >> nth=1` {
		t.Fatalf("positional fallback %s", raw(t, loc))
	}
	if m.Output == nil || m.Output.Type != "object" || m.Output.Properties["items"] == nil {
		t.Fatalf("output %s", raw(t, m.Output))
	}
}

func TestCompileKeepsUIWhenCallCannotBeRepeated(t *testing.T) {
	c := searchCall()
	c.Opaque = []string{"authorization carries a credential the page does not show"}
	run, steps := searchRun(t, c)
	m, _, err := Compile(run, steps, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Steps) != 3 || m.Steps[2].Action != ActClick || m.Steps[2].Expect == nil || !m.Steps[2].Result {
		t.Fatalf("steps %s", raw(t, m.Steps))
	}
}

func TestCompileMarksMutatingSteps(t *testing.T) {
	c := searchCall()
	c.Method, c.URL, c.BodyKind, c.Body = "POST", "https://shop.test/api/cart", "json", `{"sku":"{{t1}}"}`
	run, steps := searchRun(t, c)
	m, _, err := Compile(run, steps, "cart")
	if err != nil {
		t.Fatal(err)
	}
	last := m.Steps[len(m.Steps)-1]
	if !last.Mutating || last.Action != ActFetch {
		t.Fatalf("a POST must make its step mutating: %s", raw(t, last))
	}
	for _, fb := range last.Fallback {
		if fb.Action == ActClick && !fb.Mutating {
			t.Fatal("the click that posts must stay mutating in the fallback")
		}
	}
}

func TestCompileRefusesUnrecordedValues(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	steps[3].Output = nil
	if _, _, err := Compile(run, steps, "x"); err == nil || !strings.Contains(err.Error(), "not recorded") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := Compile(run, steps, "Bad Name"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestCompileWithoutCallsReturnsExtract(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	steps[4].Output = raw(t, map[string]any{"capture": Capture{Targets: []Target{button("Search")}}})
	m, _, err := Compile(run, steps, "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Steps) != 4 || m.Steps[3].Action != ActExtract || !m.Steps[3].Result || m.Output.Type != "string" {
		t.Fatalf("steps %s output %s", raw(t, m.Steps), raw(t, m.Output))
	}
}

// fakePage is a page with a fixed set of elements and a programmable API.
type fakePage struct {
	elems   map[string]int
	acts    []string
	fetches []string
	fetch   func(method, u, body string) (int, string)
	values  []browser.PageValue
	calls   []browser.Request
	bodies  map[string]string
	// onAct, when set, is called for every action and may add calls.
	onAct func(p *fakePage, sel, value string)
	// actErr, when set, is the error an action returns after it was done
	// (a dialog blocked the click, the navigation it started timed out).
	actErr func(sel string) error
	// onFetch, when set, gets the headers of every call made.
	onFetch func(headers map[string]string)
	// roles are the roles of the elements selectors find, where they are
	// not role= selectors.
	roles map[string]string
	url   string
	snap  string
}

func (p *fakePage) Goto(_ context.Context, u string) error {
	p.url = u
	p.acts = append(p.acts, "goto "+u)
	return nil
}
func (p *fakePage) Act(_ context.Context, s Step, sel, value string, _ []string) error {
	if sel != "" && p.elems[sel] == 0 {
		return &browser.NoMatchError{Selector: sel}
	}
	p.acts = append(p.acts, s.Action+" "+sel+" "+value)
	if p.onAct != nil {
		p.onAct(p, sel, value)
	}
	if p.actErr != nil {
		return p.actErr(sel)
	}
	return nil
}
func (p *fakePage) Describe(_ context.Context, sel string) (browser.Element, error) {
	if r, ok := p.roles[sel]; ok {
		return browser.Element{Role: r}, nil
	}
	if rest, ok := strings.CutPrefix(sel, "role="); ok {
		role, _, _ := strings.Cut(rest, "[")
		return browser.Element{Role: role}, nil
	}
	return browser.Element{}, nil
}
func (p *fakePage) Sent(after int64) []browser.Request               { return p.calls[after:] }
func (p *fakePage) Count(_ context.Context, sel string) (int, error) { return p.elems[sel], nil }
func (p *fakePage) Extract(_ context.Context, sel, _, _ string) (string, error) {
	if sel != "" && p.elems[sel] == 0 {
		return "", errors.New("no element matches")
	}
	return "page text", nil
}
func (p *fakePage) Query(_ context.Context, sel string, _ []string, _ int) (any, error) {
	return map[string]any{"count": float64(p.elems[sel]), "items": []any{}}, nil
}
func (p *fakePage) Wait(_ context.Context, sel, _ string) error {
	if sel != "" && p.elems[sel] == 0 {
		return errors.New("timed out")
	}
	return nil
}
func (p *fakePage) Fetch(_ context.Context, method, u string, headers map[string]string, body string) (int, []byte, error) {
	p.fetches = append(p.fetches, method+" "+u+" "+body)
	if p.onFetch != nil {
		p.onFetch(headers)
	}
	st, b := p.fetch(method, u, body)
	return st, []byte(b), nil
}
func (p *fakePage) PageValues(context.Context) ([]browser.PageValue, error) { return p.values, nil }
func (p *fakePage) Mark() int64                                             { return int64(len(p.calls)) }
func (p *fakePage) Calls(after int64) []browser.Request                     { return p.calls[after:] }
func (p *fakePage) Body(_ context.Context, r browser.Request) ([]byte, error) {
	return []byte(p.bodies[r.ID]), nil
}
func (p *fakePage) Snapshot(context.Context) (string, error) {
	if p.snap != "" {
		return p.snap, nil
	}
	return "- button \"Find\" [ref=e9]", nil
}
func (p *fakePage) URL() string { return p.url }

type fixer struct {
	fix   Fix
	needs []Need
}

func (f *fixer) Repair(_ context.Context, n Need) (Fix, error) {
	f.needs = append(f.needs, n)
	return f.fix, nil
}

func compiled(t *testing.T) Manifest {
	t.Helper()
	run, steps := searchRun(t, searchCall())
	m, _, err := Compile(run, steps, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const okBody = `{"total":1,"items":[{"name":"Laptop","price":999.5}]}`

func TestRunProtocolStep(t *testing.T) {
	m := compiled(t)
	p := &fakePage{fetch: func(string, string, string) (int, string) { return 200, okBody }}
	out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"searchProducts": "laptop bag & case"})
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if want := "GET https://shop.test/api/search?q=" + url.QueryEscape("laptop bag & case") + "&page=1 "; p.fetches[0] != want {
		t.Fatalf("fetch %q, want %q", p.fetches[0], want)
	}
	if p.acts[0] != "goto https://shop.test/?utm_source=x&lang=en" {
		t.Fatalf("acts %q", p.acts)
	}
	if out.Repaired != nil || out.Output.(map[string]any)["total"] != 1.0 {
		t.Fatalf("outcome %+v", out)
	}
}

func TestRunRejectsBadInputs(t *testing.T) {
	m := compiled(t)
	r := &Runner{Page: &fakePage{}}
	for _, params := range []map[string]any{{}, {"searchProducts": 5.0}, {"searchProducts": "x", "admin": true}} {
		if out := r.Run(context.Background(), m, params); !errors.Is(out.Err, ErrInputs) {
			t.Errorf("%v: err %v", params, out.Err)
		}
	}
}

func TestRunShapeRepairPromotes(t *testing.T) {
	m := compiled(t)
	changed := `{"total":1,"items":[{"name":"Laptop","cost":999.5}]}`
	p := &fakePage{fetch: func(string, string, string) (int, string) { return 200, changed }}
	f := &fixer{fix: Fix{Map: map[string]string{"items[].price": "items[].cost"}}}
	out := (&Runner{Page: p, Repair: f}).Run(context.Background(), m, map[string]any{"searchProducts": "laptop"})
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if len(f.needs) != 1 || f.needs[0].Kind != "shape" || !strings.Contains(strings.Join(f.needs[0].Got, ","), "items[].cost") {
		t.Fatalf("needs %+v", f.needs)
	}
	item := out.Output.(map[string]any)["items"].([]any)[0].(map[string]any)
	if item["price"] != 999.5 {
		t.Fatalf("output %v", out.Output)
	}
	if out.Repaired == nil || out.Repaired.Version != m.Version+1 || out.Repaired.Steps[1].Map["items[].price"] != "items[].cost" {
		t.Fatalf("repaired %s", raw(t, out.Repaired))
	}
	// The promoted version runs without asking again.
	f2 := &fixer{}
	out2 := (&Runner{Page: p, Repair: f2}).Run(context.Background(), *out.Repaired, map[string]any{"searchProducts": "laptop"})
	if out2.Err != nil || len(f2.needs) != 0 || out2.Repaired != nil {
		t.Fatalf("second run %v, needs %d", out2.Err, len(f2.needs))
	}
}

func TestRunShapeRepairRejectsUnknownPaths(t *testing.T) {
	m := compiled(t)
	p := &fakePage{fetch: func(string, string, string) (int, string) { return 200, `{"total":1,"items":[{"name":"L","cost":1}]}` }}
	for _, fx := range []map[string]string{{"items[].price": "items[].nope"}, {"secret": "total"}, {}} {
		out := (&Runner{Page: p, Repair: &fixer{fix: Fix{Map: fx}}}).Run(context.Background(), m, map[string]any{"searchProducts": "l"})
		if out.Err == nil || out.Repaired != nil {
			t.Errorf("map %v accepted", fx)
		}
	}
}

// uiManifest is the search flow through the page only, the answer read
// from the call the click makes.
func uiManifest(t *testing.T) Manifest {
	c := searchCall()
	c.Opaque = []string{"x"}
	run, steps := searchRun(t, c)
	m, _, err := Compile(run, steps, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func answering(p *fakePage, sel, _ string) {
	if strings.HasPrefix(sel, "role=button") || strings.HasPrefix(sel, "text=") {
		id := "r" + string(rune('0'+len(p.calls)))
		p.calls = append(p.calls, browser.Request{ID: id, Method: "GET", URL: "https://shop.test/api/search?q=x&page=1", Status: 200})
		p.bodies[id] = okBody
	}
}

func TestRunLocatorRepairOneStep(t *testing.T) {
	m := uiManifest(t)
	p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{
		`role=searchbox[name="Search products"][exact]`: 1,
		`role=button[name="Find"][exact]`:               1,
	}}
	f := &fixer{fix: Fix{Selector: `role=button[name="Find"][exact]`}}
	out := (&Runner{Page: p, Repair: f}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if len(f.needs) != 1 || f.needs[0].Step != "s3" || f.needs[0].Selector != `role=button[name="Search"][exact]` || f.needs[0].Snapshot == "" || len(f.needs[0].Tried) != 2 {
		t.Fatalf("need %+v", f.needs)
	}
	// The steps before the broken one ran once: no restart.
	if n := strings.Count(strings.Join(p.acts, "\n"), "goto "); n != 1 {
		t.Fatalf("goto ran %d times: %q", n, p.acts)
	}
	loc := out.Repaired.Steps[2].Locator
	if loc.Selector != `role=button[name="Find"][exact]` || loc.Kind != "repaired" || loc.Was[0] != `role=button[name="Search"][exact]` {
		t.Fatalf("locator %s", raw(t, loc))
	}
}

func TestRunFallbackLocatorNeedsNoRepair(t *testing.T) {
	m := uiManifest(t)
	p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{
		`label="Search products"`: 1,
		`text="Search" >> nth=1`:  1,
	}}
	out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
	if out.Err != nil || out.Repaired != nil {
		t.Fatalf("err %v repaired %v", out.Err, out.Repaired != nil)
	}
}

func TestRunRepairRules(t *testing.T) {
	ctx := context.Background()
	elems := map[string]int{`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Find"][exact]`: 1, ".btn": 1}
	cases := []struct {
		name     string
		mutating bool
		hold     bool
		repair   *fixer
		ok       bool
	}{
		{"no repairer", false, false, nil, false},
		{"class selector", false, false, &fixer{fix: Fix{Selector: ".btn"}}, false},
		{"selector that matches nothing", false, false, &fixer{fix: Fix{Selector: `role=button[name="Gone"]`}}, false},
		{"abort", false, false, &fixer{fix: Fix{Abort: true}}, false},
		{"mutating without hold", true, false, &fixer{fix: Fix{Selector: `role=button[name="Find"][exact]`}}, false},
		{"mutating with hold", true, true, &fixer{fix: Fix{Selector: `role=button[name="Find"][exact]`}}, true},
	}
	for _, c := range cases {
		m := uiManifest(t)
		m.Steps[2].Mutating = c.mutating
		p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: elems}
		r := &Runner{Page: p, Hold: c.hold}
		if c.repair != nil {
			r.Repair = c.repair
		}
		out := r.Run(ctx, m, map[string]any{"searchProducts": "x"})
		if (out.Err == nil) != c.ok {
			t.Errorf("%s: err %v", c.name, out.Err)
		}
		if c.name == "mutating without hold" && len(c.repair.needs) != 0 {
			t.Errorf("a mutating step was offered for repair without the hold")
		}
	}
}

func TestRunFetchFallsBackToPage(t *testing.T) {
	m := compiled(t)
	p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{
		`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Search"][exact]`: 1,
	}, fetch: func(string, string, string) (int, string) { return 403, `{"error":"csrf"}` }}
	out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if !strings.Contains(out.Steps[1].Note, "through the page") || len(p.acts) != 3 {
		t.Fatalf("steps %+v acts %q", out.Steps, p.acts)
	}
}

func TestRunReadsFreshTokens(t *testing.T) {
	m := Manifest{Format: Format, Name: "post", Version: 1, Inputs: &Schema{Type: "object", Properties: map[string]*Schema{"qty": {Type: "number"}}},
		Output: &Schema{Type: "object"},
		Steps: []Step{{ID: "s1", Action: ActFetch, Mode: ModeProtocol, Result: true, Request: &Request{Method: "POST", URL: "https://a.test/api", BodyKind: "json",
			Headers: map[string]string{"x-csrf-token": "{{fresh:meta:csrf-token}}"}, Body: `{"qty":{{qty|num}}}`}}}}
	var gotBody string
	p := &fakePage{values: []browser.PageValue{{Kind: "meta", Name: "csrf-token", Value: "fresh-token-2"}},
		fetch: func(_, _, body string) (int, string) { gotBody = body; return 200, `{}` }}
	out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"qty": 3.0})
	if out.Err != nil || gotBody != `{"qty":3}` {
		t.Fatalf("err %v body %q", out.Err, gotBody)
	}
	if _, err := expand("{{qty|num}}", map[string]any{"qty": `1,"admin":true`}, nil, "json"); err == nil {
		t.Fatal("a non-number went bare into a JSON body")
	}
	if _, err := expand("{{fresh:meta:csrf-token}}", nil, nil, "raw"); err == nil {
		t.Fatal("a missing token was not an error")
	}
}

func TestTemplateCall(t *testing.T) {
	typed := []Typed{{ID: "t1", Value: "laptop"}, {ID: "t2", Value: "42"}, {ID: "t3", Value: "hunter2pw", Secret: true}}
	page := []browser.PageValue{{Kind: "meta", Name: "csrf-token", Value: "abcdef123456"}}
	r := browser.Request{Method: "post", URL: "https://a.test/api/x?q=laptop&n=1#frag", ReqHeaders: map[string]string{
		"Content-Type": "application/json", "X-CSRF-Token": "abcdef123456", "Cookie": "sid=1", "User-Agent": "UA"},
		PostData: `{"query":"laptop","count":42,"nested":{"q":["laptop"]}}`, MimeType: "application/json", Type: "Fetch"}
	c := TemplateCall(r, typed, page, []byte(`{"ok":true}`))
	if c.URL != "https://a.test/api/x?q={{t1}}&n=1" || c.Headers["x-csrf-token"] != "{{fresh:meta:csrf-token}}" || c.Headers["cookie"] != "" {
		t.Fatalf("call %+v", c)
	}
	if !strings.Contains(c.Body, `"count":{{t2|num}}`) || !strings.Contains(c.Body, `"q":["{{t1}}"]`) || c.Opaque != nil || c.GraphQL != "query" {
		t.Fatalf("body %s opaque %v gql %q", c.Body, c.Opaque, c.GraphQL)
	}
	if c.Response == nil || c.Response.Properties["ok"].Type != "boolean" {
		t.Fatalf("response %+v", c.Response)
	}
	// A secret value or a credential makes the call opaque and drops the body.
	r.PostData = `{"password":"hunter2pw"}`
	if c := TemplateCall(r, typed, page, nil); c.Opaque == nil || c.Body != "" {
		t.Fatalf("secret: %+v", c)
	}
	r.PostData = ""
	r.ReqHeaders = map[string]string{"Authorization": "Bearer sk-live-xyz"}
	if c := TemplateCall(r, typed, page, nil); c.Opaque == nil || strings.Contains(c.Headers["authorization"], "sk-live") {
		t.Fatalf("credential: %+v", c)
	}
	r.ReqHeaders = nil
	r.URL = "https://a.test/api?access_token=zzz123"
	if c := TemplateCall(r, typed, page, nil); c.Opaque == nil || strings.Contains(c.URL, "zzz123") {
		t.Fatalf("token in query: %+v", c)
	}
}

func TestValidSelector(t *testing.T) {
	good := []string{`role=button[name="Save .draft"][exact]`, `text="a.b"`, `input[placeholder="Search"]`, `[data-testid="go"]`, `label="E-mail"`, `[data-testid="go"] >> nth=2`}
	bad := []string{"", ".btn", "div.card > a", "//div", "xpath=//a", `[id="ember1234"]`, strings.Repeat("a", 501)}
	for _, s := range good {
		if err := ValidSelector(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range bad {
		if ValidSelector(s) == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestGeneratedClass(t *testing.T) {
	for _, c := range []string{"css-1q2w3e4", "sc-bdVaJa", "jsx-123456"} {
		if !GeneratedClass(c) {
			t.Errorf("%q not generated", c)
		}
	}
	for _, c := range []string{"btn", "primary", "search-box"} {
		if GeneratedClass(c) {
			t.Errorf("%q generated", c)
		}
	}
}

func TestParseFix(t *testing.T) {
	f, err := ParseFix("The button was renamed.\n{\"selector\": \"role=button[name=\\\"Find\\\"]\"}\n")
	if err != nil || f.Selector != `role=button[name="Find"]` {
		t.Fatalf("%+v %v", f, err)
	}
	f, err = ParseFix(`{"map": {"items[].price": "items[].cost"}}`)
	if err != nil || f.Map["items[].price"] != "items[].cost" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range []string{"no answer", `{"selector":"x","run":"rm -rf"}`, `{}`} {
		if _, err := ParseFix(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	// Many braces stay fast (bounded search).
	if _, err := ParseFix(strings.Repeat("{", 8000) + strings.Repeat("}", 8000)); err == nil {
		t.Fatal("braces parsed")
	}
}

func TestSchemaCheckAndMap(t *testing.T) {
	var v any
	_ = json.Unmarshal([]byte(`{"items":[{"name":"a","cost":1},{"name":"b","cost":2}],"total":2}`), &v)
	if p := Check(v, resultsShape); len(p) == 0 {
		t.Fatal("missing price not found")
	}
	fixed := ApplyMap(v, map[string]string{"items[].price": "items[].cost"})
	if p := Check(fixed, resultsShape); len(p) != 0 {
		t.Fatalf("after map: %v", p)
	}
	if got := strings.Join(Paths(resultsShape), ","); !strings.Contains(got, "items[].price") || !strings.Contains(got, "total") {
		t.Fatalf("paths %s", got)
	}
	for _, p := range []string{"a.b", "items[].x"} {
		if !ValidPath(p) {
			t.Errorf("%q invalid", p)
		}
	}
	for _, p := range []string{"", "a..b"} {
		if ValidPath(p) {
			t.Errorf("%q valid", p)
		}
	}
}

func TestPlaywright(t *testing.T) {
	m := compiled(t)
	ts := Playwright(m)
	for _, want := range []string{`defineFn("shop"`, `encodeURIComponent(String(params["searchProducts"]))`,
		`"searchProducts": z.string()`, `"lang": z.string().default("en")`} {
		if !strings.Contains(ts, want) {
			t.Errorf("missing %s in\n%s", want, ts)
		}
	}
	if got := locatorJS(`role=searchbox[name="Search products"][exact]`); got != `page.getByRole("searchbox", { name: "Search products", exact: true })` {
		t.Errorf("locatorJS %s", got)
	}
	if got := locatorJS(`text="Search" >> nth=1`); got != `page.getByText("Search", { exact: true }).nth(1)` {
		t.Errorf("locatorJS %s", got)
	}
	// A name with quotes and a script end stays inside its string.
	if got := locatorJS(`role=button[name="a\"</script>"]`); !strings.Contains(got, `"a\"\u003c/script\u003e"`) {
		t.Errorf("escaping %s", got)
	}
}

// A target none of whose selectors matched when it was described (the page
// re-rendered it) is found by its role and name, with a warning.
func TestLocateUnverifiedRole(t *testing.T) {
	tg := Target{Element: browser.Element{Role: "button", Name: "Search", Tag: "button", Text: "Search", Candidates: []browser.Candidate{
		{Kind: "role", Selector: `role=button[name="Search"][exact]`, Count: 0, Index: -1},
		{Kind: "text", Selector: `text="Search"`, Count: 0, Index: -1},
	}}}
	var warn []string
	loc, _, err := locate(recorded{seq: 5, tool: "click", in: map[string]any{"ref": "e9"}}, []Target{tg}, 0, &warn)
	if err != nil || loc.Selector != `role=button[name="Search"][exact]` || len(warn) != 1 || !strings.Contains(warn[0], "could not be checked") {
		t.Fatalf("loc %+v err %v warn %v", loc, err, warn)
	}
	// With no role and name there is nothing durable: compiling refuses.
	tg = Target{Element: browser.Element{Tag: "div", Candidates: []browser.Candidate{{Kind: "given", Selector: ".css-1abc23", Count: 1, Index: 0}}}}
	if _, _, err := locate(recorded{seq: 6, tool: "click", in: map[string]any{"selector": ".css-1abc23"}}, []Target{tg}, 0, &warn); err == nil {
		t.Fatal("a generated class was accepted")
	}
}

// A click that loads a new page, then a read: the read is of the new page,
// so a call the click made is not the function's output.
func TestCompileNavigatingStepKeepsLaterReads(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	steps[4].Output = raw(t, map[string]any{"capture": Capture{Targets: []Target{button("Search")}, Calls: []Call{searchCall()}, Nav: true}})
	m, warn, err := Compile(run, steps, "")
	if err != nil {
		t.Fatal(err, warn)
	}
	last := m.Steps[len(m.Steps)-1]
	if last.Action != ActExtract {
		t.Fatalf("steps %s", raw(t, m.Steps))
	}
	for _, s := range m.Steps {
		if s.Mode == ModeProtocol || s.Expect != nil {
			t.Fatalf("the click's call was taken as the output: %s", raw(t, m.Steps))
		}
	}
}

// A secret the page sends as a JSON number or in the URL path makes the
// call opaque and is not kept.
func TestTemplateCallHidesSecretNumbersAndPaths(t *testing.T) {
	typed := []Typed{{ID: "t1", Value: "482913", Secret: true}}
	for _, r := range []browser.Request{
		{Method: "POST", URL: "https://a.test/api/login", PostData: `{"accountId":"a1","code":482913}`, MimeType: "application/json", Type: "Fetch",
			ReqHeaders: map[string]string{"Content-Type": "application/json"}},
		{Method: "POST", URL: "https://a.test/api/login", PostData: `{"pin":1234}`, MimeType: "application/json", Type: "Fetch",
			ReqHeaders: map[string]string{"Content-Type": "application/json"}},
		{Method: "GET", URL: "https://a.test/api/otp/482913/verify", Type: "Fetch"},
	} {
		c := TemplateCall(r, typed, nil, nil)
		if c.Opaque == nil || strings.Contains(c.URL+c.Body, "482913") || strings.Contains(c.Body, "1234") {
			t.Errorf("%s %s: %+v", r.URL, r.PostData, c)
		}
	}
}

// A line break in an intent (from a page path) cannot end the comment it
// is written in and start code.
func TestPlaywrightCommentsStayComments(t *testing.T) {
	m := compiled(t)
	m.Steps[0].Intent = "open a.test/x\nawait fetch(\"https://x.test/\")//\r\u2028y"
	ts := Playwright(m)
	for _, line := range strings.Split(ts, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "await fetch(\"https://x.test") {
			t.Fatalf("intent became code:\n%s", ts)
		}
	}
	if strings.ContainsAny(ts, "\r\u2028") {
		t.Fatal("a line break was written")
	}
}

// A step that changes data is not done twice: once its call may have
// reached the site, no fallback runs. A refusal (4xx) still falls back.
func TestRunMutatingStepNotRepeated(t *testing.T) {
	for _, c := range []struct {
		status   int
		mutating bool
		acts     int
		ok       bool
	}{{502, true, 1, false}, {502, false, 3, true}, {403, true, 3, true}} {
		m := compiled(t)
		m.Steps[1].Mutating = c.mutating
		p := &fakePage{bodies: map[string]string{}, onAct: answering, elems: map[string]int{
			`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Search"][exact]`: 1,
		}, fetch: func(string, string, string) (int, string) { return c.status, `{}` }}
		out := (&Runner{Page: p}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
		if (out.Err == nil) != c.ok || len(p.acts) != c.acts {
			t.Errorf("%+v: err %v acts %q", c, out.Err, p.acts)
		}
	}
	// Through the page: the click was done and its call failed; the
	// fallback locator is not clicked again.
	for _, mutating := range []bool{true, false} {
		m := uiManifest(t)
		m.Steps[2].Mutating = mutating
		p := &fakePage{bodies: map[string]string{}, elems: map[string]int{
			`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Search"][exact]`: 1, `text="Search" >> nth=1`: 1,
		}, onAct: func(p *fakePage, sel, _ string) {
			if sel != `role=searchbox[name="Search products"][exact]` {
				p.calls = append(p.calls, browser.Request{ID: "r", Method: "GET", URL: "https://shop.test/api/search?q=x", Status: 502})
			}
		}}
		out := (&Runner{Page: p, StepWait: time.Second}).Run(context.Background(), m, map[string]any{"searchProducts": "x"})
		clicks := strings.Count(strings.Join(p.acts, "\n"), "click ")
		if out.Err == nil || (mutating && clicks != 1) || (!mutating && clicks != 2) {
			t.Errorf("mutating %v: err %v acts %q", mutating, out.Err, p.acts)
		}
	}
}

// A document loaded by a form post marks its step mutating.
func TestCompileMarksFormPostMutating(t *testing.T) {
	run, steps := searchRun(t, searchCall())
	steps[4].Output = raw(t, map[string]any{"capture": Capture{Targets: []Target{button("Search")}, Nav: true, NavMethod: "POST"}})
	m, warn, err := Compile(run, steps, "")
	if err != nil {
		t.Fatal(err, warn)
	}
	for _, s := range m.Steps {
		if s.Action == ActClick && !s.Mutating {
			t.Fatalf("steps %s", raw(t, m.Steps))
		}
	}
}

// What a repair gets leaves out the run's inputs.
func TestRunRepairNeedHidesInputs(t *testing.T) {
	m := uiManifest(t)
	p := &fakePage{bodies: map[string]string{}, onAct: answering, url: "https://shop.test/?q=topsecret+value&token=abc123", elems: map[string]int{
		`role=searchbox[name="Search products"][exact]`: 1, `role=button[name="Find"][exact]`: 1,
	}, snap: "- searchbox \"Search products\": topsecret value\n- button \"Find\" [ref=e9]"}
	f := &fixer{fix: Fix{Selector: `role=button[name="Find"][exact]`}}
	out := (&Runner{Page: p, Repair: f}).Run(context.Background(), m, map[string]any{"searchProducts": "topsecret value"})
	if out.Err != nil || len(f.needs) != 1 {
		t.Fatal(out.Err, f.needs)
	}
	n := f.needs[0]
	if strings.Contains(n.URL+n.Snapshot+Prompt(n), "topsecret") || strings.Contains(n.URL, "abc123") || !strings.Contains(n.Snapshot, "[input searchProducts]") {
		t.Fatalf("need %+v", n)
	}
}

// The repair command gets only the variables a program needs, and those
// the operator names.
func TestCommandRepairerEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	script := filepath.Join(t.TempDir(), "fix.sh")
	body := "#!/bin/sh\ncat >/dev/null\nif [ -n \"$OPENBASE_TEST_SERVER_KEY\" ]; then echo '{\"abort\":true}'; else echo '{\"selector\":\"role=button[name=Go]\"}'; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_TEST_SERVER_KEY", "k")
	prog, err := safeexec.OptIn(script, "test repairs")
	if err != nil {
		t.Fatal(err)
	}
	fix, err := CommandRepairer{Program: prog}.Repair(context.Background(), Need{Step: "s1"})
	if err != nil || fix.Abort || fix.Selector != "role=button[name=Go]" {
		t.Fatalf("fix %+v err %v: the command saw the server's variable", fix, err)
	}
	fix, err = CommandRepairer{Program: prog, Env: []string{"OPENBASE_TEST_SERVER_KEY"}}.Repair(context.Background(), Need{Step: "s1"})
	if err != nil || !fix.Abort {
		t.Fatalf("fix %+v err %v: a named variable was not passed", fix, err)
	}
}
