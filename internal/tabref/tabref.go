// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package tabref says what a CDP target id names: a tab (a page target), a
// part of one (a frame or dedicated worker of it), the browser, or nothing
// any tab owns. Tab ownership is decided on a Ref, never on a raw id: a Ref
// names a tab only when it comes from the browser's list of page targets
// (Pages.Lookup) or from an attach under a tab (ChildOf). A frame, a service
// worker or a made-up id therefore can't pass for an unowned tab: it is
// Unknown, the zero Ref.
package tabref

import (
	"slices"
	"sort"
)

// Kind is what a Ref names.
type Kind uint8

const (
	// Unknown is a target no tab can be tied to: a service or shared
	// worker, a frame named only by its id, a closed or made-up id. Its
	// owner is unknown, so it is never someone's tab to drive.
	Unknown Kind = iota
	// Page is a page target: a tab.
	Page
	// Child is a frame or dedicated worker of a tab: the tab's.
	Child
	// Browser is the browser target.
	Browser
)

// Ref is a target whose kind has been shown: build one with Pages.Lookup,
// ChildOf or BrowserTarget. The zero Ref is Unknown.
type Ref struct {
	kind Kind
	page string
}

// Kind is what r names.
func (r Ref) Kind() Kind { return r.kind }

// Tab is the page target r is or is part of; "" unless r is a Page or a
// Child.
func (r Ref) Tab() string {
	if r.kind == Page || r.kind == Child {
		return r.page
	}
	return ""
}

// BrowserTarget is the browser target.
var BrowserTarget = Ref{kind: Browser}

// ChildType reports whether a target of type typ belongs to the one tab
// whose document made it: a frame (also out of process) or a dedicated
// worker. Service and shared workers serve every tab of their origin, and
// other types (worklets, tabs, webviews, anything Chromium adds later) are
// not known to belong to one tab.
func ChildType(typ string) bool { return typ == "iframe" || typ == "worker" }

// ChildOf is what a target of type typ, attached under parent, names: a
// child of parent's tab when typ is a ChildType and parent names a tab,
// else Unknown.
func ChildOf(parent Ref, typ string) Ref {
	if parent.Tab() != "" && ChildType(typ) {
		return Ref{kind: Child, page: parent.page}
	}
	return Ref{}
}

// Pages is the page targets a browser listed, each with the page that
// opened it and can still script it through window.opener ("" for none).
type Pages struct{ opener map[string]string }

// Listed wraps the page targets a browser listed (Target.getTargets or
// Target.attachedToTarget of type page), page id to opener. It does not copy
// the map.
func Listed(openers map[string]string) Pages { return Pages{opener: openers} }

// Lookup is what id names: a Page when the browser listed it as one, else
// Unknown.
func (p Pages) Lookup(id string) Ref {
	if _, ok := p.opener[id]; ok && id != "" {
		return Ref{kind: Page, page: id}
	}
	return Ref{}
}

// openersOf is the pages up page's opener chain, nearest first: at most 16,
// ending at a loop.
func (p Pages) openersOf(page string) []string {
	var up []string
	seen := map[string]bool{page: true}
	for cur := page; len(up) < 16; {
		next := p.opener[cur]
		if next == "" || seen[next] {
			break
		}
		seen[next] = true
		up = append(up, next)
		cur = next
	}
	return up
}

// Openers is the pages up the opener chain of r's tab, nearest first (each
// can be scripted from the one below it).
func (p Pages) Openers(r Ref) []string {
	if r.Tab() == "" {
		return nil
	}
	return p.openersOf(r.Tab())
}

// Owner is who may drive a tab: "human" or "agent:<client label>". A private
// tab is also hidden from every principal but its owner.
type Owner struct {
	Owner   string
	Private bool
}

// OwnerOf is who owns r's tab: its own owner, else that of the nearest page
// up its opener chain (window.opener reaches back into it). via is that
// page ("" when the tab has its own owner). owned is false for an unowned
// tab, and for a Ref that names no tab.
func (p Pages) OwnerOf(owners map[string]Owner, r Ref) (o Owner, via string, owned bool) {
	tab := r.Tab()
	if tab == "" {
		return Owner{}, "", false
	}
	if o, ok := owners[tab]; ok {
		return o, "", true
	}
	for _, up := range p.openersOf(tab) {
		if o, ok := owners[up]; ok {
			return o, up, true
		}
	}
	return Owner{}, "", false
}

// Linked is a page owned by a principal other than me that r's tab can
// script: one up its opener chain (window.opener), or one it opened,
// directly or through pages it opened (window.open handles). ok is false
// when there is none.
func (p Pages) Linked(owners map[string]Owner, r Ref, me string) (page string, o Owner, ok bool) {
	tab := r.Tab()
	if tab == "" {
		return "", Owner{}, false
	}
	for _, up := range p.openersOf(tab) {
		if x, own := owners[up]; own && x.Owner != me {
			return up, x, true
		}
	}
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		x := owners[id]
		if id == tab || x.Owner == me {
			continue
		}
		if slices.Contains(p.openersOf(id), tab) {
			return id, x, true
		}
	}
	return "", Owner{}, false
}
