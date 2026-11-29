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
	// Widget is a bot-check widget in the page: Cloudflare's challenge
	// form or Turnstile, or a CAPTCHA frame.
	Widget bool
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
		Widget   bool   `json:"widget"`
	}
	if err := b.eval(ctx, tab, signalsJS, &page); err != nil {
		return s, err
	}
	s.Title, s.URL, s.Text, s.Password, s.Widget = page.Title, page.URL, page.Text, page.Password, page.Widget
	return s, nil
}

const signalsJS = `({title: document.title, url: location.href, text: (document.body ? document.body.innerText : "").slice(0, 2000), password: !!document.querySelector("input[type=password]"), widget: !!document.querySelector("#challenge-form, #challenge-stage, .cf-turnstile, [name=cf-turnstile-response], iframe[src*=\"challenges.cloudflare.com\"], script[src*=\"challenges.cloudflare.com\"], iframe[src*=\"captcha\"]")})`

// cfChallengeTitle matches the exact titles of Cloudflare's interstitial
// pages, not titles that merely start with the same word.
var cfChallengeTitle = regexp.MustCompile(`(?i)^\s*(just a moment\.*|attention required!?( \| cloudflare)?|verifying you are human\.*|checking your browser( before accessing.*)?|one more step)\s*$`)

// blockTitle matches the titles bot-check vendors give their block pages.
var blockTitle = regexp.MustCompile(`(?i)^\s*(security check\b|access to this page has been denied|access denied\s*$|it needs a human touch|pardon our interruption|are you a robot|human verification|robot or human)`)

// botText is wording a bot check shows instead of the page.
var botText = regexp.MustCompile(`(?i)(press (&|and) hold to confirm you are a human|verify you are (a )?human|confirm you are not a robot|enable javascript and cookies to continue)`)

// loginPath matches URL paths of sign-in pages.
var loginPath = regexp.MustCompile(`(?i)(^|/)(log-?in|sign-?in|signon|auth|sso|session|account/login)(/|$|\.|\?)`)

// vendorChallenge names the bot check a response comes from, by the headers
// and URL markers the vendors set: Cloudflare, Vercel, DataDome,
// PerimeterX and AWS WAF. It returns "" for none.
func vendorChallenge(s PageSignals) string {
	d := s.Doc
	lower := func(name string) string { return strings.ToLower(strings.TrimSpace(d.Header(name))) }
	switch {
	case d.Header("cf-mitigated") != "":
		return fmt.Sprintf("Cloudflare bot check (cf-mitigated: %s)", d.Header("cf-mitigated"))
	case d.Header("x-vercel-mitigated") != "":
		return fmt.Sprintf("Vercel Security Checkpoint (x-vercel-mitigated: %s)", d.Header("x-vercel-mitigated"))
	case d.Header("x-datadome") != "" || strings.Contains(lower("server"), "datadome"):
		return "DataDome bot check"
	case d.Header("x-px-blocked") != "" || (d.Status >= 400 && strings.Contains(strings.ToLower(s.Text), "perimeterx")):
		return "PerimeterX bot check"
	case lower("x-amzn-waf-action") == "captcha" || lower("x-amzn-waf-action") == "challenge":
		return fmt.Sprintf("AWS WAF %s", lower("x-amzn-waf-action"))
	case strings.Contains(s.URL, "__cf_chl_") || strings.Contains(d.URL, "__cf_chl_"):
		return "Cloudflare bot check (the page is a __cf_chl_ challenge URL)"
	}
	return ""
}

// Judge gives a page its verdict and a short reason. The rules are kept
// simple on purpose, checked in this order:
//
//   - challenge: a bot check. First the vendors' own signals (see
//     vendorChallenge). Then Cloudflare's exact interstitial titles ("Just a
//     moment...", "Verifying you are human") on a Cloudflare response that
//     is an error status or carries the challenge widget. Then a vendor
//     block-page title ("Security Check", "Access to this page has been
//     denied") or bot-check wording on an error status.
//   - rate_limited: HTTP 429 or 503.
//   - login_wall: HTTP 401 or 407, or the tab ended on a sign-in page with a
//     password field that the agent did not ask for.
//   - http_error: any other status of 400 or more.
//   - ok: everything else, including loads with no HTTP response.
func Judge(s PageSignals) (Verdict, string) {
	d := s.Doc
	cloudflare := d.Header("cf-ray") != "" || strings.Contains(strings.ToLower(d.Header("server")), "cloudflare")
	if v := vendorChallenge(s); v != "" {
		return VerdictChallenge, v
	}
	switch {
	case cfChallengeTitle.MatchString(s.Title) && cloudflare && (d.Status >= 400 || s.Widget):
		return VerdictChallenge, fmt.Sprintf("Cloudflare bot check page %q", strings.TrimSpace(s.Title))
	case d.Status >= 400 && (blockTitle.MatchString(s.Title) || botText.MatchString(s.Text)):
		return VerdictChallenge, fmt.Sprintf("bot check page %q (%s)", strings.TrimSpace(s.Title), statusText(d.Status))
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
