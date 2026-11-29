// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

// safeSite is one fixture container running examples/safe-actions/fixture.js.
type safeSite struct{ base string }

type safeState struct {
	Orders []struct {
		ID              int
		User, Item, Qty string
	}
	Mails                                               []struct{ User, To, Subject string }
	Analytics, Beacons, Cart, Searches, WS, Gets, Posts []string
	Unsubscribed                                        int
	Hooks                                               []struct{ Path, Body string }
}

func (s safeSite) state(t *testing.T) safeState {
	t.Helper()
	resp, err := http.Get(s.base + "/state") // #nosec G107 -- test fixture address.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var v safeState
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// safeEventually polls cond for up to 20 s.
func safeEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// safeTab is one page driven over the session's CDP connection.
type safeTab struct {
	t               *testing.T
	c               *websocket.Conn
	seq             *int
	target, session string
}

func safeOpen(t *testing.T, c *websocket.Conn, seq *int, u string) *safeTab {
	t.Helper()
	p := &safeTab{t: t, c: c, seq: seq}
	raw, msg := p.call("Target.createTarget", map[string]any{"url": u})
	if msg != "" {
		t.Fatal(msg)
	}
	var target struct{ TargetID string }
	_ = json.Unmarshal(raw, &target)
	p.target = target.TargetID
	p.attach()
	return p
}

func (p *safeTab) attach() {
	raw, msg := p.call("Target.attachToTarget", map[string]any{"targetId": p.target, "flatten": true})
	if msg != "" {
		p.t.Fatal(msg)
	}
	var attach struct{ SessionID string }
	_ = json.Unmarshal(raw, &attach)
	p.session = attach.SessionID
}

func (p *safeTab) call(method string, params any) (json.RawMessage, string) {
	*p.seq++
	session := p.session
	if strings.HasPrefix(method, "Target.") {
		session = ""
	}
	return cdpTry(p.t, p.c, *p.seq, method, params, session)
}

// eval runs expr in the page; ok is false while the page is between documents.
func (p *safeTab) eval(expr string) (string, bool) {
	raw, msg := p.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "userGesture": true})
	if msg != "" {
		return msg, false
	}
	var r struct {
		Result           struct{ Value any }
		ExceptionDetails *struct{ Text string }
	}
	_ = json.Unmarshal(raw, &r)
	if r.ExceptionDetails != nil {
		return r.ExceptionDetails.Text, false
	}
	return fmt.Sprint(r.Result.Value), true
}

func (p *safeTab) run(expr string) {
	p.t.Helper()
	if v, ok := p.eval(expr); !ok {
		p.t.Fatalf("%s: %s", expr, v)
	}
}

// wait polls expr until its value contains want.
func (p *safeTab) wait(expr, want string) {
	p.t.Helper()
	var last string
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		v, ok := p.eval(expr)
		if ok && strings.Contains(v, want) {
			return
		}
		last = v
		time.Sleep(150 * time.Millisecond)
	}
	p.t.Fatalf("%s: %q, want %q", expr, last, want)
}

func (p *safeTab) title(want string) {
	p.t.Helper()
	p.wait("document.readyState + ' ' + document.title", "complete "+want)
}

// failed is true once the main frame shows Chromium's network error page.
const failedPage = "(location.href.startsWith('chrome-error:') || document.body.innerText.includes('ERR_BLOCKED_BY_CLIENT')) ? 'failed' : location.href"

// click presses the element like a person: it gets focus, so the held
// action names it.
func (p *safeTab) click(sel string) {
	p.t.Helper()
	p.wait("document.readyState", "complete")
	v, ok := p.eval("JSON.stringify(document.querySelector('" + sel + "').getBoundingClientRect())")
	if !ok {
		p.t.Fatalf("%s: %s", sel, v)
	}
	var r struct{ X, Y, Width, Height float64 }
	_ = json.Unmarshal([]byte(v), &r)
	x, y := r.X+r.Width/2, r.Y+r.Height/2
	// A tab opened in the background drops input until it is in front.
	if _, msg := p.call("Page.bringToFront", nil); msg != "" {
		p.t.Fatal(msg)
	}
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		if _, msg := p.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": x, "y": y, "button": "left", "clickCount": 1}); msg != "" {
			p.t.Fatal(msg)
		}
	}
}

func (p *safeTab) close() { _, _ = p.call("Target.closeTarget", map[string]any{"targetId": p.target}) }

// safeActions reads a session's actions with the API key.
func (f *stack) safeActions(t *testing.T, key, id, status string) []contract.Action {
	t.Helper()
	var list contract.ActionList
	f.json(t.Context(), "GET", "/v1/x/sessions/"+id+"/actions?status="+status, key, "").expect(t, 200, &list)
	return list.Actions
}

