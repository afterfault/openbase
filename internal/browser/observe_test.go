// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strconv"
	"strings"
	"testing"
)

func stateOf(t *testing.T, nodes ...string) *pageState {
	t.Helper()
	return see(testTree(t, "["+strings.Join(nodes, ",")+"]"))
}

// withProp is node with one boolean property set.
func withProp(id, role, name string, backend int, prop string, children ...string) string {
	n := node(id, role, name, backend, children...)
	return strings.TrimSuffix(n, "}") + `,"properties":[{"name":"` + prop + `","value":{"type":"boolean","value":true}}]}`
}

func TestChangesGroupsByLandmark(t *testing.T) {
	before := stateOf(t,
		node("1", "RootWebArea", "Shop", 1, "2", "3"),
		node("2", "main", "", 2, "4"), node("4", "button", "Color", 4),
		node("3", "complementary", "Filters", 3, "5"), node("5", "checkbox", "Acme", 5))
	after := stateOf(t,
		node("1", "RootWebArea", "Shop", 1, "2", "3"),
		node("2", "main", "", 2, "4", "6"), withProp("4", "button", "Color", 4, "expanded"),
		node("6", "listbox", "Colors", 6, "7"), node("7", "option", "Red", 7),
		node("3", "complementary", "Filters", 3))
	got := after.changes(before, 1500)
	want := `changes:
in main [ref=e2]:
  ~ button "Color" [expanded] [ref=e4]
  + listbox "Colors" [ref=e6]
  + option "Red" [ref=e7]
in complementary "Filters" [ref=e3]:
  - checkbox "Acme" [ref=e5]`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A list that re-renders the same rows with new nodes has not changed.
func TestChangesIgnoreRerenders(t *testing.T) {
	before := stateOf(t, node("1", "RootWebArea", "", 1, "2", "3"), node("2", "button", "Delete", 2), node("3", "button", "Delete", 3))
	after := stateOf(t, node("1", "RootWebArea", "", 1, "4", "5"), node("4", "button", "Delete", 4), node("5", "button", "Delete", 5))
	if got := after.changes(before, 1500); got != "no change on the page" {
		t.Fatalf("got:\n%s", got)
	}
}

func TestChangesCountAndDialog(t *testing.T) {
	before := stateOf(t, node("1", "RootWebArea", "", 1, "2"), node("2", "paragraph", "", 2, "3"), node("3", "StaticText", "400 results", 0))
	after := stateOf(t, node("1", "RootWebArea", "", 1, "2", "4"), node("2", "paragraph", "", 2, "3"), node("3", "StaticText", "37 results", 0),
		node("4", "dialog", "Sign in", 4, "5"), node("5", "button", "Close", 5))
	after.url, before.url = "https://shop.test/?q=1", "https://shop.test/"
	got := after.changes(before, 1500)
	for _, want := range []string{
		"url: https://shop.test/?q=1 (was https://shop.test/)",
		`opened: dialog "Sign in" [ref=e4]`,
		`text: "37 results" (was "400 results")`,
		"in dialog \"Sign in\" [ref=e4]:\n  + button \"Close\" [ref=e5]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in:\n%s", want, got)
		}
	}
}

// Over its budget a change report says how many changes it left out, and
// every change is either shown or counted.
func TestChangesCapCountsTheRest(t *testing.T) {
	root := []string{}
	nodes := []string{""}
	for i := range 200 {
		id := "n" + strconv.Itoa(i)
		root = append(root, id)
		nodes = append(nodes, node(id, "link", "Result "+strconv.Itoa(i), 10+i))
	}
	nodes[0] = node("1", "RootWebArea", "", 1, root...)
	before := stateOf(t, node("1", "RootWebArea", "", 1))
	after := stateOf(t, nodes...)
	got := after.changes(before, 1500)
	shown := strings.Count(got, "+ link")
	i := strings.Index(got, "… and ")
	if i < 0 || len(got) > 1600 {
		t.Fatalf("no count of the rest, or too long (%d):\n%s", len(got), got)
	}
	rest, _ := strconv.Atoi(strings.Fields(got[i+len("… and "):])[0])
	if shown+rest != 200 || !strings.Contains(got, "call snapshot") {
		t.Fatalf("%d shown + %d counted != 200:\n%s", shown, rest, got)
	}
}

// longTree is 300 products that each mention a price in main, and a
// sidebar after main with a price filter.
func longTree(t *testing.T) *axTree {
	t.Helper()
	nodes := []string{node("1", "RootWebArea", "Shop", 1, "9", "2", "3"), node("9", "banner", "", 9)}
	var items []string
	for i := range 300 {
		id := "p" + strconv.Itoa(i)
		items = append(items, id)
		nodes = append(nodes, node(id, "listitem", "", 1000+3*i, id+"l", id+"t"),
			node(id+"l", "link", "Laptop "+strconv.Itoa(i), 1001+3*i), node(id+"t", "StaticText", "Price: $"+strconv.Itoa(300+i), 0))
	}
	nodes = append(nodes, node("2", "main", "", 2, "4"), node("4", "list", "", 4, items...),
		node("3", "complementary", "Filters", 3, "5", "6"), node("5", "heading", "Price Range", 5), node("6", "checkbox", "Under $500", 6))
	return testTree(t, "["+strings.Join(nodes, ",")+"]")
}

func renderAll(tree *axTree, size int, keep bool) *renderer {
	r := &renderer{max: size, keep: keep, marks: map[int64]int{}, hrefs: true}
	for _, id := range tree.root.ChildIDs {
		r.walk(tree, tree.nodes[id], 0, "")
	}
	r.flush()
	return r
}

// find keeps the first match of every landmark before more of any one, so
// a sidebar after 300 matching products still shows, with its refs.
func TestFindKeepsEveryLandmark(t *testing.T) {
	tree := longTree(t)
	got := findLines(renderAll(tree, 0, true).lines, "price", 3000)
	for _, want := range []string{"301 matches", `in complementary "Filters" [ref=e3]:`, `checkbox "Under $500" [ref=e6]`, "more matches not shown:", "in main [ref=e2]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in:\n%s", want, got)
		}
	}
	if len(got) > 3000 {
		t.Fatalf("find answer is %d bytes, over its budget", len(got))
	}
	if got := findLines(renderAll(tree, 0, true).lines, "e3\\]", 3000); !strings.HasPrefix(got, "no matches") {
		t.Fatalf("find matched a ref:\n%s", got)
	}
	if got := findLines(renderAll(tree, 0, true).lines, "(unclosed", 3000); !strings.HasPrefix(got, "no matches") {
		t.Fatalf("an invalid regular expression is not searched as text:\n%s", got)
	}
}

// An over-budget snapshot lists every landmark, with whether it is shown,
// and stays within its budget.
func TestOverBudgetOutlinesEveryLandmark(t *testing.T) {
	tree := longTree(t)
	got := overBudget(tree, tree.root, 2000, func(size int, keep bool) *renderer { return renderAll(tree, size, keep) })
	for _, want := range []string{"- banner [ref=e9]: 0 elements (shown)", "- main [ref=e2]: 300 elements (partly shown)", `- complementary "Filters" [ref=e3]: 2 elements (not shown)`, "find=<text>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in:\n%s", want, got)
		}
	}
	if len(got) > 2000 || !strings.Contains(got, "Laptop 0") {
		t.Fatalf("%d bytes, or no content:\n%s", len(got), got)
	}
}
