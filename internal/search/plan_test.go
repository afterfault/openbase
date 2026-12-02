// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestPlan(t *testing.T) {
	for _, tc := range []struct {
		q    string
		want []string
	}{
		// Clauses joined by a connector become one query each.
		{"Who was the king of England when Isaac Newton first published his Principia?",
			[]string{"king England", "Isaac Newton published Principia"}},
		// A part that is only a name gets the relation asked about.
		{"How many more knock-outs did Joe Louis have than Muhammad Ali?",
			[]string{"knock-outs Joe Louis", "Muhammad Ali knock-outs"}},
		// Initials, possessives and names with joiners stay whole; a part
		// with nothing to anchor it joins the next one.
		{"Who was the mayor of the town where John F. Kennedy's mother was born, in the year the Prime Minister of France resigned?",
			[]string{"mayor town John F. Kennedy mother born", "Prime Minister of France resigned"}},
		// Quoted phrases are kept as they are; a clause without a name joins
		// the one before it.
		{`Which band recorded "Master of Puppets", and who was its drummer when Metallica toured Japan?`,
			[]string{"band recorded Master of Puppets drummer", "Metallica toured Japan"}},
		// Single facts and clauses without anything to anchor a search are not split.
		{"What is the capital city of Australia?", nil},
		{"Who wrote Pride and Prejudice?", nil},
		{"what is the best way to learn to cook when you have no time and little money?", nil},
		{"", nil},
	} {
		if got := Plan(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("Plan(%q)\n got %q\nwant %q", tc.q, got, tc.want)
		}
	}
}

func TestPlanLimits(t *testing.T) {
	q := "Which Australian painter, born in 1881 in Melbourne, was a member of the Victorian Artists Society, " +
		"exhibited at the Royal Academy in London, painted the cover of The Home magazine in 1923, " +
		"and taught at the National Gallery School when Bernard Hall was its director?"
	got := Plan(q)
	if len(got) < 2 || len(got) > maxSubQueries {
		t.Fatalf("Plan gave %d queries: %q", len(got), got)
	}
	for _, s := range got {
		if n := len(strings.Fields(s)); n == 0 || n > maxSubQueryWords {
			t.Errorf("query %q has %d words", s, n)
		}
	}
}

func FuzzPlan(f *testing.F) {
	for _, s := range []string{"Who was the king of England when Isaac Newton first published his Principia?",
		`"unclosed quote, and A. B. C. initials; U.S. "x" ""`, "Ph.D. 3.5 1,000 Dončić’s Wu-Tang & Co. (1999) — X", "…“”\x00\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		got := Plan(q)
		if len(got) == 1 || len(got) > maxSubQueries {
			t.Fatalf("Plan(%q) = %q", q, got)
		}
		seen := map[string]bool{}
		for _, s := range got {
			if strings.TrimSpace(s) == "" || !utf8.ValidString(s) && utf8.ValidString(q) || seen[strings.ToLower(s)] {
				t.Fatalf("Plan(%q) = %q", q, got)
			}
			seen[strings.ToLower(s)] = true
		}
	})
}

// byQuery answers each query from a fixed table and counts the calls.
type byQuery struct {
	mu    sync.Mutex
	hits  map[string][]Hit
	errs  map[string]error
	calls []string
}

func (b *byQuery) Search(_ context.Context, q string, page int) ([]Hit, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, q)
	if page > 1 {
		return nil, nil
	}
	if err := b.errs[q]; err != nil {
		return nil, err
	}
	if h, ok := b.hits[q]; ok {
		return h, nil
	}
	return nil, &NoUsableError{Reasons: []string{"no results"}}
}

// requestStub is a backend that takes whole requests, as hosted providers do.
type requestStub struct{ byQuery }

func (r *requestStub) SearchRequest(ctx context.Context, req Request) ([]Hit, error) {
	return r.Search(ctx, req.Query, 1)
}

const newton = "Who was the reigning king of England and Scotland in the year when Isaac Newton first published his famous Principia Mathematica?"

