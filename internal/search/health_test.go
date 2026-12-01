// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestClassifyReason(t *testing.T) {
	for reason, want := range map[string][2]string{
		"CAPTCHA":                      {StateBlocked, "CAPTCHA"},
		"Suspended: CAPTCHA":           {StateBlocked, "CAPTCHA"},
		"access denied":                {StateBlocked, "access denied (403)"},
		"Suspended: access denied":     {StateBlocked, "access denied (403)"},
		"HTTP 403 Forbidden":           {StateBlocked, "access denied (403)"},
		"too many requests":            {StateBlocked, "too many requests (429)"},
		"Suspended: too many requests": {StateBlocked, "too many requests (429)"},
		"timeout":                      {StateError, "timeout"},
		"Suspended: HTTP error":        {StateError, "HTTP error"},
		"":                             {StateError, "failed"},
	} {
		if s, r := ClassifyReason(reason); s != want[0] || r != want[1] {
			t.Errorf("%q: got %s/%s, want %s/%s", reason, s, r, want[0], want[1])
		}
	}
}

func TestClassify(t *testing.T) {
	ok := Outcome{Results: 10, Answered: true}
	miss := Outcome{Results: 10}
	for name, c := range map[string]struct {
		in            []Outcome
		state, reason string
	}{
		"answers":         {[]Outcome{ok, ok, miss}, StateOK, ""},
		"captcha":         {[]Outcome{ok, {Unresponsive: "Suspended: CAPTCHA"}}, StateBlocked, "CAPTCHA"},
		"rate limited":    {[]Outcome{{Unresponsive: "too many requests"}}, StateBlocked, "too many requests (429)"},
		"junk":            {[]Outcome{miss, miss, ok}, StateJunk, "results missed the answer to 2 of 3 probe questions"},
		"one junk answer": {[]Outcome{miss}, StateJunk, "results missed the answer to the probe question"},
		"empty":           {[]Outcome{{}, {}, {}}, StateEmpty, "no results for the probe questions"},
		"errors":          {[]Outcome{{Unresponsive: "timeout"}, {Err: "search backend unavailable: HTTP 500"}}, StateError, "search backend unavailable: HTTP 500"},
	} {
		if s, r := Classify(c.in); s != c.state || r != c.reason {
			t.Errorf("%s: got %s/%q, want %s/%q", name, s, r, c.state, c.reason)
		}
	}
}

func TestJunk(t *testing.T) {
	q := "Who was the first president of the Royal Society of Chemistry?"
	related := []Hit{
		{URL: "https://en.wikipedia.org/wiki/Royal_Society_of_Chemistry", Title: "Royal Society of Chemistry - Wikipedia"},
		{URL: "https://www.rsc.org/about-us/history", Title: "Our history", Snippet: "The society was formed in 1980 ..."},
		{URL: "https://example.com/x", Title: "Unrelated"},
	}
	if Junk(q, related) {
		t.Fatal("related results called junk")
	}
	// What Bing answered for a question like this from a datacenter address.
	unrelated := []Hit{
		{URL: "https://dictionary.cambridge.org/dictionary/english/first", Title: "FIRST | English meaning", Snippet: "coming before all others"},
		{URL: "https://www.youtube.com/watch?v=1", Title: "Top 10 songs"},
		{URL: "https://www.amazon.in/dp/1", Title: "Buy batteries online"},
		{URL: "https://www.year.org/", Title: "What year is it?"},
	}
	if !Junk(q, unrelated) {
		t.Fatal("unrelated results not called junk")
	}
	if Junk("AI", unrelated) || Junk(q, nil) {
		t.Fatal("a query with no checkable words, or no results, is not junk")
	}
	if !mentions("the olympic games", "olympics") || mentions("the olympic games", "chemistry") {
		t.Fatal("stem match")
	}
}

// fakeSearXNG answers like SearXNG: engine "good" answers the question,
// "captcha" is blocked, "junk" returns unrelated pages.
type fakeSearXNG struct {
	mu       sync.Mutex
	engines  []string // engines= of every /search call
	blockAll bool
}

