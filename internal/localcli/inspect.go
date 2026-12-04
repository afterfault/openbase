// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/local"
)

// The commands below set what the session's requests carry (header,
// useragent) and read parts of the page that otherwise take a js call
// (links, forms, attrs, css, is, storage).

func init() {
	for name, c := range map[string]command{
		"header": cmdHeader, "useragent": cmdUserAgent,
		"links": cmdLinks, "forms": cmdForms, "attrs": cmdAttrs, "css": cmdCSS, "is": cmdIs, "storage": cmdStorage,
	} {
		commands[name] = c
	}
}

// overrides are the session's headers and user agent, for its browser.
func (s *session) overrides() browser.Overrides {
	return browser.Overrides{Headers: s.headers, UserAgent: s.userAgent}
}

// headerName is an HTTP header name (a token).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

func cmdHeader(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	const shape = "header <name>:<value> | header <name>: (removes it) | header --clear | header [--values]"
	if len(args) == 1 && args[0] == "--clear" {
		s.headers = nil
		if err := s.b.SetOverrides(ctx, s.overrides()); err != nil {
			return result{}, err
		}
		return result{text: "Extra headers cleared for this session's tabs", data: map[string]any{"headers": map[string]string{}}}, nil
	}
	if len(args) == 0 || len(args) == 1 && args[0] == "--values" {
		return s.listHeaders(len(args) == 1), nil
	}
	line := strings.Join(args, " ")
	name, value, ok := strings.Cut(line, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !ok || strings.HasPrefix(name, "-") {
		return result{}, usage(shape)
	}
	if !headerName.MatchString(name) {
		return result{}, fmt.Errorf("%q is not a header name: use letters, digits and - (for example X-Request-Id)", name)
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return result{}, errors.New("a header value cannot hold line breaks")
	}
	headers := maps.Clone(s.headers)
	if headers == nil {
		headers = map[string]string{}
	}
	for k := range headers {
		if strings.EqualFold(k, name) {
			delete(headers, k)
		}
	}
	text := "Header " + name + " removed"
	if value != "" {
		headers[name] = value
		text = "Header " + name + " set"
	}
	text += fmt.Sprintf(" for this session's tabs (%d extra header(s))", len(headers))
	old := s.headers
	s.headers = headers
	if err := s.b.SetOverrides(ctx, s.overrides()); err != nil {
		s.headers = old
		return result{}, err
	}
	return result{text: text, data: map[string]any{"headers": slices.Sorted(maps.Keys(headers))}}, nil
}

// listHeaders lists the session's extra headers; values only when asked,
// since they often carry tokens.
func (s *session) listHeaders(values bool) result {
	if len(s.headers) == 0 {
		return result{text: "no extra headers", data: map[string]any{"headers": map[string]string{}}}
	}
	var lines []string
	shown := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(s.headers)) {
		v := "(value hidden; --values shows it)"
		if values {
			v = s.headers[k]
		}
		shown[k] = v
		lines = append(lines, k+": "+v)
	}
	return result{text: strings.Join(lines, "\n"), data: map[string]any{"headers": shown}}
}

func cmdUserAgent(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) == 0 {
		if err := s.openTab(ctx); err != nil {
			return result{}, err
		}
		v, err := s.b.Evaluate(ctx, "", "navigator.userAgent")
		if err != nil {
			return result{}, err
		}
		ua := jsText(v)
		return result{text: ua, data: map[string]any{"userAgent": ua, "override": s.userAgent != ""}}, nil
	}
	ua := strings.TrimSpace(strings.Join(args, " "))
	if ua == "reset" || ua == "--clear" {
		ua = ""
	}
	if strings.ContainsAny(ua, "\r\n\x00") {
		return result{}, errors.New("a user agent cannot hold line breaks")
	}
	old := s.userAgent
	s.userAgent = ua
	if err := s.b.SetOverrides(ctx, s.overrides()); err != nil {
		s.userAgent = old
		return result{}, err
	}
	if ua == "" {
		return result{text: "User agent reset to the browser's own for this session's tabs", data: map[string]any{"userAgent": ""}}, nil
	}
	return result{text: "User agent set for this session's tabs: " + ua, data: map[string]any{"userAgent": ua}}, nil
}

