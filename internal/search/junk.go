// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"strings"
	"unicode"
)

// stopwords are left out when checking that results mention the query.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for are was were what which who whom whose when where why how
		did does done has have had his her hers its their them they this that these those with from into
		onto than then there here been being about after before during over under between also only
		name named called many much more most some any each other such same very can could would should
		will shall may might must not nor but yet out off per via you your our ours year years first
		last one two three four five six seven eight nine ten`) {
		stopwords[w] = true
	}
}

// terms are the query's words that a relevant result should mention.
func terms(query string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len([]rune(w)) < 3 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

func text(h Hit) string {
	return strings.ToLower(h.Title + " " + h.Snippet + " " + strings.Join(h.Excerpts, " ") + " " + h.URL)
}

func mentions(t, term string) bool {
	if strings.Contains(t, term) {
		return true
	}
	// A shared stem is enough: "olympic" for "olympics", "elected" for "election".
	r := []rune(term)
	return len(r) >= 7 && strings.Contains(t, string(r[:5]))
}

// Junk reports whether a result list has nothing to do with the query: of
// its first ten results, fewer than three in ten mention any of the query's
// words. Measured on twenty factual questions, results from a working
// engine almost always mention them, while an engine returning unrelated
// pages (dictionary entries, shopping, videos for single words of the
// question) mentions none.
func Junk(query string, hits []Hit) bool {
	ts := terms(query)
	if len(ts) == 0 || len(hits) == 0 {
		return false
	}
	top := hits[:min(len(hits), 10)]
	var relevant int
	for _, h := range top {
		t := text(h)
		for _, term := range ts {
			if mentions(t, term) {
				relevant++
				break
			}
		}
	}
	return relevant*10 < len(top)*3
}

// answers reports whether the first ten results mention the answer.
func answers(hits []Hit, answer string) bool {
	for _, h := range hits[:min(len(hits), 10)] {
		if strings.Contains(text(h), answer) {
			return true
		}
	}
	return false
}
