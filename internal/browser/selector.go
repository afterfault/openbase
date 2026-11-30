// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// selectorHelp lists the selector forms every selector argument accepts.
const selectorHelp = "selectors can be CSS (button.primary, #email, form input[name=q]) or Playwright-style: " +
	"button:has-text(\"Price\"), :text(\"Sign in\"), text=\"Sign in\", text=sign in, role=button[name=\"Save\"], " +
	"a:visible, .card >> text=Buy, li >> nth=2, xpath=//h1"

// selStep is one step of a compiled selector: the engine applies them in
// order to a list of candidate elements that starts as the document.
type selStep struct {
	Op string `json:"op"`
	// S is the CSS, text, pattern or XPath of the step.
	S      string            `json:"s,omitempty"`
	Flags  string            `json:"flags,omitempty"`
	Exact  bool              `json:"exact,omitempty"`
	N      int               `json:"n,omitempty"`
	Role   string            `json:"role,omitempty"`
	Name   *string           `json:"name,omitempty"`
	NameRe bool              `json:"nameRe,omitempty"`
	States map[string]string `json:"states,omitempty"`
	Hidden bool              `json:"hidden,omitempty"`
	// Alts are the alternatives of a selector list (a, b): each runs from
	// the current matches and the results are united in document order.
	Alts [][]selStep `json:"alts,omitempty"`
}

// selectorError is a selector neither CSS nor the Playwright forms accept.
func selectorError(sel, why string) error {
	return fmt.Errorf("invalid selector %s: %s; %s", jsString(sel), why, selectorHelp)
}

