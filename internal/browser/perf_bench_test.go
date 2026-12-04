// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// benchAXTreeJSON builds a realistic e-commerce/app accessibility tree JSON
// with landmarks, headings, links, forms, properties and ~2,000 nodes.
func benchAXTreeJSON(items int) []byte {
	var nodes []string
	nodes = append(nodes, `{"nodeId":"1","role":{"type":"role","value":"RootWebArea"},"name":{"type":"computedString","value":"OpenBase Shop — Catalog"},"backendDOMNodeId":1,"childIds":["2","3","4"]}`)
	// Navigation banner with links
	navKids := make([]string, 0, 12)
	for i := range 12 {
		id := fmt.Sprintf("nav%d", i)
		navKids = append(navKids, strconv.Quote(id))
		nodes = append(nodes, fmt.Sprintf(
			`{"nodeId":%q,"role":{"type":"role","value":"link"},"name":{"type":"computedString","value":"Section %d"},"properties":[{"name":"url","value":{"type":"string","value":"https://shop.example.com/section/%d?utm_source=nav&ref=header"}}],"backendDOMNodeId":%d}`,
			id, i, i, 10+i))
	}
	nodes = append(nodes, fmt.Sprintf(`{"nodeId":"2","role":{"type":"role","value":"navigation"},"name":{"type":"computedString","value":"Top"},"backendDOMNodeId":2,"childIds":[%s]}`, strings.Join(navKids, ",")))

	// Main landmark with product cards (each card = listitem + link + heading + text + button)
	cardIDs := make([]string, 0, items)
	nextBackend := 100
	for i := range items {
		cid := fmt.Sprintf("c%d", i)
		lid := cid + "l"
		tid := cid + "t"
		bid := cid + "b"
		cardIDs = append(cardIDs, strconv.Quote(cid))
		b0, b1, b2 := nextBackend, nextBackend+1, nextBackend+2
		nextBackend += 3
		nodes = append(nodes,
			fmt.Sprintf(`{"nodeId":%q,"role":{"type":"role","value":"listitem"},"backendDOMNodeId":%d,"childIds":[%q,%q,%q]}`, cid, b0, lid, tid, bid),
			fmt.Sprintf(`{"nodeId":%q,"role":{"type":"role","value":"link"},"name":{"type":"computedString","value":"Mechanical Keyboard Model %d — Wireless Hot-Swap"},"properties":[{"name":"url","value":{"type":"string","value":"https://shop.example.com/products/kb-%d?color=black&switch=tactile&campaign=winter2026"}}],"backendDOMNodeId":%d}`, lid, i, i, b1),
			fmt.Sprintf(`{"nodeId":%q,"role":{"type":"role","value":"StaticText"},"name":{"type":"computedString","value":"Price: $%d.99 · In stock · Free shipping"}}`, tid, 49+i%200),
			fmt.Sprintf(`{"nodeId":%q,"role":{"type":"role","value":"button"},"name":{"type":"computedString","value":"Add to cart"},"properties":[{"name":"disabled","value":{"type":"boolean","value":false}},{"name":"focused","value":{"type":"boolean","value":false}}],"backendDOMNodeId":%d}`, bid, b2),
		)
	}
	nodes = append(nodes,
		`{"nodeId":"3","role":{"type":"role","value":"main"},"name":{"type":"computedString","value":"Products"},"backendDOMNodeId":3,"childIds":["list1"]}`,
		fmt.Sprintf(`{"nodeId":"list1","role":{"type":"role","value":"list"},"backendDOMNodeId":5,"childIds":[%s]}`, strings.Join(cardIDs, ",")),
	)

	// Sidebar filters
	filterKids := make([]string, 0, 20)
	for i := range 20 {
		id := fmt.Sprintf("f%d", i)
		filterKids = append(filterKids, strconv.Quote(id))
		nodes = append(nodes, fmt.Sprintf(
			`{"nodeId":%q,"role":{"type":"role","value":"checkbox"},"name":{"type":"computedString","value":"Price Filter %d"},"properties":[{"name":"checked","value":{"type":"tristate","value":"false"}}],"backendDOMNodeId":%d}`,
			id, i, nextBackend+i))
	}
	nodes = append(nodes, fmt.Sprintf(`{"nodeId":"4","role":{"type":"role","value":"complementary"},"name":{"type":"computedString","value":"Filters"},"backendDOMNodeId":4,"childIds":[%s]}`, strings.Join(filterKids, ",")))

	return []byte(`{"nodes":[` + strings.Join(nodes, ",") + `]}`)
}

