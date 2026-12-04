// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// Rate-limit retries: at most this many loads in all, within this budget.
const (
	retryTries  = 3
	retryBudget = 20 * time.Second
)

// judged is a load's verdict as the tools report it.
type judged struct {
	doc     browser.Document
	has     bool // the tab made a document request
	verdict browser.Verdict
	reason  string
	tries   int
	waited  time.Duration
	// limited is true when a try was rate limited (a later one may have
	// worked); retryAfter is the Retry-After it sent.
	limited    bool
	retryAfter string
}

// judge reads the verdict of the tab's current page. before is the document
// sequence number before the action: when it is unchanged, the action
// loaded no new document and has is false.
func judge(ctx context.Context, b *browser.Browser, tab, requested string, before int64) judged {
	s, err := b.Signals(ctx, tab, requested)
	j := judged{doc: s.Doc, has: s.Doc.Seq != 0 && s.Doc.Seq != before, tries: 1}
	if err != nil && !j.has {
		return j
	}
	j.verdict, j.reason = browser.Judge(s)
	return j
}

// load runs a page load and judges it, loading again while the site rate
// limits it: up to retryTries loads within retryBudget, waiting as long as
// Retry-After asks (or 3 s, then 6 s). again is the load to repeat; nil
// means no retry.
func load(ctx context.Context, b *browser.Browser, tab, requested string, before int64, again func() error) judged {
	start := time.Now()
	j := judge(ctx, b, tab, requested, before)
	limited, retryAfter := false, ""
	for j.has && j.verdict == browser.VerdictRateLimited && again != nil && j.tries < retryTries {
		limited, retryAfter = true, j.doc.Header("Retry-After")
		wait := retryDelay(j.doc.Header("Retry-After"), j.tries, time.Now())
		if time.Since(start)+wait > retryBudget {
			break
		}
		select {
		case <-ctx.Done():
			return j
		case <-time.After(wait):
		}
		prev := j.doc.Seq
		if err := again(); err != nil {
			break
		}
		tries := j.tries + 1
		j = judge(ctx, b, tab, requested, prev)
		j.tries, j.waited = tries, time.Since(start)
		j.limited, j.retryAfter = limited, retryAfter
	}
	return j
}

// maxRetryAfter caps the Retry-After seconds read from a site: one day.
const maxRetryAfter = 86400

// retryDelay is the wait before retry number n (1-based): Retry-After in
// seconds or as an HTTP date when the site sent it, else 3 s then 6 s:
// sites that shed load from a new browser often answer again within 5-15 s.
func retryDelay(retryAfter string, n int, now time.Time) time.Duration {
	retryAfter = strings.TrimSpace(retryAfter)
	if secs, err := strconv.Atoi(retryAfter); err == nil && secs >= 0 {
		// Capped before multiplying, so a huge value cannot overflow
		// into a negative wait.
		return time.Duration(min(secs, maxRetryAfter)) * time.Second
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return max(at.Sub(now), 0)
	}
	return time.Duration(3*n) * time.Second
}

// line reports the verdict, or nothing when the action loaded no document.
func (j judged) line() string {
	if !j.has {
		return ""
	}
	status := "no HTTP response"
	if j.doc.Status > 0 {
		status = "HTTP " + strconv.Itoa(j.doc.Status)
	} else if j.doc.Failure != "" {
		status = "failed: " + j.doc.Failure
	}
	out := fmt.Sprintf("document: %s, verdict %s", status, j.verdict)
	if j.tries > 1 {
		out += fmt.Sprintf(" (%d tries over %s)", j.tries, j.waited.Round(time.Second))
	}
	switch j.verdict {
	case browser.VerdictRateLimited:
		out += "\nthe site is rate limiting this browser (" + j.reason + "); wait before trying again, or slow down"
		if ra := strings.TrimSpace(j.doc.Header("Retry-After")); ra != "" {
			now := time.Now().UTC()
			wait := retryDelay(ra, 1, now)
			out += fmt.Sprintf("\nthe site asked to wait %s (Retry-After: %s), until %s", wait.Round(time.Second), clip(ra, 40), now.Add(wait).Format("15:04:05Z"))
		}
	case browser.VerdictChallenge:
		out += "\nthis is a bot check, not the page (" + j.reason + "); use handoff and wait_for_human to let a person pass it"
	case browser.VerdictLoginWall:
		out += "\nthe page needs a sign-in (" + j.reason + "); sign in, use handoff, or start the session from a saved context"
	case browser.VerdictHTTPError:
		out += "\nthe page is the site's error page (" + j.reason + "), not the content asked for"
	}
	return out
}

// baselineRefusal says why a page must not become a visual baseline: its
// document is not a 2xx response, or its verdict is not ok.
func baselineRefusal(j judged) error {
	if !j.has {
		return nil
	}
	bad := j.verdict != browser.VerdictOK
	if j.doc.Status > 0 && (j.doc.Status < 200 || j.doc.Status > 299) {
		bad = true
	}
	if j.doc.Status == 0 && j.doc.Failure != "" {
		bad = true
	}
	if !bad {
		return nil
	}
	return fmt.Errorf("not saved as a baseline: %s; a baseline of it would make every later compare fail or pass for the wrong reason. Load the real page, or pass force: true to save it anyway", strings.SplitN(j.line(), "\n", 2)[0])
}
