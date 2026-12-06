// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/redact"
	"github.com/afterfault/openbase/internal/store"
)

// masked is how a stored step shows a value it does not keep.
var masked = regexp.MustCompile(`^\[\d+ chars\]$`)

// Limits on what a compiled function holds.
const (
	MaxParams = 16
	MaxSteps  = 200
)

// NameRe is the form of a compiled function's name.
var NameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

var paramRe = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,39}$`)

// recorded is a run step as compiling reads it.
type recorded struct {
	seq     int
	tool    string
	in      map[string]any
	capture *Capture
}

// Tools whose steps only read or manage the session: nothing to repeat.
var passive = map[string]bool{"snapshot": true, "screenshot": true, "scroll": true, "session_create": true, "session_release": true,
	"session_info": true, "session_extend": true, "session_use": true, "sessions_list": true, "network_requests": true,
	"console_logs": true, "tabs": true, "handle_dialog": true, "downloads": true, "run_info": true, "explain_slow": true,
	"perf_trace": true, "crash_reports": true, "control_state": true, "contexts_list": true, "list_pending_actions": true,
	"compile_run": true, "run_function": true, "repair_step": true}

// Compile turns a recorded run into a compiled function's first version.
// name may be empty: one is made from the run's task. Warnings list the
// steps left out.
func Compile(run store.Run, steps []store.Step, name string) (Manifest, []string, error) {
	var warn []string
	var recs []recorded
	for _, st := range steps {
		if st.Kind != "tool" || st.Error != "" {
			continue
		}
		r := recorded{seq: st.Seq, tool: st.Name}
		_ = json.Unmarshal(st.Input, &r.in)
		var out struct {
			Capture *Capture `json:"capture"`
		}
		_ = json.Unmarshal(st.Output, &out)
		r.capture = out.Capture
		recs = append(recs, r)
	}
	if name == "" {
		name = nameFrom(run.Task, run.ID)
	}
	if err := CheckName(name); err != nil {
		return Manifest{}, nil, err
	}
	c := &compiler{params: map[string]string{}, inputs: &Schema{Type: "object", Properties: map[string]*Schema{}}}
	for _, r := range recs {
		if err := c.step(r, &warn); err != nil {
			return Manifest{}, warn, err
		}
	}
	if c.origin == "" {
		return Manifest{}, warn, errors.New("the run opened no page: start it with navigate")
	}
	if len(c.steps) == 0 {
		return Manifest{}, warn, errors.New("the run has no steps to repeat")
	}
	if len(c.steps) > MaxSteps {
		return Manifest{}, warn, fmt.Errorf("the run has %d steps to repeat, more than %d", len(c.steps), MaxSteps)
	}
	if len(c.inputs.Properties) > MaxParams {
		return Manifest{}, warn, fmt.Errorf("the run has %d inputs, more than %d", len(c.inputs.Properties), MaxParams)
	}
	c.protocol()
	m := Manifest{Format: Format, Name: name, Version: 1, Origin: c.origin, SourceRun: run.ID, Task: run.Task, Inputs: c.inputs, Steps: c.steps}
	m.Output = c.output()
	for i := range m.Steps {
		m.Steps[i].ID = "s" + strconv.Itoa(i+1)
		for j := range m.Steps[i].Fallback {
			m.Steps[i].Fallback[j].ID = m.Steps[i].ID + "f" + strconv.Itoa(j+1)
		}
	}
	return m, warn, nil
}

// Hash is the SHA-256 of a manifest's JSON encoding.
func Hash(m Manifest) (json.RawMessage, string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, "", fmt.Errorf("the function cannot be stored: %w", err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

// CheckName checks a compiled function's name. A name never looks like a
// function's id (cfn_...), which lookups take in its place.
func CheckName(name string) error {
	if !NameRe.MatchString(name) {
		return fmt.Errorf("name %q: use 1 to 40 lowercase letters, digits, - and _, starting with a letter", name)
	}
	if strings.HasPrefix(name, "cfn_") {
		return fmt.Errorf("name %q: names cannot start with cfn_, which function ids use", name)
	}
	return nil
}

// secretWords are words in a query parameter's name that say its value is
// a credential or a one-time value: it never becomes a default.
var secretWords = map[string]bool{"token": true, "secret": true, "password": true, "passwd": true, "pass": true, "pwd": true, "sig": true,
	"signature": true, "session": true, "sid": true, "otp": true, "nonce": true, "auth": true, "code": true, "state": true, "key": true,
	"apikey": true, "jwt": true, "ticket": true, "hash": true, "hmac": true, "credential": true, "credentials": true}

var wordSplit = regexp.MustCompile(`[A-Z]?[a-z0-9]+|[A-Z]+`)

// SecretQuery says a query parameter's value must be given on every run.
func SecretQuery(name, value string) bool {
	if redact.Field.MatchString(name) || strings.Contains(value, redact.Mask) {
		return true
	}
	for _, w := range wordSplit.FindAllString(name, -1) {
		if secretWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

func nameFrom(task, id string) string {
	var sb strings.Builder
	dash := false
	for _, r := range strings.ToLower(task) {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			if sb.Len() == 0 && !unicode.IsLetter(r) {
				continue
			}
			sb.WriteRune(r)
			dash = false
		case sb.Len() > 0 && !dash:
			sb.WriteByte('-')
			dash = true
		}
		if sb.Len() >= 40 {
			break
		}
	}
	n := strings.Trim(sb.String(), "-")
	if strings.HasPrefix(task, "MCP session") || n == "" {
		n = "run-" + strings.ToLower(strings.ReplaceAll(id, "-", ""))
		if len(n) > 16 {
			n = n[:16]
		}
	}
	if len(n) > 40 {
		n = strings.TrimRight(n[:40], "-")
	}
	return n
}

type compiler struct {
	origin string
	steps  []Step
	// params maps a typed value's id (t1) to its input's name.
	params map[string]string
	inputs *Schema
	// calls holds, per compiled step, the calls its recorded step made;
	// navs the steps that loaded a new document.
	calls map[int][]Call
	navs  map[int]bool
}

func (c *compiler) step(r recorded, warn *[]string) error {
	str := func(k string) string { s, _ := r.in[k].(string); return s }
	targets := func() []Target {
		if r.capture == nil {
			return nil
		}
		return r.capture.Targets
	}()
	add := func(s Step) {
		s.Source = r.seq
		if r.capture != nil {
			if c.calls == nil {
				c.calls = map[int][]Call{}
			}
			if len(r.capture.Calls) > 0 {
				c.calls[len(c.steps)] = r.capture.Calls
			}
			if r.capture.Nav && s.Action != ActGoto {
				if c.navs == nil {
					c.navs = map[int]bool{}
				}
				c.navs[len(c.steps)] = true
			}
			if m := r.capture.NavMethod; m != "" && m != "GET" && m != "HEAD" {
				s.Mutating = true
			}
		}
		c.steps = append(c.steps, s)
	}
	switch r.tool {
	case "navigate":
		u := str("url")
		switch u {
		case "reload", "back", "forward":
			prev := c.lastGoto()
			if prev == "" || u != "reload" {
				*warn = append(*warn, fmt.Sprintf("step %d: navigate %s is not compiled", r.seq, u))
				return nil
			}
			add(Step{Action: ActGoto, Mode: ModeUI, URL: prev, Intent: "reload the page"})
			return nil
		}
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			*warn = append(*warn, fmt.Sprintf("step %d: %q is not an http(s) URL", r.seq, u))
			return nil
		}
		if c.origin == "" {
			c.origin = p.Scheme + "://" + p.Host
		}
		add(Step{Action: ActGoto, Mode: ModeUI, URL: c.gotoTemplate(p), Intent: "open " + p.Host + p.Path})
	case "click", "hover", "press":
		s := Step{Action: r.tool, Mode: ModeUI}
		if r.tool == "press" {
			s.Key = str("key")
			if str("ref") == "" && str("selector") == "" {
				s.Intent = "press " + s.Key
				add(s)
				return nil
			}
		}
		loc, intent, err := locate(r, targets, 0, warn)
		if err != nil {
			return err
		}
		s.Locator = loc
		s.Intent = r.tool + " " + intent
		if s.Key != "" {
			s.Intent = "press " + s.Key + " on " + intent
		}
		add(s)
	case "type", "fill", "select_option":
		type entry struct{ ref, sel, value string }
		var es []entry
		switch r.tool {
		case "type":
			es = []entry{{str("ref"), str("selector"), ""}}
		case "select_option":
			es = []entry{{str("ref"), str("selector"), ""}}
		default:
			if fs, ok := r.in["fields"].([]any); ok && len(fs) > 0 {
				for _, f := range fs {
					m, _ := f.(map[string]any)
					ref, _ := m["ref"].(string)
					sel, _ := m["selector"].(string)
					es = append(es, entry{ref, sel, ""})
				}
			} else {
				es = []entry{{str("ref"), str("selector"), ""}}
			}
		}
		for i := range es {
			loc, intent, err := locate(r, targets, i, warn)
			if err != nil {
				return err
			}
			var tg *Target
			if i < len(targets) {
				tg = &targets[i]
			}
			s := Step{Action: map[string]string{"type": ActType, "fill": ActFill, "select_option": ActSelect}[r.tool], Mode: ModeUI, Locator: loc}
			param := ""
			if tg != nil && tg.Typed != "" {
				param = c.param(*tg, r)
			}
			switch {
			case param != "" && s.Action == ActSelect:
				s.Values = []string{"{{" + param + "}}"}
			case param != "":
				s.Value = "{{" + param + "}}"
			default:
				return fmt.Errorf("step %d: the value typed was not recorded (the run was recorded under the strict privacy level or before recording for compile existed)", r.seq)
			}
			if r.tool == "type" {
				s.Submit, _ = r.in["submit"].(bool)
			}
			verb := map[string]string{ActType: "type", ActFill: "fill", ActSelect: "choose"}[s.Action]
			s.Intent = verb + " " + firstNonEmpty(param, "a value") + " into " + intent
			add(s)
		}
	case "extract":
		st := Step{Action: ActExtract, Mode: ModeUI, Format: str("format"), Scope: str("mode")}
		if str("ref") != "" || str("selector") != "" {
			loc, intent, err := locate(r, targets, 0, warn)
			if err != nil {
				return err
			}
			st.Locator, st.Intent = loc, "read "+intent
		} else {
			st.Intent = "read the page's content"
		}
		add(st)
	case "query":
		sel := str("selector")
		if GeneratedSelector(sel) {
			*warn = append(*warn, fmt.Sprintf("step %d: query %q uses a generated class name and is left out", r.seq, sel))
			return nil
		}
		s := Step{Action: ActQuery, Mode: ModeUI, Locator: &Locator{Kind: "css", Selector: sel}, Intent: "list the elements matching " + sel}
		if attrs, ok := r.in["attrs"].([]any); ok {
			for _, a := range attrs {
				if a, ok := a.(string); ok {
					s.Attrs = append(s.Attrs, a)
				}
			}
		}
		if l, ok := r.in["limit"].(float64); ok {
			s.Limit = int(l)
		}
		add(s)
	case "wait_for":
		s := Step{Action: ActWait, Mode: ModeUI}
		switch {
		case str("selector") != "" && !GeneratedSelector(str("selector")):
			s.Locator = &Locator{Kind: "css", Selector: str("selector")}
			s.Intent = "wait for " + str("selector")
		case masked.MatchString(str("text")):
			// The text waited for is not stored: the runner waits for the
			// page to settle after each step instead.
			*warn = append(*warn, fmt.Sprintf("step %d: wait_for text is not stored, so the step is left out", r.seq))
			return nil
		case str("text") != "":
			s.Text = str("text")
			s.Intent = "wait for the text " + strconv.Quote(s.Text)
		default:
			return nil // waits for time or network: the runner settles after each step anyway
		}
		add(s)
	default:
		if !passive[r.tool] {
			*warn = append(*warn, fmt.Sprintf("step %d: %s is not compiled", r.seq, r.tool))
		}
	}
	return nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func (c *compiler) lastGoto() string {
	for i := len(c.steps) - 1; i >= 0; i-- {
		if c.steps[i].Action == ActGoto {
			return c.steps[i].URL
		}
	}
	return ""
}

// tracking query parameters are kept as they were, not made inputs.
var tracking = regexp.MustCompile(`(?i)^(utm_.*|fbclid|gclid|msclkid|ref|ref_|_ga|mc_.*|yclid|igshid)$`)

// gotoTemplate makes a URL's query parameters optional inputs, defaulting
// to the values the run used.
func (c *compiler) gotoTemplate(p *url.URL) string {
	if p.RawQuery == "" {
		return p.String()
	}
	parts := strings.Split(p.RawQuery, "&")
	for i, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		name, _ := url.QueryUnescape(k)
		val, err := url.QueryUnescape(strings.ReplaceAll(v, "+", " "))
		secret := ok && SecretQuery(name, val)
		if secret && len(c.inputs.Properties) >= MaxParams {
			parts[i] = escapeBraces(k) + "=" + url.QueryEscape(redact.Mask)
			continue
		}
		if !ok || err != nil || (!secret && (tracking.MatchString(name) || len(val) > 200)) || len(c.inputs.Properties) >= MaxParams {
			parts[i] = escapeBraces(part)
			continue
		}
		param := c.newParam(name)
		s := &Schema{Type: "string", Default: val, Description: "query parameter " + name}
		switch {
		case secret:
			// A credential or a one-time value: never a default, given on
			// every run.
			s = &Schema{Type: "string", Description: "query parameter " + name}
			c.inputs.Required = append(c.inputs.Required, param)
		case isNumber(val):
			f, _ := strconv.ParseFloat(val, 64)
			s = &Schema{Type: "number", Default: f, Description: "query parameter " + name}
		}
		c.inputs.Properties[param] = s
		parts[i] = escapeBraces(k) + "={{" + param + "}}"
	}
	q := p.RawQuery
	p.RawQuery = strings.Join(parts, "&")
	out := p.String()
	p.RawQuery = q
	return out
}

// param is the input a typed value becomes, named after its field.
func (c *compiler) param(t Target, r recorded) string {
	if p, ok := c.params[t.Typed]; ok {
		return p
	}
	base := firstNonEmpty(t.Label, t.Placeholder, t.Name, t.NameAttr, t.ID, "value")
	if t.Role == "combobox" || t.Role == "listbox" {
		base = firstNonEmpty(t.Label, t.Name, t.NameAttr, t.ID, "choice")
	}
	p := c.newParam(base)
	s := &Schema{Type: "string"}
	switch t.Kind {
	case "number":
		s = &Schema{Type: "number"}
	case "email":
		s.Format = "email"
	case "date":
		s.Format = "date"
	case "url":
		s.Format = "uri"
	case "secret":
		s.Format = "password"
	}
	if r.tool == "select_option" {
		// The values chosen are not stored, only how many there were.
		if vs, ok := r.in["values"].([]any); ok && len(vs) > 1 {
			s = &Schema{Type: "array", Items: &Schema{Type: "string"}}
		} else {
			s = &Schema{Type: "string"}
		}
	}
	s.Description = clipText(firstNonEmpty(t.Label, t.Name, t.Placeholder, t.NameAttr), 100)
	c.inputs.Properties[p] = s
	if s.Default == nil {
		c.inputs.Required = append(c.inputs.Required, p)
	}
	c.params[t.Typed] = p
	return p
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// newParam makes a camelCase input name from a label, unique in the
// function.
func (c *compiler) newParam(label string) string {
	var words []string
	var cur strings.Builder
	for _, r := range label {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			cur.WriteRune(r)
			continue
		}
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		words = append(words, cur.String())
	}
	var sb strings.Builder
	for _, w := range words {
		if sb.Len() == 0 {
			if !unicode.IsLetter(rune(w[0])) {
				continue
			}
			sb.WriteString(strings.ToLower(w[:1]) + w[1:])
		} else {
			sb.WriteString(strings.ToUpper(w[:1]) + strings.ToLower(w[1:]))
		}
		if sb.Len() >= 30 {
			break
		}
	}
	base := sb.String()
	if len(base) > 30 {
		base = base[:30]
	}
	if !paramRe.MatchString(base) {
		base = "value"
	}
	p := base
	for i := 2; ; i++ {
		if _, taken := c.inputs.Properties[p]; !taken && !slices.Contains(c.inputs.Required, p) {
			return p
		}
		p = base + strconv.Itoa(i)
	}
}

// locate builds the locator for a recorded step's i-th element.
func locate(r recorded, targets []Target, i int, warn *[]string) (*Locator, string, error) {
	if i < len(targets) {
		t := targets[i]
		var picked []Locator
		for _, cand := range t.Candidates {
			switch {
			case GeneratedSelector(cand.Selector), cand.Kind == "given" && strings.Contains(cand.Selector, "nth="):
				continue
			case cand.Index < 0:
				continue
			case cand.Count == 1:
				picked = append(picked, Locator{Kind: cand.Kind, Selector: cand.Selector})
			case cand.Count > 1 && cand.Count <= 20 && cand.Kind != "given":
				// Several matches: the one the run used, by position.
				picked = append(picked, Locator{Kind: cand.Kind, Selector: cand.Selector + " >> nth=" + strconv.Itoa(cand.Index)})
			}
		}
		// Unique locators first, then positional ones, in priority order.
		slices.SortStableFunc(picked, func(a, b Locator) int {
			return boolInt(strings.Contains(a.Selector, " >> nth=")) - boolInt(strings.Contains(b.Selector, " >> nth="))
		})
		if len(picked) > 0 {
			loc := picked[0]
			if len(picked) > 1 {
				loc.Fallbacks = picked[1:min(len(picked), 4)]
			}
			loc.Role = t.Role
			return &loc, describe(t.Element), nil
		}
		// None of the selectors found the element when it was described
		// (the page was re-rendering it): its role and name still say
		// what it is. If they find nothing when the function runs, the
		// step pauses for a repair.
		for _, cand := range browser.ElementCandidates(t.Element) {
			if cand.Kind == "role" || cand.Kind == "label" {
				*warn = append(*warn, fmt.Sprintf("step %d: the %s could not be checked on the page when it was recorded; it is found by %s", r.seq, describe(t.Element), cand.Selector))
				return &Locator{Kind: cand.Kind, Selector: cand.Selector, Role: t.Role}, describe(t.Element), nil
			}
		}
	}
	// No capture: a selector the agent gave may still be durable.
	sel, _ := r.in["selector"].(string)
	if fs, ok := r.in["fields"].([]any); ok && i < len(fs) {
		m, _ := fs[i].(map[string]any)
		sel, _ = m["selector"].(string)
	}
	if sel != "" && !GeneratedSelector(sel) {
		return &Locator{Kind: "given", Selector: sel}, sel, nil
	}
	return nil, "", fmt.Errorf("step %d (%s): the element it acted on was not recorded in a form that can be found again; record the run again with this version of OpenBase, or act on elements by selector", r.seq, r.tool)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func describe(e browser.Element) string {
	role := firstNonEmpty(e.Role, e.Tag, "element")
	name := firstNonEmpty(e.Name, e.Label, e.Placeholder, e.Text)
	if name == "" {
		return role
	}
	return role + " " + strconv.Quote(clipText(name, 60))
}

var classRe = regexp.MustCompile(`\.(-?[_a-zA-Z][_a-zA-Z0-9-]*)`)

// GeneratedSelector reports whether a CSS selector names a class or id
// that looks machine-made (css-1x2y3z, sc-bdVaJa, _3xYz9), which changes
// from one build of a site to the next.
func GeneratedSelector(sel string) bool {
	if strings.HasPrefix(sel, "role=") || strings.HasPrefix(sel, "text=") || strings.HasPrefix(sel, "xpath=") {
		return false
	}
	for _, m := range classRe.FindAllStringSubmatch(sel, -1) {
		if GeneratedClass(m[1]) {
			return true
		}
	}
	for _, m := range idRe.FindAllStringSubmatch(sel, -1) {
		if browser.Generated(m[1]) {
			return true
		}
	}
	for _, m := range attrRe.FindAllStringSubmatch(sel, -1) {
		v := m[2][1 : len(m[2])-1]
		if u, err := strconv.Unquote(m[2]); err == nil {
			v = u
		}
		if browser.Generated(v) || GeneratedClass(v) && m[1] == "class" {
			return true
		}
	}
	return false
}

var (
	idRe   = regexp.MustCompile(`#([_a-zA-Z][_a-zA-Z0-9-]*)`)
	attrRe = regexp.MustCompile(`\[(id|data-testid|name|for|class)[~^*$|]?=("(?:[^"\\]|\\.)*"|'[^']*')`)
)

