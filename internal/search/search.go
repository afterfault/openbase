// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package search answers the Search API from a pluggable backend. The
// shipped backend is SearXNG, a self-hosted metasearch engine that needs no
// paid keys.
package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Request is a validated Search API call.
type Request struct {
	Query                        string
	NumResults                   int
	IncludeDomains               []string
	ExcludeDomains               []string
	StartPublished, EndPublished *time.Time
}

// Result is one normalised hit. Snippet and Rank are OpenBase additions.
type Result struct {
	ID            string     `json:"id"`
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	PublishedDate *time.Time `json:"publishedDate,omitempty"`
	Image         string     `json:"image,omitempty"`
	Excerpts      []string   `json:"excerpts,omitempty"`
	Snippet       string     `json:"snippet"`
	Rank          int        `json:"rank"`
}

// Hit is what a backend returns before filtering.
type Hit struct {
	URL, Title, Snippet, Image string
	Published                  *time.Time
}

// Backend runs one query page; page counts from 1.
type Backend interface {
	Search(ctx context.Context, query string, page int) ([]Hit, error)
}

// ErrBackend means the backend failed or answered something unreadable.
var ErrBackend = errors.New("search backend unavailable")

// Run queries the backend, filters by domain and date, and ranks the rest.
// It reads up to three backend pages to fill numResults after filtering.
func Run(ctx context.Context, b Backend, req Request) ([]Result, error) {
	out := []Result{}
	seen := map[string]bool{}
	for page := 1; page <= 3 && len(out) < req.NumResults; page++ {
		hits, err := b.Search(ctx, req.Query, page)
		if err != nil {
			return nil, err
		}
		if len(hits) == 0 {
			break
		}
		for _, h := range hits {
			if len(out) == req.NumResults {
				break
			}
			u, err := url.Parse(h.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || seen[h.URL] || !keep(u.Hostname(), req) || !inRange(h.Published, req) {
				continue
			}
			seen[h.URL] = true
			r := Result{ID: strconv.Itoa(len(out) + 1), URL: h.URL, Title: strings.TrimSpace(h.Title), PublishedDate: h.Published,
				Image: h.Image, Snippet: strings.TrimSpace(h.Snippet), Rank: len(out) + 1}
			if r.Snippet != "" {
				r.Excerpts = []string{r.Snippet}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func matches(host, domain string) bool {
	host, domain = strings.ToLower(host), strings.ToLower(strings.TrimPrefix(domain, "*."))
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func keep(host string, req Request) bool {
	for _, d := range req.ExcludeDomains {
		if matches(host, d) {
			return false
		}
	}
	if len(req.IncludeDomains) == 0 {
		return true
	}
	for _, d := range req.IncludeDomains {
		if matches(host, d) {
			return true
		}
	}
	return false
}

func inRange(p *time.Time, req Request) bool {
	if req.StartPublished == nil && req.EndPublished == nil {
		return true
	}
	if p == nil {
		return false
	}
	return (req.StartPublished == nil || !p.Before(*req.StartPublished)) && (req.EndPublished == nil || !p.After(*req.EndPublished))
}

// SearXNG queries a SearXNG instance's JSON API. The instance must enable the
// json format (search.formats in settings.yml).
type SearXNG struct {
	Base   *url.URL
	Client *http.Client
}

// NewSearXNG validates the base URL.
func NewSearXNG(base string) (*SearXNG, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("OPENBASE_SEARCH_URL must be an http or https URL")
	}
	return &SearXNG{Base: u, Client: &http.Client{Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Search runs one page of the query.
func (s *SearXNG) Search(ctx context.Context, query string, page int) ([]Hit, error) {
	u := *s.Base
	u.Path += "/search"
	u.RawQuery = url.Values{"q": {query}, "format": {"json"}, "pageno": {strconv.Itoa(page)}, "safesearch": {"0"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	// SearXNG's bot detection wants a forwarded address on direct requests.
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set("X-Real-IP", "127.0.0.1")
	resp, err := s.Client.Do(req) // #nosec G704 -- the operator's configured search backend.
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBackend, "request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrBackend, resp.StatusCode)
	}
	var body struct {
		Results []struct {
			URL           string  `json:"url"`
			Title         string  `json:"title"`
			Content       string  `json:"content"`
			PublishedDate *string `json:"publishedDate"`
			ImgSrc        string  `json:"img_src"`
			Thumbnail     string  `json:"thumbnail"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%w: unreadable response", ErrBackend)
	}
	hits := make([]Hit, 0, len(body.Results))
	for _, r := range body.Results {
		h := Hit{URL: r.URL, Title: r.Title, Snippet: r.Content, Image: r.ImgSrc}
		if h.Image == "" {
			h.Image = r.Thumbnail
		}
		if r.PublishedDate != nil {
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
				if t, err := time.Parse(layout, *r.PublishedDate); err == nil {
					t = t.UTC()
					h.Published = &t
					break
				}
			}
		}
		hits = append(hits, h)
	}
	return hits, nil
}
