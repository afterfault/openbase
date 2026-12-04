// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFrameRefRoundTrip(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int64
		out  string
	}{
		{"e42", 42, "e42"},
		{"[ref=e42]", 42, "e42"},
		{"42", 42, "e42"},
		{"f1e42", 1<<32 | 42, "f1e42"},
		{"[ref=f3e7]", 3<<32 | 7, "f3e7"},
		{"ref=f2147483647e4294967295", maxFrameSeq<<32 | backendMask, "f2147483647e4294967295"},
	} {
		got, err := ParseRef(c.in)
		if err != nil || got != c.want {
			t.Fatalf("ParseRef(%q) = %d, %v; want %d", c.in, got, err, c.want)
		}
		if Ref(got) != c.out {
			t.Fatalf("Ref(%d) = %q, want %q", got, Ref(got), c.out)
		}
	}
}

// A page ref must never alias a frame's, and a frame ref must name a real
// frame number and node.
func TestParseRefRefusesAliases(t *testing.T) {
	for _, in := range []string{"e4294967296", "e4294967338", "4294967338", "f0e5", "f-1e5", "f2147483648e1",
		"f1e4294967296", "f1e0", "f1", "fe5", "f1e", "f1e-3", "ff1e2", "f1e2e3", "f9223372036854775807e1"} {
		if id, err := ParseRef(in); err == nil {
			t.Errorf("ParseRef(%q) = %d (%s), want an error", in, id, Ref(id))
		}
	}
}

func FuzzParseRef(f *testing.F) {
	for _, s := range []string{"e42", "f1e42", "[ref=f2e9]", "f0e1", "e4294967296", "f1e4294967295", "ref='f12e3'"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, err := ParseRef(s)
		if err != nil {
			return
		}
		seq, backend := splitRef(id)
		if backend <= 0 || backend > backendMask || seq < 0 || seq > maxFrameSeq {
			t.Fatalf("ParseRef(%q) = %d: frame %d node %d out of range", s, id, seq, backend)
		}
		back, err := ParseRef(Ref(id))
		if err != nil || back != id {
			t.Fatalf("ParseRef(Ref(%d)) = %d, %v (from %q)", id, back, err, s)
		}
	})
}

func frameTab() (*Browser, *Tab) {
	tab := &Tab{ID: "t1", session: "PAGE", oop: &oopState{frames: map[string]*oopFrame{
		"F2": {seq: 2, frameID: "FRAME2", session: "F2", parent: "PAGE"},
	}, next: 2, objects: map[string]string{}}}
	return &Browser{tabs: []*Tab{tab}}, tab
}

func TestRouteSendsFrameRefsToTheFrame(t *testing.T) {
	b, tab := frameTab()
	params := map[string]any{"backendNodeId": qualify(2, 42), "depth": 1}
	session, out, f, err := b.route(tab, params)
	if err != nil || session != "F2" || f == nil || f.seq != 2 {
		t.Fatalf("route = %q, %v, %v", session, f, err)
	}
	if got := out.(map[string]any)["backendNodeId"]; got != int64(42) {
		t.Fatalf("the frame got node %v, want its own ID 42", got)
	}
	if params["backendNodeId"] != qualify(2, 42) {
		t.Fatal("route changed the caller's params")
	}
	if session, _, f, err := b.route(tab, map[string]any{"backendNodeId": int64(42)}); err != nil || session != "PAGE" || f != nil {
		t.Fatalf("a page ref went to %q (%v, %v)", session, f, err)
	}
	tab.oop.objects["obj-1"] = "F2"
	if session, _, _, _ := b.route(tab, map[string]any{"objectId": "obj-1"}); session != "F2" {
		t.Fatalf("a frame's object went to %q", session)
	}
	if session, _, _, _ := b.route(tab, map[string]any{"objectId": "obj-2"}); session != "PAGE" {
		t.Fatalf("a page object went to %q", session)
	}
}

