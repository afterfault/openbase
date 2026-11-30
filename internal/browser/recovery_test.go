// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// scriptedCDP answers each CDP command through a test's handler; a nil
// result gets the attach-time defaults and an error string a protocol error.
type scriptedCDP struct {
	mu     sync.Mutex
	calls  []string
	handle func(method string, p map[string]any) (any, string)
	emit   func(method string, params any) // sends an event on the tab's session
}

func (s *scriptedCDP) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.calls, "\n")
}

func startScripted(t *testing.T, handle func(method string, p map[string]any) (any, string)) (*Browser, *scriptedCDP) {
	t.Helper()
	s := &scriptedCDP{handle: handle}
	defaults := json.RawMessage(`{"sessionId":"S1","targetId":"T1","targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		var wmu sync.Mutex
		s.mu.Lock()
		s.emit = func(method string, params any) {
			b, _ := json.Marshal(map[string]any{"method": method, "params": params, "sessionId": "S1"})
			wmu.Lock()
			defer wmu.Unlock()
			_ = c.Write(context.Background(), websocket.MessageText, b)
		}
		s.mu.Unlock()
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			go func() {
				fn, _ := m.Params["functionDeclaration"].(string)
				s.mu.Lock()
				s.calls = append(s.calls, fmt.Sprintf("%s %v %.40s", m.Method, m.Params["backendNodeId"], fn))
				s.mu.Unlock()
				res, msg := s.handle(m.Method, m.Params)
				out := map[string]any{"id": m.ID}
				switch {
				case msg != "":
					out["error"] = map[string]any{"code": -32000, "message": msg}
				case res == nil:
					out["result"] = defaults
				default:
					out["result"] = res
				}
				b, _ := json.Marshal(out)
				wmu.Lock()
				defer wmu.Unlock()
				_ = c.Write(context.Background(), websocket.MessageText, b)
			}()
		}
	}))
	t.Cleanup(srv.Close)
	d := NewDriver(func(context.Context, string) (string, string, error) {
		return "ws" + strings.TrimPrefix(srv.URL, "http"), "token", nil
	}, nil)
	t.Cleanup(d.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	return b, s
}

func axButton(backend int, name string) map[string]any {
	return map[string]any{"nodes": []any{
		map[string]any{"nodeId": "1", "role": map[string]any{"type": "role", "value": "RootWebArea"}, "childIds": []string{"2"}, "backendDOMNodeId": 1},
		map[string]any{"nodeId": "2", "role": map[string]any{"type": "role", "value": "button"}, "name": map[string]any{"type": "computedString", "value": name}, "backendDOMNodeId": backend},
	}}
}

var box = map[string]any{"quads": [][]float64{{10, 10, 110, 10, 110, 40, 10, 40}}}

func value(v any) map[string]any {
	return map[string]any{"result": map[string]any{"type": "string", "value": v}}
}

func backendOf(p map[string]any) int {
	f, _ := p["backendNodeId"].(float64)
	return int(f)
}

// common answers the commands every page action makes.
func common(method string, p map[string]any) (any, string, bool) {
	switch method {
	case "Runtime.evaluate":
		return value("complete"), "", true
	case "DOM.resolveNode":
		return map[string]any{"object": map[string]any{"objectId": fmt.Sprint("o", backendOf(p))}}, "", true
	case "DOM.getContentQuads":
		return box, "", true
	case "Runtime.callFunctionOn":
		return value(""), "", true
	}
	return nil, "", false
}

// TestStaleRefFoundAgain: the page re-rendered the button a snapshot showed
// (its node is gone); click finds it again by role and name and clicks it.
func TestStaleRefFoundAgain(t *testing.T) {
	var mu sync.Mutex
	rendered := false
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "Accessibility.getFullAXTree":
			if rendered {
				return axButton(9, "Save"), ""
			}
			return axButton(5, "Save"), ""
		case "DOM.scrollIntoViewIfNeeded", "DOM.getContentQuads", "DOM.resolveNode":
			if backendOf(p) == 5 && rendered {
				return nil, "No node found for given backend id"
			}
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	ctx := t.Context()
	if _, _, err := b.Snapshot(ctx, "", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	rendered = true
	mu.Unlock()
	if err := b.Click(ctx, "", Target{Ref: "e5"}, ClickOptions{}); err != nil {
		t.Fatalf("click on a re-rendered ref: %v\n%s", err, s.log())
	}
	if !strings.Contains(s.log(), "DOM.getContentQuads 9") || !strings.Contains(s.log(), "Input.dispatchMouseEvent") {
		t.Fatalf("did not click the new node:\n%s", s.log())
	}

}

func TestStaleRefReallyGone(t *testing.T) {
	b, _ := startScripted(t, func(method string, p map[string]any) (any, string) {
		switch method {
		case "Accessibility.getFullAXTree":
			return axButton(5, "Save"), ""
		case "DOM.scrollIntoViewIfNeeded":
			if backendOf(p) == 7 {
				return nil, "No node found for given backend id"
			}
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	ctx := t.Context()
	b.mu.Lock()
	b.active.refs = map[int64]refMeta{7: {role: "link", name: "Pricing"}}
	b.mu.Unlock()
	err := b.Click(ctx, "", Target{Ref: "e7"}, ClickOptions{})
	if err == nil {
		t.Fatal("click on a gone element succeeded")
	}
	msg := err.Error()
	if !strings.Contains(msg, "e7") || !strings.Contains(msg, "Pricing") || !strings.Contains(msg, "no longer on the page") {
		t.Fatalf("message does not name the gone element: %s", msg)
	}
	if strings.Contains(msg, "backend id") || strings.Contains(msg, "DOM.") {
		t.Fatalf("raw protocol text reached the agent: %s", msg)
	}
}

// TestCoveredClickScrollsToCenter: a sticky header covers the target; the
// click scrolls it to the middle of the viewport and clicks it.
func TestCoveredClickScrollsToCenter(t *testing.T) {
	var mu sync.Mutex
	centered := false
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		if method == "Runtime.callFunctionOn" {
			fn, _ := p["functionDeclaration"].(string)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(fn, "elementFromPoint") && !centered:
				return value("header#top"), ""
			case strings.Contains(fn, "block: \"center\""):
				centered = true
			}
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	if err := b.Click(t.Context(), "", Target{Ref: "e5"}, ClickOptions{}); err != nil {
		t.Fatalf("covered click: %v\n%s", err, s.log())
	}
	// Still covered after scrolling: today's message.
	b2, _ := startScripted(t, func(method string, p map[string]any) (any, string) {
		if fn, _ := p["functionDeclaration"].(string); method == "Runtime.callFunctionOn" && strings.Contains(fn, "elementFromPoint") {
			return value("div.cookie-banner"), ""
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	err := b2.Click(t.Context(), "", Target{Ref: "e5"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "covered by div.cookie-banner") {
		t.Fatalf("still-covered click: %v", err)
	}
}

// TestHiddenFillNamesExpander: fill on an input inside a collapsed section
// names the visible control that opens it.
func TestHiddenFillNamesExpander(t *testing.T) {
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		fn, _ := p["functionDeclaration"].(string)
		switch {
		case method == "DOM.scrollIntoViewIfNeeded" && backendOf(p) == 5:
			return nil, "Node does not have a layout object"
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "more|filter"):
			return map[string]any{"result": map[string]any{"type": "object", "objectId": "exp"}}, ""
		case method == "DOM.describeNode":
			return map[string]any{"node": map[string]any{"backendNodeId": 77}}, ""
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "JSON.stringify(name)"):
			return value(`summary "More filters"`), ""
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	err := b.Fill(t.Context(), "", Target{Ref: "e5"}, "42")
	if err == nil {
		t.Fatal("fill on a hidden input succeeded")
	}
	if !strings.Contains(err.Error(), `summary "More filters" [ref=e77]`) {
		t.Fatalf("message does not name the expander: %v\n%s", err, s.log())
	}
	if !strings.Contains(s.log(), "this.scrollIntoView({block") {
		t.Fatalf("did not scroll the input into view before giving up:\n%s", s.log())
	}
}

// TestSnapshotWaitsForNavigation: a snapshot issued while a navigate is in
// flight on the tab waits for the new page instead of reading a blank one.
func TestSnapshotWaitsForNavigation(t *testing.T) {
	var mu sync.Mutex
	loaded := false
	var order []string
	b, _ := startScripted(t, func(method string, _ map[string]any) (any, string) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "Runtime.evaluate":
			if !loaded {
				return value("loading"), ""
			}
			return value("complete"), ""
		case "Accessibility.getFullAXTree":
			order = append(order, fmt.Sprint("tree loaded=", loaded))
			return axButton(5, "Save"), ""
		}
		return nil, ""
	})
	ctx := t.Context()
	nav := make(chan error, 1)
	go func() { _, err := b.Navigate(ctx, "", "https://example.test/", 5*time.Second); nav <- err }()
	time.Sleep(200 * time.Millisecond)
	go func() {
		time.Sleep(400 * time.Millisecond)
		mu.Lock()
		loaded = true
		mu.Unlock()
	}()
	out, _, err := b.Snapshot(ctx, "", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-nav; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) == 0 || order[0] != "tree loaded=true" || !strings.Contains(out, "Save") {
		t.Fatalf("snapshot read the page before navigate finished: %v\n%s", order, out)
	}
}

func TestPlainWrapsProtocolErrors(t *testing.T) {
	for _, raw := range []string{"No node found for given backend id", "Could not compute content quads.", "Cannot find context with specified id", "Something new"} {
		err := fmt.Errorf("DOM.resolveNode: %w", &Error{Code: -32000, Message: raw})
		msg, ok := Plain(err)
		if !ok || msg == "" || strings.Contains(msg, raw) || strings.Contains(msg, "DOM.") {
			t.Errorf("%q -> %q", raw, msg)
		}
	}
	if _, ok := Plain(errors.New("plain")); ok {
		t.Error("a non-protocol error was rewritten")
	}
}

func TestParseRefForms(t *testing.T) {
	for _, s := range []string{"e42", "[ref=e42]", "ref=e42", "42", " e42 "} {
		if n, err := ParseRef(s); err != nil || n != 42 {
			t.Errorf("%q: %d %v", s, n, err)
		}
	}
	for _, s := range []string{"", "button", "e0", "#id"} {
		if _, err := ParseRef(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

// TestSelectCustomDropdown: select_option on a role=combobox opens it and
// clicks the option whose label matches.
func TestSelectCustomDropdown(t *testing.T) {
	var mu sync.Mutex
	open := false
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		fn, _ := p["functionDeclaration"].(string)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "click the option instead"):
			return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"error": "not a <select> element; click the option instead"}}}, ""
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "aria-haspopup"):
			return value("combobox"), ""
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "role=option"):
			if !open {
				return map[string]any{"result": map[string]any{"type": "object", "subtype": "null"}}, ""
			}
			return map[string]any{"result": map[string]any{"type": "object", "objectId": "opt"}}, ""
		case method == "DOM.describeNode":
			return map[string]any{"node": map[string]any{"backendNodeId": 31}}, ""
		case method == "Runtime.callFunctionOn" && strings.Contains(fn, "return (this.getAttribute(\"aria-label\")"):
			return value("Large"), ""
		case method == "Input.dispatchMouseEvent" && p["type"] == "mouseReleased":
			open = true
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	picked, err := b.Select(t.Context(), "", Target{Ref: "e5"}, []string{"large"})
	if err != nil || len(picked) != 1 || picked[0] != "Large" {
		t.Fatalf("picked %v, %v\n%s", picked, err, s.log())
	}
	if !strings.Contains(s.log(), "DOM.getContentQuads 31") {
		t.Fatalf("did not click the option:\n%s", s.log())
	}
}

// TestDialogDuringClick: a click that opens a confirm() returns at once
// naming the dialog, instead of waiting for the blocked input command.
func TestDialogDuringClick(t *testing.T) {
	blocked := make(chan struct{})
	t.Cleanup(func() { close(blocked) })
	var s *scriptedCDP
	b, s := startScripted(t, func(method string, p map[string]any) (any, string) {
		if method == "Input.dispatchMouseEvent" && p["type"] == "mousePressed" {
			s.mu.Lock()
			emit := s.emit
			s.mu.Unlock()
			emit("Page.javascriptDialogOpening", map[string]any{"type": "confirm", "message": "Delete this item?"})
			<-blocked // Chromium answers once the dialog closes
		}
		res, msg, _ := common(method, p)
		return res, msg
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := b.Click(ctx, "", Target{Ref: "e5"}, ClickOptions{})
	var d *DialogError
	if !errors.As(err, &d) || !strings.Contains(err.Error(), `dialog open: confirm "Delete this item?"; call handle_dialog`) {
		t.Fatalf("click opening a dialog: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("click waited %v", time.Since(start))
	}
	// While the dialog stays open, a blocked call is reported too.
	err = b.Click(ctx, "", Target{Ref: "e5"}, ClickOptions{})
	if !errors.As(err, &d) {
		t.Fatalf("click with the dialog open: %v", err)
	}
}
