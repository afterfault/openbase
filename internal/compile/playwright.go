// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	roleSel  = regexp.MustCompile(`^role=([a-z]+)\[name=("(?:[^"\\]|\\.)*")\](\[exact\])?$`)
	textSel  = regexp.MustCompile(`^text=("(?:[^"\\]|\\.)*")$`)
	labelSel = regexp.MustCompile(`^label=("(?:[^"\\]|\\.)*")$`)
	nthSel   = regexp.MustCompile(`^(.*) >> nth=(\d+)$`)
)

func js(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// locatorJS is a Playwright locator expression for a selector.
func locatorJS(sel string) string {
	nth := ""
	if m := nthSel.FindStringSubmatch(sel); m != nil {
		sel, nth = m[1], ".nth("+m[2]+")"
	}
	if m := roleSel.FindStringSubmatch(sel); m != nil {
		name, err := strconv.Unquote(m[2])
		if err == nil {
			return fmt.Sprintf("page.getByRole(%s, { name: %s, exact: %t })%s", js(m[1]), js(name), m[3] != "", nth)
		}
	}
	if m := textSel.FindStringSubmatch(sel); m != nil {
		if t, err := strconv.Unquote(m[1]); err == nil {
			return fmt.Sprintf("page.getByText(%s, { exact: true })%s", js(t), nth)
		}
	}
	if m := labelSel.FindStringSubmatch(sel); m != nil {
		if t, err := strconv.Unquote(m[1]); err == nil {
			return fmt.Sprintf("page.getByLabel(%s, { exact: true })%s", js(t), nth)
		}
	}
	return "page.locator(" + js(sel) + ")" + nth
}

// locatorChain is a step's locator with its fallbacks (Locator.or).
func locatorChain(l *Locator) string {
	out := locatorJS(l.Selector)
	for _, f := range l.Fallbacks {
		out += ".or(" + locatorJS(f.Selector) + ")"
	}
	if len(l.Fallbacks) > 0 {
		out += ".first()"
	}
	return out
}

// tsTemplate turns a {{param}} template into a TypeScript expression.
func tsTemplate(t, how string) string {
	var parts []string
	last := 0
	for _, m := range placeholder.FindAllStringSubmatchIndex(t, -1) {
		if m[0] > last {
			parts = append(parts, js(t[last:m[0]]))
		}
		name := t[m[2]:m[3]]
		num := m[4] >= 0
		if name == "!" {
			parts = append(parts, js("{{"))
			last = m[1]
			continue
		}
		var expr string
		if rest, ok := strings.CutPrefix(name, "fresh:"); ok {
			kind, key, _ := strings.Cut(rest, ":")
			expr = fmt.Sprintf("fresh[%s]", js(kind+":"+key))
		} else {
			expr = fmt.Sprintf("String(params[%s])", js(name))
		}
		switch {
		case num:
			expr = "String(Number(" + strings.TrimSuffix(strings.TrimPrefix(expr, "String("), ")") + "))"
		case how == "url" || how == "form":
			expr = "encodeURIComponent(" + expr + ")"
		case how == "json":
			expr = "JSON.stringify(" + expr + ").slice(1, -1)"
		}
		parts = append(parts, expr)
		last = m[1]
	}
	if last < len(t) {
		parts = append(parts, js(t[last:]))
	}
	if len(parts) == 0 {
		return `""`
	}
	return strings.Join(parts, " + ")
}

// Playwright is a compiled function as a deployable Function (docs/functions.md)
// in TypeScript: the same steps, locators, calls and fallbacks, without the
// pause for repairs, which needs the OpenBase server. A protocol step whose
// call fails is done through the page, as recorded, unless it changes data
// and its call may have reached the site.
func Playwright(m Manifest) string {
	var sb strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&sb, format, a...) }
	w("// %s version %d, compiled from run %s by OpenBase. Origin: %s\n", comment(m.Name), m.Version, comment(m.SourceRun), comment(m.Origin))
	w("import { defineFn } from \"@browserbasehq/sdk-functions\";\nimport { chromium } from \"playwright-core\";\nimport { z } from \"zod\";\n\n")
	w("const freshJS = () => {\n  const out: Record<string, string> = {};\n")
	w("  for (const m of document.querySelectorAll(\"meta[name][content]\")) out[\"meta:\" + (m as HTMLMetaElement).name] = (m as HTMLMetaElement).content;\n")
	w("  for (const i of document.querySelectorAll(\"input[type=hidden][name]\")) out[\"input:\" + (i as HTMLInputElement).name] = (i as HTMLInputElement).value;\n")
	w("  for (const c of document.cookie.split(\";\")) { const k = c.split(\"=\")[0].trim(); if (k) out[\"cookie:\" + k] = decodeURIComponent(c.slice(c.indexOf(\"=\") + 1).trim()); }\n  return out;\n};\n\n")
	w("const call = async (page: any, req: { method: string; url: string; headers: Record<string, string>; body: string }) =>\n")
	w("  page.evaluate(async (r: any) => {\n    const res = await fetch(r.url, { method: r.method, headers: r.headers, body: r.body === \"\" ? undefined : r.body, credentials: \"include\" });\n")
	w("    return { status: res.status, body: await res.text() };\n  }, req);\n\n")
	w("const remap = (v: any, map: Record<string, string>) => {\n  // Fields a repair renamed: output path <- answer path (same shape rules as the server).\n")
	w("  const get = (o: any, p: string[]) => p.reduce((x, k) => (x == null ? undefined : x[k]), o);\n")
	w("  for (const [to, from] of Object.entries(map)) {\n    const a = to.split(\".\"), b = from.split(\".\");\n")
	w("    const at = a[0].endsWith(\"[]\") && b[0] === a[0] ? a[0].slice(0, -2) : \"\";\n")
	w("    if (at && Array.isArray(v?.[at])) { for (const item of v[at]) { const x = get(item, b.slice(1)); if (x !== undefined) item[a[1]] = x; } }\n")
	w("    else { const x = get(v, b); if (x !== undefined) { let o = v; for (const k of a.slice(0, -1)) o = o[k] ??= {}; o[a[a.length - 1]] = x; } }\n  }\n  return v;\n};\n\n")
	w("defineFn(%s, async (ctx: any, params: any) => {\n", js(m.Name))
	w("  const browser = await chromium.connectOverCDP(ctx.session.connectUrl);\n  const page = browser.contexts()[0].pages()[0];\n  let result: any = null;\n")
	for _, s := range m.Steps {
		w("  // %s: %s (%s)\n", comment(s.ID), comment(s.Intent), comment(s.Mode))
		writeStep(&sb, s, "  ")
	}
	w("  return result;\n}, {\n  parametersSchema: %s,\n});\n", zodOf(m.Inputs))
	return sb.String()
}

