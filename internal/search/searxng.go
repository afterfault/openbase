// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SearXNG queries a SearXNG instance's JSON API. The instance must enable the
// json format (search.formats in settings.yml).
//
// Many engines block datacenter addresses (a CAPTCHA, 403 or 429) or return
// results unrelated to the question. Probe checks every enabled engine with
// questions whose answers are known; Search then asks only the engines that
// answered, and reports which engines failed when nothing usable comes back.
type SearXNG struct {
	Base   *url.URL
	Client *http.Client
	Logger *slog.Logger

	mu      sync.Mutex
	engines map[string]*EngineStatus // nil until the first probe
	order   []string
	probed  time.Time
	probeOK bool
}

// Engine states.
const (
	StateOK      = "ok"      // answered the probe questions
	StateBlocked = "blocked" // CAPTCHA, access denied (403) or too many requests (429)
	StateJunk    = "junk"    // answered with results that do not answer the probe questions
	StateEmpty   = "empty"   // no results and no error; kept in rotation
	StateError   = "error"   // timeouts and other failures
	StateUnknown = "unknown" // not probed yet
)

// EngineStatus is one engine's health as the last probe or query saw it.
type EngineStatus struct {
	Name    string    `json:"name"`
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	Checked time.Time `json:"checked"`
	// until is when a block seen on a live query lapses and the engine is
	// tried again; a probe's verdict lasts until the next probe.
	until time.Time
}

// Status is a backend's health for /healthz.
type Status struct {
	Backend string `json:"backend"`
	// Usable is false when the last probe found no engine that answers.
	Usable   bool           `json:"usable"`
	Reason   string         `json:"reason,omitempty"`
	Probed   *time.Time     `json:"probed,omitempty"`
	Engines  []EngineStatus `json:"engines,omitempty"`
	Fallback *Status        `json:"fallback,omitempty"`
}

// Reporter is a backend that reports its health.
type Reporter interface {
	Health() Status
}

func statusOf(b Backend) Status {
	if r, ok := b.(Reporter); ok {
		return r.Health()
	}
	return Status{Backend: "custom", Usable: true}
}

// observedBlock is how long a block seen on a live query keeps an engine
// out of rotation before it is tried again.
const observedBlock = 5 * time.Minute

