// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
	"time"
)

// site renders a compact view of a page of one site: the same navigation
// and footer around main, with refs offset by base as on a new document.
func site(t *testing.T, base int, main ...string) (string, []int64) {
	t.Helper()
	nodes := []string{
		node("1", "RootWebArea", "Shop", 1, "2", "20", "30"),
		node("2", "navigation", "", base+2, "n0", "n1", "n2", "n3"),
	}
	for i := range 4 {
		id := "n" + itoa(i)
		nodes = append(nodes, node(id, "link", "Section "+itoa(i), base+100+i))
	}
	kids := []string{}
	for i, m := range main {
		id := "m" + itoa(i)
		kids = append(kids, id)
		nodes = append(nodes, node(id, "button", m, base+200+i))
	}
	nodes = append(nodes, node("20", "main", "", base+20, kids...),
		node("30", "contentinfo", "", base+30, "f"), node("f", "navigation", "Footer", base+31, "f0", "f1", "f2"))
	for i := range 3 {
		nodes = append(nodes, node("f"+itoa(i), "link", "Legal "+itoa(i), base+300+i))
	}
	tree := testTree(t, "["+strings.Join(nodes, ",")+"]")
	r := &renderer{compact: true, hrefs: true}
	for _, id := range tree.root.ChildIDs {
		r.walk(tree, tree.nodes[id], 0, "")
	}
	r.flush()
	return r.sb.String(), r.heads
}

func TestSeenBeforeCollapsesRepeatedLandmarks(t *testing.T) {
	b := &Browser{}
	tab := &Tab{refs: map[int64]refMeta{}}
	first, heads := site(t, 0, "Buy")
	got := b.seenBefore(tab, first, heads, true)
	want := `== navigation ==
[e100] link Section 0
[e101] link Section 1
[e102] link Section 2
[e103] link Section 3
== main ==
[e200] button Buy
== contentinfo > navigation Footer ==
[e300] link Legal 0
[e301] link Legal 1
[e302] link Legal 2
`
	if got != want {
		t.Fatalf("first view:\n%s\nwant:\n%s", got, want)
	}

	// The next document: same navigation and footer, new refs, new main.
	second, heads := site(t, 1000, "Pay")
	for _, id := range []int64{1100, 1101, 1102, 1103, 1200, 1300, 1301, 1302} {
		tab.refs[id] = refMeta{}
	}
	got = b.seenBefore(tab, second, heads, true)
	want = `== navigation == same as before (4 elements, their earlier refs still work; snapshot ref=e1002 lists it)
== main ==
[e1200] button Pay
== contentinfo > navigation Footer == same as before (3 elements, their earlier refs still work; snapshot ref=e1031 lists it)
`
	if got != want {
		t.Fatalf("second view:\n%s\nwant:\n%s", got, want)
	}
	// The refs the first view showed find the new page's elements.
	if tab.alias[101] != 1101 || tab.alias[302] != 1302 {
		t.Fatalf("alias: %v", tab.alias)
	}

	// A part read on its own is shown whole, and a third document maps the
	// refs the agent saw last.
	part, heads := site(t, 2000, "Pay")
	if got := b.seenBefore(tab, part, heads, false); !strings.Contains(got, "[e2101] link Section 1") {
		t.Fatalf("scoped view collapsed:\n%s", got)
	}
	third, heads := site(t, 3000, "Done")
	b.seenBefore(tab, third, heads, true)
	if tab.alias[2101] != 3101 {
		t.Fatalf("alias after a part was read: %v", tab.alias)
	}
}

func TestSeenBeforeShowsChangedLandmarks(t *testing.T) {
	b := &Browser{}
	tab := &Tab{}
	first, heads := site(t, 0, "Buy", "Save", "Share")
	b.seenBefore(tab, first, heads, true)
	// Same main part with a changed button: main is shown again.
	second, heads := site(t, 0, "Buy", "Saved", "Share")
	got := b.seenBefore(tab, second, heads, true)
	if !strings.Contains(got, "[e201] button Saved") || !strings.Contains(got, "== navigation == same as before") {
		t.Fatalf("view:\n%s", got)
	}
	// peekSeen records nothing.
	third, heads := site(t, 0, "Buy", "Save", "Gone")
	before := len(tab.sections)
	_ = b.peekSeen(tab, third, heads)
	if len(tab.sections) != before {
		t.Fatal("peekSeen recorded a landmark")
	}
}

