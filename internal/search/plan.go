// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// Query planning. A question that joins several facts ("the king of England
// when Isaac Newton published the Principia") rarely finds every page it
// needs as one query on a general web engine: the engine matches the whole
// sentence and returns pages about none of its parts. Plan splits such a
// question into short keyword queries, one per part, with plain text rules
// (no language model); RunPlanned searches the question and its parts at
// once, then merges the results and ranks them against the whole question.

// Plan modes, set with OPENBASE_SEARCH_PLAN.
const (
	// PlanAuto plans long multi-part questions on the built-in engines.
	// Hosted providers get the query as sent: they read whole questions
	// and charge per call.
	PlanAuto = "auto"
	// PlanOff never plans: every query is searched as sent.
	PlanOff = "off"
	// PlanAlways plans every query that splits into parts, on any backend.
	PlanAlways = "always"
)

// PlanModes are the accepted OPENBASE_SEARCH_PLAN values.
var PlanModes = []string{PlanAuto, PlanOff, PlanAlways}

var (
	// planMinTerms is the fewest content words a query needs before auto
	// mode plans it. Short questions behave as before.
	planMinTerms = 10
	// maxSubQueries is the most keyword queries a plan adds to the query.
	maxSubQueries = 3
	// maxSubQueryWords caps the words of one keyword query.
	maxSubQueryWords = 8
	// subResults is how many results each query of a plan keeps from its
	// first page, so the merge has more pages to choose from than it returns.
	subResults = 20
	// fusionWeight and fusionK weigh a result's ranks in the queries that
	// found it against its overlap with the whole question.
	fusionWeight = 0.25
	fusionK      = 3.0
	// maxMergedExcerpts caps the distinct snippets a merged result keeps.
	maxMergedExcerpts = 3
)

// connectors start a new part of a question when they appear in lower case
// inside a sentence.
var connectors = map[string]bool{}

// planStop are words a keyword query leaves out, on top of stopwords.
var planStop = map[string]bool{}

// openers are capitalised words that do not start a name.
var openers = map[string]bool{}

// nameJoiners may sit inside a name between two capitalised words
// ("Prime Minister of France", "Gone with the Wind").
var nameJoiners = map[string]bool{}

func init() {
	for _, w := range strings.Fields("when while whose which who whom where that after before since because if than compared during until whereas although though") {
		connectors[w] = true
	}
	for _, w := range strings.Fields("a an in on at of to is it as by or so if be do my me we i im ive id its he she him us tell can help remember want please give find list know think thinking answer note exactly someone something person thing things using based according consider imagine suppose") {
		planStop[w] = true
	}
	for w := range stopwords {
		openers[w] = true
	}
	for w := range planStop {
		openers[w] = true
	}
	for _, w := range strings.Fields("of the de la le du del da von van der den and for on y") {
		nameJoiners[w] = true
	}
}

type tokKind int

const (
	tokWord tokKind = iota
	tokQuote
	tokClause   // , ; : ( ) and the like
	tokSentence // . ? !
)

type token struct {
	text string
	kind tokKind
}

func isQuoteOpen(r rune) bool  { return r == '"' || r == '“' || r == '”' }
func isQuoteClose(r rune) bool { return r == '"' || r == '”' || r == '“' }

