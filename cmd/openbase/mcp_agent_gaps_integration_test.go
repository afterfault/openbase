// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	heldPattern        = regexp.MustCompile(`request held: (act_\w+) \(POST [^)]*/checkout\)`)
	heldRequestPattern = regexp.MustCompile(`held request (act_\w+) \(POST [^)]*/checkout\)`)
)

// An agent driving a safe-action session over MCP is told at once that its
// click got a request held, can decide it, and hears about a timeout on its
// next call; a refused page load shows that it was blocked.
func TestMCPSafeHold(t *testing.T) {
	f, shop, _ := safeStack(t)
	a := connectHTTP(t, f, f.key)
	var sids []string
	defer func() {
		for _, sid := range sids {
			f.release(t, f.key, sid)
		}
	}()
	safe := func(timeoutMs int, onTimeout ...string) string {
		t.Helper()
		when := "reject"
		if len(onTimeout) > 0 {
			when = onTimeout[0]
		}
		// One session at a time: the project's concurrency limit is small.
		for _, sid := range sids {
			f.release(t, f.key, sid)
		}
		sids = nil
		created, _ := a.call("session_create", map[string]any{"safeActions": map[string]any{
			"mode": "hold", "timeoutMs": timeoutMs, "onTimeout": when, "mcpApprove": true,
			"rules": []map[string]any{{"action": "allow", "methods": []string{"POST"}, "url": shop.base + "/analytics"}},
		}})
		sid := sessionPattern.FindStringSubmatch(created)[1]
		sids = append(sids, sid)
		a.call("navigate", map[string]any{"url": shop.base + "/login?as=alice"})
		return sid
	}
	buy := func() string {
		t.Helper()
		start := time.Now()
		out, _ := a.call("click", map[string]any{"selector": "#buy"})
		took := time.Since(start)
		t.Logf("click returned in %s: %s", took.Round(time.Millisecond), out)
		if took > 5*time.Second {
			t.Errorf("the click waited %s for the hold", took)
		}
		m := heldPattern.FindStringSubmatch(out)
		if m == nil || !strings.Contains(out, "decide_action") {
			t.Fatalf("click did not report the held request: %s", out)
		}
		return m[1]
	}
	orders := func() int { return len(shop.state(t).Orders) }

	sid := safe(60000)
	t.Run("approve", func(t *testing.T) {
		before := orders()
		id := buy()
		if list, _ := a.call("list_pending_actions", nil); !strings.Contains(list, id) {
			t.Fatalf("pending list lacks %s: %s", id, list)
		}
		if msg := a.fail("snapshot", nil); !strings.Contains(msg, id) || !strings.Contains(msg, "decide_action") {
			t.Fatalf("snapshot during the hold: %s", msg)
		}
		if orders() != before {
			t.Fatal("the held order reached the shop")
		}
		a.call("decide_action", map[string]any{"actionId": id, "decision": "approve"})
		a.call("wait_for", map[string]any{"text": "placed"})
		if orders() != before+1 {
			t.Fatalf("orders %d, want %d", orders(), before+1)
		}
		for _, p := range f.safeActions(t, f.key, sid, "pending") {
			if p.ID == id {
				t.Fatalf("the approved action is still pending: %+v", p)
			}
		}
	})
	t.Run("reject", func(t *testing.T) {
		before := orders()
		a.call("navigate", map[string]any{"url": shop.base + "/cart"})
		id := buy()
		out, _ := a.call("decide_action", map[string]any{"actionId": id, "decision": "reject", "reason": "not asked for"})
		if !strings.Contains(out, "nothing was sent") {
			t.Fatalf("reject: %s", out)
		}
		a.call("wait_for", map[string]any{"text": "Request blocked"})
		page, _ := a.call("extract", map[string]any{"format": "text"})
		if !strings.Contains(page, "Nothing was sent to the site.") || strings.Contains(page, "ERR_") {
			t.Fatalf("rejected page: %s", page)
		}
		if orders() != before {
			t.Fatal("a rejected order reached the shop")
		}
	})

	t.Run("timeout is reported on the next call", func(t *testing.T) {
		before := orders()
		safe(2000)
		id := buy()
		time.Sleep(3500 * time.Millisecond)
		out, _ := a.call("snapshot", nil)
		if !strings.Contains(out, "held request "+id) || !strings.Contains(out, "timed out with no decision and was rejected: nothing was sent") {
			t.Fatalf("next call after the timeout: %s", out)
		}
		if !strings.Contains(out, "Request blocked") {
			t.Fatalf("timed-out page: %s", out)
		}
		// Once only.
		if again, _ := a.call("snapshot", nil); strings.Contains(again, "held request "+id) {
			t.Fatalf("the timeout was reported twice: %s", again)
		}
		if orders() != before {
			t.Fatal("a timed-out order reached the shop")
		}
	})

	reject := func(t *testing.T, id string) {
		t.Helper()
		if out, _ := a.call("decide_action", map[string]any{"actionId": id, "decision": "reject"}); !strings.Contains(out, "nothing was sent") {
			t.Fatalf("reject: %s", out)
		}
	}
	t.Run("navigate to a page that posts as it loads", func(t *testing.T) {
		before := orders()
		safe(60000)
		page := dataPage("Auto", "<form id=f method=post action="+shop.base+"/checkout><input name=item value=x></form><script>f.submit()</script>")
		out, _, took := timedResult(a, "navigate", map[string]any{"url": page})
		t.Logf("navigate returned in %s: %s", took.Round(time.Millisecond), out)
		m := heldPattern.FindStringSubmatch(out)
		if took > 5*time.Second || m == nil {
			t.Fatalf("navigate waited %s and did not report the hold: %s", took.Round(time.Millisecond), out)
		}
		reject(t, m[1])
		if orders() != before {
			t.Fatal("a held order reached the shop")
		}
	})
	t.Run("navigate to a page that posts after it loads", func(t *testing.T) {
		before := orders()
		safe(60000)
		out, _, took := timedResult(a, "navigate", map[string]any{"url": shop.base + "/autobuy"})
		time.Sleep(time.Second)
		next, _, _ := timedResult(a, "snapshot", nil)
		t.Logf("navigate (%s): %s\nnext call: %s", took.Round(time.Millisecond), out, next)
		if took > 5*time.Second {
			t.Errorf("navigate waited %s", took.Round(time.Millisecond))
		}
		m := heldRequestPattern.FindStringSubmatch(next)
		if m == nil {
			m = heldPattern.FindStringSubmatch(out)
		}
		if m == nil {
			t.Fatalf("neither navigate nor the next call reported the held order")
		}
		reject(t, m[1])
		if orders() != before {
			t.Fatal("a held order reached the shop")
		}
	})
	t.Run("navigate to a page that posts while the step is recorded", func(t *testing.T) {
		// The post comes once navigate has its answer, while the step's
		// screenshot is taken: a held page load must not stall it.
		before := orders()
		safe(60000)
		page := dataPage("Later", "<form id=f method=post action="+shop.base+"/checkout><input name=item value=x></form><script>setTimeout(()=>f.submit(),300)</script>")
		out, _, took := timedResult(a, "navigate", map[string]any{"url": page})
		time.Sleep(time.Second)
		next, _, _ := timedResult(a, "snapshot", nil)
		t.Logf("navigate (%s): %s\nnext call: %s", took.Round(time.Millisecond), out, next)
		if took > 5*time.Second {
			t.Errorf("navigate waited %s", took.Round(time.Millisecond))
		}
		m := heldRequestPattern.FindStringSubmatch(next)
		if m == nil {
			m = heldPattern.FindStringSubmatch(out)
		}
		if m == nil {
			t.Fatalf("neither navigate nor the next call reported the held order")
		}
		reject(t, m[1])
		if orders() != before {
			t.Fatal("a held order reached the shop")
		}
	})
	t.Run("record_flow stops at a held page load", func(t *testing.T) {
		before := orders()
		// The timeout is longer than record_flow may take to return, so the
		// order is still held when it does, however slow the host is.
		const holdFor = 12 * time.Second
		safe(int(holdFor/time.Millisecond), "approve")
		out, _, took := timedResult(a, "record_flow", map[string]any{"steps": []map[string]any{
			{"action": "navigate", "url": shop.base + "/cart"},
			{"action": "click", "selector": "#buy"},
		}})
		t.Logf("record_flow returned in %s: %s", took.Round(time.Millisecond), out)
		m := heldPattern.FindStringSubmatch(out)
		if took > 10*time.Second || m == nil || !strings.Contains(out, "recorded 1 of 2 steps") {
			t.Fatalf("record_flow waited %s and did not report the hold: %s", took.Round(time.Millisecond), out)
		}
		if orders() != before {
			t.Fatal("the held order reached the shop before the timeout")
		}
		// The hold times out to approve while the agent does nothing: the
		// next call says the order was sent.
		var next string
		video := false // the video is saved after record_flow returns
		for deadline := time.Now().Add(holdFor + 20*time.Second); ; {
			time.Sleep(time.Second)
			next, _, _ = timedResult(a, "snapshot", nil)
			video = video || strings.Contains(next, "flow.mp4")
			if strings.Contains(next, "approved automatically") || time.Now().After(deadline) {
				break
			}
		}
		if !strings.Contains(next, "held request "+m[1]) || !strings.Contains(next, "approved automatically: it was sent") {
			t.Fatalf("next call after the timeout: %s", next)
		}
		if orders() != before+1 {
			t.Fatalf("orders %d, want %d", orders(), before+1)
		}
		for deadline := time.Now().Add(60 * time.Second); !video && time.Now().Before(deadline); {
			time.Sleep(time.Second)
			next, _, _ = timedResult(a, "snapshot", nil)
			video = strings.Contains(next, "flow.mp4")
		}
		if !video {
			t.Fatalf("no later call gave the held flow's video: %s", next)
		}
	})
}

