// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewProvider(t *testing.T) {
	for _, name := range Providers {
		p, err := NewProvider(name, "k")
		if err != nil || p.Endpoint == "" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := NewProvider("google", "k"); err == nil || !strings.Contains(err.Error(), "exa, parallel, brave, tavily") {
		t.Fatalf("unknown provider: %v", err)
	}
	if _, err := NewProvider("exa", ""); err == nil {
		t.Fatal("no key accepted")
	}
}

func TestProviders(t *testing.T) {
	answers := map[string]string{
		"exa":        `{"results":[{"url":"https://a.test/","title":"A","highlights":["one","two"],"publishedDate":"2026-01-02T00:00:00.000Z"}]}`,
		"parallel":   `{"results":[{"url":"https://a.test/","title":"A","excerpts":["one","two"],"publish_date":"2026-01-02"}]}`,
		"tavily":     `{"results":[{"url":"https://a.test/","title":"A","content":"one"}]}`,
		"search1api": `{"searchParameters":{"query":"who"},"results":[{"title":"A","link":"https://a.test/","snippet":"one &amp; only"}]}`,
		"brave":      `{"web":{"results":[{"url":"https://a.test/","title":"<strong>A</strong>","description":"one &amp; <strong>only</strong>","extra_snippets":["two"]}]}}`,
	}
	for _, name := range Providers {
		t.Run(name, func(t *testing.T) {
			var got *http.Request
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)
				_, _ = w.Write([]byte(answers[name]))
			}))
			defer srv.Close()
			p, _ := NewProvider(name, "secret")
			p.Endpoint = srv.URL
			res, err := Run(context.Background(), p, Request{Query: "who", NumResults: 3, IncludeDomains: []string{"a.test"}})
			if err != nil || len(res) != 1 || res[0].URL != "https://a.test/" || res[0].Title != "A" || res[0].Snippet == "" {
				t.Fatalf("%v %+v", err, res)
			}
			switch name {
			case "exa":
				if got.Header.Get("x-api-key") != "secret" || body["query"] != "who" || body["numResults"] != float64(3) || body["includeDomains"] == nil {
					t.Fatalf("request %v %v", got.Header, body)
				}
				if len(res[0].Excerpts) != 2 || res[0].PublishedDate == nil {
					t.Fatalf("result %+v", res[0])
				}
			case "parallel":
				if got.Header.Get("x-api-key") != "secret" || body["objective"] != "who" {
					t.Fatalf("request %v %v", got.Header, body)
				}
			case "tavily":
				if got.Header.Get("Authorization") != "Bearer secret" || body["include_domains"] == nil {
					t.Fatalf("request %v %v", got.Header, body)
				}
			case "search1api":
				if got.Header.Get("Authorization") != "Bearer secret" || body["query"] != "who" || body["max_results"] != float64(3) || body["include_sites"] == nil {
					t.Fatalf("request %v %v", got.Header, body)
				}
				if res[0].Snippet != "one & only" {
					t.Fatalf("result %+v", res[0])
				}
			case "brave":
				if got.Method != http.MethodGet || got.Header.Get("X-Subscription-Token") != "secret" || got.URL.Query().Get("q") != "who" || got.URL.Query().Get("count") != "3" {
					t.Fatalf("request %s %v %v", got.Method, got.Header, got.URL)
				}
				if res[0].Snippet != "one & only" || len(res[0].Excerpts) != 2 {
					t.Fatalf("result %+v", res[0])
				}
			}
		})
	}
}

func TestProviderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusUnauthorized) }))
	defer srv.Close()
	p, _ := NewProvider("exa", "bad")
	p.Endpoint = srv.URL
	if _, err := Run(context.Background(), p, Request{Query: "q", NumResults: 3}); !errors.Is(err, ErrBackend) || !strings.Contains(err.Error(), "exa answered HTTP 401") {
		t.Fatalf("401: %v", err)
	}
	if h := p.Health(); h.Usable || !strings.Contains(h.Reason, "401") {
		t.Fatalf("health %+v", h)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"results":[]}`)) }))
	defer empty.Close()
	p.Endpoint = empty.URL
	var nu *NoUsableError
	if _, err := Run(context.Background(), p, Request{Query: "q", NumResults: 3}); !errors.As(err, &nu) {
		t.Fatalf("empty: %v", err)
	}
	if res, err := Run(context.Background(), p, Request{Query: "q", NumResults: 3, IncludeDomains: []string{"x.test"}}); err != nil || len(res) != 0 {
		t.Fatalf("empty with a domain filter: %v %+v", err, res)
	}
}

func TestFallback(t *testing.T) {
	good := &stub{pages: [][]Hit{{{URL: "https://b.test/", Title: "B"}}}}
	for name, primary := range map[string]Backend{
		"failing provider": &stub{err: ErrBackend},
		"no results":       &stub{err: &NoUsableError{Reasons: []string{"exa: no results"}}},
	} {
		f := &Fallback{Primary: primary, Secondary: good}
		ctx, notes := WithNotes(context.Background())
		res, err := Run(ctx, f, Request{Query: "q", NumResults: 3})
		if err != nil || len(res) != 1 || res[0].URL != "https://b.test/" {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		if l := notes.List(); len(l) != 1 || !strings.HasPrefix(l[0], "provider failed") {
			t.Fatalf("%s: notes %q", name, l)
		}
	}
	f := &Fallback{Primary: &stub{pages: [][]Hit{{{URL: "https://a.test/", Title: "A"}}}}, Secondary: good}
	if res, err := Run(context.Background(), f, Request{Query: "q", NumResults: 3}); err != nil || res[0].URL != "https://a.test/" {
		t.Fatalf("primary answered: %v %+v", err, res)
	}
	f = &Fallback{Primary: &stub{err: ErrBackend}, Secondary: &stub{err: &NoUsableError{Reasons: []string{"yahoo: CAPTCHA"}}}}
	var nu *NoUsableError
	if _, err := Run(context.Background(), f, Request{Query: "q", NumResults: 3}); !errors.As(err, &nu) || !errors.Is(err, ErrBackend) {
		t.Fatalf("both failed: %v", err)
	}
	if h := f.Health(); h.Backend != "custom" || h.Fallback == nil {
		t.Fatalf("health %+v", h)
	}
}