func (f *fakeSearXNG) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/config" {
		_, _ = w.Write([]byte(`{"engines":[{"name":"good","enabled":true,"categories":["general","web"]},
			{"name":"captcha","enabled":true,"categories":["general"]},{"name":"junk","enabled":true,"categories":["general"]},
			{"name":"off","enabled":false,"categories":["general"]},{"name":"images","enabled":true,"categories":["images"]}]}`))
		return
	}
	q, eng := r.URL.Query().Get("q"), r.URL.Query().Get("engines")
	f.mu.Lock()
	f.engines = append(f.engines, eng)
	block := f.blockAll
	f.mu.Unlock()
	type res struct{ URL, Title, Content string }
	var body struct {
		Results      []res      `json:"results"`
		Unresponsive [][]string `json:"unresponsive_engines"`
	}
	answer := ""
	for _, p := range probes {
		if p.query == q {
			answer = p.answer
		}
	}
	relevant := res{URL: "https://good.test/", Title: q + " " + answer, Content: "about " + q}
	unrelated := res{URL: "https://junk.test/", Title: "Cheap flights", Content: "deals"}
	switch {
	case block:
		body.Unresponsive = [][]string{{"good", "Suspended: CAPTCHA"}, {"captcha", "CAPTCHA"}, {"junk", "too many requests"}}
	case eng == "good":
		body.Results = []res{relevant}
	case eng == "captcha":
		body.Unresponsive = [][]string{{"captcha", "Suspended: CAPTCHA"}}
	case eng == "junk":
		body.Results = []res{unrelated, unrelated}
	default: // the routed or default set
		body.Results = []res{relevant}
		if strings.Contains(eng, "junk") || eng == "" {
			body.Results = append(body.Results, unrelated)
		}
		if eng == "" {
			body.Unresponsive = [][]string{{"captcha", "Suspended: CAPTCHA"}}
		}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func TestSearXNGProbesAndRoutesAroundBadEngines(t *testing.T) {
	f := &fakeSearXNG{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s, _ := NewSearXNG(srv.URL)
	if h := s.Health(); !h.Usable || h.Reason != "engines not probed yet" {
		t.Fatalf("before the probe: %+v", h)
	}
	// Before the first probe every engine is asked.
	if _, err := s.Search(context.Background(), "capital of australia", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := s.Health()
	states := map[string]string{}
	for _, e := range h.Engines {
		states[e.Name] = e.State + "/" + e.Reason
	}
	if !h.Usable || len(h.Engines) != 3 || states["good"] != "ok/" || states["captcha"] != "blocked/CAPTCHA" || !strings.HasPrefix(states["junk"], "junk/") {
		t.Fatalf("health %+v", h)
	}
	f.mu.Lock()
	f.engines = nil
	f.mu.Unlock()
	if _, err := s.Search(context.Background(), "capital of australia", 1); err != nil {
		t.Fatal(err)
	}
	if f.engines[0] != "good" {
		t.Fatalf("routed to %q, want only the working engine", f.engines[0])
	}
}

func TestSearchNotesUnresponsiveEngines(t *testing.T) {
	srv := httptest.NewServer(&fakeSearXNG{})
	defer srv.Close()
	s, _ := NewSearXNG(srv.URL)
	ctx, notes := WithNotes(context.Background())
	res, err := Run(ctx, s, Request{Query: "capital of australia", NumResults: 1})
	if err != nil || len(res) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	if l := notes.List(); len(l) != 1 || l[0] != "captcha: CAPTCHA" {
		t.Fatalf("notes %q", l)
	}
}

// TestTimedOutEngineSkippedOnLaterPages: an engine that timed out on page 1
// is not asked for page 2 of the same search.
func TestTimedOutEngineSkippedOnLaterPages(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]string{} // pageno -> engines
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/config" {
			_, _ = w.Write([]byte(`{"engines":[{"name":"fast","enabled":true,"categories":["general"]},{"name":"slow","enabled":true,"categories":["general"]}]}`))
			return
		}
		q, eng, page := r.URL.Query().Get("q"), r.URL.Query().Get("engines"), r.URL.Query().Get("pageno")
		answer := ""
		for _, p := range probes {
			if p.query == q {
				answer = p.answer
			}
		}
		body := map[string]any{"results": []map[string]string{{"url": "https://" + eng + page + ".test/", "title": q + " " + answer, "content": "about " + q}}}
		if answer == "" {
			mu.Lock()
			asked[page] = eng
			mu.Unlock()
			if page == "1" {
				body["unresponsive_engines"] = [][]string{{"slow", "timeout"}}
			}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	s, _ := NewSearXNG(srv.URL)
	if err := s.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), s, Request{Query: "capital of australia", NumResults: 5})
	if err != nil || len(res) < 2 {
		t.Fatalf("%v %v", res, err)
	}
	if asked["1"] != "" || asked["2"] != "fast" {
		t.Fatalf("engines asked per page: %v", asked)
	}
}

func TestSearXNGNoUsableResults(t *testing.T) {
	f := &fakeSearXNG{blockAll: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s, _ := NewSearXNG(srv.URL)
	_, err := s.Search(context.Background(), "capital of australia", 1)
	var nu *NoUsableError
	if !errors.As(err, &nu) {
		t.Fatalf("got %v, want a NoUsableError", err)
	}
	msg := err.Error()
	for _, want := range []string{"no usable results: engines blocked or empty", "good: CAPTCHA", "captcha: CAPTCHA", "junk: too many requests (429)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q does not mention %q", msg, want)
		}
	}
	// Run passes it through rather than returning an empty list.
	if _, err := Run(context.Background(), s, Request{Query: "capital of australia", NumResults: 5}); !errors.As(err, &nu) {
		t.Fatalf("Run: %v", err)
	}
	if err := s.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h := s.Health(); h.Usable || h.Reason == "" {
		t.Fatalf("every engine blocked but health says %+v", h)
	}
	// Unrelated results are no better than none.
	junk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"url":"https://a.test/","title":"Cheap flights"},{"url":"https://b.test/","title":"Hotel deals"}]}`))
	}))
	defer junk.Close()
	s, _ = NewSearXNG(junk.URL)
	if _, err := s.Search(context.Background(), "Who wrote Pride and Prejudice?", 1); !errors.As(err, &nu) || !strings.Contains(err.Error(), "do not mention") {
		t.Fatalf("junk results: %v", err)
	}
}

func TestFiltersThatEmptyResultsAreNotAnError(t *testing.T) {
	b := &stub{pages: [][]Hit{{{URL: "https://a.test/1", Title: "A"}}}}
	got, err := Run(context.Background(), b, Request{Query: "q", NumResults: 5, IncludeDomains: []string{"other.test"}})
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
}