func timedResult(a agent, name string, args map[string]any) (string, bool, time.Duration) {
	start := time.Now()
	res := a.result(name, args)
	s, _ := text(res)
	return s, res.IsError, time.Since(start)
}

func dataPage(title, body string) string {
	doc := "<!doctype html><html><head><meta charset=utf-8><title>" + title + "</title><style>body{margin:0;padding:20px;font:16px sans-serif}</style></head><body>" + body + "</body></html>"
	return "data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte(doc))
}

const (
	dropZonePage = `<div id=src draggable=true style="width:120px;height:40px;background:#cde">Card</div>
<div id=zone style="margin-top:120px;width:240px;height:120px;background:#eee">Drop here</div><p id=out>none</p>
<script>
src.addEventListener("dragstart", (e) => e.dataTransfer.setData("text/plain", "card-1"));
zone.addEventListener("dragover", (e) => e.preventDefault());
zone.addEventListener("drop", (e) => { e.preventDefault(); out.textContent = "dropped " + e.dataTransfer.getData("text/plain"); });
</script>`
	sortablePage = `<ul id=list style="list-style:none;padding:0;width:200px">
<li style="height:40px;background:#def;margin:4px">Alpha</li><li style="height:40px;background:#fed;margin:4px">Beta</li><li style="height:40px;background:#efd;margin:4px">Gamma</li></ul><p id=out></p>
<script>
let held = null, moves = 0;
const show = () => out.textContent = "order " + [...list.children].map((li) => li.textContent).join(",") + " moves " + (moves > 2 ? "many" : moves);
list.addEventListener("mousedown", (e) => { held = e.target.closest("li"); moves = 0; });
addEventListener("mousemove", (e) => { if (held && e.buttons === 1) moves++; });
addEventListener("mouseup", (e) => {
  if (!held) return;
  const over = document.elementFromPoint(e.clientX, e.clientY)?.closest("li");
  if (over && over !== held) over.after(held);
  held = null; show();
});
show();
</script>`
	sliderPage = `<input id=r type=range min=0 max=100 value=0 style="width:400px;margin:0"><p id=out>value 0</p>
<script>r.addEventListener("input", () => out.textContent = "value " + r.value);</script>`
	viewportPage = `<p id=out></p><script>out.textContent = "window " + innerWidth + "x" + innerHeight;</script>`
)

