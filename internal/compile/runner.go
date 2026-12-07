// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/redact"
)

// Page is what a compiled function drives: a browser tab (BrowserPage)
// or, in tests, a fake.
type Page interface {
	Goto(ctx context.Context, url string) error
	// Act runs a click, hover, press, fill, type or select on the element
	// sel finds (sel is empty for a key press on the page).
	Act(ctx context.Context, s Step, sel, value string, values []string) error
	Count(ctx context.Context, sel string) (int, error)
	Extract(ctx context.Context, sel, format, scope string) (string, error)
	Query(ctx context.Context, sel string, attrs []string, limit int) (any, error)
	Wait(ctx context.Context, sel, text string) error
	// Fetch makes a request from inside the page with its cookies.
	Fetch(ctx context.Context, method, url string, headers map[string]string, body string) (int, []byte, error)
	PageValues(ctx context.Context) ([]browser.PageValue, error)
	// Mark is the network log's position; Calls the XHR and fetch calls
	// that finished after it; Body a call's response body.
	Mark() int64
	Calls(after int64) []browser.Request
	// Sent is every request the page sent after the mark, of any type,
	// answered or not.
	Sent(after int64) []browser.Request
	Body(ctx context.Context, r browser.Request) ([]byte, error)
	// Describe is the role and name of the element sel finds.
	Describe(ctx context.Context, sel string) (browser.Element, error)
	Snapshot(ctx context.Context) (string, error)
	URL() string
}

// Need is what a paused step asks a repairer for.
type Need struct {
	// Kind is locator (find the element again) or shape (the answer's
	// fields changed: map the output's fields to the new ones).
	Kind     string   `json:"kind"`
	Function string   `json:"function"`
	Version  int      `json:"version"`
	Step     string   `json:"step"`
	Action   string   `json:"action"`
	Intent   string   `json:"intent"`
	Problem  string   `json:"problem"`
	Selector string   `json:"selector,omitempty"`
	Tried    []string `json:"tried,omitempty"`
	URL      string   `json:"url,omitempty"`
	Snapshot string   `json:"snapshot,omitempty"`
	Expected []string `json:"expected,omitempty"`
	Got      []string `json:"got,omitempty"`
	Answer   string   `json:"answer"`
}

// Fix is a repairer's answer: a new selector for a locator need, a map
// (output path: new answer path) for a shape need, or abort.
type Fix struct {
	Selector string            `json:"selector,omitempty"`
	Map      map[string]string `json:"map,omitempty"`
	Abort    bool              `json:"abort,omitempty"`
}

// Repairer answers a paused step.
type Repairer interface {
	Repair(ctx context.Context, n Need) (Fix, error)
}

const (
	locatorAnswer = `Answer with a JSON object {"selector": "..."}: one selector that finds the element for this step's intent on the page now. Use role=ROLE[name="NAME"][exact], text="...", or attribute selectors such as input[placeholder="..."] or [data-testid="..."]; never CSS class names. Or {"abort": true}.`
	shapeAnswer   = `Answer with a JSON object {"map": {"OUTPUT_PATH": "NEW_PATH", ...}}: for each expected path that is missing, the path in the new answer that holds the same data (paths from "got"). Or {"abort": true}.`
)

