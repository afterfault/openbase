// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// crashReason words Target.targetCrashed's termination status.
func crashReason(status string, code int) string {
	switch status {
	case "":
		status = "crashed"
	case "oom":
		status = "ran out of memory (oom)"
	}
	if code != 0 {
		status += fmt.Sprintf(", exit code %d", code)
	}
	return status
}

// Recover reloads the tabs whose renderer crashed since the last call, at
// the URL each was on, and says what happened. The browser itself survives a
// renderer crash, so each tab comes back; its page state (forms, scroll) does
// not. It returns nothing when no tab crashed.
func (b *Browser) Recover(ctx context.Context) []string {
	type dead struct {
		tab         *Tab
		reason, url string
	}
	b.mu.Lock()
	var list []dead
	for _, t := range b.tabs {
		if t.crashed != "" {
			list = append(list, dead{t, t.crashed, t.URL})
			t.crashed = ""
			t.dead = make(chan struct{})
		}
	}
	b.mu.Unlock()
	var notes []string
	for _, d := range list {
		note := fmt.Sprintf("the page in tab %s crashed (%s)", d.tab.ID, d.reason)
		if d.url == "" || strings.HasPrefix(d.url, "about:") {
			notes = append(notes, note)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := b.Navigate(cctx, d.tab.ID, d.url, 20*time.Second)
		cancel()
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s; reloading %s failed: %v", note, d.url, err))
			continue
		}
		b.mu.Lock()
		unenabled := d.tab.unenabled
		b.mu.Unlock()
		if unenabled {
			if err := b.enable(ctx, d.tab, enableTimeout); err != nil {
				notes = append(notes, fmt.Sprintf("%s; reloaded %s, but the tab still does not answer (%v): open a new tab", note, d.url, err))
				continue
			}
		}
		notes = append(notes, fmt.Sprintf("%s; reloaded %s (page state such as form input is lost)", note, d.url))
	}
	return notes
}