// drag moves elements the ways pages listen for: HTML5 drag and drop,
// mouse-event sortable lists and range sliders; record_flow takes it too.
// A session created without a viewport opens at 1280x800.
func TestMCPDragAndViewport(t *testing.T) {
	f := newStack(t)
	a := connectHTTP(t, f, f.key)
	created, _ := a.call("session_create", nil)
	sid := sessionPattern.FindStringSubmatch(created)[1]
	defer f.release(t, f.key, sid)
	read := func() string {
		t.Helper()
		out, _ := a.call("extract", map[string]any{"selector": "#out", "format": "text"})
		return out
	}

	t.Run("default viewport", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Viewport", viewportPage)})
		if got := read(); !strings.Contains(got, "window 1280x800") {
			t.Fatalf("default window: %s", got)
		}
	})
	t.Run("html5 drop zone", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Drop", dropZonePage)})
		out, _ := a.call("drag", map[string]any{"sourceSelector": "#src", "targetSelector": "#zone"})
		if got := read(); !strings.Contains(got, "dropped card-1") {
			t.Fatalf("drop zone after %q: %s", out, got)
		}
	})
	t.Run("sortable list", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Sortable", sortablePage)})
		snap, _ := a.call("snapshot", nil)
		items := regexp.MustCompile(`listitem[^\n]*\[ref=(e\d+)\]`).FindAllStringSubmatch(snap, -1)
		if len(items) != 3 {
			t.Fatalf("list items in snapshot: %s", snap)
		}
		a.call("drag", map[string]any{"sourceRef": items[0][1], "targetRef": items[2][1]})
		if got := read(); !strings.Contains(got, "order Beta,Gamma,Alpha moves many") {
			t.Fatalf("sortable list: %s", got)
		}
	})
	t.Run("range slider by dx", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Slider", sliderPage)})
		a.call("drag", map[string]any{"sourceSelector": "#r", "dx": 150})
		got := read()
		v, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(got), "value ")))
		if v < 75 || v > 95 {
			t.Fatalf("slider: %s", got)
		}
		if msg := a.fail("drag", map[string]any{"sourceSelector": "#r"}); !strings.Contains(msg, "dx and dy") {
			t.Fatalf("drag with no target: %s", msg)
		}
	})
	t.Run("html5 drop zone in an iframe", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Frame", iframeDropPage)})
		snap, _ := a.call("snapshot", nil)
		src, zone := refOf(t, snap, "button", "Card"), refOf(t, snap, "button", "Drop here")
		out, _ := a.call("drag", map[string]any{"sourceRef": src, "targetRef": zone})
		if after, _ := a.call("snapshot", nil); !strings.Contains(after, "dropped card-1") {
			t.Fatalf("drag said %q but nothing was dropped:\n%s", out, after)
		}
	})
	t.Run("sortable list, target far from source", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Far", farSortablePage)})
		snap, _ := a.call("snapshot", nil)
		items := regexp.MustCompile(`listitem[^\n]*\[ref=(e\d+)\]`).FindAllStringSubmatch(snap, -1)
		if len(items) != 3 {
			t.Fatalf("list items in snapshot: %s", snap)
		}
		out, _ := a.call("drag", map[string]any{"sourceRef": items[0][1], "targetRef": items[2][1]})
		if got := read(); !strings.Contains(got, "order Beta,Gamma,Alpha") {
			t.Fatalf("drag said %q but the list is %s", out, got)
		}
	})
	t.Run("record_flow drag step", func(t *testing.T) {
		a.call("record_flow", map[string]any{"steps": []map[string]any{
			{"action": "navigate", "url": dataPage("Drop", dropZonePage)},
			{"action": "drag", "selector": "#src", "targetSelector": "#zone"},
		}})
		if got := read(); !strings.Contains(got, "dropped card-1") {
			t.Fatalf("record_flow drag: %s", got)
		}
	})
}