// NewSearXNG validates the base URL.
func NewSearXNG(base string) (*SearXNG, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("OPENBASE_SEARCH_URL must be an http or https URL")
	}
	return &SearXNG{Base: u, Client: &http.Client{Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type sxResult struct {
	URL           string   `json:"url"`
	Title         string   `json:"title"`
	Content       string   `json:"content"`
	PublishedDate *string  `json:"publishedDate"`
	ImgSrc        string   `json:"img_src"`
	Thumbnail     string   `json:"thumbnail"`
	Engines       []string `json:"engines"`
}

type sxBody struct {
	Results []sxResult `json:"results"`
	// Unresponsive lists [engine, reason] pairs, e.g. ["duckduckgo", "CAPTCHA"].
	Unresponsive [][]string `json:"unresponsive_engines"`
}

func (s *SearXNG) get(ctx context.Context, path string, q url.Values, out any) error {
	u := *s.Base
	u.Path += path
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	// SearXNG's bot detection wants a forwarded address on direct requests.
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set("X-Real-IP", "127.0.0.1")
	resp, err := s.Client.Do(req) // #nosec G704 -- the operator's configured search backend.
	if err != nil {
		return fmt.Errorf("%w: %s", ErrBackend, "request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: HTTP %d", ErrBackend, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("%w: unreadable response", ErrBackend)
	}
	return nil
}

func (s *SearXNG) query(ctx context.Context, query string, page int, engines []string) (*sxBody, error) {
	q := url.Values{"q": {query}, "format": {"json"}, "pageno": {strconv.Itoa(page)}, "safesearch": {"0"}}
	if len(engines) > 0 {
		q.Set("engines", strings.Join(engines, ","))
	}
	var body sxBody
	if err := s.get(ctx, "/search", q, &body); err != nil {
		return nil, err
	}
	return &body, nil
}

func (b *sxBody) hits() []Hit {
	hits := make([]Hit, 0, len(b.Results))
	for _, r := range b.Results {
		h := Hit{URL: r.URL, Title: r.Title, Snippet: r.Content, Image: r.ImgSrc}
		if h.Image == "" {
			h.Image = r.Thumbnail
		}
		if r.PublishedDate != nil {
			h.Published = parseTime(*r.PublishedDate)
		}
		hits = append(hits, h)
	}
	return hits
}

// Search runs one page of the query on the engines that answered the last
// probe. The first page fails with a NoUsableError when no engine returned
// anything, or when the results have nothing to do with the query.
//
// An engine that timed out on one page of a Run is not asked for the next
// pages, so one stalled engine costs one timeout, not one per page.
func (s *SearXNG) Search(ctx context.Context, query string, page int) ([]Hit, error) {
	engines := s.route()
	pg := pagesOf(ctx)
	if pg != nil && page > 1 {
		s.mu.Lock()
		all := slices.Clone(s.order)
		s.mu.Unlock()
		var ok bool
		if engines, ok = pg.without(engines, all); !ok {
			return nil, nil
		}
	}
	body, err := s.query(ctx, query, page, engines)
	if err != nil {
		return nil, err
	}
	s.observe(body.Unresponsive)
	for _, u := range body.Unresponsive {
		if len(u) >= 2 {
			state, reason := ClassifyReason(u[1])
			note(ctx, u[0]+": "+reason)
			if pg != nil && state == StateError && reason == "timeout" {
				pg.markSlow(u[0])
			}
		}
	}
	hits := body.hits()
	if page > 1 {
		return hits, nil
	}
	if len(hits) == 0 {
		return nil, &NoUsableError{Reasons: s.reasons(body.Unresponsive, "no engine returned results")}
	}
	if Junk(query, hits) {
		return nil, &NoUsableError{Reasons: s.reasons(body.Unresponsive, "the results do not mention the query's terms")}
	}
	return hits, nil
}

// route names the engines to ask: those not known to be blocked, junk or
// failing. Nil asks the instance's default engines (before the first probe,
// or when every engine is out, in case they have recovered).
func (s *SearXNG) route() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engines == nil {
		return nil
	}
	now := time.Now()
	var out []string
	for _, name := range s.order {
		e := s.engines[name]
		if usable(e.State) || (!e.until.IsZero() && now.After(e.until)) {
			out = append(out, name)
		}
	}
	if len(out) == 0 || len(out) == len(s.order) {
		return nil
	}
	return out
}

func usable(state string) bool {
	return state == StateOK || state == StateEmpty || state == StateUnknown
}

// observe takes blocks that a live query reports out of rotation for a few
// minutes. Timeouts and other errors are left to SearXNG's own suspension
// and the next probe: one slow answer should not drop an engine.
func (s *SearXNG) observe(unresponsive [][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range unresponsive {
		if len(u) < 2 {
			continue
		}
		state, reason := ClassifyReason(u[1])
		e := s.engines[u[0]]
		if state != StateBlocked || e == nil {
			continue
		}
		e.State, e.Reason, e.Checked, e.until = state, reason, time.Now(), time.Now().Add(observedBlock)
	}
}

// reasons explains an unusable answer: each engine that failed this query,
// then each engine the last probe took out of rotation.
func (s *SearXNG) reasons(unresponsive [][]string, fallback string) []string {
	var out []string
	seen := map[string]bool{}
	for _, u := range unresponsive {
		if len(u) < 2 || seen[u[0]] {
			continue
		}
		seen[u[0]] = true
		_, reason := ClassifyReason(u[1])
		out = append(out, u[0]+": "+reason)
	}
	s.mu.Lock()
	for _, name := range s.order {
		if e := s.engines[name]; !seen[name] && !usable(e.State) {
			out = append(out, name+": "+e.State+" ("+e.Reason+")")
		}
	}
	s.mu.Unlock()
	if len(out) == 0 {
		out = []string{fallback}
	}
	return out
}

// ClassifyReason maps a SearXNG unresponsive-engine reason to a state and a
// short reason: "Suspended: CAPTCHA" is blocked by a CAPTCHA.
func ClassifyReason(reason string) (state, short string) {
	r := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(reason), "Suspended:"))
	l := strings.ToLower(r)
	switch {
	case strings.Contains(l, "captcha"):
		return StateBlocked, "CAPTCHA"
	case strings.Contains(l, "access denied"), strings.Contains(l, "403"), strings.Contains(l, "forbidden"):
		return StateBlocked, "access denied (403)"
	case strings.Contains(l, "too many requests"), strings.Contains(l, "429"):
		return StateBlocked, "too many requests (429)"
	case strings.Contains(l, "timeout"):
		return StateError, "timeout"
	case r == "":
		return StateError, "failed"
	}
	return StateError, r
}

// A probe is a question whose answer any working web search engine puts in
// its first ten results.
type probe struct{ query, answer string }

var probes = []probe{
	{"Who wrote the novel Pride and Prejudice?", "austen"},
	{"What is the capital city of Australia?", "canberra"},
	{"Which planet is known as the Red Planet?", "mars"},
}

type sxConfig struct {
	Engines []struct {
		Name       string   `json:"name"`
		Enabled    bool     `json:"enabled"`
		Categories []string `json:"categories"`
	} `json:"engines"`
}

// Probe checks every enabled general engine with the probe questions and
// records each engine's state. It fails only when SearXNG itself cannot be
// read.
func (s *SearXNG) Probe(ctx context.Context) error {
	var cfg sxConfig
	if err := s.get(ctx, "/config", nil, &cfg); err != nil {
		s.mu.Lock()
		s.probed, s.probeOK = time.Now(), false
		s.mu.Unlock()
		return err
	}
	var names []string
	for _, e := range cfg.Engines {
		if e.Enabled && slices.Contains(e.Categories, "general") {
			names = append(names, e.Name)
		}
	}
	results := make([]*EngineStatus, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { results[i] = s.probeEngine(ctx, name) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	m := map[string]*EngineStatus{}
	for _, e := range results {
		m[e.Name] = e
		if s.Logger != nil && e.State != StateOK {
			s.Logger.Warn("search engine out of rotation", "engine", e.Name, "state", e.State, "reason", e.Reason)
		}
	}
	s.mu.Lock()
	s.engines, s.order, s.probed, s.probeOK = m, names, time.Now(), true
	s.mu.Unlock()
	return nil
}

func (s *SearXNG) probeEngine(ctx context.Context, name string) *EngineStatus {
	var outcomes []Outcome
	for _, p := range probes {
		o := Outcome{}
		body, err := s.query(ctx, p.query, 1, []string{name})
		if err != nil {
			o.Err = err.Error()
		} else {
			for _, u := range body.Unresponsive {
				if len(u) >= 2 && u[0] == name {
					o.Unresponsive = u[1]
				}
			}
			o.Results = len(body.Results)
			o.Answered = answers(body.hits(), p.answer)
		}
		outcomes = append(outcomes, o)
		if state, _ := Classify(outcomes); state == StateBlocked {
			break // one block is enough; do not keep knocking
		}
	}
	state, reason := Classify(outcomes)
	return &EngineStatus{Name: name, State: state, Reason: reason, Checked: time.Now()}
}

// Outcome is one probe question's result for one engine.
type Outcome struct {
	Err          string // the request to SearXNG failed
	Unresponsive string // SearXNG's reason for the engine, if any
	Results      int
	Answered     bool // the known answer is in the first ten results
}

// Classify turns an engine's probe outcomes into a state and a reason.
// A block wins; then an engine whose results mostly miss known answers is
// junk; an engine with no results and no errors is empty.
func Classify(outcomes []Outcome) (state, reason string) {
	var withResults, answered int
	var errReason string
	for _, o := range outcomes {
		if o.Unresponsive != "" {
			st, r := ClassifyReason(o.Unresponsive)
			if st == StateBlocked {
				return st, r
			}
			errReason = r
		}
		if o.Err != "" {
			errReason = o.Err
		}
		if o.Results > 0 {
			withResults++
			if o.Answered {
				answered++
			}
		}
	}
	switch {
	case withResults >= 2 && answered*2 < withResults:
		return StateJunk, fmt.Sprintf("results missed the answer to %d of %d probe questions", withResults-answered, withResults)
	case answered > 0:
		return StateOK, ""
	case errReason != "":
		return StateError, errReason
	case withResults > 0:
		return StateJunk, "results missed the answer to the probe question"
	}
	return StateEmpty, "no results for the probe questions"
}

// Watch probes at once, then every interval. While SearXNG cannot be
// reached it retries every minute.
func (s *SearXNG) Watch(ctx context.Context, every time.Duration) {
	for {
		wait := every
		pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := s.Probe(pctx); err != nil && ctx.Err() == nil {
			if s.Logger != nil {
				s.Logger.Warn("search engine probe failed", "error", err.Error())
			}
			wait = min(every, time.Minute)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Health reports the engines as the last probe and queries saw them.
func (s *SearXNG) Health() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Backend: "searxng", Usable: true}
	if s.probed.IsZero() {
		st.Reason = "engines not probed yet"
		return st
	}
	p := s.probed
	st.Probed = &p
	if !s.probeOK {
		st.Usable, st.Reason = false, "SearXNG did not answer the last probe"
		return st
	}
	st.Usable = false
	for _, name := range s.order {
		e := *s.engines[name]
		st.Engines = append(st.Engines, e)
		if e.State == StateOK {
			st.Usable = true
		}
	}
	if !st.Usable {
		st.Reason = "no engine answered the probe questions; see docs/search.md"
	}
	return st
}
