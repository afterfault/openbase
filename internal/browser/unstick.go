// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"time"
)

// PageState is what Unstick found on a page that gave a call no answer.
type PageState int

const (
	// PageHung is a page that answers nothing, and stopping its script did not
	// help. Another tab of the same browser still works.
	PageHung PageState = iota
	// PageBusy is a page that answers nothing yet. Its script was left running:
	// a heavy page can be busy for a minute and then recover, and stopping
	// it could cut off what it was doing.
	PageBusy
	// PageKept is PageBusy on a second call, but the caller may not stop
	// the page's script.
	PageKept
	// PageAnswers is a page that answers. It was busy when the call ran, or the
	// call waited on something that never came.
	PageAnswers
	// PageFreed is a page that answers again: a script held it without a
	// pause, and was stopped.
	PageFreed
)

// PingWait is how long a page has to answer Unstick's question.
var PingWait = 5 * time.Second

// stopAgain is how soon after one unanswered call a second one has Unstick
// stop the page's script.
const stopAgain = 5 * time.Minute

// stopTries is how often Unstick stops the page's script before it gives up.
const stopTries = 3

// Unstick looks at a tab whose page let a call run into its deadline, and
// frees the page if it can. A script that never yields (a runaway loop)
// keeps every later call waiting too. Chromium takes
// Runtime.terminateExecution without waiting for the page's main thread, so
// the script can be stopped and the page kept, with its state and logins.
// That happens only when a second call within stopAgain went unanswered, and
// never on a page that answers, nor when mayStop says no: a script stopped
// under a person at work, or in someone else's tab, is their loss. It does
// not wait for the tab's other calls.
func (b *Browser) Unstick(ctx context.Context, tabID string, mayStop func(context.Context) bool) PageState {
	tab, err := b.tab(tabID)
	if err != nil {
		return PageHung
	}
	if b.ping(ctx, tab) {
		b.mu.Lock()
		tab.unanswered = time.Time{}
		b.mu.Unlock()
		return PageAnswers
	}
	b.mu.Lock()
	again := !tab.unanswered.IsZero() && time.Since(tab.unanswered) < stopAgain
	tab.unanswered = time.Now()
	b.mu.Unlock()
	if !again {
		return PageBusy
	}
	if !mayStop(ctx) {
		return PageKept
	}
	// One stop ends one task. A page that queued many (a chat page rendering
	// an answer faster than it can draw it) goes on with the next, so stop a
	// few.
	for range stopTries {
		cctx, cancel := context.WithTimeout(ctx, PingWait)
		err = b.call(cctx, tab, "Runtime.terminateExecution", nil, nil)
		cancel()
		if err != nil {
			break
		}
		b.mu.Lock()
		tab.stopped, tab.stoppedNavs = true, tab.navs
		b.mu.Unlock()
		if b.ping(ctx, tab) {
			return PageFreed
		}
	}
	return PageHung
}

// StoppedNote warns that the page in a tab may be incomplete because Unstick
// stopped its script: text that was still arriving is cut off, and nothing on
// the page shows it. It is "" once the tab has loaded a page again.
func (b *Browser) StoppedNote(tabID string) string {
	tab, err := b.tab(tabID)
	if err != nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !tab.stopped || tab.stoppedNavs != tab.navs {
		return ""
	}
	return fmt.Sprintf("page may be incomplete: OpenBase stopped a script on the page in tab %s that kept it from answering, so text that was still arriving can be cut off. "+
		"Do not treat it as the full page: load it again (navigate reload), or repeat what you asked it, first", tab.ID)
}

// ping reports whether the page answers within PingWait.
func (b *Browser) ping(ctx context.Context, tab *Tab) bool {
	ctx, cancel := context.WithTimeout(ctx, PingWait)
	defer cancel()
	return b.call(ctx, tab, "Runtime.evaluate", map[string]any{"expression": "1", "returnByValue": true}, nil) == nil
}

// cleanupWait bounds what a call does to tidy up after itself.
var cleanupWait = 2 * time.Second

// cleanup is the context for tidying up after a call, which must happen even
// when the call was cancelled. It always ends: a call holds its tab until its
// cleanup returns, so one that waited on a hung page with no limit would keep
// the tab from every later call.
func cleanup(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
}
