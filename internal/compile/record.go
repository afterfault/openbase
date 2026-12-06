// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"encoding/json"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/redact"
)

// Typed is a value an agent typed or chose during a recorded run. It is
// held in memory only, to find where the page sent it; the id stands in
// for it in what is stored.
type Typed struct {
	ID     string
	Value  string
	Secret bool
}

// KindOf says what a typed value looks like, for its input's type.
func KindOf(v string) string {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "text"
	case isNumber(v):
		return "number"
	case strings.Contains(v, "@") && validEmail(v):
		return "email"
	case dateRe.MatchString(v):
		return "date"
	case strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://"):
		return "url"
	}
	return "text"
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func isNumber(v string) bool {
	if len(v) > 1 && v[0] == '0' && v[1] != '.' {
		return false // a code with a leading zero is text
	}
	return IsFinite(v) && len(v) <= 15
}

func validEmail(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && a.Address == v
}

// Headers a page sets on every request or that describe the transfer: left
// out of a call template, the browser sets them again.
var dropHeaders = map[string]bool{"cookie": true, "user-agent": true, "referer": true, "origin": true, "host": true,
	"content-length": true, "accept-encoding": true, "accept-language": true, "connection": true, "pragma": true,
	"cache-control": true, "priority": true, "dnt": true}

// Limits on what a call keeps.
const (
	maxCallBody   = 16 << 10
	MaxCalls      = 20
	minFreshValue = 8
	numMark       = "@@openbase-num:"
)

// NoCapture is why a call recorded without compile capture is opaque.
const NoCapture = "the run was recorded without compile capture (run_start compile:true), so only the call's shape was kept"

// ShapeCall is what a run recorded without compile capture keeps of a
// call: its method, the address without query or fragment, its type and
// status, and its body's field names and types. No value is kept.
func ShapeCall(r browser.Request) Call {
	c := Call{At: r.Started, Method: strings.ToUpper(r.Method), Type: r.Type, Status: r.Status, Mime: r.MimeType, Opaque: []string{NoCapture}}
	if u, err := url.Parse(r.URL); err == nil {
		c.URL = u.Scheme + "://" + u.Host + u.EscapedPath()
	}
	ct := ""
	for k, v := range r.ReqHeaders {
		if strings.EqualFold(k, "content-type") {
			ct = strings.ToLower(v)
		}
	}
	switch {
	case r.PostData == "" || len(r.PostData) > maxCallBody:
	case strings.Contains(ct, "json") || (ct == "" && json.Valid([]byte(r.PostData))):
		c.BodyKind = "json"
		dec := json.NewDecoder(strings.NewReader(r.PostData))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil {
			c.BodyShape = Infer(v)
		}
	case strings.Contains(ct, "x-www-form-urlencoded"):
		c.BodyKind = "form"
		if q, err := url.ParseQuery(r.PostData); err == nil {
			c.BodyShape = &Schema{Type: "object", Properties: map[string]*Schema{}}
			for k := range q {
				c.BodyShape.Properties[k] = &Schema{Type: "string"}
			}
		}
	default:
		c.BodyKind = "text"
	}
	return c
}

