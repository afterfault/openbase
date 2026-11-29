// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func axTreeOf(nodes ...[3]any) map[string]any {
	out := []any{map[string]any{"nodeId": "1", "role": map[string]any{"type": "role", "value": "RootWebArea"}, "backendDOMNodeId": 1}}
	var kids []string
	for i, n := range nodes {
		id := string(rune('a' + i))
		kids = append(kids, id)
		out = append(out, map[string]any{"nodeId": id, "role": map[string]any{"type": "role", "value": n[0]}, "name": map[string]any{"type": "computedString", "value": n[1]}, "backendDOMNodeId": n[2]})
	}
	out[0].(map[string]any)["childIds"] = kids
	return map[string]any{"nodes": out}
}

// TestStaleRefIsNotMatchedByGuess: the snapshot showed three "Delete"
// buttons; after a re-render two are left, so the click is refused and the
// error lists both instead of picking one by position.
func TestStaleRefIsNotMatchedByGuess(t *testing.T) {
	var mu sync.Mutex
	clicked := false
	b, _ := startScripted(t, func(method string, p map[string]any) (any, string) {
		switch method {
		case "Accessibility.getFullAXTree":
			return axTreeOf([3]any{"button", "Delete", 11}, [3]any{"button", "Delete", 12}), ""
		case "DOM.scrollIntoViewIfNeeded":
			if backendOf(p) == 7 {
				return nil, "No node found for given backend id"
			}
		case "Input.dispatchMouseEvent":
			mu.Lock()
			clicked = true
			mu.Unlock()
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	b.mu.Lock()
	b.active.refs = map[int64]refMeta{7: {role: "button", name: "Delete", count: 3}}
	b.mu.Unlock()
	err := b.Click(t.Context(), "", Target{Ref: "e7"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "(e11, e12)") || !strings.Contains(err.Error(), "not certain") {
		t.Fatalf("got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if clicked {
		t.Fatal("clicked a guessed element")
	}
}

// TestStaleRefOneLeftOfSeveral: one of several lookalikes is left; it may
// be another element, so it is offered, not clicked.
func TestStaleRefOneLeftOfSeveral(t *testing.T) {
	b, _ := startScripted(t, func(method string, p map[string]any) (any, string) {
		switch method {
		case "Accessibility.getFullAXTree":
			return axTreeOf([3]any{"button", "Delete", 12}), ""
		case "DOM.scrollIntoViewIfNeeded":
			if backendOf(p) == 7 {
				return nil, "No node found for given backend id"
			}
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	b.mu.Lock()
	b.active.refs = map[int64]refMeta{7: {role: "button", name: "Delete", count: 2}}
	b.mu.Unlock()
	err := b.Click(t.Context(), "", Target{Ref: "e7"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "use e12 if it is") {
		t.Fatalf("got %v", err)
	}
}

// TestRefFromEarlierDocumentIsStale: after a main-frame navigation, a ref
// from the old document is refused even though the node ID exists again,
// until a snapshot of the new document shows it.
func TestRefFromEarlierDocumentIsStale(t *testing.T) {
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		if method == "Accessibility.getFullAXTree" {
			return axButton(7, "Delete"), ""
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	ctx := t.Context()
	if _, _, err := b.Snapshot(ctx, "", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	emit := s.emit
	s.mu.Unlock()
	emit("Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "T1", "url": "https://example.test/next"}})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b.mu.Lock()
		u := b.active.URL
		b.mu.Unlock()
		if u == "https://example.test/next" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("navigation event not seen")
		}
	}
	err := b.Click(ctx, "", Target{Ref: "e7"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "earlier page") {
		t.Fatalf("got %v", err)
	}
	if _, _, err := b.Snapshot(ctx, "", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(ctx, "", Target{Ref: "e7"}, ClickOptions{}); err != nil {
		t.Fatalf("a ref the new snapshot showed: %v", err)
	}
}

// TestOneActionAtATimePerTab: browser actions on one tab never overlap,
// while handle_dialog does not wait for them.
func TestOneActionAtATimePerTab(t *testing.T) {
	var mu sync.Mutex
	active, most := 0, 0
	b, _ := startScripted(t, func(method string, p map[string]any) (any, string) {
		if strings.HasPrefix(method, "Input.") {
			mu.Lock()
			active++
			most = max(most, active)
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	ctx := t.Context()
	var wg sync.WaitGroup
	for _, text := range []string{"alice", "hunter2", "bob"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := b.Type(ctx, "", Target{}, text, true); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(10 * time.Millisecond)
	start := time.Now()
	_ = b.HandleDialog(ctx, "", true, "")
	waited := time.Since(start)
	wg.Wait()
	if most != 1 {
		t.Fatalf("%d input events overlapped", most)
	}
	if waited > 200*time.Millisecond {
		t.Fatalf("handle_dialog waited %v for the actions", waited)
	}
}

func TestCompilePlaywrightForms(t *testing.T) {
	for sel, want := range map[string]string{
		"text=Don't have an account?":                         `[{"op":"textEngine","s":"Don't have an account?"}]`,
		"text=Sign in :)":                                     `[{"op":"textEngine","s":"Sign in :)"}]`,
		"text=Don't >> nth=1":                                 `[{"op":"textEngine","s":"Don't"},{"op":"nth","n":1}]`,
		"title=It's here":                                     `[{"op":"css","s":"[title=\"It's here\"]"}]`,
		"button:has-text(Don't)":                              `[{"op":"css","s":"button"},{"op":"hasText","s":"Don't"}]`,
		"li:has-text(Don't) >> nth=0":                         `[{"op":"css","s":"li"},{"op":"hasText","s":"Don't"},{"op":"nth"}]`,
		"role=button[name=\"Save\"i]":                         `[{"op":"role","role":"button","name":"Save"}]`,
		"role=button[name=\"Save\" i]":                        `[{"op":"role","role":"button","name":"Save"}]`,
		"role=button[name=\"Save\"s]":                         `[{"op":"role","exact":true,"role":"button","name":"Save"}]`,
		"role=button[name=\"Yes\"]":                           `[{"op":"role","role":"button","name":"Yes"}]`,
		"p:text-matches(\"m\", \"gi\")":                       `[{"op":"css","s":"p"},{"op":"textRe","s":"m","flags":"i"}]`,
		"text=/m/gy":                                          `[{"op":"textEngineRe","s":"m"}]`,
		"text=\"a >> b\"":                                     `[{"op":"textEngine","s":"a \u003e\u003e b","exact":true}]`,
		"div:has(:has-text(\"x\"))":                           `[{"op":"css","s":"div"},{"op":"has","alts":[[{"op":"css","s":"*"},{"op":"hasText","s":"x"}]]}]`,
		"div:has(> p)":                                        "null",
		"button:has-text(\"Log in\"), a:has-text(\"Log in\")": `[{"op":"or","alts":[[{"op":"css","s":"button"},{"op":"hasText","s":"Log in"}],[{"op":"css","s":"a"},{"op":"hasText","s":"Log in"}]]}]`,
		".card:has-text(\"Hi\") > span, p":                    `[{"op":"or","alts":[[{"op":"css","s":".card"},{"op":"hasText","s":"Hi"},{"op":"rel","s":" \u003e span"}],[{"op":"css","s":"p"}]]}]`,
		"#box >> span:visible, p":                             `[{"op":"css","s":"#box"},{"op":"or","alts":[[{"op":"css","s":"span"},{"op":"visible","exact":true}],[{"op":"css","s":"p"}]]}]`,
		"a, b":                                                "null",
	} {
		steps, err := compileSelector(sel)
		if err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if got, _ := json.Marshal(steps); string(got) != want {
			t.Errorf("%s:\n got %s\nwant %s", sel, got, want)
		}
	}
	for _, bad := range []string{"p:text-matches(\"m\", \"x\")", "p:text-matches(\"m\", \"ii\")", "role=button[name=/x/ii]", "a:has-text(\"x\"), ", "text=\"open"} {
		if _, err := compileSelector(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