// tokenize reads words, quoted phrases and the punctuation that ends a
// clause or a sentence.
func tokenize(q string) []token {
	rs := []rune(q)
	var out []token
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case isQuoteOpen(r):
			end := -1
			for j := i + 1; j < len(rs) && j-i <= 120; j++ {
				if isQuoteClose(rs[j]) {
					end = j
					break
				}
			}
			if end > i+1 {
				if p := strings.Trim(strings.TrimSpace(string(rs[i+1:end])), ",.;:!? "); p != "" {
					out = append(out, token{p, tokQuote})
				}
				i = end + 1
				continue
			}
			i++
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			j := i
			for j < len(rs) {
				c := rs[j]
				if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.IsMark(c) {
					j++
					continue
				}
				// Inner apostrophes, hyphens and ampersands stay in the word.
				if (c == '\'' || c == '’' || c == '-' || c == '&') && j+1 < len(rs) && (unicode.IsLetter(rs[j+1]) || unicode.IsNumber(rs[j+1])) {
					j++
					continue
				}
				// Initials and abbreviations keep their dots: "U.S.", "John F. Kennedy".
				if c == '.' && j+1 < len(rs) && unicode.IsLetter(rs[j+1]) && j > 0 && unicode.IsUpper(rs[j-1]) && (j-1 == i || !unicode.IsLetter(rs[j-2])) {
					j++
					continue
				}
				if c == '.' && j+2 < len(rs) && unicode.IsLetter(rs[j+1]) && rs[j+2] == '.' && unicode.IsUpper(rs[i]) {
					j++ // "Ph.D."
					continue
				}
				if c == '.' && j-i == 1 && unicode.IsUpper(rs[i]) {
					j++ // a lone initial: "F."
					continue
				}
				if c == '.' && j > i && unicode.IsUpper(rs[j-1]) && j-2 >= i && rs[j-2] == '.' {
					j++ // the last dot of "U.S."
					continue
				}
				if (c == '.' || c == ',') && j+1 < len(rs) && unicode.IsDigit(rs[j+1]) && unicode.IsDigit(rs[j-1]) {
					j++ // 3.5, 1,000
					continue
				}
				break
			}
			out = append(out, token{string(rs[i:j]), tokWord})
			i = j
		case r == '.' || r == '?' || r == '!':
			out = append(out, token{string(r), tokSentence})
			i++
		case r == ',' || r == ';' || r == ':' || r == '(' || r == ')' || r == '[' || r == ']' || r == '—' || r == '–':
			out = append(out, token{string(r), tokClause})
			i++
		default:
			i++
		}
	}
	return out
}

// bare is a word without a possessive and the dots of an abbreviation's end.
func bare(w string) string {
	for _, s := range []string{"'s", "’s"} {
		w = strings.TrimSuffix(w, s)
	}
	return w
}

func capitalised(w string) bool {
	r := []rune(w)
	return len(r) > 0 && (unicode.IsUpper(r[0]) || unicode.IsDigit(r[0]) && strings.ContainsFunc(w, unicode.IsLetter))
}

func isYear(w string) bool {
	if len(w) != 4 {
		return false
	}
	n, err := strconv.Atoi(w)
	return err == nil && n >= 1000 && n <= 2100
}

// part is one clause of a question: its keywords in order and whether it
// names something a search can anchor on (a name, a quoted phrase, a year).
type part struct {
	words  []string
	names  int
	anchor bool
	head   bool // the clause that holds the question word
}

// parts splits a question into clauses at sentence ends, clause
// punctuation and connector words.
func parts(q string) []part {
	toks := tokenize(q)
	var out []part
	cur := part{}
	sentenceStart := true
	flush := func() {
		if len(cur.words) > 0 {
			out = append(out, cur)
		}
		cur = part{}
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch t.kind {
		case tokSentence:
			flush()
			sentenceStart = true
			continue
		case tokClause:
			flush()
			continue
		case tokQuote:
			cur.words = append(cur.words, t.text)
			cur.names++
			cur.anchor = true
			sentenceStart = false
			continue
		}
		w := bare(t.text)
		lw := strings.NewReplacer("'", "", "’", "").Replace(strings.ToLower(w))
		if connectors[lw] && (!capitalised(w) || sentenceStart) {
			flush()
			if sentenceStart && (lw == "which" || lw == "who" || lw == "whom" || lw == "whose" || lw == "when" || lw == "where") {
				cur.head = true
			}
			sentenceStart = false
			continue
		}
		if capitalised(w) && !openers[lw] || isYear(w) {
			// A name: this word and the capitalised words after it, with
			// joiners between them.
			name := []string{w}
			j := i + 1
			for j < len(toks) && toks[j].kind == tokWord {
				nw := bare(toks[j].text)
				if capitalised(nw) && !connectors[strings.ToLower(nw)] {
					name = append(name, nw)
					j++
					continue
				}
				if nameJoiners[strings.ToLower(nw)] && j+1 < len(toks) && toks[j+1].kind == tokWord && capitalised(bare(toks[j+1].text)) {
					name = append(name, nw)
					j++
					continue
				}
				break
			}
			cur.words = append(cur.words, name...)
			cur.names++
			cur.anchor = true
			i = j - 1
			sentenceStart = false
			continue
		}
		if sentenceStart && (lw == "what" || lw == "how" || lw == "who" || lw == "which" || lw == "when" || lw == "where" || lw == "why") {
			cur.head = true
		}
		sentenceStart = false
		if stopwords[lw] || planStop[lw] {
			continue
		}
		if len([]rune(lw)) < 3 && !strings.ContainsFunc(lw, unicode.IsDigit) {
			continue
		}
		cur.words = append(cur.words, lw)
	}
	flush()
	return out
}