// TemplateCall turns a request the page made into a call template:
// values from typed become {{tN}} placeholders, values the page holds for
// its own requests become {{fresh:kind:name}}, and anything that carries
// a credential the page does not hold, or a secret field's value, makes
// the call opaque. Response is the response body, when it was read; only
// its shape is kept.
func TemplateCall(r browser.Request, typed []Typed, page []browser.PageValue, response []byte) Call {
	c := Call{At: r.Started, Method: strings.ToUpper(r.Method), Type: r.Type, Status: r.Status, Mime: r.MimeType}
	t := &templater{typed: typed, page: page}
	u, err := url.Parse(r.URL)
	if err != nil {
		c.URL = redact.URL(r.URL)
		t.note("the URL does not parse")
	} else {
		if u.User != nil {
			t.note("the URL carries a user name")
			u.User = nil
		}
		// A secret in the path (an OTP or a PIN in a route) is never kept.
		for _, ty := range t.typed {
			if !ty.Secret || ty.Value == "" {
				continue
			}
			if slices.Contains(strings.Split(u.Path, "/"), ty.Value) || (len(ty.Value) >= 4 && strings.Contains(u.Path, ty.Value)) {
				t.note("the URL path carries a value typed into a secret field")
				u.Path, u.RawPath = strings.ReplaceAll(u.Path, ty.Value, redact.Mask), ""
			}
		}
		if u.RawQuery != "" {
			parts := strings.Split(u.RawQuery, "&")
			for i, p := range parts {
				k, v, ok := strings.Cut(p, "=")
				if !ok {
					continue
				}
				name, _ := url.QueryUnescape(k)
				val, err := url.QueryUnescape(v)
				if err != nil {
					val = v
				}
				if tv, ok := t.value(name, val); ok {
					parts[i] = escapeBraces(k) + "=" + tv
				} else {
					parts[i] = escapeBraces(p)
				}
			}
			u.RawQuery = strings.Join(parts, "&")
		}
		u.Fragment = ""
		c.URL = u.String()
	}
	names := make([]string, 0, len(r.ReqHeaders))
	for k := range r.ReqHeaders {
		names = append(names, k)
	}
	sort.Strings(names)
	ct := ""
	for _, k := range names {
		lk := strings.ToLower(k)
		v := r.ReqHeaders[k]
		if lk == "content-type" {
			ct = strings.ToLower(v)
		}
		if dropHeaders[lk] || strings.HasPrefix(lk, "sec-") || strings.HasPrefix(lk, ":") {
			continue
		}
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		if tv, ok := t.value(lk, v); ok {
			c.Headers[lk] = tv
			continue
		}
		c.Headers[lk] = escapeBraces(v)
	}
	switch {
	case r.PostData == "":
	case len(r.PostData) > maxCallBody:
		t.note("the request body is too large to keep")
	case strings.Contains(ct, "json") || (ct == "" && json.Valid([]byte(r.PostData))):
		c.BodyKind = "json"
		var v any
		dec := json.NewDecoder(strings.NewReader(r.PostData))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.note("the JSON body does not parse")
			break
		}
		if m, ok := v.(map[string]any); ok {
			if q, ok := m["query"].(string); ok {
				c.GraphQL = graphQLOp(q)
			}
		}
		v = t.walk("", v)
		out, _ := json.Marshal(v)
		c.Body = t.unmark(string(out))
	case strings.Contains(ct, "x-www-form-urlencoded"):
		c.BodyKind = "form"
		parts := strings.Split(r.PostData, "&")
		for i, p := range parts {
			k, v, ok := strings.Cut(p, "=")
			if !ok {
				continue
			}
			name, _ := url.QueryUnescape(k)
			val, err := url.QueryUnescape(strings.ReplaceAll(v, "+", " "))
			if err != nil {
				val = v
			}
			if tv, ok := t.value(name, val); ok {
				parts[i] = escapeBraces(k) + "=" + tv
			} else {
				parts[i] = escapeBraces(p)
			}
		}
		c.Body = strings.Join(parts, "&")
	default:
		c.BodyKind = "text"
		t.note("the request body is not JSON or a form")
	}
	c.Opaque = t.opaque
	if c.Opaque != nil {
		// An opaque call is kept to explain the step, without its values.
		c.Body = ""
		c.URL = redact.URL(c.URL)
		for k, v := range c.Headers {
			if redact.Header(k) && !strings.HasPrefix(v, "{{") {
				c.Headers[k] = redact.Mask
			}
		}
	}
	if len(response) > 0 && JSONResponse(r) {
		var v any
		if json.Unmarshal(response, &v) == nil {
			c.Response = Infer(v)
		}
	}
	return c
}

func graphQLOp(q string) string {
	q = strings.TrimSpace(q)
	switch {
	case strings.HasPrefix(q, "mutation"):
		return "mutation"
	case strings.HasPrefix(q, "subscription"):
		return "subscription"
	}
	return "query"
}

type templater struct {
	typed  []Typed
	page   []browser.PageValue
	opaque []string
}