// evalJSON evaluates an expression in the active tab and decodes it.
func (s *session) evalJSON(ctx context.Context, expr string, out any) error {
	if err := s.openTab(ctx); err != nil {
		return err
	}
	v, err := s.b.Evaluate(ctx, "", expr)
	if err != nil {
		return err
	}
	return json.Unmarshal(v, out)
}

const linksJS = `[...document.querySelectorAll("a[href], area[href]")].map(a => ({
  text: (a.innerText || a.getAttribute("aria-label") || a.title || a.alt || "").trim().replace(/\s+/g, " ").slice(0, 120),
  href: a.href,
}))`

type link struct {
	Text string `json:"text"`
	Href string `json:"href"`
}

func cmdLinks(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 0 {
		return result{}, usage("links")
	}
	var links []link
	if err := s.evalJSON(ctx, linksJS, &links); err != nil {
		return result{}, err
	}
	if len(links) == 0 {
		return result{text: "no links", data: map[string]any{"links": []link{}}}, nil
	}
	lines := make([]string, len(links))
	for i, l := range links {
		text := l.Text
		if text == "" {
			text = "(no text)"
		}
		lines[i] = text + " -> " + l.Href
	}
	return result{text: strings.Join(lines, "\n"), data: map[string]any{"links": links}}, nil
}

// formsJS lists the page's forms and their fields. Password fields' values
// are never read; fields outside any form are listed as a form of their own.
const formsJS = `(() => {
  const label = f => {
    const l = f.labels && f.labels[0];
    return ((l && l.innerText) || f.getAttribute("aria-label") || f.placeholder || (f.tagName === "BUTTON" ? f.innerText : "") || "").trim().replace(/\s+/g, " ").slice(0, 80);
  };
  const field = f => {
    const type = (f.type || f.tagName).toLowerCase();
    const o = {tag: f.tagName.toLowerCase(), type, name: f.name || "", id: f.id || "", label: label(f)};
    if (type === "password") o.value = f.value ? "(hidden)" : "";
    else if (type === "checkbox" || type === "radio") o.checked = f.checked;
    else if (type === "file") o.value = [...(f.files || [])].map(x => x.name).join(", ");
    else if (f.tagName === "SELECT") o.value = [...f.selectedOptions].map(x => x.value).join(", ");
    else if ("value" in f && type !== "submit" && type !== "button" && type !== "reset") o.value = String(f.value).slice(0, 200);
    if (f.required) o.required = true;
    if (f.disabled) o.disabled = true;
    return o;
  };
  const sel = "input:not([type=hidden]), select, textarea, button";
  const out = [...document.forms].map((f, i) => ({
    index: i + 1, id: f.id || "", name: f.getAttribute("name") || "", method: (f.method || "get").toUpperCase(), action: f.action || "",
    fields: [...f.elements].filter(e => e.matches(sel)).map(field),
  }));
  const loose = [...document.querySelectorAll(sel)].filter(e => !e.form);
  if (loose.length) out.push({index: 0, id: "", name: "", method: "", action: "", fields: loose.map(field)});
  return out;
})()`

type formField struct {
	Tag      string  `json:"tag"`
	Type     string  `json:"type"`
	Name     string  `json:"name,omitempty"`
	ID       string  `json:"id,omitempty"`
	Label    string  `json:"label,omitempty"`
	Value    *string `json:"value,omitempty"`
	Checked  *bool   `json:"checked,omitempty"`
	Required bool    `json:"required,omitempty"`
	Disabled bool    `json:"disabled,omitempty"`
}

type form struct {
	Index  int         `json:"index"`
	ID     string      `json:"id,omitempty"`
	Name   string      `json:"name,omitempty"`
	Method string      `json:"method,omitempty"`
	Action string      `json:"action,omitempty"`
	Fields []formField `json:"fields"`
}

