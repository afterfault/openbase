// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type stub struct {
	pages [][]Hit
	calls int
	err   error
}

func (s *stub) Search(_ context.Context, _ string, page int) ([]Hit, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if page > len(s.pages) {
		return nil, nil
	}
	return s.pages[page-1], nil
}

func TestRunFiltersAndRanks(t *testing.T) {
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	b := &stub{pages: [][]Hit{
		{{URL: "https://a.example.com/1", Title: " One ", Snippet: "first", Published: &recent}, {URL: "https://spam.test/x", Title: "Spam"},
			{URL: "javascript:alert(1)", Title: "bad"}, {URL: "https://a.example.com/1", Title: "dup"}},
		{{URL: "https://example.com/2", Title: "Two", Published: &old}, {URL: "https://other.org/3", Title: "Three"}},
	}}
	got, err := Run(context.Background(), b, Request{Query: "q", NumResults: 10, ExcludeDomains: []string{"spam.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Title != "One" || got[0].Rank != 1 || got[0].Excerpts[0] != "first" || got[2].URL != "https://other.org/3" || got[2].Rank != 3 {
		t.Fatalf("unexpected results %+v", got)
	}
	got, _ = Run(context.Background(), b, Request{Query: "q", NumResults: 10, IncludeDomains: []string{"example.com"}})
	if len(got) != 2 {
		t.Fatalf("include filter: %+v", got)
	}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	got, _ = Run(context.Background(), b, Request{Query: "q", NumResults: 10, StartPublished: &start})
	if len(got) != 1 || got[0].URL != "https://a.example.com/1" {
		t.Fatalf("date filter: %+v", got)
	}
	b.calls = 0
	if got, _ = Run(context.Background(), b, Request{Query: "q", NumResults: 1}); len(got) != 1 || b.calls != 1 {
		t.Fatalf("numResults 1 read %d pages: %+v", b.calls, got)
	}
	if _, err = Run(context.Background(), &stub{err: ErrBackend}, Request{Query: "q", NumResults: 1}); !errors.Is(err, ErrBackend) {
		t.Fatalf("backend error: %v", err)
	}
}

func TestSearXNG(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || r.URL.Query().Get("q") != "open base" {
			http.Error(w, "bad", 400)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"url":"https://x.test/","title":"X","content":"about open base","publishedDate":"2026-03-04T05:06:07","thumbnail":"https://x.test/t.png"}]}`))
	}))
	defer srv.Close()
	s, err := NewSearXNG(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(context.Background(), "open base", 1)
	if err != nil || len(hits) != 1 || hits[0].Snippet != "about open base" || hits[0].Image != "https://x.test/t.png" || hits[0].Published == nil || hits[0].Published.Day() != 4 {
		t.Fatalf("%v %+v", err, hits)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", http.StatusTooManyRequests) }))
	defer broken.Close()
	s, _ = NewSearXNG(broken.URL)
	if _, err := s.Search(context.Background(), "q", 1); !errors.Is(err, ErrBackend) {
		t.Fatalf("429: %v", err)
	}
	if _, err := NewSearXNG("ftp://x"); err == nil {
		t.Fatal("ftp accepted")
	}
}
