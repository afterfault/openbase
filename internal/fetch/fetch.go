// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package fetch retrieves one URL for the Fetch API, either with a real
// browser session (the default) or with a plain HTTP client.
package fetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
)

// Request is a validated Fetch API call.
type Request struct {
	URL              *url.URL
	AllowRedirects   bool
	AllowInsecureSSL bool
	Format           string // raw, markdown or text
	Screenshot       bool
	Timeout          time.Duration
	// Routes are the proxy routes; Egress is the whole egress setting for a
	// browser fetch (routes plus ignoreCertificateErrors).
	Routes    []contract.ProxyRoute
	ContextID string
}

// Result is the Fetch API response body.
type Result struct {
	ID          string            `json:"id"`
	StatusCode  int               `json:"statusCode"`
	Headers     map[string]string `json:"headers"`
	Content     string            `json:"content"`
	ContentType string            `json:"contentType"`
	Encoding    string            `json:"encoding"`
	// OpenBase additions. URL and Engine travel as response headers
	// (X-OpenBase-Final-Url, X-OpenBase-Engine) so the body keeps the
	// Browserbase shape; Screenshot appears only when the caller asks.
	URL        string `json:"-"`
	Engine     string `json:"-"`
	Screenshot string `json:"screenshot,omitempty"`
	// empty marks an HTML page with almost no text and scripts to render it
	// (RetryInBrowser).
	empty bool
}

// Error carries the HTTP status the API should answer with.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(status int, format string, args ...any) error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}

// Fetcher holds the address policy and limits shared by both engines.
type Fetcher struct {
	Guard    *netguard.Guard
	MaxBytes int64
	// Browsers opens fetch sessions; nil disables the browser engine.
	Browsers Browsers
}

// CheckTarget rejects URLs whose host resolves only to denied addresses
// before any work starts. The dial-time guard still applies afterwards, so a
// name that later resolves elsewhere is caught too.
func (f *Fetcher) CheckTarget(ctx context.Context, u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fail(400, "url must be an http or https URL")
	}
	if u.Hostname() == "" || u.User != nil {
		return fail(400, "url must have a host and no credentials")
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := f.Guard.Resolve(lookup, u.Hostname()); err != nil {
		if errors.Is(err, netguard.ErrDenied) {
			return fail(400, "url resolves to an address this server does not fetch (private, loopback, link-local or metadata)")
		}
		return fail(502, "url host could not be resolved")
	}
	return nil
}

var errLoop = errors.New("redirect loop")
var errTooMany = errors.New("too many redirects")

const maxRedirects = 10

// HTTP fetches with a plain client. Every connection, including each
// redirect hop, is dialled through the address guard.
func (f *Fetcher) HTTP(ctx context.Context, req Request) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	dialer := f.Guard.DialContext
	transport := &http.Transport{
		DialContext:           dialer,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: req.AllowInsecureSSL, MinVersion: tls.VersionTLS12}, // #nosec G402 -- the caller's explicit allowInsecureSsl.
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: req.Timeout,
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     true,
	}
	if len(req.Routes) > 0 {
		proxy, trusted, err := proxyFunc(req.Routes)
		if err != nil {
			return nil, err
		}
		transport.Proxy = proxy
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			// The operator's pool may sit on a private network; caller-supplied
			// proxies obey the address policy like any destination.
			if trusted[addr] {
				return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, addr)
			}
			return dialer(ctx, network, addr)
		}
	}
	defer transport.CloseIdleConnections()
	seen := map[string]bool{req.URL.String(): true}
	client := &http.Client{Transport: transport, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if !req.AllowRedirects {
			return http.ErrUseLastResponse
		}
		if len(via) >= maxRedirects {
			return errTooMany
		}
		if seen[next.URL.String()] {
			return errLoop
		}
		seen[next.URL.String()] = true
		if next.URL.Scheme != "http" && next.URL.Scheme != "https" {
			return fail(502, "redirect to a non-HTTP URL")
		}
		// A hop through a trusted pool proxy is dialled by the proxy, not
		// through the guard, so every hop's host is checked here too. The
		// proxy resolves the name itself, so pool proxies must also enforce
		// their own deny list (docs/fetch.md).
		lookup, cancel := context.WithTimeout(next.Context(), 5*time.Second)
		defer cancel()
		_, err := f.Guard.Resolve(lookup, next.URL.Hostname())
		return err
	}}
	hr, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL.String(), nil)
	if err != nil {
		return nil, fail(400, "invalid url")
	}
	hr.Header.Set("User-Agent", "Mozilla/5.0 (compatible; OpenBase-Fetch/1)")
	hr.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	// The browser engine's language, so both engines get the same page.
	hr.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(hr) // #nosec G704 -- dials go through the address guard.
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, f.readLimit(req.Format)+1))
	if err != nil {
		return nil, transportError(ctx, err)
	}
	r := &Result{StatusCode: resp.StatusCode, Headers: flatten(resp.Header), URL: resp.Request.URL.String(), Engine: "http",
		ContentType: resp.Header.Get("Content-Type")}
	if err := f.convert(r, body, req.Format); err != nil {
		return nil, err
	}
	if r.StatusCode == http.StatusOK && isHTML(r.ContentType) && r.Encoding == "utf-8" {
		t := r.Content
		if req.Format != "text" {
			t = Text(string(body))
		}
		// A short page counts as unrendered only when it has scripts to
		// render it; a small static page is complete as it is.
		r.empty = len(strings.TrimSpace(t)) < 100 && hasScript(body)
	}
	return r, nil
}

