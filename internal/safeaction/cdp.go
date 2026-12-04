// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"crypto/rand"
	"encoding/base64"
	"html"
	"strings"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
)

// What a CDP Fetch interceptor needs to hold requests: the session
// sandbox's agent and local mode's browser daemon share it, so a request is
// paused, recorded and refused the same way in both.

// FetchPatterns are the Fetch.enable patterns that pause what p may hold:
// every request when a rule can hold a GET, HEAD or OPTIONS, else the
// resource types that can carry a write (PausedTypes). nil for a nil p.
func (p *Policy) FetchPatterns() []map[string]string {
	if p == nil {
		return nil
	}
	if p.HoldsSafeMethods() {
		return []map[string]string{{"urlPattern": "*", "requestStage": "Request"}}
	}
	out := make([]map[string]string, 0, len(PausedTypes))
	for _, typ := range PausedTypes {
		out = append(out, map[string]string{"urlPattern": "*", "resourceType": typ, "requestStage": "Request"})
	}
	return out
}

// Request is one paused request as the interceptor saw it.
type Request struct {
	SessionID    string // the OpenBase session it belongs to
	Method       string
	URL          string
	ResourceType string
	Headers      map[string]string
	HasPostData  bool
	// Body is the request body, nil when the browser did not hand it over.
	Body []byte
}

// Record describes a request for Book.Hold: masked URL, headers and body,
// the rule that decided it, warnings, and the request digest under a fresh
// salt (docs/receipts.md).
func Record(r Request, rule string, warnings []string) contract.Action {
	headers, omitted := Headers(r.Headers)
	salt := make([]byte, receipt.SaltBytes)
	_, _ = rand.Read(salt)
	method := strings.ToUpper(r.Method)
	return contract.Action{SessionID: r.SessionID, Method: method,
		URL: URL(r.URL), Host: Host(r.URL), ResourceType: r.ResourceType,
		Headers: headers, HeadersOmitted: omitted, Body: Body(r.Headers, r.HasPostData, r.Body),
		Rule: rule, Warnings: warnings, RequestDigest: receipt.RequestDigest(salt, method, r.URL, r.Body), RequestSalt: salt}
}

// BlockedTitle is the title of the page a refused page load shows.
const BlockedTitle = "Request blocked"

// BlockedPage is the Fetch.fulfillRequest answer to a refused page or frame
// load, in place of the site: a page that says it was blocked. A failed
// load would show Chromium's error page, which says nothing of why. It runs
// no script and loads nothing.
func BlockedPage(requestID, method, rawURL string) map[string]any {
	page := "<!doctype html><html lang=en><head><meta charset=utf-8><meta name=viewport content=\"width=device-width\"><title>" + BlockedTitle + "</title>" +
		"<style>body{font:16px/1.5 system-ui,sans-serif;max-width:40em;margin:48px auto;padding:0 24px;color:#111;background:#fff}code{word-break:break-all}</style></head><body>" +
		"<h1>" + BlockedTitle + "</h1><p>Safe-action mode stopped this <code>" + html.EscapeString(strings.ToUpper(method)) + "</code> to <code>" + html.EscapeString(URL(rawURL)) +
		"</code>: it was rejected or timed out without a decision. Nothing was sent to the site.</p></body></html>"
	return map[string]any{"requestId": requestID, "responseCode": 403, "responsePhrase": "Forbidden",
		"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html; charset=utf-8"}, {"name": "Cache-Control", "value": "no-store"},
			{"name": "Content-Security-Policy", "value": "default-src 'none'; style-src 'unsafe-inline'"}},
		"body": base64.StdEncoding.EncodeToString([]byte(page))}
}