var enginePrefix = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9_-]*)\s*=`)

// extPseudos are the Playwright pseudo-classes CSS does not have.
var extPseudos = []string{":has-text(", ":text-is(", ":text-matches(", ":text(", ":visible"}

// compileSelector turns a selector into engine steps. It returns nil steps
// for plain CSS, which the page's own querySelector runs unchanged.
func compileSelector(sel string) ([]selStep, error) {
	s := strings.TrimSpace(sel)
	if s == "" {
		return nil, selectorError(sel, "it is empty")
	}
	parts, err := splitChain(s)
	if err != nil {
		return nil, selectorError(sel, err.Error())
	}
	if len(parts) == 1 && !extended(parts[0]) {
		return nil, nil
	}
	var steps []selStep
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, selectorError(sel, "a part between >> is empty")
		}
		got, err := compilePart(p, i == 0)
		if err != nil {
			return nil, selectorError(sel, err.Error())
		}
		if i > 0 && got[0].Op == "css" {
			got[0].Op = "within"
		}
		steps = append(steps, got...)
	}
	return steps, nil
}

// extended reports whether a single part uses syntax plain CSS lacks.
func extended(p string) bool {
	p = strings.TrimSpace(p)
	if enginePrefix.MatchString(p) || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "(//") || strings.HasPrefix(p, "..") {
		return true
	}
	if len(p) >= 2 && (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		return true
	}
	_, i := nextPseudo(p, 0)
	return i >= 0
}

// scanTop calls at for each byte of s outside quotes, brackets and
// parentheses, with i its index; at returns false to stop. It reports an
// unclosed quote or bracket.
func scanTop(s string, at func(i int) bool) error {
	depth := 0
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if q == 0 && c == ':' {
			if end := rawArgEnd(s, i); end >= 0 {
				if depth == 0 && !at(i) {
					return nil
				}
				i = end
				continue
			}
		}
		switch {
		case q != 0:
			switch c {
			case '\\':
				i++
			case q:
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case depth == 0:
			if !at(i) {
				return nil
			}
		}
	}
	if q != 0 {
		return fmt.Errorf("a quote is not closed")
	}
	if depth != 0 {
		return fmt.Errorf("a bracket or parenthesis is not closed")
	}
	return nil
}

// rawEngines take their body as written, up to the next >>, when it is not
// quoted: text=Don't have an account? has no structure to parse.
var rawEngines = map[string]bool{"text": true, "id": true, "data-testid": true, "data-test-id": true, "data-test": true,
	"placeholder": true, "alt": true, "title": true, "nth": true, "visible": true}

// splitChain splits a selector into its >> parts. An unquoted body of a
// raw engine ends at the next >>; other parts end at a >> outside quotes,
// brackets and parentheses.
func splitChain(s string) ([]string, error) {
	var parts []string
	for {
		rest := strings.TrimLeft(s, " \t\n")
		end := -1
		if m := enginePrefix.FindStringSubmatch(rest); m != nil && rawEngines[strings.ToLower(m[1])] && !startsQuoted(rest[len(m[0]):]) {
			end = strings.Index(rest, ">>")
		} else if err := scanTop(rest, func(i int) bool {
			if strings.HasPrefix(rest[i:], ">>") {
				end = i
				return false
			}
			return true
		}); err != nil {
			return nil, err
		}
		if end < 0 {
			return append(parts, rest), nil
		}
		parts = append(parts, rest[:end])
		s = rest[end+2:]
	}
}

func startsQuoted(s string) bool {
	s = strings.TrimLeft(s, " \t\n")
	return s != "" && (s[0] == '"' || s[0] == '\'')
}

// rawPseudos take an unquoted argument as written, up to its closing
// parenthesis: button:has-text(Don't).
var rawPseudos = []string{":has-text(", ":text-is(", ":text("}

// rawArgEnd returns the index of the ")" closing an unquoted argument of a
// raw pseudo-class that starts at i, or -1 when there is none there.
func rawArgEnd(s string, i int) int {
	for _, ps := range rawPseudos {
		if !strings.HasPrefix(s[i:], ps) {
			continue
		}
		j := i + len(ps)
		if startsQuoted(s[j:]) {
			return -1
		}
		depth := 1
		for k := j; k < len(s); k++ {
			switch s[k] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					return k
				}
			}
		}
		return -1
	}
	return -1
}

// splitTop splits s at sep outside quotes, brackets and parentheses.
func splitTop(s, sep string) ([]string, error) {
	var parts []string
	start := 0
	err := scanTop(s, func(i int) bool {
		if i >= start && strings.HasPrefix(s[i:], sep) {
			parts = append(parts, s[start:i])
			start = i + len(sep)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return append(parts, s[start:]), nil
}

// unquote strips matching quotes and their escapes; ok says it was quoted.
func unquote(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || (s[0] != '"' && s[0] != '\'') || s[len(s)-1] != s[0] {
		return s, false
	}
	var b strings.Builder
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String(), true
}

// textStep compiles a text engine body: "quoted" is an exact match,
// /pattern/flags a regular expression, anything else a case-insensitive
// substring.
func textStep(op, body string) (selStep, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return selStep{}, fmt.Errorf("text is empty")
	}
	if body[0] == '"' || body[0] == '\'' {
		v, ok := unquote(body)
		if !ok {
			return selStep{}, fmt.Errorf("a quote is not closed")
		}
		return selStep{Op: op, S: v, Exact: true}, nil
	}
	if re, flags, ok := regexBody(body); ok {
		return selStep{Op: op + "Re", S: re, Flags: flags}, nil
	}
	return selStep{Op: op, S: body}, nil
}

var regexLit = regexp.MustCompile(`^/(.*)/([dgimsuy]*)$`)

func regexBody(s string) (string, string, bool) {
	m := regexLit.FindStringSubmatch(s)
	if m == nil || m[1] == "" {
		return "", "", false
	}
	return m[1], cleanFlags(m[2]), true
}

// cleanFlags drops the g and y flags: the engine tests each element's text
// with one RegExp, and with them each test starts where the last match
// ended, so matches would be skipped.
func cleanFlags(f string) string {
	return strings.NewReplacer("g", "", "y", "").Replace(f)
}

// checkFlags refuses flags JavaScript's RegExp does not take.
func checkFlags(f string) error {
	for i, c := range f {
		if !strings.ContainsRune("dimsuv", c) || strings.ContainsRune(f[:i], c) {
			return fmt.Errorf("regular expression flags %q: use i, m, s, u, d or v, each once", f)
		}
	}
	return nil
}

func cssString(v string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(v) + "\""
}

// compilePart compiles one part of a >> chain.
func compilePart(p string, first bool) ([]selStep, error) {
	if m := enginePrefix.FindStringSubmatch(p); m != nil {
		body := strings.TrimSpace(p[len(m[0]):])
		switch strings.ToLower(m[1]) {
		case "css":
			return compileList(body)
		case "text":
			st, err := textStep("textEngine", body)
			return []selStep{st}, err
		case "xpath":
			return []selStep{{Op: "xpath", S: body}}, nil
		case "role":
			st, err := compileRole(body)
			return []selStep{st}, err
		case "nth":
			n, err := strconv.Atoi(body)
			if err != nil {
				return nil, fmt.Errorf("nth=%s is not a number (nth=0 is the first match, nth=-1 the last)", body)
			}
			if first {
				return nil, fmt.Errorf("nth= picks among earlier matches, so it goes after >> (li >> nth=0)")
			}
			return []selStep{{Op: "nth", N: n}}, nil
		case "visible":
			if body != "true" && body != "false" {
				return nil, fmt.Errorf("visible= takes true or false")
			}
			return []selStep{{Op: "visible", Exact: body == "true"}}, nil
		case "id", "data-testid", "data-test-id", "data-test", "placeholder", "alt", "title":
			v, _ := unquote(body)
			return compileCSS("[" + strings.ToLower(m[1]) + "=" + cssString(v) + "]")
		}
		return nil, fmt.Errorf("unknown selector engine %q", m[1]+"=")
	}
	if strings.HasPrefix(p, "//") || strings.HasPrefix(p, "(//") || strings.HasPrefix(p, "..") {
		return []selStep{{Op: "xpath", S: p}}, nil
	}
	if v, ok := unquote(p); ok {
		return []selStep{{Op: "textEngine", S: v, Exact: true}}, nil
	}
	return compileList(p)
}

// compileList compiles CSS that may be a selector list (a, b): with more
// than one alternative, each compiles on its own into an or step, so a
// pseudo-class or a combinator in one never applies to another.
func compileList(s string) ([]selStep, error) {
	alts, err := splitTop(s, ",")
	if err != nil {
		return nil, err
	}
	if len(alts) == 1 {
		return compileCSS(s)
	}
	or := selStep{Op: "or"}
	for _, a := range alts {
		a = strings.TrimSpace(a)
		if a == "" {
			return nil, fmt.Errorf("a selector in the list (a, b) is empty")
		}
		steps, err := compileCSS(a)
		if err != nil {
			return nil, err
		}
		or.Alts = append(or.Alts, steps)
	}
	return []selStep{or}, nil
}

// nextPseudo finds the next Playwright pseudo-class at or after from,
// outside quotes, brackets and parentheses.
func nextPseudo(s string, from int) (string, int) {
	found, at := "", -1
	_ = scanTop(s, func(i int) bool {
		if i < from || s[i] != ':' {
			return true
		}
		if strings.HasPrefix(s[i:], ":has(") {
			// :has() is CSS, unless its argument uses a Playwright form.
			if arg, _, err := parenArg(s, i+len(":has(")); err == nil {
				if _, j := nextPseudo(arg, 0); j >= 0 {
					found, at = ":has(", i
					return false
				}
			}
		}
		for _, ps := range extPseudos {
			if strings.HasPrefix(s[i:], ps) {
				if ps == ":visible" && i+len(ps) < len(s) && isIdent(s[i+len(ps)]) {
					continue
				}
				found, at = ps, i
				return false
			}
		}
		return true
	})
	return found, at
}

func isIdent(c byte) bool {
	return c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// endsOpen reports whether CSS ends where a compound selector must follow
// (after a combinator or a descendant space).
func endsOpen(s string) bool {
	if s == "" {
		return true
	}
	t := strings.TrimRight(s, " \t\n")
	if t == "" || len(t) < len(s) {
		return true
	}
	c := t[len(t)-1]
	return c == '>' || c == '+' || c == '~' || c == ','
}

// compileCSS compiles CSS that may carry Playwright pseudo-classes. The
// CSS around each one becomes a query (the first), a filter on the current
// matches (a compound such as .active) or a relative query (a combinator).
func compileCSS(s string) ([]selStep, error) {
	if err := scanTop(s, func(int) bool { return true }); err != nil {
		return nil, err
	}
	var steps []selStep
	pos, first := 0, true
	for {
		ps, i := nextPseudo(s, pos)
		end := i
		if i < 0 {
			end = len(s)
		}
		chunk := s[pos:end]
		if i >= 0 && endsOpen(chunk) {
			chunk += "*"
		}
		if first {
			if strings.TrimSpace(chunk) == "" {
				chunk = "*"
			}
			steps = append(steps, selStep{Op: "css", S: strings.TrimSpace(chunk)})
			first = false
		} else if strings.TrimSpace(chunk) != "" {
			steps = append(steps, continuation(chunk)...)
		}
		if i < 0 {
			return steps, nil
		}
		pos = i + len(ps)
		if ps == ":visible" {
			steps = append(steps, selStep{Op: "visible", Exact: true})
			continue
		}
		arg, next, err := parenArg(s, pos)
		if err != nil {
			return nil, err
		}
		pos = next
		name := strings.TrimSuffix(strings.TrimPrefix(ps, ":"), "(")
		switch name {
		case "has":
			sub, err := compileList(arg)
			if err != nil {
				return nil, err
			}
			steps = append(steps, selStep{Op: "has", Alts: [][]selStep{sub}})
		case "has-text", "text":
			v, _ := unquote(arg)
			if v == "" {
				return nil, fmt.Errorf(":%s() needs text", name)
			}
			op := map[string]string{"has-text": "hasText", "text": "text"}[name]
			steps = append(steps, selStep{Op: op, S: v})
		case "text-is":
			v, _ := unquote(arg)
			steps = append(steps, selStep{Op: "text", S: v, Exact: true})
		case "text-matches":
			args, err := splitTop(arg, ",")
			if err != nil {
				return nil, err
			}
			re, _ := unquote(args[0])
			flags := ""
			if len(args) > 1 {
				flags, _ = unquote(args[1])
			}
			flags = cleanFlags(strings.TrimSpace(flags))
			if err := checkFlags(flags); err != nil {
				return nil, err
			}
			steps = append(steps, selStep{Op: "textRe", S: re, Flags: flags})
		}
	}
}

// continuation compiles CSS that follows a pseudo-class: a compound filter,
// then possibly a combinator and more CSS.
func continuation(chunk string) []selStep {
	switch chunk[0] {
	case ' ', '>', '+', '~', '\t', '\n':
		return []selStep{{Op: "rel", S: chunk}}
	}
	cut := -1
	_ = scanTop(chunk, func(i int) bool {
		if c := chunk[i]; c == ' ' || c == '>' || c == '+' || c == '~' {
			cut = i
			return false
		}
		return true
	})
	if cut < 0 {
		return []selStep{{Op: "match", S: chunk}}
	}
	out := []selStep{{Op: "match", S: chunk[:cut]}}
	if strings.TrimSpace(chunk[cut:]) != "" {
		out = append(out, selStep{Op: "rel", S: chunk[cut:]})
	}
	return out
}

// parenArg reads a balanced (...) argument whose "(" is just before pos. An
// unquoted argument is read as written, so it may hold an apostrophe.
func parenArg(s string, pos int) (string, int, error) {
	if pos > 0 {
		if end := rawArgEnd(s, strings.LastIndexByte(s[:pos], ':')); end >= 0 {
			return strings.TrimSpace(s[pos:end]), end + 1, nil
		}
	}
	depth := 1
	var q byte
	for i := pos; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			switch c {
			case '\\':
				i++
			case q:
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[pos:i]), i + 1, nil
			}
		}
	}
	return "", 0, fmt.Errorf("a parenthesis is not closed")
}

var roleName = regexp.MustCompile(`^[a-zA-Z]+`)

var roleStates = map[string]bool{"checked": true, "disabled": true, "expanded": true, "pressed": true, "selected": true, "level": true}

// compileRole compiles role=button[name="Save"][exact][checked=true].
func compileRole(body string) (selStep, error) {
	role := roleName.FindString(body)
	if role == "" {
		return selStep{}, fmt.Errorf("role= needs a role name, like role=button[name=\"Save\"]")
	}
	st := selStep{Op: "role", Role: strings.ToLower(role)}
	rest := strings.TrimSpace(body[len(role):])
	for rest != "" {
		if rest[0] != '[' {
			return selStep{}, fmt.Errorf("unexpected %q after role=%s; attributes look like [name=\"Save\"]", rest, role)
		}
		attr, next, err := bracketArg(rest)
		if err != nil {
			return selStep{}, err
		}
		rest = strings.TrimSpace(rest[next:])
		key, val, hasVal := strings.Cut(attr, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		switch {
		case key == "name" && hasVal:
			if re, flags, ok := regexBody(val); ok {
				if err := checkFlags(flags); err != nil {
					return selStep{}, err
				}
				st.Name, st.NameRe, st.Flags = &re, true, flags
				continue
			}
			sensitive := false
			if n := len(val); n >= 3 && (val[n-1] == 's' || val[n-1] == 'i') {
				// A case flag after the quoted name: "Save"i or "Save" s.
				if q := strings.TrimSpace(val[:n-1]); startsQuoted(q) && q[len(q)-1] == q[0] {
					sensitive = val[n-1] == 's'
					val = q
				}
			}
			v, _ := unquote(val)
			st.Name = &v
			if sensitive {
				st.Exact = true
			}
		case key == "exact":
			st.Exact = !hasVal || val == "true"
		case key == "include-hidden":
			st.Hidden = !hasVal || val == "true"
		case roleStates[key]:
			if st.States == nil {
				st.States = map[string]string{}
			}
			v, _ := unquote(val)
			if !hasVal {
				v = "true"
			}
			st.States[key] = strings.ToLower(v)
		default:
			return selStep{}, fmt.Errorf("role attribute [%s] is not supported (use name, exact, checked, disabled, expanded, pressed, selected, level or include-hidden)", attr)
		}
	}
	return st, nil
}

// bracketArg reads a [...] at the start of s, honouring quotes.
func bracketArg(s string) (string, int, error) {
	var q byte
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			switch c {
			case '\\':
				i++
			case q:
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == ']':
			return s[1:i], i + 1, nil
		}
	}
	return "", 0, fmt.Errorf("a bracket is not closed")
}

// findExpr is a JavaScript expression that finds the first element a
// selector matches, preferring a visible one, or null. With visibleOnly it
// returns null rather than a hidden match. Plain CSS runs as one css step, so
// it reaches into open shadow roots and same-origin frames too.
func findExpr(sel string, visibleOnly bool) (string, error) {
	steps, err := compileSelector(sel)
	if err != nil {
		return "", err
	}
	if steps == nil {
		steps = []selStep{{Op: "css", S: sel}}
	}
	prog, _ := json.Marshal(steps)
	return "(" + selectorEngineJS + ")(" + string(prog) + ", false, " + fmt.Sprint(visibleOnly) + ")", nil
}

// allExpr is a JavaScript expression for every element a selector matches,
// in page order (open shadow roots and same-origin frames included).
func allExpr(sel string) (string, error) {
	steps, err := compileSelector(sel)
	if err != nil {
		return "", err
	}
	if steps == nil {
		steps = []selStep{{Op: "css", S: sel}}
	}
	prog, _ := json.Marshal(steps)
	return "(" + selectorEngineJS + ")(" + string(prog) + ", true, false)", nil
}

// selectorEngineJS runs compiled steps. With all false it returns the first
// visible match (or, unless visibleOnly, the first match); with all true,
// every match. Open shadow roots and the documents of same-origin frames are
// searched as part of the page; cross-origin frames cannot be.
const selectorEngineJS = `function(steps, all, visibleOnly) {
  const norm = s => (s || "").replace(/\s+/g, " ").trim();
  const skip = new Set(["HEAD", "SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE"]);
  const view = e => (e.ownerDocument && e.ownerDocument.defaultView) || window;
  const visible = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && view(e).getComputedStyle(e).visibility !== "hidden"; };
  // inner lists what an element holds besides its children: its open shadow
  // root, or the document of a same-origin frame.
  const hosts = [];
  const inner = e => {
    const out = [];
    if (e.shadowRoot) { out.push(e.shadowRoot); hosts.push(e); }
    if (e.tagName === "IFRAME" || e.tagName === "FRAME") {
      let d = null;
      try { d = e.contentDocument; } catch (_) {}
      if (d && d.documentElement) out.push(d);
    }
    return out;
  };
  // deepQuery runs CSS in root and in every shadow root and same-origin
  // frame below it, in page order (a host's shadow content right after it).
  const deepQuery = (root, sel) => {
    const out = [];
    const visit = r => {
      const hits = new Set(r.querySelectorAll(sel));
      for (const e of r.querySelectorAll("*")) {
        if (hits.has(e)) out.push(e);
        for (const s of inner(e)) visit(s);
      }
    };
    if (root.nodeType === 1) for (const s of inner(root)) visit(s);
    visit(root);
    return out;
  };
  let order = null;
  const rank = e => {
    if (!order) { order = new Map(); let i = 0; for (const x of deepQuery(document, "*")) order.set(x, i++); }
    const r = order.get(e);
    return r === undefined ? -1 : r;
  };
  // kids are an element's children as rendered: its shadow root's, then its own.
  const kids = e => e.shadowRoot ? [...e.shadowRoot.children, ...e.children] : [...e.children];
  const deepText = n => {
    if (n.nodeType === 3) return n.data;
    if (n.nodeType === 1 && skip.has(n.tagName)) return "";
    if (n.nodeType !== 1 && n.nodeType !== 11) return "";
    let list = n.childNodes;
    if (n.nodeType === 1 && n.shadowRoot) list = n.shadowRoot.childNodes;
    else if (n.tagName === "SLOT" && n.assignedNodes().length) list = n.assignedNodes();
    let s = "";
    for (const c of list) s += deepText(c);
    return s;
  };
  // text is textContent, or the rendered text when a shadow root, script or
  // style is inside (textContent would count a script's source as text).
  let mixed = null;
  const text = e => {
    if (!mixed) {
      mixed = new Set();
      for (const s of deepQuery(document, [...skip].join(","))) for (let a = s.parentNode; a; a = a.parentNode || a.host) mixed.add(a);
    }
    return (mixed.has(e) || (hosts.length && hosts.some(h => h === e || e.contains(h)))) ? deepText(e) : e.textContent;
  };
  const textOf = e => {
    if (e.tagName === "INPUT" && ["button", "submit", "reset"].includes(e.type)) return norm(e.value);
    return norm(text(e));
  };
  const tester = st => {
    if (st.op.endsWith("Re")) { const re = new RegExp(st.s, st.flags || ""); return t => re.test(t); }
    if (st.exact) return t => t === norm(st.s);
    const want = norm(st.s).toLowerCase();
    return t => t.toLowerCase().includes(want);
  };
  const descendants = roots => {
    const out = [];
    for (const r of roots) for (const e of deepQuery(r, "*")) if (!skip.has(e.tagName)) out.push(e);
    return out;
  };
  // smallest keeps matching elements none of whose element children match.
  const smallest = (els, test) => els.filter(e => test(textOf(e)) && !kids(e).some(c => !skip.has(c.tagName) && test(textOf(c))));
  const implicit = e => {
    switch (e.tagName.toLowerCase()) {
      case "button": case "summary": return "button";
      case "a": case "area": return e.hasAttribute("href") ? "link" : "generic";
      case "input": {
        const ty = (e.getAttribute("type") || "text").toLowerCase();
        if (["button", "submit", "reset", "image"].includes(ty)) return "button";
        if (ty === "checkbox") return "checkbox";
        if (ty === "radio") return "radio";
        if (ty === "range") return "slider";
        if (ty === "number") return "spinbutton";
        if (ty === "hidden") return "";
        if (ty === "search") return e.hasAttribute("list") ? "combobox" : "searchbox";
        return e.hasAttribute("list") ? "combobox" : "textbox";
      }
      case "textarea": return "textbox";
      case "select": return e.multiple || e.size > 1 ? "listbox" : "combobox";
      case "option": return "option";
      case "h1": case "h2": case "h3": case "h4": case "h5": case "h6": return "heading";
      case "img": return e.getAttribute("alt") === "" ? "presentation" : "img";
      case "nav": return "navigation";
      case "main": return "main";
      case "header": return "banner";
      case "footer": return "contentinfo";
      case "aside": return "complementary";
      case "form": return "form";
      case "dialog": return "dialog";
      case "ul": case "ol": case "menu": return "list";
      case "li": return "listitem";
      case "table": return "table";
      case "tr": return "row";
      case "td": return "cell";
      case "th": return "columnheader";
      case "p": return "paragraph";
      case "article": return "article";
      case "section": return "region";
      case "details": case "fieldset": return "group";
      case "hr": return "separator";
      case "progress": return "progressbar";
    }
    return "";
  };
  const roleOf = e => { const r = e.getAttribute("role"); return r ? r.trim().split(/\s+/)[0].toLowerCase() : implicit(e); };
  const nameOf = e => {
    const by = e.getAttribute("aria-labelledby");
    if (by) { const t = by.split(/\s+/).map(id => { const l = e.getRootNode().getElementById(id); return l ? norm(l.textContent) : ""; }).join(" ").trim(); if (t) return t; }
    const al = norm(e.getAttribute("aria-label")); if (al) return al;
    if (e.labels && e.labels.length) { const t = norm([...e.labels].map(l => l.textContent).join(" ")); if (t) return t; }
    if (e.tagName === "IMG") return norm(e.alt);
    if (e.tagName === "INPUT") {
      if (["button", "submit", "reset"].includes(e.type)) return norm(e.value) || (e.type === "submit" ? "Submit" : "");
      if (e.type === "image") return norm(e.alt);
      return norm(e.getAttribute("placeholder")) || norm(e.title);
    }
    if (e.tagName === "TEXTAREA" || e.tagName === "SELECT") return norm(e.getAttribute("placeholder")) || norm(e.title);
    return norm(text(e)) || norm(e.title);
  };
  const hiddenAX = e => !!e.closest("[aria-hidden=true]") || (e.checkVisibility ? !e.checkVisibility({visibilityProperty: true}) : !visible(e));
  const state = (e, k) => {
    switch (k) {
      case "checked": { const a = e.getAttribute("aria-checked"); return a !== null ? a : String(!!e.checked); }
      case "disabled": return String(!!e.disabled || e.getAttribute("aria-disabled") === "true");
      case "expanded": return e.getAttribute("aria-expanded") || (e.tagName === "DETAILS" ? String(e.open) : "false");
      case "pressed": return e.getAttribute("aria-pressed") || "false";
      case "selected": { const a = e.getAttribute("aria-selected"); return a !== null ? a : String(!!e.selected); }
      case "level": return e.getAttribute("aria-level") || (/^H[1-6]$/.test(e.tagName) ? e.tagName[1] : "");
    }
    return "";
  };
  const roleTest = st => {
    let nameTest = null;
    if (st.name !== undefined && st.name !== null) {
      if (st.nameRe) { const re = new RegExp(st.name, st.flags || ""); nameTest = n => re.test(n); }
      else if (st.exact) nameTest = n => n === norm(st.name);
      else { const w = norm(st.name).toLowerCase(); nameTest = n => n.toLowerCase().includes(w); }
    }
    return e => roleOf(e) === st.role && (st.hidden || !hiddenAX(e)) &&
      (!nameTest || nameTest(nameOf(e))) &&
      Object.entries(st.states || {}).every(([k, v]) => state(e, k) === v);
  };
  const mark = "data-openbase-scope";
  const run = (steps, cur) => {
  for (const st of steps) {
    switch (st.op) {
      case "has": cur = cur.filter(e => e.querySelectorAll && run(st.alts[0], [e]).some(d => d !== e)); break;
      case "or": { const out = []; for (const alt of st.alts) out.push(...run(alt, cur)); cur = out; break; }
      case "css": case "within": { const out = []; for (const r of cur) out.push(...deepQuery(r, st.s)); cur = out; break; }
      case "match": cur = cur.filter(e => e.matches && e.matches(st.s)); break;
      case "rel": {
        const out = [];
        for (const e of cur) {
          if (!e.setAttribute) continue;
          e.setAttribute(mark, "");
          try { out.push(...e.getRootNode().querySelectorAll("[" + mark + "]" + st.s)); } finally { e.removeAttribute(mark); }
        }
        cur = out; break;
      }
      case "hasText": { const t = tester(st); cur = cur.filter(e => e.nodeType === 1 && t(textOf(e))); break; }
      case "text": case "textRe": { const t = tester(st); cur = cur.filter(e => e.nodeType === 1 && t(textOf(e)) && !kids(e).some(c => t(textOf(c)))); break; }
      case "textEngine": case "textEngineRe": cur = smallest(descendants(cur), tester(st)); break;
      case "role": { const t = roleTest(st); cur = descendants(cur).filter(t); break; }
      case "visible": cur = cur.filter(e => e.nodeType === 1 && visible(e) === st.exact); break;
      case "nth": { const i = st.n < 0 ? cur.length + st.n : st.n; cur = i >= 0 && i < cur.length ? [cur[i]] : []; break; }
      case "xpath": {
        const out = [];
        for (const r of cur) {
          const x = (r.ownerDocument || r).evaluate(st.s, r, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
          for (let i = 0; i < x.snapshotLength; i++) if (x.snapshotItem(i).nodeType === 1) out.push(x.snapshotItem(i));
        }
        cur = out; break;
      }
    }
    cur = [...new Set(cur)];
    if (cur.length > 1) cur.sort((a, b) => rank(a) - rank(b));
  }
  return cur;
  };
  const cur = run(steps, [document]).filter(e => e !== document);
  if (all) return cur;
  const v = cur.find(visible);
  if (v || visibleOnly) return v || null;
  return cur[0] || null;
}`
