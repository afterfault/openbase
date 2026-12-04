// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var leftover = regexp.MustCompile(`\{\{t\d+(\|num)?\}\}`)

// Mutating reports whether a call changes data on the site: any method but
// GET, HEAD and OPTIONS, except a GraphQL query.
func (c Call) Mutating() bool {
	switch c.Method {
	case "GET", "HEAD", "OPTIONS":
		return false
	}
	return c.GraphQL != "query"
}

func (c Call) ok() bool { return c.Status >= 200 && c.Status < 300 }

// protocol picks the call whose answer the function returns and, when the
// call can be repeated from its template, replaces the page steps that
// led to it with that call (a protocol step), keeping them as its
// fallback. Steps whose calls change data are marked mutating.
func (c *compiler) protocol(warn *[]string) {
	for i, calls := range c.calls {
		for _, call := range calls {
			if call.Mutating() {
				c.steps[i].Mutating = true
			}
		}
	}
	// The result: the last JSON answer, from a step followed only by
	// steps that read the page.
	at, pick := -1, -1
	for i := len(c.steps) - 1; i >= 0 && at < 0; i-- {
		calls := c.calls[i]
		if c.navs[i] && i < len(c.steps)-1 {
			// The step loaded a new page: the reads after it are of that
			// page, not of this step's calls.
			calls = nil
		}
		for j := len(calls) - 1; j >= 0; j-- {
			if calls[j].Response != nil && calls[j].ok() && (calls[j].Response.Type == "object" || calls[j].Response.Type == "array") {
				at, pick = i, j
				break
			}
		}
		if at < 0 && !readOnly(c.steps[i].Action) {
			break
		}
	}
	if at < 0 {
		return
	}
	call := c.calls[at][pick]
	expect := &Expect{Method: call.Method, URL: stripQuery(call.URL), Status: call.Status, Schema: call.Response}
	// Steps after it only read what the call brought: the call's answer
	// is the function's output instead.
	c.steps = c.steps[:at+1]
	req, templ := c.request(call)
	if !templ || c.navs[at] {
		// Repeated through the page: the step watches for the call.
		c.steps[at].Expect, c.steps[at].Result = expect, true
		return
	}
	p := Step{Action: ActFetch, Mode: ModeProtocol, Request: req, Expect: expect, Result: true, Mutating: call.Mutating(),
		Intent: "call " + call.Method + " " + pathOf(call.URL)}
	if c.steps[at].Action == ActGoto {
		// A call the page makes as it loads: open the page, then call.
		fb := c.steps[at]
		fb.Expect = expect
		p.Fallback = []Step{fb}
		p.Source = c.steps[at].Source
		c.steps = append(c.steps, p)
		return
	}
	// Fold the steps since the last page load into the call.
	from := at
	for from > 0 && c.steps[from-1].Action != ActGoto && !c.navs[from-1] {
		if c.steps[from-1].Mutating {
			break
		}
		from--
	}
	fb := slices.Clone(c.steps[from : at+1])
	fb[len(fb)-1].Expect = expect
	for _, s := range fb {
		p.Folds = append(p.Folds, s.Source)
	}
	p.Source = c.steps[at].Source
	p.Fallback = fb
	c.steps = append(c.steps[:from], p)
}

func readOnly(action string) bool {
	return action == ActExtract || action == ActQuery || action == ActWait
}

// request is the call as a template over the function's inputs; ok is
// false when it cannot be repeated without the page: it carries a
// credential the page does not show, or a value typed into a step that
// was not compiled.
func (c *compiler) request(call Call) (*Request, bool) {
	if len(call.Opaque) > 0 || !strings.HasPrefix(call.URL, "http") {
		return nil, false
	}
	sub := func(s string) string {
		for id, p := range c.params {
			s = strings.ReplaceAll(s, "{{"+id+"}}", "{{"+p+"}}")
			s = strings.ReplaceAll(s, "{{"+id+"|num}}", "{{"+p+"|num}}")
		}
		return s
	}
	r := &Request{Method: call.Method, URL: sub(call.URL), BodyKind: call.BodyKind, Body: sub(call.Body)}
	for k, v := range call.Headers {
		if r.Headers == nil {
			r.Headers = map[string]string{}
		}
		r.Headers[k] = sub(v)
	}
	all := r.URL + r.Body
	for _, v := range r.Headers {
		all += v
	}
	if leftover.MatchString(all) {
		return nil, false
	}
	return r, true
}

func stripQuery(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

func pathOf(u string) string {
	p, err := url.Parse(stripQuery(strings.NewReplacer("{{", "", "}}", "").Replace(u)))
	if err != nil {
		return stripQuery(u)
	}
	return p.Path
}

// output is the function's output shape and marks the step it comes from.
func (c *compiler) output() *Schema {
	for i := len(c.steps) - 1; i >= 0; i-- {
		s := &c.steps[i]
		if s.Result && s.Expect != nil && s.Expect.Schema != nil {
			return s.Expect.Schema
		}
	}
	for i := len(c.steps) - 1; i >= 0; i-- {
		s := &c.steps[i]
		switch s.Action {
		case ActExtract:
			s.Result = true
			return &Schema{Type: "string"}
		case ActQuery:
			s.Result = true
			return QuerySchema()
		}
	}
	return &Schema{Type: "null"}
}

// QuerySchema is the shape of a query step's answer.
func QuerySchema() *Schema {
	return &Schema{Type: "object", Required: []string{"count", "items"}, Properties: map[string]*Schema{
		"count": {Type: "integer"},
		"items": {Type: "array", Items: &Schema{Type: "object", Required: []string{"tag"}, Properties: map[string]*Schema{
			"tag": {Type: "string"}, "text": {Type: "string"}, "attrs": {Type: "object"},
		}}},
	}}
}