func (f formField) line() string {
	var b strings.Builder
	b.WriteString("  " + f.Tag)
	if f.Type != f.Tag {
		b.WriteString("[" + f.Type + "]")
	}
	if f.Name != "" {
		b.WriteString(" name=" + f.Name)
	}
	if f.ID != "" {
		b.WriteString(" #" + f.ID)
	}
	if f.Label != "" {
		b.WriteString(" " + strconv.Quote(f.Label))
	}
	if f.Value != nil && *f.Value != "" {
		b.WriteString(" = " + strconv.Quote(*f.Value))
	}
	if f.Checked != nil {
		if *f.Checked {
			b.WriteString(" (checked)")
		} else {
			b.WriteString(" (unchecked)")
		}
	}
	if f.Required {
		b.WriteString(" (required)")
	}
	if f.Disabled {
		b.WriteString(" (disabled)")
	}
	return b.String()
}

func cmdForms(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 0 {
		return result{}, usage("forms")
	}
	var forms []form
	if err := s.evalJSON(ctx, formsJS, &forms); err != nil {
		return result{}, err
	}
	if len(forms) == 0 {
		return result{text: "no forms or fields", data: map[string]any{"forms": []form{}}}, nil
	}
	var lines []string
	for _, f := range forms {
		head := fmt.Sprintf("Form %d", f.Index)
		if f.Index == 0 {
			head = "Fields outside a form"
		}
		if f.ID != "" {
			head += " #" + f.ID
		}
		if f.Name != "" {
			head += " name=" + f.Name
		}
		if f.Action != "" {
			head += " " + f.Method + " " + f.Action
		}
		lines = append(lines, head+":")
		for _, fl := range f.Fields {
			lines = append(lines, fl.line())
		}
	}
	return result{text: strings.Join(lines, "\n"), data: map[string]any{"forms": forms}}, nil
}

// callOn runs a function on an element of the active tab.
func (s *session) callOn(ctx context.Context, arg string, wait time.Duration, fn string, fnArgs []any) (json.RawMessage, error) {
	t, err := s.target(arg)
	if err != nil {
		return nil, err
	}
	var v json.RawMessage
	err = s.b.CallOn(ctx, "", t, wait, fn, fnArgs, &v)
	return v, err
}

const attrsJS = `function() { const o = {}; for (const a of this.attributes) o[a.name] = a.value; return o; }`

func cmdAttrs(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("attrs <@eN|selector>")
	}
	v, err := s.callOn(ctx, args[0], 0, attrsJS, nil)
	if err != nil {
		return result{}, err
	}
	var attrs map[string]string
	if err := json.Unmarshal(v, &attrs); err != nil {
		return result{}, err
	}
	if len(attrs) == 0 {
		return result{text: "no attributes", data: map[string]any{"attributes": attrs}}, nil
	}
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		lines = append(lines, k+"="+strconv.Quote(attrs[k]))
	}
	return result{text: strings.Join(lines, "\n"), data: map[string]any{"attributes": attrs}}, nil
}

const cssJS = `function(props) {
  const st = getComputedStyle(this);
  const o = {};
  for (const p of props) o[p] = st.getPropertyValue(p);
  return o;
}`

func cmdCSS(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) < 2 {
		return result{}, usage("css <@eN|selector> <property>...")
	}
	props := args[1:]
	v, err := s.callOn(ctx, args[0], 0, cssJS, []any{props})
	if err != nil {
		return result{}, err
	}
	var got map[string]string
	if err := json.Unmarshal(v, &got); err != nil {
		return result{}, err
	}
	if len(props) == 1 {
		return result{text: got[props[0]], data: map[string]any{"properties": got}}, nil
	}
	lines := make([]string, len(props))
	for i, p := range props {
		lines[i] = p + ": " + got[p]
	}
	return result{text: strings.Join(lines, "\n"), data: map[string]any{"properties": got}}, nil
}

// visibleJS is whether an element shows: it has a box and neither it nor
// an ancestor is display: none or visibility: hidden.
const visibleJS = `(() => { const r = this.getBoundingClientRect(); return r.width > 0 && r.height > 0 && this.checkVisibility({visibilityProperty: true}); })()`