// Plan returns the keyword queries for a question's parts, at most
// maxSubQueries of them, in the question's order. It returns nil when the
// question has fewer than two parts worth searching on their own.
func Plan(query string) []string {
	ps := parts(query)
	// A clause without an anchor, or with a single word, is too vague to
	// search alone: its words join the clause before it (or after it, at
	// the start).
	var merged []part
	var carry []string
	for _, p := range ps {
		if !p.anchor || len(p.words) < 2 {
			if len(merged) > 0 {
				m := &merged[len(merged)-1]
				m.words = append(m.words, p.words...)
				m.head = m.head || p.head
			} else {
				carry = append(carry, p.words...)
			}
			continue
		}
		if len(carry) > 0 {
			p.words = append(carry, p.words...)
			carry = nil
		}
		merged = append(merged, p)
	}
	if len(merged) < 2 {
		return nil
	}
	// The relation asked for (the head clause's lower-case words) is added
	// to clauses that are only a name, so "Michael Schumacher" searches
	// "Michael Schumacher races".
	var relation []string
	for _, p := range merged {
		if p.head {
			for _, w := range p.words {
				if w == strings.ToLower(w) && !isYear(w) {
					relation = append(relation, w)
				}
			}
			break
		}
	}
	type cand struct {
		q     string
		names int
		at    int
	}
	var cands []cand
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(query)): true}
	for i, p := range merged {
		words := dedupeWords(p.words)
		lower := 0
		for _, w := range words {
			if w == strings.ToLower(w) {
				lower++
			}
		}
		if lower == 0 {
			words = append(words, relation[:min(len(relation), 2)]...)
		}
		words = capWords(words, maxSubQueryWords)
		q := strings.Join(words, " ")
		if k := strings.ToLower(q); !seen[k] {
			seen[k] = true
			cands = append(cands, cand{q, p.names, i})
		}
	}
	if len(cands) < 2 {
		return nil
	}
	// Keep the parts with the most names, then restore the question's order.
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].names > cands[b].names })
	cands = cands[:min(len(cands), maxSubQueries)]
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].at < cands[b].at })
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.q
	}
	return out
}

func dedupeWords(ws []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range ws {
		k := strings.ToLower(w)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, w)
	}
	return out
}

// capWords keeps at most n words of a phrase, the words of names and
// quoted phrases first.
func capWords(ws []string, n int) []string {
	if len(strings.Fields(strings.Join(ws, " "))) <= n {
		return ws
	}
	keep := make([]bool, len(ws))
	count := 0
	for pass := 0; pass < 2; pass++ {
		for i, w := range ws {
			if keep[i] || (pass == 0) == (w == strings.ToLower(w)) {
				continue
			}
			c := len(strings.Fields(w))
			if count+c > n {
				continue
			}
			keep[i] = true
			count += c
		}
	}
	var out []string
	for i, w := range ws {
		if keep[i] {
			out = append(out, w)
		}
	}
	return out
}

// planned decides whether a query is planned in the given mode on b.
func planned(mode string, b Backend, query string) []string {
	switch mode {
	case PlanOff, "":
		return nil
	case PlanAuto:
		if _, ok := b.(RequestBackend); ok {
			return nil
		}
		if _, ok := b.(*Fallback); ok {
			return nil
		}
		if len(terms(query)) < planMinTerms {
			return nil
		}
	}
	return Plan(query)
}