// The drop-zone page inside a same-origin iframe.
const iframeDropPage = `<iframe style="width:600px;height:400px;border:0" srcdoc="
<button id=src draggable=true>Card</button><div style='height:120px'></div>
<button id=zone>Drop here</button><button id=out>none</button>
<script>
src.addEventListener('dragstart', (e) => e.dataTransfer.setData('text/plain', 'card-1'));
zone.addEventListener('dragover', (e) => e.preventDefault());
zone.addEventListener('drop', (e) => { e.preventDefault(); out.textContent = 'dropped ' + e.dataTransfer.getData('text/plain'); });
</script>"></iframe>`

// A mouse-event sortable list whose last item is far below the first.
const farSortablePage = `<ul id=list style="list-style:none;padding:0;width:200px">
<li style="height:40px;background:#def;margin:4px">Alpha</li><li style="height:3000px;background:#fed;margin:4px">Beta</li><li style="height:40px;background:#efd;margin:4px">Gamma</li></ul><p id=out></p>
<script>
let held = null;
const show = () => out.textContent = "order " + [...list.children].map((li) => li.textContent).join(",");
list.addEventListener("mousedown", (e) => { held = e.target.closest("li"); });
addEventListener("mouseup", (e) => {
  if (!held) return;
  const over = document.elementFromPoint(e.clientX, e.clientY)?.closest("li");
  if (over && over !== held) over.after(held);
  held = null; show();
});
show();
</script>`