// queries lists the distinct queries a backend was asked.
func (b *byQuery) queries() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, q := range b.calls {
		if !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

func TestRunPlannedLeavesShortQueries(t *testing.T) {
	q := "Who was the king of England when Isaac Newton first published his Principia?"
	b := &byQuery{hits: map[string][]Hit{q: {{URL: "https://a.test/1", Title: "A", Snippet: "a"}, {URL: "https://b.test/2", Title: "B"}}}}
	want, err := Run(context.Background(), b, Request{Query: q, NumResults: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{PlanAuto, PlanOff, ""} {
		b.calls = nil
		got, searched, err := RunPlanned(context.Background(), b, Request{Query: q, NumResults: 10}, mode)
		if err != nil || searched != nil || !slices.EqualFunc(got, want, func(a, b Result) bool { return a.URL == b.URL && a.Rank == b.Rank && a.Snippet == b.Snippet }) || len(b.queries()) != 1 {
			t.Fatalf("mode %q: %+v %q %v, calls %q", mode, got, searched, err, b.calls)
		}
	}
	// The same short question is planned when asked to.
	b.calls = nil
	if _, searched, _ := RunPlanned(context.Background(), b, Request{Query: q, NumResults: 10}, PlanAlways); len(searched) != 3 {
		t.Fatalf("always: searched %q", searched)
	}
	// Long questions are searched as sent with planning off.
	b.calls = nil
	if _, searched, _ := RunPlanned(context.Background(), b, Request{Query: newton, NumResults: 10}, PlanOff); searched != nil || len(b.queries()) != 1 {
		t.Fatalf("off: searched %q, calls %q", searched, b.calls)
	}
}

func TestRunPlannedProviders(t *testing.T) {
	p := &requestStub{byQuery{hits: map[string][]Hit{newton: {{URL: "https://a.test/", Title: "A"}}}}}
	if _, searched, err := RunPlanned(context.Background(), p, Request{Query: newton, NumResults: 10}, PlanAuto); err != nil || searched != nil || len(p.calls) != 1 {
		t.Fatalf("auto planned a provider query: %q %v, calls %q", searched, err, p.calls)
	}
	f := &Fallback{Primary: p, Secondary: &byQuery{}}
	p.calls = nil
	if _, searched, err := RunPlanned(context.Background(), f, Request{Query: newton, NumResults: 10}, PlanAuto); err != nil || searched != nil || len(p.calls) != 1 {
		t.Fatalf("auto planned a fallback query: %q %v, calls %q", searched, err, p.calls)
	}
	p.calls = nil
	if _, searched, err := RunPlanned(context.Background(), p, Request{Query: newton, NumResults: 10}, PlanAlways); err != nil || len(searched) < 3 || len(p.calls) != len(searched) {
		t.Fatalf("always: %q %v, calls %q", searched, err, p.calls)
	}
}

func TestRunPlannedMerges(t *testing.T) {
	subs := Plan(newton)
	if len(subs) != 2 {
		t.Fatalf("plan: %q", subs)
	}
	b := &byQuery{hits: map[string][]Hit{
		newton: {
			{URL: "https://news.test/newton-apples", Title: "Apples", Snippet: "a story about apples"},
			{URL: "https://en.wikipedia.org/wiki/Philosophi%C3%A6_Naturalis_Principia_Mathematica", Title: "Principia", Snippet: "Newton's Principia"},
		},
		subs[0]: {
			{URL: "https://en.wikipedia.org/wiki/List_of_English_monarchs", Title: "List of English monarchs", Snippet: "kings of England"},
			{URL: "https://spam.test/x", Title: "Spam", Snippet: "king of England Isaac Newton Principia Mathematica 1687"},
		},
		subs[1]: {
			{URL: "http://www.en.wikipedia.org/wiki/Philosophi%C3%A6_Naturalis_Principia_Mathematica/#History", Title: "Principia (dup)",
				Snippet: "Isaac Newton first published the Principia Mathematica in 1687, in the reign of King James II of England"},
			{URL: "https://en.wikipedia.org/wiki/Isaac_Newton", Title: "Isaac Newton", Snippet: "Isaac Newton was an English mathematician"},
		},
	}}
	ctx, notes := WithNotes(context.Background())
	got, searched, err := RunPlanned(ctx, b, Request{Query: newton, NumResults: 4, ExcludeDomains: []string{"spam.test"}}, PlanAuto)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(searched, append([]string{newton}, subs...)) || len(notes.List()) != 0 {
		t.Fatalf("searched %q, notes %q", searched, notes.List())
	}
	// The parts read one page each; the whole question pages as without a plan.
	if n := len(b.calls) - len(subs); n < 1 || n > 3 {
		t.Fatalf("calls %q", b.calls)
	}
	if len(got) != 4 {
		t.Fatalf("want 4 results, got %+v", got)
	}
	// The page found by two queries merges, keeps the first URL, and leads
	// with the snippet that mentions most of the question.
	top := got[0]
	if top.URL != "https://en.wikipedia.org/wiki/Philosophi%C3%A6_Naturalis_Principia_Mathematica" || top.Title != "Principia" ||
		!strings.Contains(top.Snippet, "James II") || len(top.Excerpts) != 2 || top.Excerpts[0] != top.Snippet {
		t.Fatalf("top result %+v", top)
	}
	for i, r := range got {
		if r.Rank != i+1 || r.ID != string(rune('1'+i)) || strings.Contains(r.URL, "spam.test") {
			t.Fatalf("result %d: %+v", i, r)
		}
	}
	// The unrelated page from the question as sent ranks last.
	if got[3].URL != "https://news.test/newton-apples" {
		t.Fatalf("ranking: %+v", got)
	}
}

func TestRunPlannedPartFails(t *testing.T) {
	subs := Plan(newton)
	b := &byQuery{hits: map[string][]Hit{subs[1]: {{URL: "https://a.test/", Title: "Isaac Newton", Snippet: "Principia"}}},
		errs: map[string]error{newton: &NoUsableError{Reasons: []string{"yahoo: CAPTCHA"}}}}
	ctx, notes := WithNotes(context.Background())
	got, searched, err := RunPlanned(ctx, b, Request{Query: newton, NumResults: 10}, PlanAuto)
	if err != nil || len(got) != 1 || len(searched) != 3 {
		t.Fatalf("%+v %q %v", got, searched, err)
	}
	if n := notes.List(); len(n) != 1 || !strings.Contains(n[0], subs[0]) {
		t.Fatalf("notes %q", n)
	}
	// Every query failing fails the search; a backend error wins over an
	// empty answer, since it says more.
	b = &byQuery{errs: map[string]error{subs[0]: ErrBackend}}
	if _, _, err := RunPlanned(context.Background(), b, Request{Query: newton, NumResults: 10}, PlanAuto); !errors.Is(err, ErrBackend) {
		t.Fatalf("want the backend error, got %v", err)
	}
	b = &byQuery{}
	var nu *NoUsableError
	if _, _, err := RunPlanned(context.Background(), b, Request{Query: newton, NumResults: 10}, PlanAuto); !errors.As(err, &nu) {
		t.Fatalf("want no usable results, got %v", err)
	}
}

func TestMergeKey(t *testing.T) {
	same := []string{"https://www.example.com/a/", "http://example.com/a", "https://example.com/a#b", "https://EXAMPLE.com/a/#x"}
	for _, u := range same[1:] {
		if mergeKey(u) != mergeKey(same[0]) {
			t.Errorf("%s and %s should merge", u, same[0])
		}
	}
	for _, u := range []string{"https://example.com/a?x=1", "https://example.com/b", "https://example.org/a", "https://example.com:8443/a"} {
		if mergeKey(u) == mergeKey(same[0]) {
			t.Errorf("%s should not merge with %s", u, same[0])
		}
	}
}
