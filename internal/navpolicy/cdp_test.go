package navpolicy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestCDPFilter(t *testing.T) {
	for _, p := range []*contract.NavigationPolicy{nil, {Layers: []contract.NavigationRules{{AllowedDomains: []string{"a.test"}}}}} {
		// Without URL rules only chrome: pages are refused; nothing else is
		// rewritten or held to the strict parser.
		f, err := NewCDPFilter(p)
		if err != nil || f == nil {
			t.Fatal(err)
		}
		for _, m := range []string{
			`{"id":1,"method":"Page.navigate","params":{"url":"https://a.test/"}}`,
			`{"id":2,"method":"Browser.setDownloadBehavior","params":{"behavior":"allow"}}`,
			`{"id":3,"method":"Fetch.continueRequest","params":{"url":"https://a.test/x"}}`,
			`{"id":4,"method":"Runtime.evaluate","params":{"expression":"'chrome is a browser'"}}`,
			`{"id":5,"method":"Page.navigate","params":{"url":"https://a.test/\u0041"}}`,
		} {
			if out, reply, ref := f.Message([]byte(m)); string(out) != m || reply != nil || ref != nil {
				t.Errorf("%s: forward %s reply %s", m, out, reply)
			}
		}
		for _, m := range []string{
			`{"id":6,"method":"Page.navigate","params":{"url":"chrome://settings"},"sessionId":"S"}`,
			`{"id":7,"method":"Target.createTarget","params":{"url":"CHROME://net-internals"}}`,
			`{"id":8,"method":"Page.navigate","params":{"url":" view-source:chrome://version"}}`,
			`{"id":9,"method":"Page.navigate","params":{"url":"chr\tome://flags"}}`,
			`{"id":10,"method":"Page.navigate","params":{"url":"\u0063hrome://inspect"}}`,
			`{"id":11,"method":"Page.navigate","params":{"url":"chrome-untrusted://terminal/"}}`,
			`{"id":12,"method":"Target.sendMessageToTarget","params":{"message":"{\"id\":1,\"method\":\"Page.navigate\",\"params\":{\"url\":\"chrome://version\"}}"}}`,
		} {
			out, reply, ref := f.Message([]byte(m))
			if out != nil || reply == nil || ref == nil || ref.Rule != BrowserPageRule {
				t.Errorf("%s: forward %s reply %s refusal %+v", m, out, reply, ref)
			}
		}
	}
	if _, err := NewCDPFilter(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedURLs: []string{"nope"}}}}); err == nil {
		t.Fatal("invalid policy accepted")
	}
	f, err := NewCDPFilter(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedURLs: []string{"https://*.test/private*"}, Downloads: "block"}}})
	if err != nil || f == nil {
		t.Fatal(err)
	}
	pass := []string{
		`{"id":1,"method":"Page.navigate","params":{"url":"https://a.test/private"}}`, // the interceptor catches the request
		`{"id":2,"method":"Fetch.continueRequest","params":{"requestId":"r"}}`,
		`{"id":3,"method":"Fetch.continueRequest","params":{"requestId":"r","url":"https://a.test/public"}}`,
		`{"id":4,"method":"Runtime.evaluate","params":{"expression":"1"},"sessionId":"S"}`,
	}
	for _, m := range pass {
		out, reply, ref := f.Message([]byte(m))
		if string(out) != m || reply != nil || ref != nil {
			t.Errorf("%s: forward %s reply %s", m, out, reply)
		}
	}
	block := map[string]string{
		`{"id":5,"method":"Fetch.continueRequest","params":{"requestId":"r","url":"https://a.test/private/x"},"sessionId":"S"}`:                                                                                      "https://*.test/private*",
		`{"id":6,"method":"Network.continueInterceptedRequest","params":{"interceptionId":"r","url":"https://B.TEST/private"}}`:                                                                                      "https://*.test/private*",
		`{"id":7,"method":"Fetch.continueRequest","params":{"requestId":"r","url":"https://a.test/%70rivate"}}`:                                                                                                      "https://*.test/private*",
		`{"id":8,"method":"Fetch.continueRequest","params":{"requestId":"r","url":"https://a.test:99999/"}}`:                                                                                                         "invalid URL",
		`{"id":9,"method":"Target.exposeDevToolsProtocol","params":{"targetId":"T"}}`:                                                                                                                                "Target.exposeDevToolsProtocol",
		`{"id":10,"method":"Target.sendMessageToTarget","params":{"sessionId":"S","message":"{\"id\":1,\"method\":\"Fetch.continueRequest\",\"params\":{\"requestId\":\"r\",\"url\":\"https://a.test/private\"}}"}}`: "https://*.test/private*",
		// encoding/json would match these keys case-insensitively or take the
		// last duplicate; Chromium reads the exact, first spelling.
		`{"id":11,"method":"Fetch.continueRequest","Method":"Runtime.evaluate","params":{"requestId":"r","url":"https://a.test/private"}}`: "https://*.test/private*",
		`{"id":12,"method":"Fetch.continueRequest","method":"Runtime.evaluate","params":{"url":"https://a.test/private"}}`:                 "malformed CDP message",
		`{"id":13,"method":"Fetch.continueRequest","params":{"url":"https://a.test/public","url":"https://a.test/private"}}`:               "malformed CDP message",
		`{"id":14,"method":"Fetch.continueRequest","params":{"requestId":"r","url":"https://a.test/pub"} } x`:                              "malformed CDP message",
		"{\"id\":15,\"method\":\"Fetch.continueRequest\",\"params\":{\"url\":\"https://a.test/\xffprivate\"}}":                             "malformed CDP message",
		`[{"id":16,"method":"Fetch.continueRequest"}]`:                                                                                     "malformed CDP message",
		`{"id":17,"method":"Target.sendMessageToTarget","params":{"message":"not json"}}`:                                                  "malformed CDP message",
		`{"id":18,"method":"Fetch.continueRequest","params":{"url":7}}`:                                                                    "malformed CDP message",
	}
	for m, rule := range block {
		out, reply, ref := f.Message([]byte(m))
		if out != nil || reply == nil || ref == nil || ref.Rule != rule {
			t.Errorf("%s: forward %s reply %s refusal %+v, want rule %q", m, out, reply, ref, rule)
			continue
		}
		var r struct {
			ID        json.RawMessage
			SessionID string
			Error     struct{ Code int }
		}
		if err := json.Unmarshal(reply, &r); err != nil || r.Error.Code != -32000 {
			t.Errorf("%s: reply %s", m, reply)
		}
		if strings.Contains(m, `"sessionId":"S"}`) && r.SessionID != "S" {
			t.Errorf("%s: reply lost the session: %s", m, reply)
		}
	}
	if _, reply, _ := f.Message([]byte(`{"id":5,"method":"Fetch.continueRequest","params":{"url":"https://a.test/private"}}`)); !strings.HasPrefix(string(reply), `{"error":`) || !strings.Contains(string(reply), `"id":5`) {
		t.Errorf("reply %s", reply)
	}
	// Downloads turned back on are turned off again, also inside a wrapped command.
	for _, m := range []string{
		`{"id":20,"method":"Browser.setDownloadBehavior","params":{"behavior":"allow","downloadPath":"/tmp/x","eventsEnabled":true}}`,
		`{"id":21,"method":"Page.setDownloadBehavior","params":{"behavior":"allow"},"sessionId":"S"}`,
	} {
		out, reply, _ := f.Message([]byte(m))
		var got struct {
			ID     int
			Params map[string]any
		}
		if reply != nil || json.Unmarshal(out, &got) != nil || got.Params["behavior"] != "deny" || got.Params["downloadPath"] != nil || got.ID < 20 {
			t.Errorf("%s: forward %s reply %s", m, out, reply)
		}
	}
	wrapped := `{"id":22,"method":"Target.sendMessageToTarget","params":{"sessionId":"S","message":"{\"id\":3,\"method\":\"Page.setDownloadBehavior\",\"params\":{\"behavior\":\"allow\"}}"}}`
	out, _, _ := f.Message([]byte(wrapped))
	var outer struct{ Params struct{ Message string } }
	if json.Unmarshal(out, &outer) != nil || !strings.Contains(outer.Params.Message, `"behavior":"deny"`) {
		t.Errorf("wrapped download behavior: %s", out)
	}
	nested := `{"id":1,"method":"Fetch.continueRequest","params":{"url":"https://a.test/private"}}`
	for range 6 {
		s, _ := json.Marshal(nested)
		nested = `{"id":1,"method":"Target.sendMessageToTarget","params":{"message":` + string(s) + `}}`
	}
	if out, reply, _ := f.Message([]byte(nested)); out != nil || reply == nil {
		t.Error("deep nesting was forwarded")
	}
}

