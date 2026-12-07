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

// crashLoopWindow is how soon after Recover reloaded a page a crash of that
// page again counts as a page that crashes each time it loads: Recover does
// not load it a third time.
const crashLoopWindow = 30 * time.Second

// Opening is what a call is about to load into a tab (Tab "" is the active
// one): a URL, or back or forward. Recover does not reload that tab's crashed
// page, since the call replaces it: a page that crashes each time it loads
// would crash the tab again during the call.
type Opening struct{ Tab, URL string }

// replaces words what the opening does to its tab's page, or is "" when it
// keeps the page (no URL, or reload).
func (o Opening) replaces() string {
	switch o.URL {
	case "", "reload":
		return ""
	case "back", "forward":
		return "goes " + o.URL
	}
	return "opens " + o.URL
}

// Recover reloads the tabs whose renderer crashed since the last call, at
// the URL each was on, and says what happened. The browser itself survives a
// renderer crash, so each tab comes back; its page state (forms, scroll) does
// not. It returns nothing when no tab crashed.
//
// Two crashed pages are not reloaded: the page of the tab the call opens a
// new page in (opening), and a page that crashed again within
// crashLoopWindow of Recover reloading it, which is left on about:blank.
func (b *Browser) Recover(ctx context.Context, opening ...Opening) []string {
	return b.RecoverTabs(ctx, nil, opening...)
}

// RecoverTabs is Recover for the tabs keep accepts (by target id; nil
// keeps all): a crashed tab it does not keep stays crashed, for a caller
// that may drive it.
func (b *Browser) RecoverTabs(ctx context.Context, keep func(targetID string) bool, opening ...Opening) []string {
	type dead struct {
		tab         *Tab
		reason, url string
		replaces    string // what the call does instead, for the tab it opens a page in
		loop        bool   // crashed again soon after Recover reloaded it
	}
	var replaced *Tab
	var replaces string
	for _, o := range opening {
		if w := o.replaces(); w != "" {
			if t, err := b.tab(o.Tab); err == nil {
				replaced, replaces = t, w
			}
		}
	}
	b.mu.Lock()
	var list []dead
	for _, t := range b.tabs {
		if t.crashed != "" && (keep == nil || keep(t.TargetID)) {
			d := dead{tab: t, reason: t.crashed, url: t.URL}
			if t == replaced {
				d.replaces = replaces
			} else {
				since := t.crashedAt.Sub(t.reloadedAt)
				d.loop = t.reloaded != "" && t.reloaded == t.URL && since >= 0 && since < crashLoopWindow
			}
			list = append(list, d)
			t.crashed = ""
			t.dead = make(chan struct{})
		}
	}
	b.mu.Unlock()
	var notes []string
	for _, d := range list {
		note := fmt.Sprintf("the page in tab %s crashed (%s)", d.tab.ID, d.reason)
		switch {
		case d.replaces != "":
			note += "; not reloaded, since this call " + d.replaces
			if b.unenabled(d.tab) {
				// The call's own load needs the tab's events: load a page
				// that cannot crash and turn them on first.
				if err := b.blank(ctx, d.tab); err != nil {
					note += fmt.Sprintf(" (the tab does not answer: %v; open a new tab)", err)
				}
			}
			notes = append(notes, note)
			continue
		case d.loop:
			note = fmt.Sprintf("the page in tab %s crashed (%s) again within %s of reloading %s; not reloaded again, since it crashes each time it loads", d.tab.ID, d.reason, crashLoopWindow, d.url)
			if err := b.blank(ctx, d.tab); err != nil {
				notes = append(notes, fmt.Sprintf("%s; opening about:blank in the tab failed (%v): open a new tab", note, err))
				continue
			}
			notes = append(notes, note+": the tab shows about:blank now, navigate to another page")
			continue
		case d.url == "" || strings.HasPrefix(d.url, "about:"):
			notes = append(notes, note)
			continue
		}
		b.mu.Lock()
		d.tab.reloaded, d.tab.reloadedAt = d.url, time.Now()
		b.mu.Unlock()
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := b.Navigate(cctx, d.tab.ID, d.url, 20*time.Second)
		cancel()
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s; reloading %s failed: %v", note, d.url, err))
			continue
		}
		if b.unenabled(d.tab) {
			if err := b.enable(ctx, d.tab, enableTimeout); err != nil {
				notes = append(notes, fmt.Sprintf("%s; reloaded %s, but the tab still does not answer (%v): open a new tab", note, d.url, err))
				continue
			}
		}
		notes = append(notes, fmt.Sprintf("%s; reloaded %s (page state such as form input is lost)", note, d.url))
	}
	return notes
}

// unenabled reports a tab whose CDP domains could not be turned on.
func (b *Browser) unenabled(t *Tab) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return t.unenabled
}

// blank loads about:blank into a crashed tab, which brings its renderer back
// without the page, and turns on the CDP domains of a tab that never
// answered.
func (b *Browser) blank(ctx context.Context, t *Tab) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := b.Navigate(cctx, t.ID, "about:blank", 10*time.Second); err != nil {
		return err
	}
	if b.unenabled(t) {
		return b.enable(ctx, t, enableTimeout)
	}
	return nil
}
