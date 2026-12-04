// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/redact"
)

// Preview limits.
const (
	maxFields     = 50
	maxValue      = 200
	maxText       = 512
	maxHeaders    = 40
	maxPreviewSum = 2048
)

// URL masks credentials and secret-looking query values in a request URL.
func URL(raw string) string { return redact.URL(raw) }

// Host is the URL's host (and port when not the default), "" when it does
// not parse.
func Host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// Headers lists request headers sorted by name, with credential and
// secret-looking values masked and long values cut, and counts the ones
// past the limit.
func Headers(h map[string]string) (list []contract.ActionHeader, omitted int) {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	out := make([]contract.ActionHeader, 0, min(len(names), maxHeaders))
	for _, k := range names {
		if len(out) == maxHeaders {
			return out, len(names) - maxHeaders
		}
		v := h[k]
		switch {
		case redact.Header(k):
			v = redact.Mask
		case strings.EqualFold(k, "Referer"):
			v = redact.URL(v)
		default:
			v = maskCards(clip(v, maxValue))
		}
		out = append(out, contract.ActionHeader{Name: k, Value: v})
	}
	return out, 0
}

// overrideHeaders ask a server to treat a request as another method.
var overrideHeaders = []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"}

// MethodOverride is the method a request asks the server to use instead of
// its own, upper cased: a method-override header, or a _method query
// parameter; "" when it asks for none.
func MethodOverride(h map[string]string, raw string) string {
	for _, n := range overrideHeaders {
		if v := strings.TrimSpace(header(h, n)); v != "" {
			return strings.ToUpper(clip(v, 32))
		}
	}
	if u, err := url.Parse(raw); err == nil {
		if v := strings.TrimSpace(u.Query().Get("_method")); v != "" {
			return strings.ToUpper(clip(v, 32))
		}
	}
	return ""
}

func header(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// Body previews a request body. present says whether the request has one;
// body is nil when Chromium did not hand it over (a large upload).
func Body(headers map[string]string, present bool, body []byte) *contract.ActionBody {
	if !present {
		return nil
	}
	ct := header(headers, "Content-Type")
	b := &contract.ActionBody{ContentType: clip(ct, maxValue), Bytes: len(body)}
	if body == nil {
		b.Kind = "unavailable"
		if n, err := strconv.Atoi(header(headers, "Content-Length")); err == nil {
			b.Bytes = n
		}
		return b
	}
	media, params, _ := mime.ParseMediaType(ct)
	switch {
	case media == "application/x-www-form-urlencoded":
		b.Kind = "form"
		form(b, body)
	case media == "multipart/form-data" && params["boundary"] != "":
		b.Kind = "multipart"
		parts(b, body, params["boundary"])
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		var v any
		d := json.NewDecoder(bytes.NewReader(body))
		d.UseNumber()
		if d.Decode(&v) == nil {
			b.Kind = "json"
			walk(b, "", v)
			// Anything after the first value (a second object, say) is not
			// in the fields, and a server may read it.
			var rest json.RawMessage
			b.TrailingData = d.Decode(&rest) != io.EOF
			break
		}
		fallthrough
	case strings.HasPrefix(media, "text/") || media == "" && utf8.Valid(body):
		b.Kind = "text"
		s := string(body)
		if !utf8.ValidString(s) {
			s = strings.ToValidUTF8(s, "?")
		}
		if len(s) > maxText {
			s, b.Truncated = clip(s, maxText), true
		}
		b.Text = maskCards(s)
	default:
		b.Kind = "binary"
	}
	return b
}

func form(b *contract.ActionBody, body []byte) {
	// Some servers also split pairs on ";": the preview splits on "&" only,
	// so a ";" is flagged.
	b.TrailingData = strings.Contains(string(body), ";")
	for _, pair := range strings.Split(string(body), "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		if dk, err := url.QueryUnescape(k); err == nil {
			k = dk
		}
		if dv, err := url.QueryUnescape(v); err == nil {
			v = dv
		}
		if !add(b, k, v) {
			return
		}
	}
}

func parts(b *contract.ActionBody, body []byte, boundary string) {
	r := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := r.NextPart()
		if err != nil {
			if err != io.EOF {
				b.Truncated = true
			}
			return
		}
		data, _ := io.ReadAll(io.LimitReader(p, 1<<20))
		name := p.FormName()
		var ok bool
		if fn := p.FileName(); fn != "" {
			ok = add(b, name, fmt.Sprintf("file %q (%d bytes)", clip(fn, 100), len(data)))
		} else {
			ok = add(b, name, string(data))
		}
		if !ok {
			return
		}
	}
}