// heldFor waits for the one pending action whose URL contains path.
func (f *stack) heldFor(t *testing.T, key, id, path string) contract.Action {
	t.Helper()
	var found []contract.Action
	defer func() {
		if t.Failed() {
			for _, a := range f.safeActions(t, key, id, "") {
				t.Logf("action %s %s %s %s updated=%v", a.ID, a.Status, a.Method, a.URL, a.UpdatedAt.After(a.CreatedAt))
			}
		}
	}()
	safeEventually(t, "a held "+path, func() bool {
		found = nil
		details := true
		for _, a := range f.safeActions(t, key, id, "pending") {
			if strings.Contains(a.URL, path) {
				found = append(found, a)
				// The page details follow the first report.
				details = details && a.UpdatedAt.After(a.CreatedAt)
			}
		}
		return len(found) > 0 && details
	})
	if len(found) != 1 {
		t.Fatalf("%d pending actions for %s, want 1: %+v", len(found), path, found)
	}
	return found[0]
}

func (f *stack) noPending(t *testing.T, key, id string) {
	t.Helper()
	if list := f.safeActions(t, key, id, "pending"); len(list) != 0 {
		t.Fatalf("still pending: %+v", list)
	}
}

func (f *stack) decideAction(t *testing.T, key, id, actionID, verb, body string, code int) contract.Action {
	t.Helper()
	var a contract.Action
	r := f.json(t.Context(), "POST", "/v1/x/sessions/"+id+"/actions/"+actionID+"/"+verb, key, body)
	if code == 200 {
		r.expect(t, 200, &a)
	} else {
		r.expect(t, code, nil)
	}
	return a
}

// safeStack starts two fixture sites (different IPs, so different sites
// to the browser) and a control plane whose sessions may reach them.
func safeStack(t *testing.T) (*stack, safeSite, safeSite) {
	t.Helper()
	fnImage := config.IntegrationFunctionImage()
	command(t, "image", "inspect", "--format", "{{.Id}}", fnImage)
	script, err := os.ReadFile(filepath.Join("..", "..", "examples", "safe-actions", "fixture.js"))
	if err != nil {
		t.Fatal(err)
	}
	network := "openbase-safe-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=safe", network)
	var sites [2]safeSite
	var allow []string
	for i := range sites {
		id := command(t, "run", "-d", "--name", "openbase-safe-fixture-"+uuid.NewString()[:8], "--label", "openbase.network="+network,
			"--network", network, "--read-only", "--cap-drop", "ALL", "--user", "10001:10001", "--memory", "128m", "--entrypoint", "node", fnImage, "-e", string(script))
		ip := dockerIP(t, id)
		sites[i] = safeSite{base: "http://" + ip + ":8000"}
		allow = append(allow, ip+"/32")
		waitHTTP(t, sites[i].base+"/state", 30*time.Second)
	}
	shop, other := sites[0], sites[1]
	// The fixtures are containers on the session network, which a session on
	// a network of its own cannot reach (docs/security-model.md).
	for k, v := range map[string]string{"OPENBASE_EGRESS_ALLOW": strings.Join(allow, ","), "OPENBASE_WEBHOOK_ALLOW_HTTP": "true", "OPENBASE_WEBHOOK_RETRY_BASE": "1s", "OPENBASE_SESSION_NETWORKS": "shared"} {
		t.Setenv(k, v)
	}
	return newStackOn(t, network), shop, other
}

// safeAgentLog streams the session's agent and browser log to
// OPENBASE_SAFE_LOG_DIR, when set, for diagnosing a failed run.
func safeAgentLog(t *testing.T, f *stack, id string) {
	dir := os.Getenv("OPENBASE_SAFE_LOG_DIR")
	if dir == "" {
		return
	}
	names, err := exec.Command("docker", "ps", "-a", "--filter", "label=openbase.network="+f.network, "--format", "{{.Names}}").Output()
	if err != nil {
		return
	}
	for _, name := range strings.Fields(string(names)) {
		if !strings.Contains(name, id) {
			continue
		}
		out, err := os.Create(filepath.Join(dir, name+".log"))
		if err != nil {
			return
		}
		cmd := exec.Command("docker", "logs", "-f", "--timestamps", name)
		cmd.Stdout, cmd.Stderr = out, out
		if cmd.Start() != nil {
			_ = out.Close()
			return
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = out.Close() })
	}
}