// RunPlanned answers req like Run, after planning the query in the given
// mode. When the query is planned it searches the query and its keyword
// queries at once, merges the results by URL and ranks them by how much
// of the whole question they mention; searched then lists every query
// sent, the query itself first. A part that finds nothing is noted and
// skipped; the search fails only when every query fails.
func RunPlanned(ctx context.Context, b Backend, req Request, mode string) (results []Result, searched []string, err error) {
	subs := planned(mode, b, req.Query)
	if len(subs) == 0 {
		results, err = Run(ctx, b, req)
		return results, nil, err
	}
	queries := append([]string{req.Query}, subs...)
	lists := make([][]Result, len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Go(func() {
			r := req
			r.Query = q
			r.NumResults = max(req.NumResults, subResults)
			if i > 0 {
				r.pages = 1 // one engine call per part; the whole question pages as usual
			}
			lists[i], errs[i] = Run(ctx, b, r)
		})
	}
	wg.Wait()
	ok := false
	for i, e := range errs {
		if e == nil {
			ok = true
			continue
		}
		if i > 0 && ctx.Err() == nil {
			note(ctx, "query part "+strconv.Quote(queries[i])+": "+e.Error())
		}
	}
	if !ok {
		return nil, queries, firstErr(errs)
	}
	return Merge(req.Query, lists, req.NumResults), queries, nil
}

func firstErr(errs []error) error {
	var nu *NoUsableError
	for _, e := range errs {
		if errors.As(e, &nu) {
			continue
		}
		if e != nil {
			return e // a backend failure explains more than an empty answer
		}
	}
	return errs[0]
}

// mergeKey is a URL without its scheme, "www.", fragment and final slash,
// so two engines' links to one page merge.
func mergeKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if p := u.Port(); p != "" {
		host += ":" + p
	}
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return host + path
}

// weights gives each content word of the question a weight: words of
// names, quoted phrases and years count twice.
func weights(question string) map[string]float64 {
	w := map[string]float64{}
	for _, t := range terms(question) {
		w[t] = 1
	}
	for _, p := range parts(question) {
		for _, word := range p.words {
			if word == strings.ToLower(word) && !isYear(word) {
				continue
			}
			for _, t := range terms(word) {
				if _, ok := w[t]; ok {
					w[t] = 2
				}
			}
		}
	}
	return w
}

func overlap(text string, w map[string]float64) float64 {
	var got, all float64
	for t, x := range w {
		all += x
		if mentions(text, t) {
			got += x
		}
	}
	if all == 0 {
		return 0
	}
	return got / all
}

// Merge combines the result lists of a question's queries (the question's
// own first): one result per page, the snippets that mention most of the
// question first, ranked by that overlap plus how high the queries ranked
// the page. It returns at most n results.
func Merge(question string, lists [][]Result, n int) []Result {
	w := weights(question)
	type entry struct {
		r        Result
		snippets []string
		fusion   float64
		score    float64
		first    int
	}
	byKey := map[string]*entry{}
	var order []*entry
	for _, list := range lists {
		for _, r := range list {
			k := mergeKey(r.URL)
			e := byKey[k]
			if e == nil {
				e = &entry{r: r, first: len(order)}
				byKey[k] = e
				order = append(order, e)
			}
			e.fusion += (fusionK + 1) / (fusionK + float64(r.Rank))
			if e.r.Title == "" {
				e.r.Title = r.Title
			}
			if e.r.PublishedDate == nil {
				e.r.PublishedDate = r.PublishedDate
			}
			if e.r.Image == "" {
				e.r.Image = r.Image
			}
			for _, s := range append([]string{r.Snippet}, r.Excerpts...) {
				if s = strings.TrimSpace(s); s != "" && !slices.Contains(e.snippets, s) {
					e.snippets = append(e.snippets, s)
				}
			}
		}
	}
	for _, e := range order {
		sort.SliceStable(e.snippets, func(a, b int) bool {
			return overlap(strings.ToLower(e.snippets[a]), w) > overlap(strings.ToLower(e.snippets[b]), w)
		})
		e.snippets = e.snippets[:min(len(e.snippets), maxMergedExcerpts)]
		text := strings.ToLower(e.r.Title + " " + strings.Join(e.snippets, " ") + " " + e.r.URL)
		e.score = overlap(text, w) + fusionWeight*e.fusion
	}
	sort.SliceStable(order, func(a, b int) bool { return order[a].score > order[b].score })
	out := make([]Result, 0, min(n, len(order)))
	for _, e := range order[:min(n, len(order))] {
		r := e.r
		r.Snippet, r.Excerpts = "", nil
		if len(e.snippets) > 0 {
			r.Snippet = e.snippets[0]
			r.Excerpts = e.snippets
		}
		r.Rank = len(out) + 1
		r.ID = strconv.Itoa(r.Rank)
		out = append(out, r)
	}
	return out
}