func TestOversize(t *testing.T) {
	strict, _ := NewCDPFilter(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedURLs: []string{"https://a.test/x*"}}}})
	if strict.Oversize() != nil {
		t.Fatal("a session with URL rules must refuse messages it cannot parse")
	}
	light, _ := NewCDPFilter(nil)
	for pieces, want := range map[string]bool{
		`{"padding":"pppp"}|{"x":"chrome is a browser"}`: true,
		`{"url":"chr|ome://version"}`:                    false,
		`{"url":"\u0063hrome:x"}`:                        false,
		`{"url":"\u00|63hr|ome:x"}`:                      false,
		`{"url":"c\t\t\t|\n\nhrome:x"}`:                  false,
		"{\"url\":\"c\thr\nome:x\"}":                     false,
		`{"url":"CHROME-UNTRUSTED://terminal"}`:          false,
		`{"url":"chrome-extension://abc/x"}`:             true,
		`{"s":"chrome\u00e9:"}`:                          true,
		`{"s":"\\chrome:"}`:                              false,
	} {
		check, got := light.Oversize(), true
		for _, p := range strings.Split(pieces, "|") {
			got = check([]byte(p))
		}
		if got != want {
			t.Errorf("%s: %v, want %v", pieces, got, want)
		}
	}
}