func TestStripRefs(t *testing.T) {
	got := stripRefs([]string{"[e12] link A -> /a", "[f2e7] button B", "… 4 more links (snapshot ref=e99 lists them)", `"text [e1]"`})
	want := "[] link A -> /a\n[] button B\n… 4 more links (snapshot ref= lists them)\n\"text [e1]\"\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
}

// The compact view leaves out a label that repeats its control's name,
// separators between links, and gives a <select> one line.
func TestCompactDropsRepeatedText(t *testing.T) {
	tree := testTree(t, "["+strings.Join([]string{
		node("1", "RootWebArea", "Form", 1, "2"),
		node("2", "form", "", 2, "l1", "3", "4", "l4", "n", "5"),
		node("l1", "StaticText", "Email:", 0), node("3", "textbox", "Email", 3),
		node("4", "checkbox", "I agree", 4), node("l4", "StaticText", "I agree", 0),
		node("n", "navigation", "", 9, "a1", "s1", "a2", "s2", "a3"),
		node("a1", "link", "One", 10), node("s1", "StaticText", " · ", 0),
		node("a2", "link", "Two", 11), node("s2", "StaticText", "|", 0),
		node("a3", "link", "Three", 12),
		node("5", "combobox", "Country", 5, "p"), node("p", "MenuListPopup", "", 0, "o1", "o2"),
		node("o1", "option", "Canada", 6), node("o2", "option", "India", 7),
	}, ",")+"]")
	got := render(tree, true)
	want := `== form ==
[e3] textbox Email
[e4] checkbox I agree
== navigation ==
[e10] link One
[e11] link Two
[e12] link Three
[e5] combobox Country options: Canada | India
`
	if got != want {
		t.Fatalf("compact view:\n%s\nwant:\n%s", got, want)
	}
	if !separator(" · ") || !separator("|") || separator("$") || separator("a") {
		t.Fatal("separator")
	}
	if !sameLabel("Email:", "email") || sameLabel("Email me", "Email") {
		t.Fatal("sameLabel")
	}
}

// TestRealSeenBeforeAcrossPages: on the second page of a site the compact
// snapshot says the navigation is the same as before, and a ref the first
// page showed for one of its links still clicks it.
func TestRealSeenBeforeAcrossPages(t *testing.T) {
	frame := func(title, main string) string {
		return `<title>` + title + `</title><nav aria-label=Main><a href="/a">Alpha</a> · <a href="/b">Beta</a> · <a href="/c">Gamma</a> · <a href="/d">Delta</a></nav><main><h1>` + title + `</h1>` + main + `</main>`
	}
	b, base := realBrowser(t, map[string]string{
		"/a": frame("Alpha", `<button>One</button>`),
		"/b": frame("Beta", `<button>Two</button>`),
		"/d": frame("Delta", `<p>Last</p>`),
	})
	open(t, b, base+"/a")
	first, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{Compact: true, MaxChars: 12000})
	if err != nil {
		t.Fatal(err)
	}
	delta := ""
	for _, l := range strings.Split(first, "\n") {
		if strings.HasSuffix(l, "link Delta -> /d") {
			delta = l[1:strings.IndexByte(l, ']')]
		}
	}
	if delta == "" {
		t.Fatalf("no Delta link:\n%s", first)
	}
	open(t, b, base+"/b")
	second, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{Compact: true, MaxChars: 12000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second, `== navigation Main == same as before (4 elements`) || strings.Contains(second, "Delta") || !strings.Contains(second, "button Two") {
		t.Fatalf("second page:\n%s", second)
	}
	if err := b.Click(t.Context(), "", Target{Ref: delta}, ClickOptions{}); err != nil {
		t.Fatalf("click %s from the first page: %v", delta, err)
	}
	b.Settle(t.Context(), "", 0, 5*time.Second)
	if _, title, _, _ := b.Page(t.Context(), ""); title != "Delta" {
		t.Fatalf("clicked into %q", title)
	}
}
