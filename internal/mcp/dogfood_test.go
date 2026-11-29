// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/inbox"
)

func TestRetryDelay(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		header string
		n      int
		want   time.Duration
	}{
		{"", 1, 3 * time.Second},
		{"", 2, 6 * time.Second},
		{"3", 1, 3 * time.Second},
		{" 0 ", 2, 0},
		{now.Add(4 * time.Second).Format(http.TimeFormat), 1, 4 * time.Second},
		{now.Add(-time.Minute).Format(http.TimeFormat), 1, 0},
		{"soon", 1, 3 * time.Second},
		{"10000000000", 1, 24 * time.Hour}, // capped, not overflowed into a negative wait
	}
	for _, c := range cases {
		if got := retryDelay(c.header, c.n, now); got != c.want {
			t.Errorf("Retry-After %q try %d: %s, want %s", c.header, c.n, got, c.want)
		}
	}
}

func TestVerdictLine(t *testing.T) {
	j := judged{has: true, doc: browser.Document{Status: 503}, verdict: browser.VerdictRateLimited, reason: "HTTP 503 Service Unavailable", tries: 3, waited: 14 * time.Second}
	line := j.line()
	if !strings.HasPrefix(line, "document: HTTP 503, verdict rate_limited (3 tries over 14s)") || !strings.Contains(line, "rate limiting") {
		t.Fatalf("line = %q", line)
	}
	if (judged{}).line() != "" {
		t.Fatal("a call that loaded no document reports one")
	}
	ch := judged{has: true, doc: browser.Document{Status: 403}, verdict: browser.VerdictChallenge, tries: 1}
	if !strings.Contains(ch.line(), "handoff") {
		t.Fatalf("challenge line has no next step: %q", ch.line())
	}
}

// A Retry-After longer than the retry budget is not waited out, so the line
// says how long the site asked for.
func TestVerdictLineSaysHowLongToWait(t *testing.T) {
	j := judged{doc: browser.Document{Seq: 2, Status: 429, Headers: map[string]string{"Retry-After": "120"}}, has: true, verdict: browser.VerdictRateLimited, reason: "HTTP 429 Too Many Requests", tries: 1}
	if line := j.line(); !strings.Contains(line, "the site asked to wait 2m0s (Retry-After: 120), until ") {
		t.Errorf("line = %q", line)
	}
	if line := (judged{doc: browser.Document{Seq: 2, Status: 429}, has: true, verdict: browser.VerdictRateLimited, tries: 1}).line(); strings.Contains(line, "asked to wait") {
		t.Errorf("a wait without Retry-After: %q", line)
	}
}

func TestBaselineRefusal(t *testing.T) {
	ok := judged{has: true, doc: browser.Document{Status: 200}, verdict: browser.VerdictOK}
	if err := baselineRefusal(ok); err != nil {
		t.Fatalf("200 refused: %v", err)
	}
	if err := baselineRefusal(judged{}); err != nil {
		t.Fatalf("a page with no document request refused: %v", err)
	}
	for _, j := range []judged{
		{has: true, doc: browser.Document{Status: 503}, verdict: browser.VerdictRateLimited},
		{has: true, doc: browser.Document{Status: 404}, verdict: browser.VerdictHTTPError},
		{has: true, doc: browser.Document{Status: 200}, verdict: browser.VerdictChallenge},
		{has: true, doc: browser.Document{Status: 204}, verdict: browser.VerdictLoginWall},
		{has: true, doc: browser.Document{Status: 0, Failure: "net::ERR_CONNECTION_REFUSED"}, verdict: browser.VerdictOK},
		{has: true, doc: browser.Document{Status: 304}, verdict: browser.VerdictOK},
	} {
		err := baselineRefusal(j)
		if err == nil || !strings.Contains(err.Error(), "force: true") {
			t.Errorf("%+v: %v", j, err)
		}
	}
}

// The inbox is only called real where the domain can get mail from other
// sites; the default test domain cannot.
func TestInboxWording(t *testing.T) {
	for domain, reachable := range map[string]bool{"inbox.openbase.test": false, "mail.localhost": false, "x.example": false,
		"inbox.corp.internal": false, "inbox.example.com": true, "mail.acme.io": true, "": false} {
		if got := realMailDomain(domain); got != reachable {
			t.Errorf("%q real = %v", domain, got)
		}
		if desc := inboxDescription(domain); strings.Contains(desc, "real mail") != reachable {
			t.Errorf("%q description: %s", domain, desc)
		}
	}
	test := serverInstructions(Deps{Config: config.Config{InboxDomain: "inbox.openbase.test"}, Inbox: &inbox.Service{}})
	if strings.Contains(test, "real address") || !strings.Contains(test, "test address under inbox.openbase.test") {
		t.Fatalf("instructions for a test domain: %s", test)
	}
	if got := serverInstructions(Deps{Config: config.Config{InboxDomain: "inbox.acme.io"}, Inbox: &inbox.Service{}}); !strings.Contains(got, "real address") {
		t.Fatalf("instructions for a real domain: %s", got)
	}
	if none := serverInstructions(Deps{}); strings.Contains(none, "inbox_create") || strings.Contains(none, "%!") {
		t.Fatalf("instructions without an inbox: %s", none)
	}
}

func TestEvaluateOffNamesTheTools(t *testing.T) {
	msg := evaluateOff("p1").Error()
	for _, want := range []string{"link URLs use snapshot", "for text use extract", "/v1/x/admin/projects/p1/mcp"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q lacks %q", msg, want)
		}
	}
}
