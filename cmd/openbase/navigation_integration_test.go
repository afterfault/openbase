//go:build integration

package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/afterfault/openbase/internal/contract"
)

// cdpTry sends one command and returns its result or its CDP error message.
func cdpTry(t *testing.T, c *websocket.Conn, id int, method string, params any, session string) (json.RawMessage, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		cmd["sessionId"] = session
	}
	if err := wsjson.Write(ctx, c, cmd); err != nil {
		t.Fatalf("write %s: %v", method, err)
	}
	for {
		var r struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		if err := wsjson.Read(ctx, c, &r); err != nil {
			t.Fatalf("read %s: %v", method, err)
		}
		if r.ID != id {
			continue
		}
		if r.Error != nil {
			return nil, r.Error.Message
		}
		return r.Result, ""
	}
}

func TestNavigationPolicies(t *testing.T) {
	f := newStack(t)
	ctx := t.Context()
	t.Run("project policy CRUD", func(t *testing.T) {
		f.json(ctx, "GET", "/v1/x/navigation-policy", f.key, "").expect(t, 404, nil)
		f.json(ctx, "DELETE", "/v1/x/navigation-policy", f.key, "").expect(t, 404, nil)
		f.json(ctx, "PUT", "/v1/x/navigation-policy", "", `{}`).expect(t, 401, nil)
		for body, want := range map[string]string{
			`{"blockedDomain":["a.test"]}`:     "unknown field",
			`{"blockedDomains":"a.test"}`:      "wrong type",
			`{"blockedDomains":["a b"]}`:       "blockedDomains",
			`{"blockedUrls":["a.test/x"]}`:     "scheme",
			`{"downloads":"sometimes"}`:        "downloads",
			`[]`:                               "JSON object",
			`{"blockedDomains":["a.test"]} {}`: "single",
		} {
			r := f.json(ctx, "PUT", "/v1/x/navigation-policy", f.key, body)
			r.expect(t, 400, nil)
			if !strings.Contains(string(r.data), want) {
				t.Errorf("%s: %s, want %q", body, r.data, want)
			}
		}
		var put struct {
			contract.NavigationRules
			CreatedAt, UpdatedAt time.Time
		}
		f.json(ctx, "PUT", "/v1/x/navigation-policy", f.key, `{"blockedDomains":["BLOCKED.invalid.","blocked.invalid"],"blockedUrls":["http://*/blocked*"]}`).expect(t, 200, &put)
		if len(put.BlockedDomains) != 1 || put.BlockedDomains[0] != "blocked.invalid" || put.CreatedAt.IsZero() {
			t.Fatalf("stored %+v", put)
		}
		var got contract.NavigationRules
		f.json(ctx, "GET", "/v1/x/navigation-policy", f.key, "").expect(t, 200, &got)
		if got.BlockedURLs[0] != "http://*/blocked*" {
			t.Fatalf("read back %+v", got)
		}
		// Projects do not see each other's policy.
		f.json(ctx, "GET", "/v1/x/navigation-policy", f.otherKey, "").expect(t, 404, nil)
	})
	t.Run("session override is validated", func(t *testing.T) {
		r := f.json(ctx, "POST", "/v1/sessions", f.key, `{"browserSettings":{"navigationPolicy":{"allowedDomains":["*"]}}}`)
		r.expect(t, 400, nil)
		if !strings.Contains(string(r.data), "browserSettings.navigationPolicy") {
			t.Fatalf("message %s", r.data)
		}
		f.json(ctx, "POST", "/v1/sessions", f.key, `{"browserSettings":{"navigationPolicy":{"downloads":1}}}`).expect(t, 400, nil)
	})
	t.Run("enforced in the browser and reported", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"navigationPolicy":{"downloads":"block","blockedUrls":["http://*/also-blocked"]}}}`)
		defer f.release(t, f.key, b.ID)
		defer func() {
			if t.Failed() {
				out, _ := exec.Command("docker", "logs", "--tail", "60", "openbase-session-"+b.ID).CombinedOutput()
				t.Logf("agent log:\n%s", out)
			}
		}()
		c := dial(t, b.ConnectURL)
		raw, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var target struct{ TargetID string }
		_ = json.Unmarshal(raw, &target)
		raw, msg = cdpTry(t, c, 2, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var attach struct{ SessionID string }
		_ = json.Unmarshal(raw, &attach)
		for i, nav := range []struct{ url, want string }{
			{"https://blocked.invalid/", "ERR_"},                       // project domain rule, at the proxy (CONNECT refused)
			{"http://x.invalid/blocked/page", "ERR_BLOCKED_BY_CLIENT"}, // project URL rule, in the browser
			{"http://x.invalid/also-blocked", "ERR_BLOCKED_BY_CLIENT"}, // session URL rule
			{"https://169.254.169.254/latest/meta-data/", "ERR_"},      // private network, at the proxy
			{"file:///etc/passwd", "ERR_BLOCKED_BY_ADMINISTRATOR"},     // image policy
		} {
			raw, msg := cdpTry(t, c, 10+i, "Page.navigate", map[string]any{"url": nav.url}, attach.SessionID)
			var res struct{ ErrorText string }
			_ = json.Unmarshal(raw, &res)
			if msg != "" || !strings.Contains(res.ErrorText, nav.want) {
				t.Errorf("%s: error %q (%s), want %s", nav.url, res.ErrorText, msg, nav.want)
			}
		}
		// chrome: pages are refused by the gateway, in every session.
		for i, u := range []string{"chrome://version", "chrome://settings", "CHROME://net-internals"} {
			if _, msg := cdpTry(t, c, 40+i, "Page.navigate", map[string]any{"url": u}, attach.SessionID); !strings.Contains(msg, "chrome: pages") {
				t.Errorf("%s: %q, want it refused", u, msg)
			}
		}
		// Pages no rule covers still load.
		for i, u := range []string{"about:blank", "http://x.invalid/fine"} {
			raw, msg := cdpTry(t, c, 20+i, "Page.navigate", map[string]any{"url": u}, attach.SessionID)
			var res struct{ ErrorText string }
			_ = json.Unmarshal(raw, &res)
			if msg != "" || strings.Contains(res.ErrorText, "BLOCKED") {
				t.Errorf("%s: error %q (%s), want it allowed", u, res.ErrorText, msg)
			}
		}
		// Commands that would get around the policy are refused by the gateway.
		if _, msg := cdpTry(t, c, 30, "Target.exposeDevToolsProtocol", map[string]any{"targetId": target.TargetID}, ""); !strings.Contains(msg, "navigation policy") {
			t.Errorf("exposeDevToolsProtocol: %q", msg)
		}
		if _, msg := cdpTry(t, c, 31, "Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": "/tmp"}, ""); msg != "" {
			t.Errorf("rewritten download behavior failed: %s", msg)
		}
		var list struct {
			Violations []contract.NavigationViolation
			Dropped    int64
		}
		deadline := time.Now().Add(20 * time.Second)
		kinds := map[string]bool{}
		for time.Now().Before(deadline) && len(kinds) < 3 {
			f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/navigation-violations", f.key, "").expect(t, 200, &list)
			kinds = map[string]bool{}
			for _, v := range list.Violations {
				kinds[v.Kind+"/"+v.Source] = true
			}
			time.Sleep(500 * time.Millisecond)
		}
		for _, k := range []string{"domain/proxy", "url/browser", "private_network/proxy"} {
			if !kinds[k] {
				t.Errorf("no %s violation in %+v", k, list.Violations)
			}
		}
		for _, v := range list.Violations {
			if strings.Contains(v.Target, "?") {
				t.Errorf("target kept a query: %q", v.Target)
			}
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/navigation-violations", f.otherKey, "").expect(t, 404, nil)
	})
	t.Run("chrome pages are refused without a policy", func(t *testing.T) {
		b := f.create(t, f.otherKey, "{}")
		defer f.release(t, f.otherKey, b.ID)
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		if _, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "chrome://version"}, ""); !strings.Contains(msg, "chrome: pages") {
			t.Fatalf("createTarget chrome://version: %q, want it refused", msg)
		}
		if _, msg := cdpTry(t, c, 2, "Target.createTarget", map[string]any{"url": "about:blank"}, ""); msg != "" {
			t.Fatalf("createTarget about:blank: %s", msg)
		}
	})

	t.Run("policy removed", func(t *testing.T) {
		f.json(ctx, "DELETE", "/v1/x/navigation-policy", f.key, "").expect(t, 204, nil)
		f.json(ctx, "GET", "/v1/x/navigation-policy", f.key, "").expect(t, 404, nil)
	})
}