func TestSafeActions(t *testing.T) {
	f, shop, other := safeStack(t)
	ctx := t.Context()

	t.Run("settings are validated", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"browserSettings":{"safeActions":{"mode":"maybe"}}}`:                                       "browserSettings.safeActions.mode",
			`{"browserSettings":{"safeActions":{"mode":"hold","timeoutMs":10}}}`:                         "timeoutMs",
			`{"browserSettings":{"safeActions":{"mode":"hold","rules":[{"action":"allow"}]}}}`:           "needs methods, a url",
			`{"browserSettings":{"safeActions":{"mode":"hold","rules":[{"action":"allow","url":"x"}]}}}`: "rules[0].url",
			`{"browserSettings":{"safeActions":{"mode":"off","timeoutMs":5000}}}`:                        "mode must be hold or block",
		} {
			r := f.json(ctx, "POST", "/v1/sessions", f.key, body)
			r.expect(t, 400, nil)
			if !strings.Contains(string(r.data), want) {
				t.Errorf("%s: %s, want %q", body, r.data, want)
			}
		}
	})

	t.Run("off by default", func(t *testing.T) {
		b := f.create(t, f.otherKey, `{"keepAlive":true}`)
		defer f.release(t, f.otherKey, b.ID)
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions", f.otherKey, "").expect(t, 404, nil)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		p := safeOpen(t, c, &seq, shop.base+"/cart")
		p.title("Cart")
		p.run("window.out = 'waiting'; fetch('/api/cart', {method: 'POST', body: 'off=1'}).then((r) => window.out = 'ok ' + r.status)")
		p.wait("window.out", "ok 200")
	})

	hook := shop.base + "/hook/safe"
	f.json(ctx, "POST", "/v1/webhooks", f.key, obj(t, map[string]any{"endpoint": hook, "eventTypes": []string{"session.action.held", "session.action.decided"}})).expect(t, 201, nil)
	rules := []map[string]any{
		{"action": "allow", "methods": []string{"POST"}, "url": shop.base + "/analytics"},
		{"action": "hold", "methods": []string{"GET"}, "url": shop.base + "/unsubscribe*"},
	}
	b := f.create(t, f.key, obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold", "rules": rules}}}))
	defer f.release(t, f.key, b.ID)
	safeAgentLog(t, f, b.ID)
	key := f.key
	newConn := func(t *testing.T) (*websocket.Conn, *int) {
		c := dial(t, b.ConnectURL)
		t.Cleanup(func() { _ = c.CloseNow() })
		return c, new(int)
	}
	login := func(t *testing.T, c *websocket.Conn, seq *int) *safeTab {
		p := safeOpen(t, c, seq, shop.base+"/login?as=alice&next=/cart")
		p.title("Cart")
		return p
	}
	orders := func() int { return len(shop.state(t).Orders) }

	t.Run("checkout approved creates the order", func(t *testing.T) {
		c, seq := newConn(t)
		p := login(t, c, seq)
		// Page script cannot reach the watcher's binding to forge a click.
		if v, _ := p.eval("typeof window.__openbaseSafeSeen"); v != "undefined" {
			t.Fatalf("the watcher binding is visible to the page: %q", v)
		}
		// The analytics beacon matches the allow rule: sent, never held.
		safeEventually(t, "the analytics beacon", func() bool { return slices.Contains(shop.state(t).Analytics, "view=cart") })
		for _, a := range f.safeActions(t, key, b.ID, "") {
			if strings.Contains(a.URL, "/analytics") {
				t.Fatalf("analytics was held: %+v", a)
			}
		}
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		if orders() != 0 || slices.Contains(shop.state(t).Posts, "POST /checkout") {
			t.Fatal("the held checkout reached the shop")
		}
		if a.Method != "POST" || a.Status != "pending" || a.Body == nil || a.Body.Kind != "form" || !strings.Contains(a.Element, "Place order") ||
			!strings.Contains(a.PageURL, "/cart") || a.ExpiresAt == nil || !strings.Contains(a.Summary, "Place order") {
			t.Fatalf("record %+v", a)
		}
		fields := map[string]string{}
		for _, x := range a.Body.Fields {
			fields[x.Name] = x.Value
		}
		if fields["item"] != "kettle" || fields["qty"] != "1" || strings.Contains(fields["card_number"], "4111") || fields["card_number"] == "" {
			t.Fatalf("fields %v", fields)
		}
		for _, h := range a.Headers {
			if strings.EqualFold(h.Name, "Cookie") && strings.Contains(h.Value, "alice") {
				t.Fatalf("cookie not masked: %+v", h)
			}
		}
		safeEventually(t, "the hold screenshot", func() bool {
			r := f.call(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID+"/screenshot", key, nil, nil)
			return r.status == 200 && bytes.HasPrefix(r.data, []byte{0xFF, 0xD8, 0xFF}) && r.header.Get("Content-Type") == "image/jpeg"
		})
		f.call(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID+"/screenshot", f.otherKey, nil, nil).expect(t, 404, nil)
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions", f.otherKey, "").expect(t, 404, nil)
		got := f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
		if got.Status != "approved" || got.DecidedBy != "api" || got.Outcome != "sent" {
			t.Fatalf("decision %+v", got)
		}
		p.title("Order placed")
		st := shop.state(t)
		if len(st.Orders) != 1 || st.Orders[0].User != "alice" || st.Orders[0].Item != "kettle" {
			t.Fatalf("orders %+v", st.Orders)
		}
		// The control plane kept the record; webhooks told the project.
		var stored contract.Action
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID, key, "").expect(t, 200, &stored)
		if stored.Status != "approved" {
			t.Fatalf("stored %+v", stored)
		}
		safeEventually(t, "both webhooks", func() bool {
			held, decided := false, false
			for _, h := range shop.state(t).Hooks {
				held = held || strings.Contains(h.Body, `"session.action.held"`) && strings.Contains(h.Body, a.ID)
				decided = decided || strings.Contains(h.Body, `"session.action.decided"`) && strings.Contains(h.Body, a.ID)
			}
			return held && decided
		})
		for _, h := range shop.state(t).Hooks {
			if strings.Contains(h.Body, "4111111111111111") || strings.Contains(h.Body, "sid=alice") {
				t.Fatal("a webhook carried a secret")
			}
		}
		p.close()
	})

	t.Run("checkout rejected leaves no order and the page shows it", func(t *testing.T) {
		before := orders()
		c, seq := newConn(t)
		p := login(t, c, seq)
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		got := f.decideAction(t, key, b.ID, a.ID, "reject", `{"reason":"the user only asked for the order status"}`, 200)
		if got.Status != "rejected" || got.Reason != "the user only asked for the order status" {
			t.Fatalf("decision %+v", got)
		}
		p.wait(failedPage, "failed")
		if orders() != before {
			t.Fatal("a rejected checkout created an order")
		}
		// One decision only: approve after reject is refused, and sends nothing.
		f.decideAction(t, key, b.ID, a.ID, "approve", "", 409)
		f.decideAction(t, key, b.ID, "act_000000000000", "approve", "", 404)
		time.Sleep(time.Second)
		if orders() != before {
			t.Fatal("approve after reject sent the request")
		}
		p.close()
	})

	t.Run("approve is idempotent", func(t *testing.T) {
		before := orders()
		c, seq := newConn(t)
		p := login(t, c, seq)
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		var wg sync.WaitGroup
		codes := make([]int, 8)
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := f.json(ctx, "POST", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID+"/approve", key, "")
				codes[i] = r.status
			}()
		}
		wg.Wait()
		slices.Sort(codes)
		if codes[0] != 200 || codes[1] != 409 || codes[len(codes)-1] != 409 {
			t.Fatalf("codes %v, want one 200 and the rest 409", codes)
		}
		p.title("Order placed")
		time.Sleep(time.Second)
		if n := orders(); n != before+1 {
			t.Fatalf("%d new orders, want exactly 1", n-before)
		}
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 409)
		p.close()
	})

	t.Run("fetch, XHR and beacon are held", func(t *testing.T) {
		c, seq := newConn(t)
		p := login(t, c, seq)
		send := "window.out = 'waiting'; fetch('/api/cart', {method: 'POST', body: 'item=tea'}).then((r) => window.out = 'ok ' + r.status, (e) => window.out = 'err ' + e.name)"
		p.run(send)
		a := f.heldFor(t, key, b.ID, "/api/cart")
		if (a.ResourceType != "Fetch" && a.ResourceType != "XHR") || a.Body == nil || a.Body.Text != "item=tea" {
			t.Fatalf("fetch record %+v %+v", a, a.Body)
		}
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.wait("window.out", "err TypeError")
		p.run(send)
		a = f.heldFor(t, key, b.ID, "/api/cart")
		f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
		p.wait("window.out", "ok 200")
		if n := strings.Count(strings.Join(shop.state(t).Cart, "|"), "item=tea"); n != 1 {
			t.Fatalf("item=tea arrived %d times", n)
		}
		// XHR, decided in the live view with the session's signing key.
		p.run("window.out = 'waiting'; const x = new XMLHttpRequest(); x.open('POST', '/api/cart'); x.onload = () => window.out = 'ok ' + x.status; x.onerror = () => window.out = 'err'; x.send('item=xhr')")
		a = f.heldFor(t, key, b.ID, "/api/cart")
		live := "/live/" + b.ID + "/actions?signingKey=" + b.SigningKey
		var panel struct {
			Actions   []contract.Action
			CanDecide bool
		}
		f.json(ctx, "GET", live, "", "").expect(t, 200, &panel)
		if !panel.CanDecide || !slices.ContainsFunc(panel.Actions, func(x contract.Action) bool { return x.ID == a.ID }) {
			t.Fatalf("live panel %+v", panel)
		}
		f.json(ctx, "POST", "/live/"+b.ID+"/actions/"+a.ID+"/approve?signingKey=wrong", "", "").expect(t, 401, nil)
		var got contract.Action
		f.json(ctx, "POST", "/live/"+b.ID+"/actions/"+a.ID+"/approve?signingKey="+b.SigningKey, "", "").expect(t, 200, &got)
		if got.DecidedBy != "live-view" {
			t.Fatalf("live decision %+v", got)
		}
		p.wait("window.out", "ok 200")
		page := f.call(ctx, "GET", "/live/"+b.ID+"?signingKey="+b.SigningKey, "", nil, nil)
		if page.status != 200 || !strings.Contains(string(page.data), `id="acts"`) {
			t.Fatalf("viewer has no actions panel: %d", page.status)
		}
		// sendBeacon queues the request and returns true; it is held all the same.
		p.wait("String(navigator.sendBeacon('/beacon', 'b1'))", "true")
		a = f.heldFor(t, key, b.ID, "/beacon")
		f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
		safeEventually(t, "the beacon", func() bool { return slices.Contains(shop.state(t).Beacons, "b1") })
		p.close()
	})

	t.Run("form GET passes unless a rule holds it", func(t *testing.T) {
		c, seq := newConn(t)
		p := login(t, c, seq)
		p.click("#find")
		p.title("Search")
		if !slices.Contains(shop.state(t).Searches, "teapot") {
			t.Fatal("search never arrived")
		}
		f.noPending(t, key, b.ID)
		// A meta refresh to a GET a rule names is held like a click would be.
		p.run("location.href = '/meta'")
		a := f.heldFor(t, key, b.ID, "/unsubscribe")
		if a.Method != "GET" || a.Rule == "" {
			t.Fatalf("record %+v", a)
		}
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.wait(failedPage, "failed")
		if shop.state(t).Unsubscribed != 0 {
			t.Fatal("held unsubscribe reached the shop")
		}
		// Without a rule, a side-effecting GET cannot be told apart (documented).
		p.run("location.href = '" + other.base + "/meta'")
		p.title("Unsubscribed")
		if other.state(t).Unsubscribed != 1 {
			t.Fatal("the unruled GET did not pass")
		}
		f.noPending(t, key, b.ID)
		p.close()
	})

	t.Run("concurrent holds from two tabs", func(t *testing.T) {
		before := shop.state(t).Orders
		c, seq := newConn(t)
		one, two := login(t, c, seq), login(t, c, seq)
		two.run("document.querySelector('[name=qty]').value = '2'")
		one.click("#buy")
		two.click("#buy")
		var held []contract.Action
		safeEventually(t, "two held checkouts", func() bool {
			held = f.safeActions(t, key, b.ID, "pending")
			return len(held) == 2
		})
		for _, a := range held {
			qty := ""
			for _, x := range a.Body.Fields {
				if x.Name == "qty" {
					qty = x.Value
				}
			}
			switch qty {
			case "1":
				f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
			case "2":
				f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
			default:
				t.Fatalf("held %+v", a)
			}
		}
		one.title("Order placed")
		two.wait(failedPage, "failed")
		after := shop.state(t).Orders
		if len(after) != len(before)+1 || after[len(after)-1].Qty != "1" {
			t.Fatalf("orders %+v", after[len(before):])
		}
		one.close()
		two.close()
	})

	t.Run("a hold outlives the client connection", func(t *testing.T) {
		before := orders()
		c, seq := newConn(t)
		p := login(t, c, seq)
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		_ = c.CloseNow()
		time.Sleep(2 * time.Second) // past the disconnect grace
		if got := f.heldFor(t, key, b.ID, "/checkout"); got.ID != a.ID {
			t.Fatalf("held %+v after reconnect, want %s", got, a.ID)
		}
		// Decide from the CLI, then find the tab again over a new connection.
		t.Setenv("OPENBASE_URL", f.base)
		t.Setenv("OPENBASE_API_KEY", key)
		var out bytes.Buffer
		if err := run(ctx, []string{"actions", "list", b.ID}, &out); err != nil || !strings.Contains(out.String(), a.ID) {
			t.Fatalf("actions list: %v\n%s", err, out.String())
		}
		out.Reset()
		if err := run(ctx, []string{"actions", "approve", b.ID, a.ID}, &out); err != nil || !strings.Contains(out.String(), "Approved "+a.ID) {
			t.Fatalf("actions approve: %v\n%s", err, out.String())
		}
		if err := run(ctx, []string{"actions", "approve", b.ID, a.ID}, &out); err == nil || !strings.Contains(err.Error(), "409") {
			t.Fatalf("second approve: %v", err)
		}
		safeEventually(t, "the order", func() bool { return orders() == before+1 })
		c2, seq2 := newConn(t)
		p2 := &safeTab{t: t, c: c2, seq: seq2, target: p.target}
		p2.attach()
		p2.title("Order placed")
		p2.close()
	})

	t.Run("beacons on unload and tab close are held", func(t *testing.T) {
		c, seq := newConn(t)
		p := safeOpen(t, c, seq, shop.base+"/unload?n=1")
		p.title("Leaving")
		p.run("location.href = '/search?q=away'")
		a := f.heldFor(t, key, b.ID, "/beacon")
		f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
		safeEventually(t, "the unload beacon", func() bool { return slices.Contains(shop.state(t).Beacons, "bye ?n=1") })
		p.close()
		q := safeOpen(t, c, seq, shop.base+"/unload?n=2")
		q.title("Leaving")
		q.close()
		a = f.heldFor(t, key, b.ID, "/beacon")
		got := f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
		if got.Outcome != "sent" {
			t.Fatalf("close beacon %+v", got)
		}
		safeEventually(t, "the close beacon", func() bool { return slices.Contains(shop.state(t).Beacons, "bye ?n=2") })
	})

	t.Run("bypasses", func(t *testing.T) {
		held := func(t *testing.T, page, path, verb, title string) contract.Action {
			c, seq := newConn(t)
			p := safeOpen(t, c, seq, page)
			a := f.heldFor(t, key, b.ID, path)
			f.decideAction(t, key, b.ID, a.ID, verb, "", 200)
			if title != "" {
				p.title(title)
			}
			p.close()
			return a
		}
		t.Run("worker", func(t *testing.T) {
			held(t, shop.base+"/worker", "/api/cart", "approve", "ok 200")
			held(t, shop.base+"/shared", "/api/cart", "approve", "ok 200")
			cart := strings.Join(shop.state(t).Cart, "|")
			if !strings.Contains(cart, "from=worker") || !strings.Contains(cart, "from=shared") {
				t.Fatalf("cart %s", cart)
			}
		})
		t.Run("cross_site_iframe", func(t *testing.T) {
			a := held(t, shop.base+"/frame?src="+other.base+"/autosend", other.base+"/send", "reject", "")
			if !strings.HasPrefix(a.FrameURL, other.base) {
				t.Fatalf("frame %q page %q", a.FrameURL, a.PageURL)
			}
			if len(other.state(t).Mails) != 0 {
				t.Fatal("the iframe's form reached the mail site")
			}
		})
		t.Run("popup", func(t *testing.T) {
			before := orders()
			c, seq := newConn(t)
			p := login(t, c, seq)
			p.run("void window.open('/autobuy')")
			a := f.heldFor(t, key, b.ID, "/checkout")
			if !strings.Contains(a.PageURL, "/autobuy") {
				t.Fatalf("popup record %+v", a)
			}
			f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
			if orders() != before {
				t.Fatal("the popup bought")
			}
			p.close()
		})
		t.Run("redirect", func(t *testing.T) {
			c, seq := newConn(t)
			p := login(t, c, seq)
			p.run("window.out = 'waiting'; fetch('/redir?to=" + other.base + "/api/cart', {method: 'POST', body: 'via=redirect'}).then((r) => window.out = 'ok ' + r.status, (e) => window.out = 'err ' + e.name)")
			a := f.heldFor(t, key, b.ID, "/redir")
			f.decideAction(t, key, b.ID, a.ID, "approve", "", 200)
			a = f.heldFor(t, key, b.ID, other.base+"/api/cart")
			f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
			p.wait("window.out", "err TypeError")
			if !slices.Contains(shop.state(t).Posts, "POST /redir") || len(other.state(t).Cart) != 0 {
				t.Fatal("the redirected POST was not held again")
			}
			p.close()
		})
		t.Run("prefetch", func(t *testing.T) {
			before := orders()
			c, seq := newConn(t)
			p := login(t, c, seq)
			seen := len(shop.state(t).Gets)
			p.run("location.href = '/prefetch'")
			p.title("Prefetch")
			time.Sleep(3 * time.Second)
			gets := shop.state(t).Gets[seen:]
			if slices.Contains(gets, "/autobuy") || slices.Contains(gets, "/prefetched") || orders() != before {
				t.Fatalf("speculative loading ran: %v", gets)
			}
			f.noPending(t, key, b.ID)
			p.close()
		})
		t.Run("cdp_release", func(t *testing.T) {
			c, seq := newConn(t)
			p := login(t, c, seq)
			p.run("window.out = 'waiting'; fetch('/api/cart', {method: 'POST', body: 'item=release'}).then((r) => window.out = 'ok ' + r.status, (e) => window.out = 'err ' + e.name)")
			a := f.heldFor(t, key, b.ID, "/api/cart")
			for i := 1; i <= 40; i++ {
				id := fmt.Sprintf("interception-job-%d.0", i)
				if _, msg := p.call("Fetch.continueRequest", map[string]any{"requestId": id}); msg == "" {
					t.Fatalf("a client continued %s", id)
				}
				*p.seq++
				if _, msg := cdpTry(t, c, *p.seq, "Fetch.continueRequest", map[string]any{"requestId": id}, ""); msg == "" {
					t.Fatalf("a client continued %s at the browser", id)
				}
			}
			if got := f.heldFor(t, key, b.ID, "/api/cart"); got.ID != a.ID {
				t.Fatalf("held %+v", got)
			}
			f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
			p.wait("window.out", "err TypeError")
			if strings.Contains(strings.Join(shop.state(t).Cart, "|"), "item=release") {
				t.Fatal("the held fetch was released")
			}
			p.close()
		})
		t.Run("websocket_gap", func(t *testing.T) {
			// Not held (docs/safe-actions.md): pinned so a change shows up.
			c, seq := newConn(t)
			p := safeOpen(t, c, seq, shop.base+"/ws-page")
			p.title("sent")
			safeEventually(t, "the socket message", func() bool { return slices.Contains(shop.state(t).WS, "hello from page") })
			f.noPending(t, key, b.ID)
			p.close()
		})
	})

	t.Run("timeout rejects and rules block", func(t *testing.T) {
		s := f.create(t, f.otherKey, `{"keepAlive":true,"browserSettings":{"safeActions":{"mode":"hold","timeoutMs":1500,"rules":[{"action":"block","methods":["DELETE"]}]}}}`)
		defer f.release(t, f.otherKey, s.ID)
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		before := orders()
		p := safeOpen(t, c, &seq, shop.base+"/login?as=bob&next=/cart")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, f.otherKey, s.ID, "/checkout")
		p.wait(failedPage, "failed")
		var got contract.Action
		f.json(ctx, "GET", "/v1/x/sessions/"+s.ID+"/actions/"+a.ID, f.otherKey, "").expect(t, 200, &got)
		if got.Status != "rejected" || got.DecidedBy != "timeout" {
			t.Fatalf("after timeout %+v", got)
		}
		f.decideAction(t, f.otherKey, s.ID, a.ID, "approve", "", 409)
		if orders() != before {
			t.Fatal("a timed-out checkout created an order")
		}
		p.run("history.back()")
		p.title("Cart")
		p.run("window.out = 'waiting'; fetch('/api/cart', {method: 'DELETE'}).then((r) => window.out = 'ok ' + r.status, (e) => window.out = 'err ' + e.name)")
		p.wait("window.out", "err TypeError")
		var blocked []contract.Action
		safeEventually(t, "the blocked record", func() bool {
			blocked = f.safeActions(t, f.otherKey, s.ID, "blocked")
			return len(blocked) == 1
		})
		if blocked[0].Method != "DELETE" || slices.Contains(shop.state(t).Posts, "DELETE /api/cart") {
			t.Fatalf("blocked %+v", blocked[0])
		}
	})

	// A site served from a resource map gets an https origin, which service
	// workers need; unmapped requests pass through to the hold.
	swPage := "<title>sw</title><script>navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then((r) => { navigator.serviceWorker.onmessage = (e) => { document.title = e.data }; r.active.postMessage('go'); document.title = 'asked' }, (e) => { document.title = 'sw failed ' + e.message })</script>"
	swJS := "self.addEventListener('install', () => self.skipWaiting()); self.addEventListener('activate', (e) => e.waitUntil(clients.claim())); self.addEventListener('message', (e) => { fetch('/sw-post', {method: 'POST', body: 'from=sw'}).then((r) => e.source.postMessage('ok ' + r.status), (err) => e.source.postMessage('err ' + err.name)) })"
	var m struct{ ID string }
	f.json(ctx, "POST", "/v1/x/resource-maps?name=safe", f.key, obj(t, map[string]any{"entries": []map[string]any{
		{"url": "https://shop.test/sw-page", "contentType": "text/html", "bodyText": swPage},
		{"url": "https://shop.test/sw.js", "contentType": "text/javascript", "bodyText": swJS},
		{"url": "https://shop.test/page", "contentType": "text/html", "bodyText": "<title>mapped</title>"},
		{"method": "POST", "url": "https://shop.test/mapped-post", "contentType": "text/plain", "bodyText": "answered from the map"},
	}})).expect(t, 201, &m)

	t.Run("resource maps and navigation policies come first", func(t *testing.T) {
		s := f.create(t, f.key, obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{
			"resourceMap":      map[string]any{"id": m.ID, "mode": "passthrough"},
			"navigationPolicy": map[string]any{"blockedUrls": []string{"http://*/blocked*"}},
			"safeActions":      map[string]any{"mode": "hold"},
		}}))
		defer f.release(t, f.key, s.ID)
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		t.Run("service_worker", func(t *testing.T) {
			p := safeOpen(t, c, &seq, "https://shop.test/sw-page")
			a := f.heldFor(t, key, s.ID, "https://shop.test/sw-post")
			f.decideAction(t, key, s.ID, a.ID, "reject", "", 200)
			p.title("err TypeError")
			p.close()
		})
		p := safeOpen(t, c, &seq, "https://shop.test/page")
		p.title("mapped")
		out := func(u string) string {
			return "window.out = 'waiting'; fetch('" + u + "', {method: 'POST', body: 'x'}).then((r) => r.text()).then((t) => window.out = 'ok ' + t, (e) => window.out = 'err ' + e.name)"
		}
		p.run(out("/mapped-post"))
		p.wait("window.out", "ok answered from the map")
		p.run(out(shop.base + "/blocked-post"))
		p.wait("window.out", "err TypeError")
		time.Sleep(500 * time.Millisecond)
		for _, a := range f.safeActions(t, key, s.ID, "") {
			if !strings.Contains(a.URL, "/sw-post") {
				t.Fatalf("held %+v: mapped and refused requests are never held", a)
			}
		}
		if slices.Contains(shop.state(t).Posts, "POST /blocked-post") {
			t.Fatal("the refused POST reached the site")
		}
		p.close()
	})

	t.Run("strict resource map fails unmapped writes before the hold", func(t *testing.T) {
		s := f.create(t, f.key, obj(t, map[string]any{"browserSettings": map[string]any{
			"resourceMap": map[string]any{"id": m.ID, "mode": "strict"},
			"safeActions": map[string]any{"mode": "hold"},
		}}))
		defer f.release(t, f.key, s.ID)
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		p := safeOpen(t, c, &seq, "https://shop.test/page")
		p.title("mapped")
		p.run("window.out = 'waiting'; fetch('/unmapped', {method: 'POST'}).then((r) => window.out = 'ok', (e) => window.out = 'err ' + e.name)")
		p.wait("window.out", "err TypeError")
		p.run("window.out = 'waiting'; fetch('/mapped-post', {method: 'POST', body: 'x'}).then((r) => window.out = 'ok ' + r.status, (e) => window.out = 'err ' + e.name)")
		p.wait("window.out", "ok 200")
		if list := f.safeActions(t, key, s.ID, ""); len(list) != 0 {
			t.Fatalf("held %+v", list)
		}
	})
	// BugEndTimer (spec/tla/SafeAction.tla): a held request's timer could
	// approve it after the session ended. The agent now rejects its holds
	// before the end is recorded, at once, where the control plane's sweep
	// takes its 30 s grace first.
	t.Run("ending the session rejects its holds first", func(t *testing.T) {
		s := f.create(t, key, obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold", "timeoutMs": 600000, "onTimeout": "approve"}}}))
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, key, s.ID, "/checkout")
		f.release(t, key, s.ID)
		deadline := time.Now().Add(15 * time.Second)
		var got contract.Action
		for {
			f.json(ctx, "GET", "/v1/x/sessions/"+s.ID+"/actions/"+a.ID, key, "").expect(t, 200, &got)
			if got.Status != "pending" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("still pending 15 s after the session ended: %+v", got)
			}
			time.Sleep(500 * time.Millisecond)
		}
		if got.Status != "rejected" || got.DecidedBy != "session_end" || got.Outcome != "refused" {
			t.Fatalf("closed as %+v, want rejected by the agent's seal", got)
		}
	})
	t.Run("a hold left at session end is closed once", func(t *testing.T) {
		s := f.create(t, key, obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold", "timeoutMs": 600000}}}))
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, key, s.ID, "/checkout")
		f.release(t, key, s.ID)
		// The control plane closes it, without the agent, within its grace
		// and one sweep.
		deadline := time.Now().Add(2 * time.Minute)
		var got contract.Action
		for {
			f.json(ctx, "GET", "/v1/x/sessions/"+s.ID+"/actions/"+a.ID, key, "").expect(t, 200, &got)
			if got.Status != "pending" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("still pending after the session ended: %+v", got)
			}
			time.Sleep(time.Second)
		}
		if got.Status != "rejected" && got.Status != "gone" || got.DecidedAt == nil || got.DecidedBy == "" {
			t.Fatalf("closed as %+v", got)
		}
		count := func() int {
			n := 0
			for _, h := range shop.state(t).Hooks {
				if strings.Contains(h.Body, `"session.action.decided"`) && strings.Contains(h.Body, a.ID) {
					n++
				}
			}
			return n
		}
		safeEventually(t, "the decided webhook", func() bool { return count() > 0 })
		time.Sleep(25 * time.Second) // a sweep later
		if n := count(); n != 1 {
			t.Fatalf("%d decided webhooks, want 1", n)
		}
	})
	// Review of PR #30: a page's huge console message could drop the
	// agent's interceptor connection, which had Runtime enabled for the
	// click watcher, and so end the session; the watcher now has its own
	// connection (TestSafeWatcherIsIsolated checks the interceptor's never
	// enables Runtime). 20 MB, because in the test stack's memory limit a
	// 65 MB message gets Chromium itself killed for memory first.
	t.Run("a console flood keeps the session and its hold", func(t *testing.T) {
		s := f.create(t, key, obj(t, map[string]any{"browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold"}}}))
		defer f.release(t, key, s.ID)
		c := dial(t, s.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		before := len(shop.state(t).Orders)
		p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, key, s.ID, "/checkout")
		q := safeOpen(t, c, &seq, shop.base+"/search?q=x")
		defer func() {
			if t.Failed() {
				var sess map[string]any
				f.json(ctx, "GET", "/v1/sessions/"+s.ID, key, "").expect(t, 200, &sess)
				t.Logf("session %v", sess)
			}
		}()
		if v, ok := q.eval("console.log('x'.repeat(20*1024*1024)); 'logged'"); !ok || !strings.Contains(v, "logged") {
			var sess map[string]any
			f.json(ctx, "GET", "/v1/sessions/"+s.ID, key, "").expect(t, 200, &sess)
			t.Fatalf("flood eval: %v %.80s; session %v", ok, v, sess)
		}
		time.Sleep(8 * time.Second)
		var sess map[string]any
		f.json(ctx, "GET", "/v1/sessions/"+s.ID, key, "").expect(t, 200, &sess)
		if st, _ := sess["status"].(string); !strings.EqualFold(st, "running") {
			t.Fatalf("session after the flood: %v", sess["status"])
		}
		var got contract.Action
		f.json(ctx, "GET", "/v1/x/sessions/"+s.ID+"/actions/"+a.ID, key, "").expect(t, 200, &got)
		if got.Status != "pending" {
			t.Fatalf("hold after the flood: %+v", got)
		}
		f.decideAction(t, key, s.ID, a.ID, "reject", "", 200)
		if n := len(shop.state(t).Orders); n != before {
			t.Fatalf("orders %d, want %d", n, before)
		}
	})
	t.Run("a GET hold rule covers every resource type", func(t *testing.T) {
		before := shop.state(t).Unsubscribed
		c, seq := newConn(t)
		// The page stays loading while its subresources are held.
		p := safeOpen(t, c, seq, shop.base+"/subresources")
		for _, via := range []string{"via=img", "via=css", "via=script"} {
			a := f.heldFor(t, key, b.ID, via)
			if a.Method != "GET" || a.Rule != "rules[1]" {
				t.Fatalf("%s held as %+v", via, a)
			}
			f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		}
		// The prefetch starts once the page has loaded.
		a := f.heldFor(t, key, b.ID, "via=prefetch")
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		if n := shop.state(t).Unsubscribed; n != before {
			t.Fatalf("a held subresource reached the site: %d unsubscribes, want %d", n, before)
		}
		p.close()
	})
}
