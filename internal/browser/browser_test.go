// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseKey(t *testing.T) {
	cases := []struct {
		chord, key, code string
		mods             int
		command          string
	}{
		{"Enter", "Enter", "Enter", 0, ""},
		{"enter", "Enter", "Enter", 0, ""},
		{"a", "a", "KeyA", 0, ""},
		{"Control+a", "a", "KeyA", 2, "selectAll"},
		{"Meta+Shift+z", "z", "KeyZ", 12, "undo"},
		{"Shift+Tab", "Tab", "Tab", 8, ""},
		{"F5", "F5", "F5", 0, ""},
		{"Control++", "+", "", 2, ""},
		{"7", "7", "Digit7", 0, ""},
	}
	for _, c := range cases {
		k, err := parseKey(c.chord)
		if err != nil {
			t.Fatalf("%q: %v", c.chord, err)
		}
		if k.key != c.key || k.code != c.code || k.modifiers != c.mods {
			t.Errorf("%q = %+v", c.chord, k)
		}
		if got := strings.Join(k.commands, ","); got != c.command {
			t.Errorf("%q commands = %q, want %q", c.chord, got, c.command)
		}
	}
	for _, bad := range []string{"Hyper+a", "Enterr", "F13", "ab"} {
		if _, err := parseKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseViewport(t *testing.T) {
	if v, err := ParseViewport("mobile"); err != nil || !v.Mobile || v.Width != Viewports["mobile"].Width {
		t.Fatalf("mobile: %+v %v", v, err)
	}
	if v, err := ParseViewport("1024x768"); err != nil || v.Width != 1024 || v.Height != 768 {
		t.Fatalf("custom: %+v %v", v, err)
	}
	for _, bad := range []string{"huge", "100x100", "5000x800", "x"} {
		if _, err := ParseViewport(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHARRedactsCredentials(t *testing.T) {
	reqs := []Request{
		{Method: "POST", URL: "https://app.test/login?next=%2Fhome", Status: 302, Started: time.Unix(0, 0),
			ReqHeaders:  map[string]string{"Cookie": "sid=abc", "Authorization": "Bearer xyz", "Content-Type": "application/x-www-form-urlencoded"},
			RespHeaders: map[string]string{"Set-Cookie": "sid=def", "Location": "/home"},
			PostData:    "email=a%40b.test&password=hunter2"},
		{Method: "GET", URL: "https://app.test/api", Failure: "net::ERR_FAILED", Started: time.Unix(1, 0), PostData: "q=1"},
	}
	raw, err := json.Marshal(HAR(reqs, "Chromium", HARStandard))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, secret := range []string{"abc", "xyz", "def", "hunter2"} {
		if strings.Contains(s, secret) {
			t.Errorf("HAR contains %q: %s", secret, s)
		}
	}
	var har struct {
		Log struct {
			Version string
			Entries []struct {
				Request struct {
					QueryString []harNV
					PostData    struct{ Text string }
				}
				Response struct {
					Status     int
					StatusText string
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &har); err != nil {
		t.Fatal(err)
	}
	e := har.Log.Entries
	if har.Log.Version != "1.2" || len(e) != 2 {
		t.Fatalf("HAR: %s", s)
	}
	if len(e[0].Request.QueryString) != 1 || e[0].Request.QueryString[0].Value != "/home" {
		t.Errorf("query: %+v", e[0].Request.QueryString)
	}
	if e[1].Response.StatusText != "net::ERR_FAILED" || e[1].Request.PostData.Text != "[3 bytes, not stored]" {
		t.Errorf("failed entry: %+v", e[1])
	}
}

func TestHARRedactsTokensInURLsHeadersAndBodies(t *testing.T) {
	reqs := []Request{
		{Method: "POST", URL: "https://app.test/cb?code=oauth-code-1&state=keep-state&access_token=at-2&X-Amz-Signature=sig-3", Status: 302, Started: time.Unix(0, 0),
			ReqHeaders:  map[string]string{"X-API-Key": "apikey-4", "X-CSRF-Token": "csrf-5", "X-Session-Token": "sess-6", "content-type": "application/json", "Accept": "text/html"},
			RespHeaders: map[string]string{"Location": "https://app.test/home?token=loc-7&tab=keep-tab"},
			PostData:    `{"user":"keep-user","pwd":"pwd-8","nested":{"api_key":"nk-9","list":[{"passphrase":"pp-10"}]}}`},
		{Method: "POST", URL: "https://app.test/form", Started: time.Unix(1, 0),
			ReqHeaders: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			PostData:   "name=keep-name&pass_word=pw-11&secret_answer=sa-12"},
		{Method: "PUT", URL: "https://u:userinfo-13@app.test/x", Started: time.Unix(2, 0),
			ReqHeaders: map[string]string{"Content-Type": "text/plain"}, PostData: "my password is pt-14"},
	}
	raw, err := json.Marshal(HAR(reqs, "Chromium", HARStandard))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, secret := range []string{"oauth-code-1", "at-2", "sig-3", "apikey-4", "csrf-5", "sess-6", "loc-7", "pwd-8", "nk-9", "pp-10", "pw-11", "sa-12", "userinfo-13", "pt-14"} {
		if strings.Contains(s, secret) {
			t.Errorf("HAR contains %q", secret)
		}
	}
	for _, kept := range []string{"keep-state", "keep-tab", "text/html"} {
		if !strings.Contains(s, kept) {
			t.Errorf("HAR lost the harmless value %q: %s", kept, s)
		}
	}
}

// TestHARKeepsNoPersonalData checks that a HAR never stores request bodies or
// the values of headers outside the harmless list, and that HARTimings keeps
// no headers, query strings or bodies at all.
func TestHARKeepsNoPersonalData(t *testing.T) {
	r := Request{Method: "POST", URL: "https://shop.test/api/address?email=jane%40example.com", Status: 200, Started: time.Unix(0, 0),
		ReqHeaders:  map[string]string{"Content-Type": "application/json", "X-Customer-Name": "Jane Roe", "Accept": "application/json"},
		RespHeaders: map[string]string{"Content-Type": "application/json", "X-Ship-To": "1 Main Street"},
		PostData:    `{"fullName":"Jane Roe","street":"1 Main Street","email":"jane@example.com"}`}
	for _, tc := range []struct {
		detail HARDetail
		kept   []string
		gone   []string
	}{
		{HARStandard, []string{"application/json", "X-Customer-Name", "/api/address", "bytes, not stored"}, []string{"1 Main Street", "Jane Roe"}},
		{HARTimings, []string{"https://shop.test/api/address", "\"status\":200"}, []string{"1 Main Street", "Jane Roe", "jane", "X-Customer-Name", "postData"}},
	} {
		b, err := json.Marshal(HAR([]Request{r}, "Chromium", tc.detail))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range tc.gone {
			if strings.Contains(string(b), s) {
				t.Errorf("detail %d: HAR keeps %q: %s", tc.detail, s, b)
			}
		}
		for _, s := range tc.kept {
			if !strings.Contains(string(b), s) {
				t.Errorf("detail %d: HAR lost %q: %s", tc.detail, s, b)
			}
		}
	}
}
