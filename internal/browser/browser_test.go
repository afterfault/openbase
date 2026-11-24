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
	raw, err := json.Marshal(HAR(reqs, "Chromium"))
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
	if e[1].Response.StatusText != "net::ERR_FAILED" || e[1].Request.PostData.Text != "q=1" {
		t.Errorf("failed entry: %+v", e[1])
	}
}