func walk(b *contract.ActionBody, path string, v any) bool {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if redact.Field.MatchString(k) {
				if !addMasked(b, p) {
					return false
				}
				continue
			}
			if !walk(b, p, x[k]) {
				return false
			}
		}
		return true
	case []any:
		for i, e := range x {
			if !walk(b, fmt.Sprintf("%s[%d]", path, i), e) {
				return false
			}
		}
		return true
	case nil:
		return add(b, path, "null")
	case json.Number:
		return add(b, path, x.String())
	default:
		return add(b, path, fmt.Sprint(x))
	}
}

// add appends a field, masking it when its name or value looks secret. Past
// the preview's limits it only counts the field in FieldsOmitted. It
// reports whether to go on (always: the count covers every field).
func add(b *contract.ActionBody, name, value string) bool {
	leaf := name
	if i := strings.LastIndexAny(leaf, ".]"); i >= 0 && i+1 < len(leaf) {
		leaf = leaf[i+1:]
	}
	if redact.Field.MatchString(leaf) || card(value) {
		return addMasked(b, name)
	}
	if len(b.Fields) >= maxFields || used(b) > maxPreviewSum {
		b.Truncated = true
		b.FieldsOmitted++
		return true
	}
	v := maskCards(clip(value, maxValue))
	if len(v) < len(value) {
		b.Truncated = true
	}
	b.Fields = append(b.Fields, contract.ActionField{Name: clip(name, maxValue), Value: v})
	return true
}

func addMasked(b *contract.ActionBody, name string) bool {
	if len(b.Fields) >= maxFields {
		b.Truncated = true
		b.FieldsOmitted++
		return true
	}
	b.Fields = append(b.Fields, contract.ActionField{Name: clip(name, maxValue), Value: redact.Mask, Masked: true})
	return true
}

func used(b *contract.ActionBody) int {
	n := 0
	for _, f := range b.Fields {
		n += len(f.Name) + len(f.Value)
	}
	return n
}

// clip cuts s to at most n bytes on a rune boundary, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

var cardRun = regexp.MustCompile(`\d(?:[ -]?\d){12,18}`)

// card reports whether s is, as a whole, a payment card number: 13 to 19
// digits (spaces or dashes allowed between them) passing the Luhn check.
func card(s string) bool {
	s = strings.TrimSpace(s)
	m := cardRun.FindString(s)
	return m != "" && m == s && luhn(m)
}

// maskCards masks every card-number-looking run inside s.
func maskCards(s string) string {
	return cardRun.ReplaceAllStringFunc(s, func(m string) string {
		if luhn(m) {
			return redact.Mask
		}
		return m
	})
}

func luhn(s string) bool {
	sum, n, double := 0, 0, false
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
		n++
	}
	return n >= 13 && n <= 19 && sum%10 == 0
}

// Summary is one deterministic sentence describing a: what it does, where,
// with which fields, from which element, and the rule that held it.
func Summary(a contract.Action) string {
	where := a.Host
	if u, err := url.Parse(a.URL); err == nil {
		where = u.Host + clip(u.EscapedPath(), 60)
	}
	var verb string
	switch {
	case a.ResourceType == "Document" && a.Method == "POST":
		verb = "Submits a form to " + where
	case a.ResourceType == "Document":
		verb = "Opens " + where + " (" + a.Method + ")"
	case a.ResourceType == "Ping":
		verb = "Sends a beacon to " + where
	case a.Method == "DELETE":
		verb = "Sends a DELETE request to " + where
	case a.Method == "PUT" || a.Method == "PATCH":
		verb = "Sends an update (" + a.Method + ") to " + where
	default:
		verb = "Sends a " + a.Method + " request to " + where
	}
	s := verb
	if a.Body != nil {
		switch {
		case len(a.Body.Fields) > 0:
			names := make([]string, 0, 5)
			for i, f := range a.Body.Fields {
				if i == 5 {
					break
				}
				n := f.Name
				if f.Masked {
					n += " (redacted)"
				}
				names = append(names, n)
			}
			s += " with " + list(names)
			if extra := len(a.Body.Fields) - len(names) + a.Body.FieldsOmitted; extra > 0 {
				s += fmt.Sprintf(" and %d more field%s", extra, plural(extra))
			}
		case a.Body.Kind == "unavailable":
			s += " with a large body"
		case a.Body.Bytes > 0:
			s += fmt.Sprintf(" with a %d-byte %s body", a.Body.Bytes, a.Body.Kind)
		}
	}
	if a.Element != "" {
		s += ", from " + a.Element
	}
	s += "."
	for _, w := range a.Warnings {
		s += " It " + w + "."
	}
	if a.Rule != "" {
		s += " Matched " + a.Rule + "."
	}
	if t := a.Transaction; t != nil {
		if t.Kind == "x402" {
			s += " The site asks for an x402 payment of " + t.Amount + " " + t.Currency + "."
		} else {
			s += " It pays " + t.Amount + " " + t.Currency + " (" + t.Source + ")."
		}
	}
	return s
}

func list(s []string) string {
	switch len(s) {
	case 0:
		return ""
	case 1:
		return s[0]
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