func benchAXTree(tb testing.TB, items int) *axTree {
	tb.Helper()
	raw := benchAXTreeJSON(items)
	var r struct {
		Nodes []*axNode `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		tb.Fatal(err)
	}
	tree := &axTree{nodes: make(map[string]*axNode, len(r.Nodes)), root: r.Nodes[0], order: r.Nodes}
	for _, n := range r.Nodes {
		tree.nodes[n.NodeID] = n
	}
	return tree
}

func BenchmarkAXTreeUnmarshalAndSnapshot(b *testing.B) {
	raw := benchAXTreeJSON(500)
	base, _ := url.Parse("https://shop.example.com/products")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var r struct {
			Nodes []*axNode `json:"nodes"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			b.Fatal(err)
		}
		tree := &axTree{nodes: make(map[string]*axNode, len(r.Nodes)), root: r.Nodes[0], order: r.Nodes}
		for _, n := range r.Nodes {
			tree.nodes[n.NodeID] = n
		}
		ren := &renderer{hrefs: true, base: base, marks: map[int64]int{}}
		for _, id := range tree.root.ChildIDs {
			ren.walk(tree, tree.nodes[id], 0, "")
		}
		ren.flush()
		if ren.sb.Len() == 0 {
			b.Fatal("empty snapshot")
		}
	}
}

func BenchmarkSnapshotFull(b *testing.B) {
	tree := benchAXTree(b, 500) // ~2,035 nodes
	base, _ := url.Parse("https://shop.example.com/products")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r := &renderer{hrefs: true, base: base, marks: map[int64]int{}}
		for _, id := range tree.root.ChildIDs {
			r.walk(tree, tree.nodes[id], 0, "")
		}
		r.flush()
		if r.sb.Len() == 0 {
			b.Fatal("empty snapshot")
		}
	}
}

func BenchmarkSnapshotCompact(b *testing.B) {
	tree := benchAXTree(b, 500)
	base, _ := url.Parse("https://shop.example.com/products")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r := &renderer{compact: true, hrefs: true, base: base, marks: map[int64]int{}}
		for _, id := range tree.root.ChildIDs {
			r.walk(tree, tree.nodes[id], 0, "")
		}
		r.flush()
		if r.sb.Len() == 0 {
			b.Fatal("empty compact snapshot")
		}
	}
}

func BenchmarkSnapshotOverBudget(b *testing.B) {
	tree := benchAXTree(b, 500)
	base, _ := url.Parse("https://shop.example.com/products")
	render := func(size int, keep bool) *renderer {
		r := &renderer{max: size, hrefs: true, base: base, keep: keep, marks: map[int64]int{}}
		for _, id := range tree.root.ChildIDs {
			r.walk(tree, tree.nodes[id], 0, "")
		}
		r.flush()
		return r
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := overBudget(tree, tree.root, 6000, render)
		if len(out) == 0 {
			b.Fatal("empty overBudget")
		}
	}
}

func BenchmarkSnapshotFind(b *testing.B) {
	tree := benchAXTree(b, 500)
	base, _ := url.Parse("https://shop.example.com/products")
	r := &renderer{hrefs: true, base: base, keep: true, marks: map[int64]int{}}
	for _, id := range tree.root.ChildIDs {
		r.walk(tree, tree.nodes[id], 0, "")
	}
	r.flush()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := findLines(r.lines, "price", 4000)
		if !strings.Contains(out, "matches") {
			b.Fatal("unexpected find output")
		}
	}
}