// value is the template for a value sent under a name: a placeholder for a
// typed or page value, or the value itself. ok is false to keep it as it
// was sent; a value that carries a secret makes the call opaque.
func (t *templater) value(name, v string) (string, bool) {
	if v == "" {
		return "", false
	}
	for _, ty := range t.typed {
		if ty.Value == "" || ty.Value != v {
			continue
		}
		if ty.Secret {
			t.note(fmt.Sprintf("%s carries a value typed into a secret field", name))
			return redact.Mask, true
		}
		return "{{" + ty.ID + "}}", true
	}
	if len(v) >= minFreshValue {
		for _, p := range t.page {
			if p.Value == v {
				return "{{fresh:" + p.Kind + ":" + p.Name + "}}", true
			}
		}
	}
	for _, ty := range t.typed {
		if ty.Secret && len(ty.Value) >= 4 && strings.Contains(v, ty.Value) {
			t.note(fmt.Sprintf("%s carries a value typed into a secret field", name))
			return redact.Mask, true
		}
	}
	if name != "" && (redact.Field.MatchString(name) || (redact.Header(name) && !harmlessHeader(name))) {
		t.note(fmt.Sprintf("%s carries a credential the page does not show", name))
		return redact.Mask, true
	}
	return "", false
}

func harmlessHeader(name string) bool {
	return name == "content-type" || name == "accept" || name == "x-requested-with"
}

func (t *templater) note(s string) {
	for _, o := range t.opaque {
		if o == s {
			return
		}
	}
	t.opaque = append(t.opaque, s)
}

// walk templates a decoded JSON body. A number the agent typed becomes a
// marker string, put back as {{tN|num}} after the body is encoded.
func (t *templater) walk(name string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[escapeBraces(k)] = t.walk(k, val)
		}
		return out
	case []any:
		for i, val := range x {
			x[i] = t.walk(name, val)
		}
		return x
	case string:
		if tv, ok := t.value(name, x); ok {
			return tv
		}
		return escapeBraces(x)
	case json.Number:
		for _, ty := range t.typed {
			if ty.Secret && ty.Value != "" && (ty.Value == x.String() || (len(ty.Value) >= 4 && strings.Contains(x.String(), ty.Value))) {
				t.note(fmt.Sprintf("%s carries a value typed into a secret field", name))
				return redact.Mask
			}
		}
		if name != "" && redact.Field.MatchString(name) {
			t.note(fmt.Sprintf("%s carries a credential the page does not show", name))
			return redact.Mask
		}
		for _, ty := range t.typed {
			if !ty.Secret && ty.Value != "" && ty.Value == x.String() && len(ty.Value) >= 2 {
				return numMark + ty.ID + "@@"
			}
		}
		return x
	}
	return v
}

func (t *templater) unmark(body string) string {
	for _, ty := range t.typed {
		body = strings.ReplaceAll(body, strconv.Quote(numMark+ty.ID+"@@"), "{{"+ty.ID+"|num}}")
	}
	return body
}

// Recorder gathers what a recorded step needs for compiling (see
// Capture). It lives on an MCP connection, per session: the values typed
// so far, in memory only, and the network log's cursor.
type Recorder struct {
	Typed  []Typed
	Cursor int64
	next   int
}

// Note remembers a value typed or chosen and returns its id.
func (r *Recorder) Note(value string, secret bool) string {
	for _, t := range r.Typed {
		if t.Value == value && t.Secret == secret {
			return t.ID
		}
	}
	r.next++
	id := "t" + strconv.Itoa(r.next)
	r.Typed = append(r.Typed, Typed{ID: id, Value: value, Secret: secret})
	if len(r.Typed) > 50 {
		r.Typed = r.Typed[len(r.Typed)-50:]
	}
	return id
}

// Relevant reports whether a request belongs in a step's capture: an XHR
// or fetch that finished with a response, not to an analytics endpoint.
func Relevant(r browser.Request) bool {
	if r.Status == 0 || r.Failure != "" || r.Canceled {
		return false
	}
	low := strings.ToLower(r.URL)
	for _, s := range []string{"google-analytics", "googletagmanager", "/collect", "doubleclick", "segment.io", "/beacon", "sentry", "hotjar", "mixpanel", "/analytics", "/telemetry", "/rum"} {
		if strings.Contains(low, s) {
			return false
		}
	}
	return true
}

// JSONResponse reports whether a request's answer is JSON.
func JSONResponse(r browser.Request) bool {
	return strings.Contains(strings.ToLower(r.MimeType), "json")
}
