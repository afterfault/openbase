// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"strings"
	"testing"
)

// tree builds an axTree from compact node specs: id, role, name, backend, children.
func testTree(t *testing.T, spec string) *axTree {
	t.Helper()
	var nodes []*axNode
	if err := json.Unmarshal([]byte(spec), &nodes); err != nil {
		t.Fatal(err)
	}
	tree := &axTree{nodes: map[string]*axNode{}, root: nodes[0]}
	for _, n := range nodes {
		tree.nodes[n.NodeID] = n
	}
	return tree
}

func node(id, role, name string, backend int, children ...string) string {
	c, _ := json.Marshal(children)
	n, _ := json.Marshal(name)
	return `{"nodeId":"` + id + `","role":{"type":"role","value":"` + role + `"},"name":{"type":"computedString","value":` + string(n) + `},"backendDOMNodeId":` + itoa(backend) + `,"childIds":` + string(c) + `}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func render(tree *axTree, compact bool) string {
	r := &renderer{compact: compact, hrefs: true}
	for _, id := range tree.root.ChildIDs {
		r.walk(tree, tree.nodes[id], 0, "")
	}
	r.flush()
	return r.sb.String()
}

func TestCompactView(t *testing.T) {
	nodes := []string{
		node("1", "RootWebArea", "Shop", 1, "2", "20", "30"),
		node("2", "navigation", "", 2, "3"),
		node("3", "list", "", 3, "l0", "l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9", "l10", "l11"),
	}
	for i := range 12 {
		id := "l" + itoa(i)
		nodes = append(nodes, node(id, "listitem", "", 100+i, "a"+itoa(i)), node("a"+itoa(i), "link", "Category "+itoa(i), 200+i, "t"+itoa(i)),
			node("t"+itoa(i), "StaticText", "Category "+itoa(i), 0))
	}
	nodes = append(nodes,
		node("20", "main", "", 20, "21", "22", "23", "24", "25", "26"),
		node("21", "heading", "Red shoes", 21, "21t"), node("21t", "StaticText", "Red shoes", 0),
		node("22", "img", "A red shoe", 22),
		node("23", "paragraph", "", 23, "23a", "23b"),
		node("23a", "StaticText", "Comfortable", 0), node("23b", "StaticText", "and light.", 0),
		node("24", "textbox", "Quantity", 24),
		node("25", "button", "Add to cart", 25, "25t"), node("25t", "StaticText", "Add to cart", 0),
		node("26", "generic", "", 26, "26t"), node("26t", "StaticText", "Free returns", 0),
		node("30", "contentinfo", "", 30),
	)
	tree := testTree(t, "["+strings.Join(nodes, ",")+"]")
	got := render(tree, true)
	want := `== navigation ==
[e200] link Category 0
[e201] link Category 1
[e202] link Category 2
[e203] link Category 3
[e204] link Category 4
[e205] link Category 5
[e206] link Category 6
[e207] link Category 7
… 4 more links (snapshot ref=e3 lists them)
== main ==
## Red shoes
"Comfortable and light."
[e24] textbox Quantity
[e25] button Add to cart
"Free returns"
== contentinfo ==
`
	if got != want {
		t.Fatalf("compact view:\n%s\nwant:\n%s", got, want)
	}
	full := render(tree, false)
	if !strings.Contains(full, "Category 11") || !strings.Contains(full, "A red shoe") {
		t.Fatalf("full snapshot must stay unchanged:\n%s", full)
	}
	if len(got) >= len(full) {
		t.Fatalf("compact (%d) not smaller than full (%d)", len(got), len(full))
	}
}

func TestQuotelessCutsOnRuneBoundary(t *testing.T) {
	if got := quoteless("héllo  wörld", 2); got != "h…" {
		t.Fatalf("got %q", got)
	}
	if got := quoteless(" a \n b ", 10); got != "a b" {
		t.Fatalf("got %q", got)
	}
}
