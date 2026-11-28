// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// maxBody caps the response body expect.request.json reads.
const maxBody = 2 << 20

// expectCount waits until exactly count visible elements match.
func (x *runner) expectCount(ctx context.Context, e Expect) error {
	expr := fmt.Sprintf(`(() => { const vis = %s; return [...document.querySelectorAll(%s)].filter(vis).length })()`, visibleJS, js(e.Selector))
	want := *e.Count
	got := -1
	for {
		v, err := x.eval(ctx, expr, false)
		if err != nil && !transient(err) && ctx.Err() == nil {
			return err
		}
		if n, ok := v.(float64); ok {
			got = int(n)
			if got == want {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if got < 0 {
				return fmt.Errorf("%s: could not count matches", e.Selector)
			}
			return fmt.Errorf("%s matched %d visible elements, want %d", e.Selector, got, want)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// expectAttribute waits until the first element matching the selector has
// the attribute (with the value, when given), or, with absent, until it
// doesn't.
func (x *runner) expectAttribute(ctx context.Context, e Expect) error {
	a := e.Attribute
	expr := fmt.Sprintf(`(() => { const el = document.querySelector(%s); if (!el) return null; return el.hasAttribute(%s) ? el.getAttribute(%s) : false })()`,
		js(e.Selector), js(a.Name), js(a.Name))
	last := "no element matched"
	for {
		v, err := x.eval(ctx, expr, false)
		if err != nil && !transient(err) && ctx.Err() == nil {
			return err
		}
		has := false
		switch t := v.(type) {
		case string:
			has = a.Value == nil || t == *a.Value
			last = fmt.Sprintf("%s is %q", a.Name, x.s.cut(t, 200))
		case bool:
			last = "it has no " + a.Name
		}
		if v != nil && has != e.Absent {
			return nil
		}
		select {
		case <-ctx.Done():
			want := a.Name
			if a.Value != nil {
				want = fmt.Sprintf("%s=%q", a.Name, *a.Value)
			}
			if e.Absent {
				return fmt.Errorf("%s still has %s", e.Selector, want)
			}
			return fmt.Errorf("%s never had %s (%s)", e.Selector, want, last)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// expectRole waits until the accessibility tree has a node with the role
// (and accessible name, when given), or, with absent, until it has none.
func (x *runner) expectRole(ctx context.Context, e Expect) error {
	what := "role " + e.Role
	if e.Name != "" {
		what += fmt.Sprintf(" named %q", e.Name)
	}
	for {
		n, err := x.countRole(ctx, e.Role, e.Name)
		if err != nil && !transient(err) && ctx.Err() == nil {
			return err
		}
		if err == nil && (n > 0) != e.Absent {
			return nil
		}
		select {
		case <-ctx.Done():
			if e.Absent {
				return fmt.Errorf("%s is still on the page", what)
			}
			return fmt.Errorf("%s never appeared", what)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (x *runner) countRole(ctx context.Context, role, name string) (int, error) {
	var doc struct {
		Root struct {
			BackendNodeID int `json:"backendNodeId"`
		} `json:"root"`
	}
	if err := x.c.call(ctx, x.page, "DOM.getDocument", map[string]int{"depth": 0}, &doc); err != nil {
		return 0, err
	}
	params := map[string]any{"backendNodeId": doc.Root.BackendNodeID, "role": role}
	if name != "" {
		params["accessibleName"] = name
	}
	var r struct {
		Nodes []struct {
			Ignored bool `json:"ignored"`
		} `json:"nodes"`
	}
	if err := x.c.call(ctx, x.page, "Accessibility.queryAXTree", params, &r); err != nil {
		return 0, err
	}
	n := 0
	for _, node := range r.Nodes {
		if !node.Ignored {
			n++
		}
	}
	return n, nil
}

// urlPattern matches request URLs against an expect.request url: resolved
// against the target, * matching any run of characters, and the query
// ignored unless the pattern has one.
type urlPattern struct {
	re        *regexp.Regexp
	withQuery bool
}

func compileURL(target *url.URL, pattern string) (urlPattern, error) {
	p := pattern
	if !strings.Contains(p, "://") {
		if !strings.HasPrefix(p, "/") {
			return urlPattern{}, fmt.Errorf("expect.request.url %q must be a path (/api/...) or a full URL", pattern)
		}
		p = Origin(target) + p
	}
	parts := strings.Split(p, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	re, err := regexp.Compile("^" + strings.Join(parts, ".*") + "$")
	if err != nil {
		return urlPattern{}, err
	}
	return urlPattern{re: re, withQuery: strings.Contains(p, "?")}, nil
}

func (p urlPattern) match(raw string) bool {
	if !p.withQuery {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			raw = raw[:i]
		}
	} else if i := strings.IndexByte(raw, '#'); i >= 0 {
		raw = raw[:i]
	}
	return p.re.MatchString(raw)
}

// expectRequest waits for a request since the last goto, click, fill or
// script step that matches the method and url and was answered with the
// status, then checks its JSON body.
func (x *runner) expectRequest(ctx context.Context, r RequestExpect) error {
	pat, err := compileURL(x.target, r.URL)
	if err != nil {
		return err
	}
	what := strings.TrimSpace(strings.ToUpper(r.Method) + " " + r.URL)
	var problem string
	checked := map[string]bool{}
	for {
		type cand struct{ id, url string }
		var ready []cand
		var seen []string
		x.mu.Lock()
		for _, n := range x.net[min(x.netMark, len(x.net)):] {
			if !pat.match(n.url) {
				if len(seen) < 5 {
					seen = append(seen, n.method+" "+MaskURL(n.url))
				}
				continue
			}
			if r.Method != "" && !strings.EqualFold(n.method, r.Method) {
				continue
			}
			if !n.answered {
				problem = "it was sent but not answered"
				continue
			}
			if r.Status != 0 && n.status != r.Status {
				problem = fmt.Sprintf("it was answered %d, want %d", n.status, r.Status)
				continue
			}
			if r.JSON == nil {
				x.mu.Unlock()
				return nil
			}
			if n.done && n.err == "" && !checked[n.id+n.url] {
				ready = append(ready, cand{n.id, n.url})
			} else if !n.done {
				problem = "its body had not arrived"
			}
		}
		x.mu.Unlock()
		for _, c := range ready {
			checked[c.id+c.url] = true
			err := x.checkBody(ctx, c.id, *r.JSON)
			if err == nil {
				return nil
			}
			problem = err.Error()
		}
		select {
		case <-ctx.Done():
			if problem != "" {
				return fmt.Errorf("%s: %s", what, x.s.text(problem))
			}
			msg := fmt.Sprintf("no request matched %s", what)
			if len(seen) > 0 {
				msg += " (saw " + strings.Join(seen, ", ") + ")"
			}
			return errors.New(x.s.text(msg))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// checkBody reads a response's body and compares the value at the path.
func (x *runner) checkBody(ctx context.Context, id string, j JSONExpect) error {
	var b struct {
		Body   string `json:"body"`
		Base64 bool   `json:"base64Encoded"`
	}
	if err := x.c.call(ctx, x.page, "Network.getResponseBody", map[string]string{"requestId": id}, &b); err != nil {
		return errors.New("its body could not be read")
	}
	body := []byte(b.Body)
	if b.Base64 {
		var err error
		if body, err = base64.StdEncoding.DecodeString(b.Body); err != nil {
			return errors.New("its body could not be read")
		}
	}
	if len(body) > maxBody {
		return fmt.Errorf("its body is over %d MB", maxBody>>20)
	}
	var doc, want any
	if json.Unmarshal(body, &doc) != nil {
		return errors.New("its body is not JSON")
	}
	if err := json.Unmarshal(j.Equals, &want); err != nil {
		return errors.New("expect.request.json.equals is not JSON")
	}
	got, ok := jsonAt(doc, j.Path)
	if !ok {
		return fmt.Errorf("its body has no %s", j.Path)
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		return fmt.Errorf("%s is %s, want %s", j.Path, x.s.cut(string(g), 200), x.s.cut(string(j.Equals), 200))
	}
	return nil
}

// jsonAt follows a dotted path (keys, and indexes into arrays).
func jsonAt(v any, path string) (any, bool) {
	for _, k := range strings.Split(path, ".") {
		switch t := v.(type) {
		case map[string]any:
			var ok bool
			if v, ok = t[k]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			v = t[i]
		default:
			return nil, false
		}
	}
	return v, true
}
