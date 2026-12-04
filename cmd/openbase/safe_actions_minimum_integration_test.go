// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
)

// TestSafeActionsMinimum drives a project's minimum hold policy against real
// browsers: only the admin key sets it, the server's
// OPENBASE_SAFE_ACTIONS_MINIMUM covers projects without one, and a session
// (whose creator, the agent, usually holds the project key) can tighten it
// but not loosen it: no policy, mode off, allow rules, mcpApprove and
// onTimeout approve all fail to get a POST past it.
func TestSafeActionsMinimum(t *testing.T) {
	admin := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	t.Setenv("OPENBASE_ADMIN_KEY", admin)
	// The server minimum holds nothing itself but refuses self-approval.
	t.Setenv("OPENBASE_SAFE_ACTIONS_MINIMUM", `{"mode":"off"}`)
	f, shop, _ := safeStack(t)
	ctx := t.Context()
	route := "/v1/x/admin/projects/" + f.otherProject + "/safe-actions"
	asAdmin := func(method, path, body string) result {
		return f.call(ctx, method, path, "", strings.NewReader(body), map[string]string{"Authorization": "Bearer " + admin, "Content-Type": "application/json"})
	}
	type minimum struct {
		ProjectID string
		Source    string
		Minimum   *struct {
			Mode                                   string
			AllowMcpApprove, AllowOnTimeoutApprove bool
		}
	}
	read := func(t *testing.T) minimum {
		t.Helper()
		var m minimum
		asAdmin("GET", route, "").expect(t, 200, &m)
		return m
	}
	refused := func(t *testing.T, key, settings string, code int, want string) {
		t.Helper()
		r := f.json(ctx, "POST", "/v1/sessions", key, `{"browserSettings":`+settings+`}`)
		r.expect(t, code, nil)
		if !strings.Contains(string(r.data), want) {
			t.Fatalf("%s: %s, want %q", settings, r.data, want)
		}
	}
	// sent reports whether the page's POST reached the shop; a held one is
	// rejected through the API and its rule returned.
	sent := func(t *testing.T, key, settings string) (bool, string) {
		t.Helper()
		b := f.create(t, key, `{"keepAlive":true,"browserSettings":`+settings+`}`)
		defer f.release(t, key, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		seq := 0
		p := safeOpen(t, c, &seq, shop.base+"/cart")
		p.title("Cart")
		marker := "m=" + uuid.NewString()[:8]
		p.run("window.out = 'waiting'; fetch('/api/cart', {method: 'POST', body: '" + marker + "'}).then((r) => window.out = 'ok ' + r.status, () => window.out = 'failed')")
		for range 100 {
			if v, _ := p.eval("window.out"); v == "ok 200" {
				return true, ""
			}
			// A session that holds nothing answers 404 here.
			var list contract.ActionList
			if r := f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions?status=pending", key, ""); r.status != 404 {
				r.expect(t, 200, &list)
			}
			if len(list.Actions) > 0 {
				a := f.heldFor(t, key, b.ID, "/api/cart")
				f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
				p.wait("window.out", "failed")
				return false, a.Rule
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("the POST was neither sent nor held")
		return false, ""
	}

	t.Run("the project key can neither read nor change the minimum", func(t *testing.T) {
		for _, key := range []string{f.otherKey, f.key} {
			for _, method := range []string{"GET", "PUT", "DELETE"} {
				f.json(ctx, method, route, key, `{"mode":"off","allowMcpApprove":true,"allowOnTimeoutApprove":true}`).expect(t, 401, nil)
			}
		}
		if m := read(t); m.Source != "server" || m.Minimum == nil || m.Minimum.Mode != "off" || m.Minimum.AllowMcpApprove {
			t.Fatalf("minimum after the project key's attempts: %+v", m)
		}
		// And the server minimum still refuses self-approval.
		refused(t, f.otherKey, `{"safeActions":{"mode":"hold","mcpApprove":true}}`, 403, "mcpApprove is not allowed")
	})

	t.Run("admin input is checked", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"mode":"hold","mcpApprove":true}`:                            "accepts mode, rules",
			`{"allowMcpApprove":true}`:                                     "minimum.mode",
			`{"mode":"off","rules":[{"action":"hold","methods":["GET"]}]}`: "minimum.rules need mode hold or block",
			`{"mode":"hold","rules":[{"action":"allow","url":"x"}]}`:       "minimum.rules[0].url",
		} {
			r := asAdmin("PUT", route, body)
			r.expect(t, 400, nil)
			if !strings.Contains(string(r.data), want) {
				t.Errorf("%s: %s, want %q", body, r.data, want)
			}
		}
		asAdmin("PUT", "/v1/x/admin/projects/"+uuid.NewString()+"/safe-actions", `{"mode":"hold"}`).expect(t, 404, nil)
		asAdmin("GET", "/v1/x/admin/projects/nope/safe-actions", "").expect(t, 404, nil)
	})

	t.Run("an operator can loosen a project, and only that project", func(t *testing.T) {
		var m minimum
		asAdmin("PUT", route, `{"mode":"off","allowMcpApprove":true,"allowOnTimeoutApprove":true}`).expect(t, 200, &m)
		if m.Source != "project" || m.ProjectID != f.otherProject || !m.Minimum.AllowMcpApprove {
			t.Fatalf("put: %+v", m)
		}
		// Every loosening setting at once: the POST goes straight out.
		if ok, _ := sent(t, f.otherKey, `{"safeActions":{"mode":"hold","mcpApprove":true,"onTimeout":"approve","rules":[{"action":"allow","url":"*://*/*"}]}}`); !ok {
			t.Fatal("the session's own allow rule did not apply with a minimum in mode off")
		}
		refused(t, f.key, `{"safeActions":{"mode":"hold","mcpApprove":true}}`, 403, "mcpApprove is not allowed")
		refused(t, f.key, `{"safeActions":{"mode":"hold","onTimeout":"approve"}}`, 403, "onTimeout approve is not allowed")
	})

	t.Run("a session cannot loosen a holding minimum", func(t *testing.T) {
		asAdmin("PUT", route, `{"mode":"hold"}`).expect(t, 200, nil)
		refused(t, f.otherKey, `{"safeActions":{"mode":"hold","mcpApprove":true}}`, 403, "mcpApprove is not allowed")
		refused(t, f.otherKey, `{"safeActions":{"mode":"hold","onTimeout":"approve"}}`, 403, "onTimeout approve is not allowed")
		refused(t, f.otherKey, `{"safeActions":{"mode":"hold","minimum":{"mode":"off","allowMcpApprove":true}}}`, 400, "safeActions.minimum")
		for settings, rule := range map[string]string{
			`{}`:                             "",
			`{"safeActions":{"mode":"off"}}`: "",
			`{"safeActions":{"mode":"hold","rules":[{"action":"allow","url":"*://*/*"},{"action":"allow","methods":["POST"]}]}}`: "minimum",
		} {
			ok, got := sent(t, f.otherKey, settings)
			if ok || got != rule {
				t.Errorf("%s: sent %v, rule %q (want held by rule %q)", settings, ok, got, rule)
			}
		}
	})

	t.Run("mcpApprove needs the project's leave", func(t *testing.T) {
		asAdmin("PUT", route, `{"mode":"hold","allowMcpApprove":true}`).expect(t, 200, nil)
		b := f.create(t, f.otherKey, `{"browserSettings":{"safeActions":{"mode":"hold","mcpApprove":true}}}`)
		f.release(t, f.otherKey, b.ID)
		refused(t, f.otherKey, `{"safeActions":{"mode":"hold","onTimeout":"approve"}}`, 403, "onTimeout approve is not allowed")
	})

	t.Run("removing it falls back to the server minimum", func(t *testing.T) {
		asAdmin("DELETE", route, "").expect(t, 204, nil)
		if m := read(t); m.Source != "server" || m.Minimum == nil || m.Minimum.Mode != "off" {
			t.Fatalf("after delete: %+v", m)
		}
		if ok, _ := sent(t, f.otherKey, `{}`); !ok {
			t.Fatal("a session with no policy held a POST under a minimum in mode off")
		}
	})
}
