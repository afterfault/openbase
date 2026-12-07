// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"testing"
)

func TestElementCandidatesLandmark(t *testing.T) {
	// A main landmark with no name is found by its role alone.
	c := ElementCandidates(Element{Role: "main", Tag: "main", ID: "content"})
	if len(c) == 0 || c[0].Selector != "role=main" {
		t.Fatalf("candidates %+v", c)
	}
	// A button keeps its role and name first.
	c = ElementCandidates(Element{Role: "button", Name: "Search", Tag: "button", Text: "Search"})
	if len(c) == 0 || c[0].Selector != `role=button[name="Search"][exact]` {
		t.Fatalf("candidates %+v", c)
	}
	// A named region is found by its name, not by its role alone.
	for _, x := range ElementCandidates(Element{Role: "region", Name: "Family", Tag: "section"}) {
		if x.Selector == "role=region" {
			t.Fatalf("bare role for a named region: %+v", x)
		}
	}
}

func TestCallBodiesKeptOnlyWhereRecording(t *testing.T) {
	ev := func(id, typ string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"requestId": id, "type": typ, "timestamp": 1.0,
			"request": map[string]any{"url": "https://app.test/api/notes", "method": "POST", "headers": map[string]any{}, "postData": `{"title":"a note"}`}})
		return raw
	}
	for _, keep := range []bool{false, true} {
		b := &Browser{pending: map[pendingKey]*Request{}}
		tab := &Tab{ID: "t1", TargetID: "T1", session: "s1", inflight: map[string]bool{}, bodies: keep}
		b.network(tab, "Network.requestWillBeSent", ev("r1", "Fetch"))
		b.network(tab, "Network.requestWillBeSent", ev("r2", "Document"))
		for _, id := range []string{"r1", "r2"} {
			r := b.pending[pendingKey{"s1", id}]
			want := ""
			if keep && id == "r1" {
				want = `{"title":"a note"}`
			}
			if r == nil || r.PostData != want || r.PostBytes != 18 {
				t.Errorf("keep=%v %s: %+v", keep, id, r)
			}
		}
	}
}
