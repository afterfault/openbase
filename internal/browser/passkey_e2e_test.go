// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestPasskeyRelayEndToEnd registers and signs in with a passkey through
// the relay, between two real browsers: A, the session's browser with the
// relay extension, showing a relying party (SimpleWebAuthn); and B, the
// person's browser with a software authenticator, running the embed's
// answerPasskey on the page that embeds the live view. It also checks that
// a request is refused while the agent holds control, and that a person can
// decline one. testdata/passkey-e2e/run.sh starts everything and runs it.
//
//	PASSKEY_E2E_A, PASSKEY_E2E_B  the browsers' CDP endpoints (http://host:port)
//	PASSKEY_E2E_RP                the relying party, e.g. https://rp.test
//	PASSKEY_E2E_APP               the embedding page, e.g. https://app.test
//	PASSKEY_E2E_ROUTE             the route B is expected to take: override or related-origins
func TestPasskeyRelayEndToEnd(t *testing.T) {
	aURL, bURL := os.Getenv("PASSKEY_E2E_A"), os.Getenv("PASSKEY_E2E_B")
	rp, app, route := os.Getenv("PASSKEY_E2E_RP"), os.Getenv("PASSKEY_E2E_APP"), os.Getenv("PASSKEY_E2E_ROUTE")
	if aURL == "" || bURL == "" {
		t.Skip("set PASSKEY_E2E_A and PASSKEY_E2E_B (see testdata/passkey-e2e/run.sh)")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	var mu sync.Mutex
	var activity []Activity
	seen := func(typ string, match func(map[string]any) bool) map[string]any {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			mu.Lock()
			for _, a := range activity {
				if a.Type == typ && match(a.Data) {
					mu.Unlock()
					return a.Data
				}
			}
			mu.Unlock()
		}
		t.Fatalf("no %s event", typ)
		return nil
	}
	var human atomic.Bool
	a, err := connect(ctx, "s1", wsEndpoint(t, aURL), "", nil, func(x Activity) {
		mu.Lock()
		activity = append(activity, x)
		mu.Unlock()
	}, func(b *Browser) {
		b.gate = func(context.Context, string) (bool, error) { return human.Load(), nil }
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.waitRelay(ctx); err != nil {
		t.Fatal("relay:", err)
	}
	var version struct{ Product string }
	_ = a.c.call(ctx, "", "Browser.getVersion", nil, &version)
	t.Logf("session's browser %s", version.Product)
	rpTab, err := a.NewTab(ctx, rp+"/")
	if err != nil {
		t.Fatal(err)
	}
	focus(ctx, t, a, rpTab)

	b, err := connect(ctx, "person", wsEndpoint(t, bURL), "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	_ = b.c.call(ctx, "", "Browser.getVersion", nil, &version)
	t.Logf("person's browser %s", version.Product)
	appTab, err := b.NewTab(ctx, app+"/")
	if err != nil {
		t.Fatal(err)
	}
	focus(ctx, t, b, appTab)
	pt := tabOf(t, b, appTab)
	if err := b.call(ctx, pt, "WebAuthn.enable", map[string]any{"enableUI": false}, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.call(ctx, pt, "WebAuthn.addVirtualAuthenticator", map[string]any{"options": map[string]any{
		"protocol": "ctap2", "transport": "internal", "hasResidentKey": true, "hasUserVerification": true,
		"isUserVerified": true, "automaticPresenceSimulation": true}}, nil); err != nil {
		t.Fatal(err)
	}

	requests := 0
	// ceremony runs fn on the relying party's page, answers the request it
	// makes with answer, and returns what the page got.
	ceremony := func(fn string, answer func(id int64)) map[string]any {
		t.Helper()
		got := make(chan json.RawMessage, 1)
		go func() {
			v, err := a.Evaluate(ctx, rpTab, fn)
			if err != nil {
				v, _ = json.Marshal(map[string]string{"evalError": err.Error()})
			}
			got <- v
		}()
		if answer != nil {
			var req map[string]any
			for end := time.Now().Add(20 * time.Second); req == nil; time.Sleep(50 * time.Millisecond) {
				if list := activityOf(&mu, &activity, EventPasskeyRequested); len(list) > requests {
					req = list[requests]
					requests++
				} else if time.Now().After(end) {
					t.Fatal("no passkey.requested event")
				}
			}
			if req["rpId"] != "rp.test" || req["origin"] != rp || req["tab"] != rpTab {
				t.Fatalf("passkey.requested %v", req)
			}
			id, _ := json.Number(req["requestId"].(string)).Int64()
			answer(id)
		}
		var out map[string]any
		select {
		case v := <-got:
			_ = json.Unmarshal(v, &out)
		case <-ctx.Done():
			t.Fatal("the page did not finish")
		}
		return out
	}
	person := func(id int64) {
		r, err := a.Passkey(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(r)
		// The related-origins route is opt-in (docs/passkeys.md).
		appOrigin := "false"
		if route == "related-origins" {
			appOrigin = "true"
		}
		v, err := b.Evaluate(ctx, appTab, "OBPasskey.answerPasskey("+string(raw)+", undefined, undefined, {appOrigin: "+appOrigin+"}).then((r) => ({ response: JSON.stringify(r.response), route: r.route }), (e) => ({ error: e.message }))")
		if err != nil {
			t.Fatal(err)
		}
		var res struct{ Response, Route, Error string }
		_ = json.Unmarshal(v, &res)
		if res.Error != "" {
			t.Fatal("person's browser:", res.Error)
		}
		if route != "" && res.Route != route {
			t.Fatalf("route %s, want %s", res.Route, route)
		}
		t.Logf("request %d answered by the person's browser, route %s", id, res.Route)
		// An answer to a request that is not waiting is refused.
		if err := a.AnswerPasskey(ctx, id+1, []byte(res.Response)); !errors.Is(err, ErrPasskeyGone) {
			t.Fatalf("answer to an unknown request: %v", err)
		}
		if err := a.AnswerPasskey(ctx, id, []byte(res.Response), app); err != nil {
			t.Fatal("answer:", err)
		}
	}

	// The agent alone: refused at once, with no request for anyone.
	human.Store(false)
	start := time.Now()
	out := ceremony("register('agent')", nil)
	if !strings.Contains(asString(out["pageError"]), "NotAllowedError") || time.Since(start) > 3*time.Second {
		t.Fatalf("agent alone: %v after %v", out, time.Since(start))
	}
	seen(EventPasskeyEnded, func(d map[string]any) bool { return d["outcome"] == "refused" })
	if len(activityOf(&mu, &activity, EventPasskeyRequested)) != 0 {
		t.Fatal("a request was offered while the agent held control")
	}
	t.Logf("agent alone: %v in %v", out["pageError"], time.Since(start).Round(time.Millisecond))

	human.Store(true)
	reg := ceremony("register('alice')", person)
	if reg["verified"] != true {
		t.Fatalf("register: %v", reg)
	}
	seen(EventPasskeyEnded, func(d map[string]any) bool { return d["outcome"] == "completed" && d["kind"] == "create" })
	t.Logf("register('alice') -> %v", reg)
	login := ceremony("login()", person)
	if login["verified"] != true {
		t.Fatalf("login: %v", login)
	}
	t.Logf("login() -> %v", login)
	declined := ceremony("login()", func(id int64) {
		if err := a.DeclinePasskey(ctx, id); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(asString(declined["pageError"]), "NotAllowedError") {
		t.Fatalf("declined: %v", declined)
	}
	seen(EventPasskeyEnded, func(d map[string]any) bool { return d["outcome"] == "declined" })
	t.Logf("declined login -> %v", declined["pageError"])
	// Control goes back to the agent: what waits is refused.
	gaveBack := ceremony("login()", func(int64) {
		human.Store(false)
		if err := a.RefusePasskeys(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(asString(gaveBack["pageError"]), "a person controls") {
		t.Fatalf("after give-back: %v", gaveBack)
	}
	t.Logf("login waiting at give-back -> %v", gaveBack["pageError"])
	if list, err := a.Passkeys(ctx); err != nil || len(list) != 0 {
		t.Fatalf("left waiting: %v %v", list, err)
	}
	mu.Lock()
	for _, x := range activity {
		if strings.HasPrefix(x.Type, "passkey.") {
			if _, ok := x.Data["options"]; ok {
				t.Errorf("%s carries the options", x.Type)
			}
			t.Logf("%s %v", x.Type, x.Data)
		}
	}
	mu.Unlock()
}

func wsEndpoint(t *testing.T, base string) string {
	t.Helper()
	res, err := http.Get(base + "/json/version")
	for i := 0; err != nil && i < 60; i++ {
		time.Sleep(250 * time.Millisecond)
		res, err = http.Get(base + "/json/version")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // teardown
	raw, _ := io.ReadAll(res.Body)
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v.WebSocketDebuggerURL
}

func tabOf(t *testing.T, b *Browser, id string) *Tab {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, x := range b.tabs {
		if x.ID == id {
			return x
		}
	}
	t.Fatal("no tab", id)
	return nil
}

// focus makes a tab's page the focused one: WebAuthn needs a focused page.
func focus(ctx context.Context, t *testing.T, b *Browser, id string) {
	t.Helper()
	x := tabOf(t, b, id)
	_ = b.call(ctx, x, "Page.bringToFront", nil, nil)
	if err := b.call(ctx, x, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, nil); err != nil {
		t.Fatal(err)
	}
}

func activityOf(mu *sync.Mutex, list *[]Activity, typ string) []map[string]any {
	mu.Lock()
	defer mu.Unlock()
	var out []map[string]any
	for _, a := range *list {
		if a.Type == typ {
			out = append(out, a.Data)
		}
	}
	return out
}

func asString(v any) string { s, _ := v.(string); return s }
