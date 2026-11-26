// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package functions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

const (
	// redacted replaces a secret in logs and error messages.
	redacted = "[REDACTED]"
	// minSecret is the shortest secret value redacted at all; shorter ones
	// would blank out ordinary text.
	minSecret = 4
	// minPart is the shortest line, JSON field or encoded fragment of a
	// secret that is redacted on its own.
	minPart = 8
	// maxHeld caps the log lines held back to match a multi-line secret; a
	// secret with more lines is still redacted line by line.
	maxHeld = 256
)

// redactor removes secret values from a job's log lines and messages. Besides
// each whole value it removes the forms a function is likely to print one in:
// its JSON-escaped, base64 and URL-encoded forms, each of its lines (a PEM key
// printed in pieces) and, for a JSON value such as a service-account key, each
// of its string fields. A multi-line value printed whole spans several log
// lines, so up to maxHeld lines are held back until the whole value can be
// matched across them.
type redactor struct {
	forms []string // single-line forms, longest first
	multi []string // multi-line values, longest first
	held  []string // lines not yet released
	keep  int      // lines to hold back: one less than the longest multi value
}

func newRedactor(values []string) *redactor {
	r := &redactor{}
	seen := map[string]bool{}
	add := func(s string, minLen int) {
		if len(s) >= minLen && !seen[s] && !strings.Contains(s, "\n") {
			seen[s] = true
			r.forms = append(r.forms, s)
		}
	}
	var addValue func(v string, minLen int, depth int)
	addValue = func(v string, minLen int, depth int) {
		v = strings.ReplaceAll(v, "\r\n", "\n")
		if len(v) < minLen {
			return
		}
		add(v, minLen)
		add(jsonEscape(v), minLen)
		add(url.QueryEscape(v), minLen)
		add(url.PathEscape(v), minLen)
		add(uriComponent(v), minLen)
		for _, f := range base64Forms([]byte(v)) {
			add(f, minPart)
		}
		if trimmed := strings.Trim(v, "\n"); strings.Contains(trimmed, "\n") {
			if lines := strings.Count(trimmed, "\n") + 1; lines <= maxHeld && !seen["\n"+trimmed] {
				seen["\n"+trimmed] = true
				r.multi = append(r.multi, trimmed)
				r.keep = max(r.keep, lines-1)
			}
			for line := range strings.SplitSeq(trimmed, "\n") {
				add(strings.TrimSpace(line), minPart)
			}
		}
		if depth < 2 {
			var doc any
			if json.Unmarshal([]byte(v), &doc) == nil {
				for _, leaf := range stringLeaves(doc, nil) {
					addValue(leaf, minPart, depth+1)
				}
			}
		}
	}
	for _, v := range values {
		addValue(v, minSecret, 0)
	}
	longestFirst := func(a, b string) int { return len(b) - len(a) }
	slices.SortFunc(r.forms, longestFirst)
	slices.SortFunc(r.multi, longestFirst)
	return r
}

// uriComponent is v as JavaScript's encodeURIComponent writes it, the usual
// way function code puts a value in a URL: like QueryEscape, but a space is
// %20. (encodeURIComponent also leaves !*'() alone; secrets rarely hold them.)
func uriComponent(v string) string {
	return strings.ReplaceAll(url.QueryEscape(v), "+", "%20")
}

// jsonEscape is v as it appears inside a JSON string.
func jsonEscape(v string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	s := strings.TrimSuffix(b.String(), "\n")
	return s[1 : len(s)-1]
}

// base64Forms returns the value's standard and URL-safe encodings, padded and
// not, and for each of the three alignments the value can have inside a longer
// encoded stream, the run of characters that depends only on the value.
func base64Forms(v []byte) []string {
	var out []string
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		out = append(out, enc.EncodeToString(v), enc.WithPadding(base64.NoPadding).EncodeToString(v))
		for k := range 3 {
			s := enc.EncodeToString(append(make([]byte, k), v...))
			first := (k + 2) / 3     // first group lying wholly inside the value
			last := (k + len(v)) / 3 // groups before this one end inside it
			if last > first {
				out = append(out, s[first*4:last*4])
			}
		}
	}
	return out
}

func stringLeaves(v any, out []string) []string {
	switch t := v.(type) {
	case string:
		out = append(out, t)
	case map[string]any:
		for _, x := range t {
			out = stringLeaves(x, out)
		}
	case []any:
		for _, x := range t {
			out = stringLeaves(x, out)
		}
	}
	return out
}

// text redacts a message that may span several lines.
func (r *redactor) text(s string) string {
	for _, v := range r.multi {
		s = strings.ReplaceAll(s, v, redacted)
	}
	for _, v := range r.forms {
		s = strings.ReplaceAll(s, v, redacted)
	}
	return s
}

// line takes the next log line and returns the lines now safe to release.
func (r *redactor) line(s string) []string {
	if r.keep == 0 {
		return []string{r.text(s)}
	}
	r.held = append(r.held, s)
	if joined := strings.Join(r.held, "\n"); strings.ContainsAny(joined, "\n") {
		replaced := joined
		for _, v := range r.multi {
			replaced = strings.ReplaceAll(replaced, v, redacted)
		}
		if replaced != joined {
			r.held = strings.Split(replaced, "\n")
		}
	}
	if len(r.held) <= r.keep {
		return nil
	}
	n := len(r.held) - r.keep
	out := make([]string, n)
	for i, l := range r.held[:n] {
		out[i] = r.text(l)
	}
	r.held = append(r.held[:0], r.held[n:]...)
	return out
}

// flush releases the lines still held.
func (r *redactor) flush() []string {
	out := make([]string, len(r.held))
	for i, l := range r.held {
		out[i] = r.text(l)
	}
	r.held = nil
	return out
}