// isStates are the states is checks, as JavaScript on the element.
var isStates = map[string]string{
	"visible":  visibleJS,
	"hidden":   "!" + visibleJS,
	"enabled":  `!this.matches(":disabled")`,
	"disabled": `this.matches(":disabled")`,
	"checked":  `this.matches(":checked") || this.getAttribute("aria-checked") === "true"`,
	"editable": `(this.isContentEditable || this.matches("input:not([type=checkbox]):not([type=radio]):not([type=button]):not([type=submit]):not([type=reset]):not([type=file]):not([type=image]), textarea")) && !this.matches(":disabled") && !this.readOnly`,
	"focused":  `this === document.activeElement || this.shadowRoot != null && this.shadowRoot.activeElement != null`,
}

func cmdIs(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	names := slices.Sorted(maps.Keys(isStates))
	shape := "is <" + strings.Join(names, "|") + "> <@eN|selector>"
	if len(args) != 2 {
		return result{}, usage(shape)
	}
	check, ok := isStates[args[0]]
	if !ok {
		return result{}, fmt.Errorf("unknown state %q: use %s", args[0], strings.Join(names, ", "))
	}
	// A state is read as the page is now: a selector does not wait for
	// a visible match.
	v, err := s.callOn(ctx, args[1], time.Millisecond, "function() { return Boolean("+check+"); }", nil)
	if err != nil {
		return result{}, err
	}
	var yes bool
	if err := json.Unmarshal(v, &yes); err != nil {
		return result{}, err
	}
	return result{text: strconv.FormatBool(yes), data: map[string]any{"state": args[0], "value": yes}}, nil
}

const storageJS = `(() => {
  const read = st => { const o = {}; try { for (let i = 0; i < st.length; i++) { const k = st.key(i); o[k] = st.getItem(k); } } catch (e) {} return o; };
  return {origin: location.origin, local: read(localStorage), session: read(sessionStorage)};
})()`

type storageDump struct {
	Origin  string            `json:"origin"`
	Local   map[string]string `json:"local"`
	Session map[string]string `json:"session"`
}

func cmdStorage(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	const shape = "storage [--values] | storage set <key> <value> | storage remove <key> | storage clear"
	if len(args) > 0 && args[0] != "--values" {
		var expr string
		switch {
		case args[0] == "set" && len(args) >= 3:
			k, _ := json.Marshal(args[1])
			v, _ := json.Marshal(strings.Join(args[2:], " "))
			expr = "localStorage.setItem(" + string(k) + ", " + string(v) + "), location.origin"
		case args[0] == "remove" && len(args) == 2:
			k, _ := json.Marshal(args[1])
			expr = "localStorage.removeItem(" + string(k) + "), location.origin"
		case args[0] == "clear" && len(args) == 1:
			expr = "localStorage.clear(), sessionStorage.clear(), location.origin"
		default:
			return result{}, usage(shape)
		}
		var origin string
		if err := s.evalJSON(ctx, expr, &origin); err != nil {
			return result{}, err
		}
		var done string
		switch args[0] {
		case "set":
			done = "Set " + args[1] + " in local storage of"
		case "remove":
			done = "Removed " + args[1] + " from local storage of"
		default:
			done = "Cleared local and session storage of"
		}
		return result{text: done + " " + origin, data: map[string]any{"origin": origin}}, nil
	}
	values := len(args) == 1
	if len(args) > 1 {
		return result{}, usage(shape)
	}
	var d storageDump
	if err := s.evalJSON(ctx, storageJS, &d); err != nil {
		return result{}, err
	}
	var lines []string
	for _, part := range []struct {
		name string
		m    map[string]string
	}{{"localStorage", d.Local}, {"sessionStorage", d.Session}} {
		if len(part.m) == 0 {
			lines = append(lines, part.name+": empty")
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %d key(s)", part.name, len(part.m)))
		for _, k := range slices.Sorted(maps.Keys(part.m)) {
			v := fmt.Sprintf("(%d chars; --values shows it)", len(part.m[k]))
			if values {
				v = strconv.Quote(part.m[k])
			}
			lines = append(lines, "  "+k+" = "+v)
		}
	}
	text := "Origin: " + d.Origin + "\n" + strings.Join(lines, "\n")
	if !values {
		return result{text: text, data: map[string]any{"origin": d.Origin, "local": slices.Sorted(maps.Keys(d.Local)), "session": slices.Sorted(maps.Keys(d.Session))}}, nil
	}
	return result{text: text, data: d}, nil
}
