// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package search answers the Search API from a pluggable backend. The free
// default is SearXNG, a self-hosted metasearch engine that needs no paid
// keys; Exa, Parallel, Brave Search, Tavily and Search1API are optional
// providers that use the operator's own key (provider.go).
package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/hostmatch"
)

// Request is a validated Search API call.
type Request struct {
	Query                        string
	NumResults                   int
	IncludeDomains               []string
	ExcludeDomains               []string
	StartPublished, EndPublished *time.Time
	// pages caps the backend pages Run reads; 0 reads up to three.
	pages int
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

// Hit is what a backend returns before filtering. Excerpts, when a provider
// returns several passages, replace the snippet as the result's excerpts.
type Hit struct {
	URL, Title, Snippet, Image string
	Excerpts                   []string
	Published                  *time.Time
}

// Backend runs one query page; page counts from 1.
type Backend interface {
	Search(ctx context.Context, query string, page int) ([]Hit, error)
}

// RequestBackend is a backend that answers the whole request in one call,
// so it can pass the result count, domains and dates to its provider. Run
// prefers it to paging through Backend.Search.
type RequestBackend interface {
	SearchRequest(ctx context.Context, req Request) ([]Hit, error)
}

// ErrBackend means the backend failed or answered something unreadable.
var ErrBackend = errors.New("search backend unavailable")

// NoUsableError means the backend answered but nothing it returned is
// usable: every engine was blocked, failed or came back empty, or the
// results had nothing to do with the query. It is never a silent empty list.
type NoUsableError struct {
	// Reasons name each engine and what went wrong, e.g. "duckduckgo: CAPTCHA".
	Reasons []string
}

func (e *NoUsableError) Error() string {
	msg := "no usable results: engines blocked or empty"
	if len(e.Reasons) > 0 {
		msg += " (" + strings.Join(e.Reasons, "; ") + ")"
	}
	return msg
}

// Notes collects what degraded a search that still answered: engines that
// did not respond, a provider that failed over to the built-in engines.
type Notes struct {
	mu   sync.Mutex
	list []string
}

type notesKey struct{}

// WithNotes returns a context whose searches record their notes in n.
func WithNotes(ctx context.Context) (context.Context, *Notes) {
	n := &Notes{}
	return context.WithValue(ctx, notesKey{}, n), n
}

// List returns the notes in the order they were made, without repeats.
func (n *Notes) List() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.list...)
}

// pages carries what the earlier pages of one Run learned, so a later page
// does not wait again for an engine that timed out on this query.
type pages struct {
	mu   sync.Mutex
	slow map[string]bool
}

type pagesKey struct{}

func pagesOf(ctx context.Context) *pages {
	p, _ := ctx.Value(pagesKey{}).(*pages)
	return p
}

func (p *pages) markSlow(engine string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.slow[engine] = true
}

// without drops the slow engines from engines (all, when engines is nil). ok
// is false when every engine is slow, so the page is not worth asking for.
func (p *pages) without(engines, all []string) (out []string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.slow) == 0 {
		return engines, true
	}
	if engines == nil {
		engines = all
	}
	if len(engines) == 0 {
		return nil, true // engines not known yet: ask the default set
	}
	for _, e := range engines {
		if !p.slow[e] {
			out = append(out, e)
		}
	}
	return out, len(out) > 0
}

func note(ctx context.Context, s string) {
	n, _ := ctx.Value(notesKey{}).(*Notes)
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, x := range n.list {
		if x == s {
			return
		}
	}
	n.list = append(n.list, s)
}

// Run queries the backend, filters by domain and date, and ranks the rest.
// It reads up to three backend pages to fill numResults after filtering.
func Run(ctx context.Context, b Backend, req Request) ([]Result, error) {
	if f, ok := b.(*Fallback); ok {
		return f.run(ctx, req)
	}
	out := []Result{}
	seen := map[string]bool{}
	add := func(hits []Hit) {
		for _, h := range hits {
			if len(out) == req.NumResults {
				return
			}
			u, err := url.Parse(h.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || seen[h.URL] || !keep(u.Hostname(), req) || !inRange(h.Published, req) {
				continue
			}
			seen[h.URL] = true
			r := Result{ID: strconv.Itoa(len(out) + 1), URL: h.URL, Title: strings.TrimSpace(h.Title), PublishedDate: h.Published,
				Image: h.Image, Snippet: strings.TrimSpace(h.Snippet), Rank: len(out) + 1}
			for _, x := range h.Excerpts {
				if x = strings.TrimSpace(x); x != "" {
					r.Excerpts = append(r.Excerpts, x)
				}
			}
			if r.Snippet == "" && len(r.Excerpts) > 0 {
				r.Snippet = r.Excerpts[0]
			}
			if len(r.Excerpts) == 0 && r.Snippet != "" {
				r.Excerpts = []string{r.Snippet}
			}
			out = append(out, r)
		}
	}
	if rb, ok := b.(RequestBackend); ok {
		hits, err := rb.SearchRequest(ctx, req)
		if err != nil {
			return nil, err
		}
		add(hits)
		return out, nil
	}
	ctx = context.WithValue(ctx, pagesKey{}, &pages{slow: map[string]bool{}})
	pages := 3
	if req.pages > 0 {
		pages = req.pages
	}
	for page := 1; page <= pages && len(out) < req.NumResults; page++ {
		hits, err := b.Search(ctx, req.Query, page)
		if err != nil {
			if page > 1 {
				break // keep what the first pages gave
			}
			return nil, err
		}
		if len(hits) == 0 {
			break
		}
		add(hits)
	}
	return out, nil
}

// Fallback answers from Primary and, when Primary fails, from Secondary:
// a paid provider first, the free built-in engines after it.
type Fallback struct {
	Primary, Secondary Backend
	Logger             *slog.Logger
}

// Search implements Backend for callers that page by hand.
func (f *Fallback) Search(ctx context.Context, query string, page int) ([]Hit, error) {
	hits, err := f.Primary.Search(ctx, query, page)
	if err == nil {
		return hits, nil
	}
	f.log(err)
	return f.Secondary.Search(ctx, query, page)
}

func (f *Fallback) run(ctx context.Context, req Request) ([]Result, error) {
	out, err := Run(ctx, f.Primary, req)
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	f.log(err)
	note(ctx, "provider failed, answered by the built-in engines: "+err.Error())
	out, err2 := Run(ctx, f.Secondary, req)
	if err2 != nil {
		return nil, fmt.Errorf("%w; fallback: %w", err, err2)
	}
	return out, nil
}

func (f *Fallback) log(err error) {
	if f.Logger != nil {
		f.Logger.Warn("search provider failed; answering from the built-in engines", "error", err.Error())
	}
}

// Health reports both backends.
func (f *Fallback) Health() Status {
	s := statusOf(f.Primary)
	fb := statusOf(f.Secondary)
	s.Fallback = &fb
	return s
}

func matches(host, domain string) bool {
	return hostmatch.Under(host, strings.TrimPrefix(strings.TrimSpace(domain), "*."))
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

// parseTime reads the date formats search backends use.
func parseTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}