// comment makes text safe in a line comment: a line break in an intent
// (a page path, a selector) would end the comment and start code.
var comment = strings.NewReplacer("\r", " ", "\n", " ", "\u2028", " ", "\u2029", " ").Replace

func writeStep(sb *strings.Builder, s Step, in string) {
	w := func(format string, a ...any) { sb.WriteString(in); fmt.Fprintf(sb, format, a...); sb.WriteString("\n") }
	if s.Mutating {
		w("// changes data on the site: never done twice")
	}
	if s.Expect != nil && s.Action != ActFetch && s.Action != ActExtract && s.Action != ActQuery && s.Action != ActWait {
		// The step's answer is the call its action makes.
		w("{")
		w("  const answer = page.waitForResponse((r: any) => r.request().method() === %s && r.url().split(\"?\")[0] === %s);", js(s.Expect.Method), js(s.Expect.URL))
		act := s
		act.Expect, act.Result, act.Mutating = nil, false, false
		writeStep(sb, act, in+"  ")
		w("  const res = await answer;")
		w("  if (res.status() < 200 || res.status() >= 300) throw new Error(%s + res.status());", js(s.Intent+": the call answered "))
		if s.Result {
			w("  result = remap(await res.json(), %s);", js(orEmpty(s.Map)))
		}
		w("}")
		return
	}
	loc := ""
	if s.Locator != nil {
		loc = locatorChain(s.Locator)
	}
	set := ""
	if s.Result {
		set = "result = "
	}
	switch s.Action {
	case ActGoto:
		w("await page.goto(%s);", tsTemplate(s.URL, "url"))
	case ActClick:
		w("await %s.click();", loc)
	case ActHover:
		w("await %s.hover();", loc)
	case ActPress:
		if loc == "" {
			w("await page.keyboard.press(%s);", js(s.Key))
		} else {
			w("await %s.press(%s);", loc, js(s.Key))
		}
	case ActFill:
		w("await %s.fill(%s);", loc, tsTemplate(s.Value, "raw"))
	case ActType:
		w("await %s.pressSequentially(%s);", loc, tsTemplate(s.Value, "raw"))
		if s.Submit {
			w("await %s.press(\"Enter\");", loc)
		}
	case ActSelect:
		var vals []string
		for _, v := range s.Values {
			if strings.HasPrefix(v, "{{") && strings.HasSuffix(v, "}}") {
				vals = append(vals, "...[params["+js(strings.Trim(v, "{}"))+"]].flat()")
			} else {
				vals = append(vals, js(v))
			}
		}
		w("await %s.selectOption([%s]);", loc, strings.Join(vals, ", "))
	case ActExtract:
		if loc == "" {
			loc = "page.locator(\"body\")"
		}
		w("%sawait %s.innerText();", set, loc)
	case ActQuery:
		w("%sawait page.locator(%s).evaluateAll((els: Element[], attrs: string[]) => ({ count: els.length, items: els.map(e => ({ tag: e.tagName.toLowerCase(), text: (e as HTMLElement).innerText.trim().slice(0, 200), attrs: Object.fromEntries(attrs.map(a => [a, e.getAttribute(a) ?? \"\"])) })) }), %s);",
			set, js(s.Locator.Selector), js(append([]string{}, s.Attrs...)))
	case ActWait:
		if loc != "" {
			w("await %s.first().waitFor();", loc)
		} else {
			w("await page.getByText(%s).first().waitFor();", js(s.Text))
		}
	case ActFetch:
		r := s.Request
		w("{")
		w("  const fresh = await page.evaluate(freshJS);")
		var hs []string
		for k, v := range r.Headers {
			hs = append(hs, js(k)+": "+tsTemplate(v, "raw"))
		}
		slices.Sort(hs)
		how := map[string]string{"json": "json", "form": "form"}[r.BodyKind]
		if len(s.Fallback) == 0 {
			w("  const res = await call(page, { method: %s, url: %s, headers: { %s }, body: %s });", js(r.Method), tsTemplate(r.URL, "url"), strings.Join(hs, ", "), tsTemplate(r.Body, how))
			w("  if (res.status < 200 || res.status >= 300) throw new Error(%s + res.status);", js(s.Intent+" answered "))
			w("  %sremap(JSON.parse(res.body), %s);", set, js(orEmpty(s.Map)))
			w("}")
			break
		}
		// As the server does: a refused call (4xx) did nothing, so the page
		// may do it; a call that may have reached the site is not done again
		// when the step changes data.
		w("  let res: any = null;")
		w("  try { res = await call(page, { method: %s, url: %s, headers: { %s }, body: %s }); } catch { res = null; }", js(r.Method), tsTemplate(r.URL, "url"), strings.Join(hs, ", "), tsTemplate(r.Body, how))
		w("  let data: any = undefined;")
		w("  if (res && res.status >= 200 && res.status < 300) { try { data = JSON.parse(res.body); } catch { data = undefined; } }")
		w("  if (data !== undefined) {")
		w("    %sremap(data, %s);", set, js(orEmpty(s.Map)))
		if s.Mutating {
			w("  } else if (res && (res.status < 400 || res.status >= 500)) {")
			w("    throw new Error(%s + res.status);", js(s.Intent+": the call may have reached the site and changes data, so it is not done again through the page; it answered "))
			w("  } else if (!res) {")
			w("    throw new Error(%s);", js(s.Intent+": the call failed after it was sent, and it changes data, so it is not done again through the page"))
		}
		w("  } else {")
		w("    // The call did not work: do the step through the page, as recorded.")
		for _, f := range s.Fallback {
			w("    // %s: %s", comment(f.ID), comment(f.Intent))
			if s.Result && f.Expect != nil {
				// The call the page makes is the step's answer.
				f.Result = true
				if f.Map == nil {
					f.Map = s.Map
				}
			}
			writeStep(sb, f, in+"    ")
		}
		w("  }")
		w("}")
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func zodOf(s *Schema) string {
	if s == nil {
		return "z.object({})"
	}
	var fields []string
	for _, k := range sortedKeys(s.Properties) {
		p := s.Properties[k]
		z := "z.any()"
		switch p.Type {
		case "string":
			z = "z.string()"
			if p.Format == "email" {
				z += ".email()"
			}
		case "number", "integer":
			z = "z.number()"
		case "boolean":
			z = "z.boolean()"
		case "array":
			z = "z.array(z.string())"
		}
		if p.Default != nil {
			z += ".default(" + js(p.Default) + ")"
		} else if !contains(s.Required, k) {
			z += ".optional()"
		}
		fields = append(fields, js(k)+": "+z)
	}
	return "z.object({ " + strings.Join(fields, ", ") + " })"
}

func sortedKeys(m map[string]*Schema) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
