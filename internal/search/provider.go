// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Providers are the hosted search APIs OpenBase can use with the operator's
// own key, in place of or in front of the built-in engines.
var Providers = []string{"exa", "parallel", "brave", "tavily", "search1api"}

var endpoints = map[string]string{
	"exa":        "https://api.exa.ai/search",
	"parallel":   "https://api.parallel.ai/v1/search",
	"brave":      "https://api.search.brave.com/res/v1/web/search",
	"tavily":     "https://api.tavily.com/search",
	"search1api": "https://api.search1api.com/search",
}

// Provider queries a hosted search API.
type Provider struct {
	Name, Key string
	// Endpoint is the API URL; tests point it at a local server.
	Endpoint string
	Client   *http.Client

	mu       sync.Mutex
	lastErr  string
	lastCall time.Time
}

// NewProvider returns the named provider, or an error naming the choices.
func NewProvider(name, key string) (*Provider, error) {
	ep, ok := endpoints[name]
	if !ok {
		return nil, fmt.Errorf("unknown search provider %q: use one of %s", name, strings.Join(Providers, ", "))
	}
	if key == "" {
		return nil, fmt.Errorf("search provider %s needs a key", name)
	}
	return &Provider{Name: name, Key: key, Endpoint: ep, Client: &http.Client{Timeout: 20 * time.Second}}, nil
}

// Search answers the first page; providers return all results at once.
func (p *Provider) Search(ctx context.Context, query string, page int) ([]Hit, error) {
	if page > 1 {
		return nil, nil
	}
	return p.SearchRequest(ctx, Request{Query: query, NumResults: 10})
}

// SearchRequest sends the query with the result count and, where the
// provider supports them, the domain and date filters. Run applies every
// filter again to what comes back.
func (p *Provider) SearchRequest(ctx context.Context, req Request) ([]Hit, error) {
	hits, err := p.call(ctx, req)
	p.mu.Lock()
	p.lastCall, p.lastErr = time.Now(), ""
	if err != nil {
		p.lastErr = err.Error()
	}
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	filtered := len(req.IncludeDomains) > 0 || len(req.ExcludeDomains) > 0 || req.StartPublished != nil || req.EndPublished != nil
	if len(hits) == 0 && !filtered {
		return nil, &NoUsableError{Reasons: []string{p.Name + ": no results"}}
	}
	return hits, nil
}

func (p *Provider) call(ctx context.Context, req Request) ([]Hit, error) {
	n := max(req.NumResults, 1)
	var (
		method      = http.MethodPost
		target      = p.Endpoint
		body        any
		headerName  = "x-api-key"
		headerValue = p.Key
	)
	switch p.Name {
	case "exa":
		b := map[string]any{"query": req.Query, "type": "auto", "numResults": n, "contents": map[string]any{"highlights": true}}
		if len(req.IncludeDomains) > 0 {
			b["includeDomains"] = req.IncludeDomains
		}
		if len(req.ExcludeDomains) > 0 {
			b["excludeDomains"] = req.ExcludeDomains
		}
		if req.StartPublished != nil {
			b["startPublishedDate"] = req.StartPublished.Format(time.RFC3339)
		}
		if req.EndPublished != nil {
			b["endPublishedDate"] = req.EndPublished.Format(time.RFC3339)
		}
		body = b
	case "parallel":
		body = map[string]any{"objective": req.Query, "search_queries": []string{req.Query}, "advanced_settings": map[string]any{"max_results": n}}
	case "tavily":
		b := map[string]any{"query": req.Query, "search_depth": "basic", "max_results": min(n, 20)}
		if len(req.IncludeDomains) > 0 {
			b["include_domains"] = req.IncludeDomains
		}
		if len(req.ExcludeDomains) > 0 {
			b["exclude_domains"] = req.ExcludeDomains
		}
		body = b
		headerName, headerValue = "Authorization", "Bearer "+p.Key
	case "search1api":
		b := map[string]any{"query": req.Query, "max_results": min(n, 50)}
		if len(req.IncludeDomains) > 0 {
			b["include_sites"] = req.IncludeDomains
		}
		if len(req.ExcludeDomains) > 0 {
			b["exclude_sites"] = req.ExcludeDomains
		}
		body = b
		headerName, headerValue = "Authorization", "Bearer "+p.Key
	case "brave":
		method, headerName = http.MethodGet, "X-Subscription-Token"
		q := url.Values{"q": {req.Query}, "count": {strconv.Itoa(min(n, 20))}, "extra_snippets": {"true"}}
		target += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	hr, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "application/json")
	if body != nil {
		hr.Header.Set("Content-Type", "application/json")
	}
	hr.Header.Set(headerName, headerValue)
	resp, err := p.Client.Do(hr) // #nosec G704 -- the operator's configured search provider.
	if err != nil {
		return nil, fmt.Errorf("%w: %s request failed", ErrBackend, p.Name)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered HTTP %d", ErrBackend, p.Name, resp.StatusCode)
	}
	var d providerBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("%w: %s answered something unreadable", ErrBackend, p.Name)
	}
	return d.hits(p.Name), nil
}