func BenchmarkObserveSeeAndChanges(b *testing.B) {
	tree1 := benchAXTree(b, 500)
	tree2 := benchAXTree(b, 500)
	old := see(tree1)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		now := see(tree2)
		_ = now.changes(old, 1500)
	}
}

func BenchmarkNetworkEventFlood(b *testing.B) {
	postBody := strings.Repeat("a", 32<<10)
	reqEv, _ := json.Marshal(map[string]any{
		"requestId": "req-1",
		"type":      "Fetch",
		"frameId":   "t1",
		"timestamp": 100.1,
		"wallTime":  1700000000.0,
		"request": map[string]any{
			"url":      "https://api.example.com/v1/items",
			"method":   "POST",
			"headers":  map[string]string{"Content-Type": "application/json", "Accept": "*/*", "User-Agent": "Chrome/156", "Authorization": "Bearer secret"},
			"postData": postBody,
		},
	})
	respEv, _ := json.Marshal(map[string]any{
		"requestId": "req-1",
		"timestamp": 100.2,
		"response": map[string]any{
			"url":        "https://api.example.com/v1/items",
			"status":     200,
			"statusText": "OK",
			"mimeType":   "application/json",
			"protocol":   "h2",
			"headers":    map[string]string{"content-type": "application/json", "cache-control": "no-store", "x-request-id": "abc"},
		},
	})
	finEv := json.RawMessage(`{"requestId":"req-1","timestamp":100.25,"encodedDataLength":1420}`)
	// Ignored high-frequency CDP Network.* events emitted on every load.
	dataEv := json.RawMessage(`{"requestId":"req-1","timestamp":100.21,"dataLength":16384,"encodedDataLength":4096}`)
	extraReqEv := json.RawMessage(`{"requestId":"req-1","associatedCookies":[],"headers":{":authority":"api.example.com",":method":"POST","accept":"*/*","cookie":"sid=very-long-session-cookie-value-1234567890"}}`)
	extraRespEv := json.RawMessage(`{"requestId":"req-1","statusCode":200,"headers":{"content-type":"application/json","set-cookie":"a=1; HttpOnly"}}`)
	cacheEv := json.RawMessage(`{"requestId":"req-1"}`)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		br := &Browser{pending: map[pendingKey]*Request{}}
		tab := &Tab{ID: "t1", TargetID: "t1", session: "s1", inflight: map[string]bool{}}
		for range 200 {
			br.network(tab, "Network.requestWillBeSent", reqEv)
			br.network(tab, "Network.requestWillBeSentExtraInfo", extraReqEv)
			br.network(tab, "Network.responseReceivedExtraInfo", extraRespEv)
			br.network(tab, "Network.responseReceived", respEv)
			br.network(tab, "Network.dataReceived", dataEv)
			br.network(tab, "Network.dataReceived", dataEv)
			br.network(tab, "Network.requestServedFromCache", cacheEv)
			br.network(tab, "Network.loadingFinished", finEv)
		}
	}
}

type noopTransport struct{}

func (noopTransport) Read() ([]byte, error)                   { return nil, context.Canceled }
func (noopTransport) Write(_ context.Context, _ []byte) error { return nil }
func (noopTransport) Close() error                            { return nil }

func BenchmarkCDPWrite(b *testing.B) {
	c := &conn{ws: noopTransport{}, pending: map[int64]chan reply{}, done: make(chan struct{})}
	ctx := context.Background()
	params := map[string]any{"backendNodeId": 42}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if err := c.write(ctx, int64(i+1), "sess-1", "DOM.scrollIntoViewIfNeeded", params); err != nil {
			b.Fatal(err)
		}
	}
}