// hasScript reports whether an HTML body has a script element.
func hasScript(body []byte) bool {
	return bytes.Contains(bytes.ToLower(body), []byte("<script"))
}

// readLimit is how much of a page is read: MaxBytes for raw content, more
// for markdown and text, whose converted output is usually far smaller than
// the HTML and is what MaxBytes then limits.
func (f *Fetcher) readLimit(format string) int64 {
	if format == "markdown" || format == "text" {
		return 4 * f.MaxBytes
	}
	return f.MaxBytes
}

// convert fills in the content and enforces the size limit: on the body
// for raw content and non-HTML bodies, on the converted output otherwise.
func (f *Fetcher) convert(r *Result, body []byte, format string) error {
	tooBig := fail(502, "response body exceeds the %d byte limit", f.MaxBytes)
	if int64(len(body)) > f.readLimit(format) || ((format == "raw" || !isHTML(r.ContentType)) && int64(len(body)) > f.MaxBytes) {
		return tooBig
	}
	r.Content, r.Encoding = content(body, r.ContentType, format, r.URL)
	if int64(len(r.Content)) > f.MaxBytes {
		return tooBig
	}
	return nil
}

// RetryInBrowser reports whether an http fetch's answer looks like a site
// refusing plain clients or a page that needs its scripts to render: a
// 401, 403, 429 or 503, a dropped connection, or an HTML page with almost
// no text. The browser engine, a real browser, may get the page.
func RetryInBrowser(r *Result, err error) bool {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Status == 502 && strings.Contains(fe.Message, "could not be reached or closed the connection")
	}
	if err != nil || r == nil {
		return false
	}
	switch r.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	}
	return r.empty
}

func transportError(ctx context.Context, err error) error {
	var fe *Error
	switch {
	case errors.As(err, &fe):
		return fe
	case errors.Is(err, netguard.ErrDenied):
		return fail(400, "url or a redirect resolves to an address this server does not fetch")
	case errors.Is(err, errLoop):
		return fail(502, "redirect loop")
	case errors.Is(err, errTooMany):
		return fail(502, "more than %d redirects", maxRedirects)
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		return fail(504, "the fetch timed out")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fail(504, "the fetch timed out")
	}
	return fail(502, "the fetch failed: the server could not be reached or closed the connection")
}

func proxyFunc(routes []contract.ProxyRoute) (func(*http.Request) (*url.URL, error), map[string]bool, error) {
	type route struct {
		re *regexp.Regexp
		u  *url.URL
	}
	list := make([]route, 0, len(routes))
	trusted := map[string]bool{}
	for _, r := range routes {
		var rt route
		if r.DomainPattern != "" {
			re, err := regexp.Compile("^(?:" + r.DomainPattern + ")$")
			if err != nil {
				return nil, nil, fail(400, "proxies domainPattern is not a valid regular expression")
			}
			rt.re = re
		}
		if r.Server != "" {
			u, err := url.Parse(r.Server)
			if err != nil {
				return nil, nil, fail(400, "invalid proxy server")
			}
			if r.Username != "" {
				u.User = url.UserPassword(r.Username, r.Password)
			}
			rt.u = u
			if r.Trusted {
				port := u.Port()
				if port == "" {
					port = map[string]string{"https": "443", "socks5": "1080"}[u.Scheme]
					if port == "" {
						port = "80"
					}
				}
				trusted[net.JoinHostPort(u.Hostname(), port)] = true
			}
		}
		list = append(list, rt)
	}
	return func(r *http.Request) (*url.URL, error) {
		host := r.URL.Hostname()
		for _, rt := range list {
			if rt.re == nil || rt.re.MatchString(host) {
				return rt.u, nil
			}
		}
		return nil, nil
	}, trusted, nil
}

func flatten(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return out
}

func textual(contentType string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return mt == "" || strings.HasPrefix(mt, "text/") || strings.HasSuffix(mt, "+xml") || strings.HasSuffix(mt, "+json") ||
		mt == "application/json" || mt == "application/xml" || mt == "application/javascript" || mt == "application/xhtml+xml"
}

func isHTML(contentType string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return mt == "" || mt == "text/html" || mt == "application/xhtml+xml"
}

// content encodes a body for the response: text formats as UTF-8, other
// bodies as base64.
func content(body []byte, contentType, format, base string) (string, string) {
	if !textual(contentType) || !utf8.Valid(body) {
		return base64.StdEncoding.EncodeToString(body), "base64"
	}
	s := string(body)
	if isHTML(contentType) {
		switch format {
		case "markdown":
			s = Markdown(s, base)
		case "text":
			s = Text(s)
		}
	}
	return s, "utf-8"
}
