// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Verdict says what a page load really got, beyond "it loaded": an error
// page, a rate limit or a bot check renders like any other page.
type Verdict string

// The verdicts, from the most specific.
const (
	VerdictOK          Verdict = "ok"
	VerdictHTTPError   Verdict = "http_error"
	VerdictRateLimited Verdict = "rate_limited"
	VerdictChallenge   Verdict = "challenge"
	VerdictLoginWall   Verdict = "login_wall"
)

// Document is a tab's main-frame document request.
type Document struct {
	Seq     int64 // changes with every new document request
	URL     string
	Method  string
	Status  int // 0 until the response arrives, or when the load failed
	Failure string
	Headers map[string]string
}

// Header returns a response header, matched in any case.
func (d Document) Header(name string) string {
	for k, v := range d.Headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// Document returns the tab's latest main-frame document request, and false
// when it has made none (about:blank, data: URLs).
func (b *Browser) Document(tabID string) (Document, bool) {
	tab, err := b.tab(tabID)
	if err != nil {
		return Document{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r := tab.doc
	if r == nil {
		return Document{}, false
	}
	h := make(map[string]string, len(r.RespHeaders))
	for k, v := range r.RespHeaders {
		h[k] = v
	}
	return Document{Seq: r.Seq, URL: r.URL, Method: r.Method, Status: r.Status, Failure: r.Failure, Headers: h}, true
}

// NavStart returns the sequence number the tab's last navigation started at,
// for NetworkFilter.Since; 0 before the first one.
func (b *Browser) NavStart(tabID string) int64 {
	tab, err := b.tab(tabID)
	if err != nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return tab.navSeq
}

// PageSignals are what a verdict is judged from.
type PageSignals struct {
	Doc       Document
	Title     string
	Text      string // the start of the page's visible text
	URL       string // where the tab ended up
	Requested string // the URL the agent asked for, if it named one
	Password  bool   // the page has a password field
}

// Signals reads a tab's verdict inputs: its document request and a short
// look at the page.
func (b *Browser) Signals(ctx context.Context, tabID, requested string) (PageSignals, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return PageSignals{}, err
	}
	s := PageSignals{Requested: requested}
	s.Doc, _ = b.Document(tab.ID)
	var page struct {
		Title    string `json:"title"`
		URL      string `json:"url"`
		Text     string `json:"text"`
		Password bool   `json:"password"`
	}
	if err := b.eval(ctx, tab, signalsJS, &page); err != nil {
		return s, err
	}
	s.Title, s.URL, s.Text, s.Password = page.Title, page.URL, page.Text, page.Password
	return s, nil
}

const signalsJS = `({title: document.title, url: location.href, text: (document.body ? document.body.innerText : "").slice(0, 2000), password: !!document.querySelector("input[type=password]")})`

// challengeTitle matches the titles of Cloudflare's interstitial pages.
var challengeTitle = regexp.MustCompile(`(?i)^\s*(just a moment|verifying|attention required|checking your browser)`)

// loginPath matches URL paths of sign-in pages.
var loginPath = regexp.MustCompile(`(?i)(^|/)(log-?in|sign-?in|signon|auth|sso|session|account/login)(/|$|\.|\?)`)

// Judge gives a page its verdict and a short reason. The rules are kept
// simple on purpose, checked in this order:
//
//   - challenge: a Cloudflare bot check. The response has a cf-mitigated
//     header (Cloudflare sets it to "challenge"), or the title is the
//     interstitial's ("Just a moment...", "Verifying...") on a page from
//     Cloudflare (a cf-ray or "server: cloudflare" header, or the text names
//     Cloudflare).
//   - rate_limited: HTTP 429 or 503.
//   - login_wall: HTTP 401 or 407, or the tab ended on a sign-in page with a
//     password field that the agent did not ask for.
//   - http_error: any other status of 400 or more.
//   - ok: everything else, including loads with no HTTP response.
func Judge(s PageSignals) (Verdict, string) {
	d := s.Doc
	cloudflare := d.Header("cf-ray") != "" || strings.Contains(strings.ToLower(d.Header("server")), "cloudflare") ||
		strings.Contains(strings.ToLower(s.Text), "cloudflare")
	switch {
	case d.Header("cf-mitigated") != "":
		return VerdictChallenge, fmt.Sprintf("Cloudflare bot check (cf-mitigated: %s)", d.Header("cf-mitigated"))
	case challengeTitle.MatchString(s.Title) && cloudflare:
		return VerdictChallenge, fmt.Sprintf("Cloudflare bot check page %q", strings.TrimSpace(s.Title))
	case d.Status == 429 || d.Status == 503:
		return VerdictRateLimited, statusText(d.Status)
	case d.Status == 401 || d.Status == 407:
		return VerdictLoginWall, statusText(d.Status)
	case s.Password && loginPath.MatchString(pathOf(s.URL)) && (s.Requested == "" || !loginPath.MatchString(pathOf(s.Requested))):
		return VerdictLoginWall, "redirected to a sign-in page"
	case d.Status >= 400:
		return VerdictHTTPError, statusText(d.Status)
	}
	return VerdictOK, ""
}

func statusText(code int) string {
	switch code {
	case 401:
		return "HTTP 401 Unauthorized"
	case 403:
		return "HTTP 403 Forbidden"
	case 404:
		return "HTTP 404 Not Found"
	case 407:
		return "HTTP 407 Proxy Authentication Required"
	case 429:
		return "HTTP 429 Too Many Requests"
	case 500:
		return "HTTP 500 Internal Server Error"
	case 502:
		return "HTTP 502 Bad Gateway"
	case 503:
		return "HTTP 503 Service Unavailable"
	}
	return "HTTP " + strconv.Itoa(code)
}

func pathOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Path
}

// StatusFilter selects requests by HTTP status.
type StatusFilter func(r *Request) bool

// ParseStatusFilter reads a status filter: an exact status (404), a class
// (4xx), a comparison (>=400, <300, >399) or "failed" (a network failure or a
// status of 400 or more).
func ParseStatusFilter(spec string) (StatusFilter, error) {
	s := strings.ToLower(strings.ReplaceAll(spec, " ", ""))
	bad := fmt.Errorf("status %q: use a status like 404, a class like 4xx, a comparison like >=400, or failed", spec)
	switch {
	case s == "":
		return nil, nil
	case s == "failed":
		return func(r *Request) bool { return r.Failed() }, nil
	case len(s) == 3 && s[1:] == "xx" && s[0] >= '1' && s[0] <= '5':
		lo := int(s[0]-'0') * 100
		return func(r *Request) bool { return r.Status >= lo && r.Status < lo+100 }, nil
	}
	op := ""
	for _, o := range []string{">=", "<=", ">", "<", "="} {
		if strings.HasPrefix(s, o) {
			op, s = o, s[len(o):]
			break
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 100 || n > 599 {
		return nil, bad
	}
	switch op {
	case ">=":
		return func(r *Request) bool { return r.Status >= n }, nil
	case "<=":
		return func(r *Request) bool { return r.Status > 0 && r.Status <= n }, nil
	case ">":
		return func(r *Request) bool { return r.Status > n }, nil
	case "<":
		return func(r *Request) bool { return r.Status > 0 && r.Status < n }, nil
	}
	return func(r *Request) bool { return r.Status == n }, nil
}