// GeneratedClass reports whether a class name looks machine-made.
func GeneratedClass(c string) bool {
	if browser.Generated(c) {
		return true
	}
	lower := strings.ToLower(c)
	for _, p := range []string{"css-", "sc-", "jsx-", "emotion-", "styled-", "makestyles-", "mui"} {
		rest := c[min(len(p), len(c)):]
		if strings.HasPrefix(lower, p) && (strings.ContainsAny(c, "0123456789") || (len(rest) >= 5 && rest != strings.ToLower(rest) && rest != strings.ToUpper(rest))) {
			return true
		}
	}
	if strings.HasPrefix(c, "_") && strings.ContainsAny(c, "0123456789") {
		return true // CSS modules
	}
	// Hash-like: mixed case and digits with no separator (e.g. bdVaJa1).
	digits, upper, lowerN := 0, 0, 0
	for _, r := range c {
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsUpper(r):
			upper++
		case unicode.IsLower(r):
			lowerN++
		}
	}
	if !strings.ContainsAny(c, "-_") && digits > 0 && upper > 0 && lowerN > 0 && len(c) <= 12 {
		return true
	}
	return strings.Contains(c, "__") && strings.ContainsAny(c[strings.LastIndex(c, "__"):], "0123456789") && len(c) > 20
}