type providerResult struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	// Exa
	Highlights    []string `json:"highlights"`
	PublishedDate string   `json:"publishedDate"`
	Image         string   `json:"image"`
	// Parallel
	Excerpts    []string `json:"excerpts"`
	PublishDate string   `json:"publish_date"`
	// Tavily
	Content       string `json:"content"`
	PublishedTime string `json:"published_date"`
	// Brave
	Description   string   `json:"description"`
	ExtraSnippets []string `json:"extra_snippets"`
	PageAge       string   `json:"page_age"`
	Thumbnail     struct {
		Src string `json:"src"`
	} `json:"thumbnail"`
	// Search1API
	Link    string `json:"link"`
	Snippet string `json:"snippet"`
}

type providerBody struct {
	Results []providerResult `json:"results"`
	Web     struct {
		Results []providerResult `json:"results"`
	} `json:"web"`
}

var tags = regexp.MustCompile(`<[^>]*>`)

func plain(s string) string {
	return strings.TrimSpace(html.UnescapeString(tags.ReplaceAllString(s, "")))
}

func (d providerBody) hits(name string) []Hit {
	rs := d.Results
	if name == "brave" {
		rs = d.Web.Results
	}
	hits := make([]Hit, 0, len(rs))
	for _, r := range rs {
		h := Hit{URL: r.URL, Title: plain(r.Title)}
		var date string
		switch name {
		case "exa":
			h.Excerpts, h.Image, date = r.Highlights, r.Image, r.PublishedDate
		case "parallel":
			h.Excerpts, date = r.Excerpts, r.PublishDate
		case "tavily":
			h.Snippet, date = r.Content, r.PublishedTime
		case "search1api":
			h.URL, h.Snippet = r.Link, plain(r.Snippet)
		case "brave":
			h.Snippet, h.Image, date = plain(r.Description), r.Thumbnail.Src, r.PageAge
			for _, x := range r.ExtraSnippets {
				h.Excerpts = append(h.Excerpts, plain(x))
			}
			if h.Snippet != "" && len(h.Excerpts) > 0 {
				h.Excerpts = append([]string{h.Snippet}, h.Excerpts...)
			}
		}
		if date != "" {
			h.Published = parseTime(date)
		}
		hits = append(hits, h)
	}
	return hits
}

// Health reports the provider and how its last call went.
func (p *Provider) Health() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Status{Backend: p.Name, Usable: p.lastErr == ""}
	if !p.lastCall.IsZero() {
		t := p.lastCall
		s.Probed = &t
	}
	if p.lastErr != "" {
		s.Reason = "last call failed: " + p.lastErr
	}
	return s
}