// StepLog is how one step of a run went.
type StepLog struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	Mode     string `json:"mode"`
	Ms       int64  `json:"ms"`
	Selector string `json:"selector,omitempty"`
	Note     string `json:"note,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Outcome is how a run of a compiled function ended. Repaired is the
// manifest with the repairs made, to promote as the next version when the
// run succeeded; nil when nothing was repaired.
type Outcome struct {
	Output   any       `json:"output"`
	Steps    []StepLog `json:"steps"`
	Repaired *Manifest `json:"-"`
	Repairs  []string  `json:"repairs,omitempty"`
	Paused   bool      `json:"-"`
	Err      error     `json:"-"`
}

// Runner runs compiled functions.
type Runner struct {
	Page Page
	// Repair answers a step that stopped working; nil means no repairs.
	Repair Repairer
	// Hold says the session holds state-changing requests for approval:
	// only then may a mutating step be repaired.
	Hold bool
	// StepWait bounds how long a step waits for its element.
	StepWait time.Duration
}

// ErrInputs wraps errors in the inputs a run was called with.
var ErrInputs = errors.New("inputs")

// maxRepairs bounds the repairs one run makes.
const maxRepairs = 3

// Run runs a manifest with the given inputs.
func (r *Runner) Run(ctx context.Context, m Manifest, params map[string]any) Outcome {
	var out Outcome
	vals, err := Inputs(m.Inputs, params)
	if err != nil {
		out.Err = err
		return out
	}
	work := clone(m)
	repairs := 0
	var result any
	have := false
	for i := range work.Steps {
		s := &work.Steps[i]
		start := time.Now()
		log := StepLog{ID: s.ID, Action: s.Action, Mode: s.Mode}
		data, got, note, err := r.step(ctx, &work, s, vals, &repairs, &out)
		log.Ms = time.Since(start).Milliseconds()
		log.Note = note
		if s.Locator != nil {
			log.Selector = s.Locator.Selector
		}
		if err != nil {
			log.Error = err.Error()
			out.Steps = append(out.Steps, log)
			out.Err = fmt.Errorf("step %s (%s): %w", s.ID, s.Intent, err)
			return out
		}
		out.Steps = append(out.Steps, log)
		if s.Result && got {
			result, have = data, true
		}
	}
	if have {
		out.Output = result
	}
	if problems := Check(out.Output, m.Output); len(problems) > 0 && m.Output != nil && m.Output.Type != "null" {
		out.Err = fmt.Errorf("the output does not have the expected shape: %s", strings.Join(problems, "; "))
		return out
	}
	if len(out.Repairs) > 0 {
		work.Version = m.Version + 1
		out.Repaired = &work
	}
	return out
}

func clone(m Manifest) Manifest {
	raw, _ := json.Marshal(m)
	var c Manifest
	_ = json.Unmarshal(raw, &c)
	return c
}

// Inputs checks a run's inputs against the function's input shape and
// fills in defaults.
func Inputs(s *Schema, params map[string]any) (map[string]any, error) {
	vals := map[string]any{}
	if s == nil {
		s = &Schema{Type: "object"}
	}
	for k := range params {
		if _, ok := s.Properties[k]; !ok {
			names := slices.Sorted(maps.Keys(s.Properties))
			return nil, fmt.Errorf("%w: %q is not an input of this function (inputs: %s)", ErrInputs, k, strings.Join(names, ", "))
		}
	}
	for k, p := range s.Properties {
		v, ok := params[k]
		if !ok || v == nil {
			if p.Default == nil {
				if slices.Contains(s.Required, k) {
					return nil, fmt.Errorf("%w: %s is required", ErrInputs, k)
				}
				continue
			}
			v = p.Default
		}
		if problems := Check(v, p); len(problems) > 0 {
			return nil, fmt.Errorf("%w: %s: %s", ErrInputs, k, strings.Join(problems, "; "))
		}
		vals[k] = v
	}
	return vals, nil
}

var placeholder = regexp.MustCompile(`\{\{([A-Za-z][A-Za-z0-9]*|fresh:(?:meta|input|cookie):[^}]{1,100}|!)(\|num)?\}\}`)

// openBraces is what a recorded "{{" is stored as, so text the site sent
// is never read as a placeholder.
const openBraces = "{{!}}"

// escapeBraces makes recorded text safe to put in a template.
func escapeBraces(s string) string { return strings.ReplaceAll(s, "{{", openBraces) }

// finite is a number as JSON writes it: a finite decimal.
var finite = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// IsFinite says s is a finite decimal number that fits a float64.
func IsFinite(s string) bool {
	if !finite.MatchString(s) {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
}

// expand fills a template's placeholders. how is url, form, json or raw:
// how a value is written where it goes.
func expand(tmpl string, vals map[string]any, fresh []browser.PageValue, how string) (string, error) {
	var missing error
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		sub := placeholder.FindStringSubmatch(m)
		name, num := sub[1], sub[2] != ""
		if name == "!" {
			return "{{"
		}
		var s string
		if rest, ok := strings.CutPrefix(name, "fresh:"); ok {
			kind, key, _ := strings.Cut(rest, ":")
			i := slices.IndexFunc(fresh, func(p browser.PageValue) bool { return p.Kind == kind && p.Name == key })
			if i < 0 {
				missing = fmt.Errorf("the page has no %s %q to send", kind, key)
				return m
			}
			s = fresh[i].Value
		} else {
			v, ok := vals[name]
			if !ok {
				missing = fmt.Errorf("no value for %s", name)
				return m
			}
			s = text(v)
			if num {
				// Written bare into a JSON body: only a number may go there.
				if !IsFinite(s) {
					missing = fmt.Errorf("%s must be a number", name)
					return m
				}
				return s
			}
		}
		switch how {
		case "url":
			return url.QueryEscape(s)
		case "form":
			return url.QueryEscape(s)
		case "json":
			raw, _ := json.Marshal(s)
			return string(raw[1 : len(raw)-1])
		}
		return s
	})
	return out, missing
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case []any:
		var parts []string
		for _, p := range x {
			parts = append(parts, text(p))
		}
		return strings.Join(parts, "\n")
	case nil:
		return ""
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func (r *Runner) wait() time.Duration {
	if r.StepWait > 0 {
		return r.StepWait
	}
	return 10 * time.Second
}

// step runs one step. got says data is the step's answer.
func (r *Runner) step(ctx context.Context, m *Manifest, s *Step, vals map[string]any, repairs *int, out *Outcome) (any, bool, string, error) {
	switch s.Action {
	case ActGoto:
		u, err := expand(s.URL, vals, nil, "url")
		if err != nil {
			return nil, false, "", err
		}
		mark := r.Page.Mark()
		if err := r.Page.Goto(ctx, u); err != nil {
			return nil, false, "", err
		}
		if s.Expect != nil {
			data, err := r.watch(ctx, s, mark)
			return data, err == nil, "", err
		}
		return nil, false, "", nil
	case ActFetch:
		data, note, err := r.fetch(ctx, m, s, vals, repairs, out)
		if err != nil && s.Mutating && wasSent(err) {
			return nil, false, "", fmt.Errorf("%w; the step changes data and the call may have reached the site, so it is not tried again", err)
		}
		if err != nil && len(s.Fallback) > 0 && !errors.Is(err, errShape) && !errors.Is(err, errNoRepair) {
			// The call needs page state the template does not carry (a
			// session the page sets up, a token): do it through the page.
			var data any
			got := false
			for i := range s.Fallback {
				fb := &s.Fallback[i]
				d, g, _, ferr := r.step(ctx, m, fb, vals, repairs, out)
				if ferr != nil {
					return nil, false, "", fmt.Errorf("%w; through the page: %w", err, ferr)
				}
				if g {
					data, got = d, true
				}
			}
			if !got {
				return nil, false, "", fmt.Errorf("%w; through the page the call was not made", err)
			}
			return data, true, "through the page: " + err.Error(), nil
		}
		return data, err == nil, note, err
	case ActExtract, ActQuery, ActWait, ActClick, ActHover, ActPress, ActFill, ActType, ActSelect:
		return r.ui(ctx, m, s, vals, repairs, out)
	}
	return nil, false, "", fmt.Errorf("unknown action %q", s.Action)
}

var (
	errShape    = errors.New("the answer changed shape")
	errNoRepair = errors.New("no repair")
)

// sent marks a failure after a step's request may have reached the site
// (an action done, a call sent): a step that changes data is not tried
// again, by a fallback or through the page, or it could act twice.
type sent struct{ error }

func (e sent) Unwrap() error { return e.error }

func wasSent(err error) bool {
	var x sent
	return errors.As(err, &x)
}

func (r *Runner) ui(ctx context.Context, m *Manifest, s *Step, vals map[string]any, repairs *int, out *Outcome) (any, bool, string, error) {
	value := ""
	var values []string
	var err error
	if s.Value != "" {
		if value, err = expand(s.Value, vals, nil, "raw"); err != nil {
			return nil, false, "", err
		}
	}
	for _, v := range s.Values {
		ev, err := expand(v, vals, nil, "raw")
		if err != nil {
			return nil, false, "", err
		}
		if strings.HasPrefix(v, "{{") {
			if list, ok := lookup(v, vals).([]any); ok {
				for _, x := range list {
					values = append(values, text(x))
				}
				continue
			}
		}
		values = append(values, ev)
	}
	do := func(sel string) (any, bool, error) {
		data, got, err := r.attempt(ctx, s, sel, value, values)
		if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			e := fmt.Errorf("no element matching %s answered within %s", sel, r.wait())
			if wasSent(err) {
				err = sent{e}
			} else {
				err = e
			}
		}
		return data, got, err
	}
	// found acts on an element found by something other than the recorded
	// selector. A step that only reads must still only read: if the
	// element it found sent a state-changing request, the step fails and
	// nothing is kept (the element is not the one recorded).
	found := func(sel string) (any, bool, error) {
		mark := r.Page.Mark()
		data, got, err := do(sel)
		if !s.Mutating {
			if c, ok := r.widened(s, mark); ok {
				return nil, false, fmt.Errorf("%w: the element found in place of the recorded one sent %s %s", errWidened, c.Method, pathOf(c.URL))
			}
		}
		return data, got, err
	}
	if s.Locator == nil {
		data, got, err := do("")
		return data, got, "", err
	}
	data, got, err := do(s.Locator.Selector)
	if err == nil || errors.Is(err, errShape) || ctx.Err() != nil || (s.Mutating && wasSent(err)) {
		return data, got, "", err
	}
	first := err
	tried := []string{s.Locator.Selector}
	for _, fb := range s.Locator.Fallbacks {
		if n, cerr := r.Page.Count(ctx, fb.Selector); cerr != nil || n == 0 {
			tried = append(tried, fb.Selector)
			continue
		}
		data, got, err = found(fb.Selector)
		if err == nil {
			return data, got, "found by fallback " + fb.Selector, nil
		}
		if errors.Is(err, errWidened) || (s.Mutating && wasSent(err)) {
			return nil, false, "", fmt.Errorf("%w; by fallback %s: %w", first, fb.Selector, err)
		}
		tried = append(tried, fb.Selector)
	}
	if s.Action == ActWait && s.Locator.Kind == "css" && s.Text == "" {
		return nil, false, "", first
	}
	// Ask for this one step to be repaired.
	fix, err := r.ask(ctx, m, s, Need{Kind: "locator", Problem: first.Error(), Selector: s.Locator.Selector, Tried: tried, Answer: locatorAnswer}, vals, repairs)
	if err != nil {
		return nil, false, "", fmt.Errorf("%w; %w", first, err)
	}
	// The repair's selector is not echoed: whoever reads the run's error
	// did not write it.
	if err := ValidSelector(fix.Selector); err != nil {
		return nil, false, "", fmt.Errorf("%w; the repair's selector: %w", first, err)
	}
	if n, err := r.Page.Count(ctx, fix.Selector); err != nil || n != 1 {
		return nil, false, "", fmt.Errorf("%w; the repair's selector does not match exactly one element", first)
	}
	if role := recordedRole(s.Locator); role != "" {
		if el, err := r.Page.Describe(ctx, fix.Selector); err != nil || !strings.EqualFold(el.Role, role) {
			return nil, false, "", fmt.Errorf("%w; the repair's selector does not find a %s, the role the step was recorded on", first, role)
		}
	}
	data, got, err = found(fix.Selector)
	if err != nil {
		if errors.Is(err, errWidened) {
			return nil, false, "", fmt.Errorf("%w; with the repair's selector: %w", first, err)
		}
		return nil, false, "", fmt.Errorf("%w; with the repair's selector the step failed", first)
	}
	old := s.Locator.Selector
	s.Locator.Was = append([]string{old}, s.Locator.Was...)
	if len(s.Locator.Was) > 5 {
		s.Locator.Was = s.Locator.Was[:5]
	}
	s.Locator.Selector, s.Locator.Kind = fix.Selector, "repaired"
	note := fmt.Sprintf("repaired: %s -> %s", old, fix.Selector)
	out.Repairs = append(out.Repairs, s.ID+" "+note)
	return data, got, note, nil
}

// errWidened is an element found by a fallback or a repair that sent a
// state-changing request on a step that only reads.
var errWidened = errors.New("this step only reads, and it changed data")

// widened is the first state-changing request the page sent after mark
// that is not the call the step expects.
func (r *Runner) widened(s *Step, mark int64) (browser.Request, bool) {
	page := siteOf(r.Page.URL())
	for _, c := range r.Page.Sent(mark) {
		// Beacons, images and scripts report or load; a page's
		// documents, forms and calls to its own site act.
		switch strings.ToLower(c.Type) {
		case "ping", "image", "stylesheet", "script", "font", "media", "manifest", "cspviolationreport", "preflight", "texttrack":
			continue
		}
		if page != "" && siteOf(c.URL) != page {
			continue
		}
		if s.Expect != nil && strings.EqualFold(c.Method, s.Expect.Method) && stripQuery(c.URL) == s.Expect.URL {
			continue
		}
		if Changes(c) {
			return c, true
		}
	}
	return browser.Request{}, false
}

// siteOf is a URL's host without its first labels: shop.example.com and
// api.example.com are one site.
func siteOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	labels := strings.Split(strings.ToLower(u.Hostname()), ".")
	if len(labels) > 2 {
		labels = labels[len(labels)-2:]
	}
	return strings.Join(labels, ".")
}

// Changes says a request may change data: any method but GET, HEAD and
// OPTIONS, except a GraphQL query (not a mutation) sent by POST.
func Changes(c browser.Request) bool {
	switch strings.ToUpper(c.Method) {
	case "GET", "HEAD", "OPTIONS", "":
		return false
	case "POST":
		var q struct {
			Query string `json:"query"`
		}
		if json.Unmarshal([]byte(c.PostData), &q) == nil && q.Query != "" {
			op := strings.TrimSpace(q.Query)
			return !strings.HasPrefix(op, "{") && !strings.HasPrefix(op, "query")
		}
	}
	return true
}

// recordedRole is the role of the element a step was recorded on.
func recordedRole(l *Locator) string {
	if l.Role != "" {
		return l.Role
	}
	for _, sel := range append([]string{l.Selector}, l.Was...) {
		if rest, ok := strings.CutPrefix(sel, "role="); ok {
			role, _, _ := strings.Cut(rest, "[")
			return strings.TrimSpace(role)
		}
	}
	return ""
}

func lookup(tmpl string, vals map[string]any) any {
	name := strings.TrimSuffix(strings.TrimPrefix(tmpl, "{{"), "}}")
	return vals[name]
}

func queryCount(q any) (int, bool) {
	switch x := q.(type) {
	case browser.QueryResult:
		return x.Count, true
	case map[string]any:
		n, ok := x["count"].(float64)
		return int(n), ok
	}
	return -1, false
}

// ask pauses at a step for a repair.
func (r *Runner) ask(ctx context.Context, m *Manifest, s *Step, n Need, vals map[string]any, repairs *int) (Fix, error) {
	if r.Repair == nil {
		return Fix{}, fmt.Errorf("%w: the run was started without repairs", errNoRepair)
	}
	if s.Mutating && !r.Hold {
		return Fix{}, fmt.Errorf("%w: this step changes data on the site, so it is repaired only in a session that holds state-changing requests for approval (safeActions mode hold)", errNoRepair)
	}
	if *repairs >= maxRepairs {
		return Fix{}, fmt.Errorf("%w: the run already made %d repairs", errNoRepair, maxRepairs)
	}
	*repairs++
	n.Function, n.Version, n.Step, n.Action, n.Intent = m.Name, m.Version, s.ID, s.Action, s.Intent
	// What the repair gets is stored and sent to a program: the run's
	// inputs (filled into fields, put in the address) are left out.
	n.URL = hideInputs(redact.URL(r.Page.URL()), vals)
	if n.Kind == "locator" {
		snap, _ := r.Page.Snapshot(ctx)
		n.Snapshot = hideInputs(snap, vals)
	}
	fix, err := r.Repair.Repair(ctx, n)
	if err != nil {
		return Fix{}, fmt.Errorf("%w: %w", errNoRepair, err)
	}
	if fix.Abort {
		return Fix{}, fmt.Errorf("%w: the repair was declined", errNoRepair)
	}
	return fix, nil
}

var cssClass = regexp.MustCompile(`(^|[\s>+,)\]a-zA-Z0-9*~])\.[_a-zA-Z-]`)
var quoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)

// The kinds of selector a repair may answer, with quoted text replaced by
// "": a role with a name, text, a label, or one element by its
// attributes; each may end in ">> nth=N".
var (
	nthSuffix  = regexp.MustCompile(`\s*>>\s*nth=[0-9]{1,3}$`)
	repairRole = regexp.MustCompile(`^role=[a-z]+(\[[a-z-]+(=("")|=(true|false))?( [is])?\])+$`)
	repairText = regexp.MustCompile(`^(text|label)=""( [is])?$`)
	repairAttr = regexp.MustCompile(`^([a-z][a-z0-9-]*)?(\[[a-zA-Z_][-a-zA-Z0-9_:.]*([~|^$*]?=("")|[~|^$*]?=[A-Za-z0-9_-]+)?( [is])?\])+$`)
)

// ValidSelector checks a repair's selector: one selector of a durable kind
// (role= with a name, text=, label=, or an element by its attributes), at
// most 500 characters, that uses no CSS class names and no generated ids.
func ValidSelector(sel string) error {
	sel = strings.TrimSpace(sel)
	switch {
	case sel == "":
		return errors.New("it is empty")
	case len(sel) > 500:
		return errors.New("it is over 500 characters")
	case strings.HasPrefix(sel, "xpath=") || strings.HasPrefix(sel, "//"):
		return errors.New("use role=, text= or an attribute selector, not XPath")
	}
	bare := quoted.ReplaceAllString(sel, `""`)
	if cssClass.MatchString(bare) {
		return errors.New("it uses a CSS class name; use role=, text= or an attribute")
	}
	if GeneratedSelector(sel) {
		return errors.New("it uses an id that looks generated")
	}
	one := nthSuffix.ReplaceAllString(bare, "")
	switch {
	case repairRole.MatchString(one):
		if !strings.Contains(one, `[name=""`) {
			return errors.New("a role= selector must name the element: role=button[name=\"Save\"]")
		}
	case repairText.MatchString(one), repairAttr.MatchString(one):
	default:
		return errors.New("use one selector: role= with a name, text=, label=, or an element by its attributes such as input[placeholder=\"Search\"]")
	}
	return nil
}

// fetch makes a protocol step's call from inside the page.
func (r *Runner) fetch(ctx context.Context, m *Manifest, s *Step, vals map[string]any, repairs *int, out *Outcome) (any, string, error) {
	req := s.Request
	if req == nil {
		return nil, "", errors.New("the step has no request")
	}
	var fresh []browser.PageValue
	if strings.Contains(req.URL+req.Body+fmt.Sprint(req.Headers), "{{fresh:") {
		var err error
		if fresh, err = r.Page.PageValues(ctx); err != nil {
			return nil, "", fmt.Errorf("reading the page's tokens: %w", err)
		}
	}
	u, err := expand(req.URL, vals, fresh, "url")
	if err != nil {
		return nil, "", err
	}
	how := map[string]string{"json": "json", "form": "form"}[req.BodyKind]
	if how == "" {
		how = "raw"
	}
	body, err := expand(req.Body, vals, fresh, how)
	if err != nil {
		return nil, "", err
	}
	headers := map[string]string{}
	for k, v := range req.Headers {
		if headers[k], err = expand(v, vals, fresh, "raw"); err != nil {
			return nil, "", err
		}
	}
	status, raw, err := r.Page.Fetch(ctx, req.Method, u, headers, body)
	if err != nil {
		return nil, "", sent{err}
	}
	if status >= 400 && status < 500 {
		// Refused: nothing was done, so the page may try it.
		return nil, "", fmt.Errorf("the call answered %d", status)
	}
	if status < 200 || status >= 300 {
		return nil, "", sent{fmt.Errorf("the call answered %d", status)}
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, "", sent{errors.New("the call's answer is not JSON")}
	}
	return r.shape(ctx, m, s, data, vals, repairs, out)
}

// watch waits for the call a step's action makes and reads its answer.
func (r *Runner) watch(ctx context.Context, s *Step, mark int64) (any, error) {
	deadline := time.Now().Add(r.wait())
	for {
		for _, c := range r.Page.Calls(mark) {
			if !strings.EqualFold(c.Method, s.Expect.Method) || stripQuery(c.URL) != s.Expect.URL {
				continue
			}
			if c.Status < 200 || c.Status >= 300 {
				return nil, fmt.Errorf("the call %s %s answered %d", c.Method, pathOf(c.URL), c.Status)
			}
			raw, err := r.Page.Body(ctx, c)
			if err != nil {
				return nil, fmt.Errorf("reading the call's answer: %w", err)
			}
			var data any
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, errors.New("the call's answer is not JSON")
			}
			return data, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the page did not make the call %s %s", s.Expect.Method, pathOf(s.Expect.URL))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// shape checks an answer against the step's expected shape, asking for a
// field map when it changed.
func (r *Runner) shape(ctx context.Context, m *Manifest, s *Step, data any, vals map[string]any, repairs *int, out *Outcome) (any, string, error) {
	if s.Expect == nil || s.Expect.Schema == nil {
		return data, "", nil
	}
	data = ApplyMap(data, s.Map)
	problems := Check(data, s.Expect.Schema)
	if len(problems) == 0 {
		return data, "", nil
	}
	fix, err := r.ask(ctx, m, s, Need{Kind: "shape", Problem: strings.Join(problems, "; "), Expected: Paths(s.Expect.Schema), Got: Paths(Infer(data)), Answer: shapeAnswer}, vals, repairs)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s; %w", errShape, strings.Join(problems, "; "), err)
	}
	if len(fix.Map) == 0 || len(fix.Map) > 50 {
		return nil, "", fmt.Errorf("%w: the repair gave no field map", errShape)
	}
	expected, got := Paths(s.Expect.Schema), Paths(Infer(data))
	for k, v := range fix.Map {
		if !slices.Contains(expected, k) || !ValidPath(v) || !slices.Contains(got, v) {
			return nil, "", fmt.Errorf("%w: the repair's map %q: %q is not a field of the answer's expected and new shapes", errShape, k, v)
		}
	}
	fixed := ApplyMap(data, fix.Map)
	if problems := Check(fixed, s.Expect.Schema); len(problems) > 0 {
		return nil, "", fmt.Errorf("%w: with the repair's map: %s", errShape, strings.Join(problems, "; "))
	}
	if s.Map == nil {
		s.Map = map[string]string{}
	}
	maps.Copy(s.Map, fix.Map)
	note := "repaired: fields " + mapText(fix.Map)
	out.Repairs = append(out.Repairs, s.ID+" "+note)
	return fixed, note, nil
}

func mapText(m map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, k+" <- "+m[k])
	}
	return strings.Join(parts, ", ")
}

// attempt runs a step's action once on a selector ("" for none).
func (r *Runner) attempt(ctx context.Context, s *Step, sel, value string, values []string) (any, bool, error) {
	sctx, cancel := context.WithTimeout(ctx, r.wait())
	defer cancel()
	mark := r.Page.Mark()
	var data any
	got := false
	switch s.Action {
	case ActExtract:
		t, err := r.Page.Extract(sctx, sel, s.Format, s.Scope)
		if err != nil {
			return nil, false, err
		}
		data, got = t, true
	case ActQuery:
		q, err := r.Page.Query(sctx, sel, s.Attrs, s.Limit)
		if err != nil {
			return nil, false, err
		}
		if n, _ := queryCount(q); n == 0 {
			return nil, false, errors.New("no element matches")
		}
		data, got = q, true
	case ActWait:
		if err := r.Page.Wait(sctx, sel, s.Text); err != nil {
			return nil, false, err
		}
	default:
		if err := r.Page.Act(sctx, *s, sel, value, values); err != nil {
			// Unless no element was found, the action may have been done
			// (a dialog blocked the click, its navigation timed out): a
			// step that changes data is not done again.
			var none *browser.NoMatchError
			if s.Mutating && !errors.As(err, &none) {
				return nil, false, sent{err}
			}
			return nil, false, err
		}
	}
	if s.Expect != nil {
		d, err := r.watch(ctx, s, mark)
		if err != nil {
			return nil, false, sent{err}
		}
		data, got = d, true
	}
	return data, got, nil
}

// hideInputs replaces a run's input values in text with their names.
func hideInputs(text string, vals map[string]any) string {
	type pair struct{ name, value string }
	var ps []pair
	for k, v := range vals {
		var vs []string
		switch x := v.(type) {
		case nil:
		case string:
			vs = []string{x}
		case []any:
			for _, e := range x {
				vs = append(vs, fmt.Sprint(e))
			}
		case []string:
			vs = x
		default:
			vs = []string{fmt.Sprint(x)}
		}
		for _, s := range vs {
			if len(s) >= 3 {
				ps = append(ps, pair{k, s}, pair{k, url.QueryEscape(s)}, pair{k, url.PathEscape(s)})
			}
		}
	}
	// Longest first, so a value inside another is not left in part.
	slices.SortFunc(ps, func(a, b pair) int { return len(b.value) - len(a.value) })
	for _, p := range ps {
		text = strings.ReplaceAll(text, p.value, "[input "+p.name+"]")
	}
	return text
}