// A frame ref whose frame is unknown (gone, or frames off) is refused, never
// sent to the page as a huge node ID.
func TestRouteRefusesUnknownFrame(t *testing.T) {
	for _, tab := range []*Tab{{session: "PAGE"}, func() *Tab { _, t := frameTab(); return t }()} {
		b := &Browser{tabs: []*Tab{tab}}
		_, _, _, err := b.route(tab, map[string]any{"backendNodeId": qualify(9, 42)})
		var se *StaleError
		if !errors.As(err, &se) || !strings.Contains(err.Error(), "f9e42") || !strings.Contains(err.Error(), "frame") {
			t.Fatalf("err = %v", err)
		}
	}
}

// Auto-attach events come on a tab's session; one on the browser session
// (a page this client attached itself) is not a frame and is left alone.
func TestFrameAttachedIgnoresBrowserSession(t *testing.T) {
	b, tab := frameTab()
	b.frameAttached(event{session: "", method: "Target.attachedToTarget",
		params: json.RawMessage(`{"sessionId":"X","targetInfo":{"targetId":"T","type":"iframe"}}`)})
	if len(tab.oop.frames) != 1 {
		t.Fatalf("frames %v", tab.oop.frames)
	}
}

func TestFrameDetachedRetiresItsRefs(t *testing.T) {
	b, tab := frameTab()
	tab.refs = map[int64]refMeta{qualify(2, 5): {role: "button", name: "Send"}, 7: {role: "button", name: "Page"}}
	tab.oop.objects["obj-1"] = "F2"
	b.frameDetached(json.RawMessage(`{"sessionId":"F2","targetId":"FRAME2"}`))
	if len(tab.oop.frames) != 0 || len(tab.oop.objects) != 0 {
		t.Fatalf("frame state left: %v %v", tab.oop.frames, tab.oop.objects)
	}
	if _, ok := tab.refs[7]; !ok || len(tab.refs) != 1 || !tab.old[qualify(2, 5)] {
		t.Fatalf("refs %v old %v", tab.refs, tab.old)
	}
	_, err := b.node(t.Context(), tab, Target{Ref: "f2e5"})
	if err == nil || !strings.Contains(err.Error(), "frame that is no longer on the page") {
		t.Fatalf("err = %v", err)
	}
	// A detach for a session nobody knows changes nothing.
	b.frameDetached(json.RawMessage(`{"sessionId":"OTHER"}`))
	if _, ok := tab.refs[7]; !ok {
		t.Fatal("an unknown detach dropped a page ref")
	}
}

func TestFromFrameQualifiesNodesAndRemembersObjects(t *testing.T) {
	b, tab := frameTab()
	f := tab.oop.frames["F2"]
	// A string the page controls that looks like a node ID stays as it is.
	raw := json.RawMessage(`{"object":{"objectId":"-71.2.3"},"node":{"backendNodeId":17,"nodeName":"\"backendNodeId\":9"}}`)
	out, err := b.fromFrame(t.Context(), tab, f, "DOM.describeNode", raw)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Node struct {
			BackendNodeID int64  `json:"backendNodeId"`
			NodeName      string `json:"nodeName"`
		} `json:"node"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Node.BackendNodeID != qualify(2, 17) || v.Node.NodeName != `"backendNodeId":9` {
		t.Fatalf("got %s (%v)", out, err)
	}
	if tab.oop.objects["-71.2.3"] != "F2" {
		t.Fatalf("objects %v", tab.oop.objects)
	}
}

func TestFindDoesNotMatchFrameRefs(t *testing.T) {
	lines := []rline{{text: `- button "Go" [ref=f1e42]`}, {text: `[f1e43] button Send`}}
	if got := findLines(lines, "f1e4", 1000); !strings.HasPrefix(got, "no matches") {
		t.Fatalf("find matched a ref: %s", got)
	}
	if got := findLines(lines, "Send", 1000); !strings.Contains(got, "1 match") {
		t.Fatalf("find missed text: %s", got)
	}
}
