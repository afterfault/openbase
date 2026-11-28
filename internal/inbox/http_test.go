// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func startHTTP(t *testing.T) (*Service, string, string) {
	t.Helper()
	s, _, addr := startServer(t, nil)
	s.auth = func(r *http.Request) (string, error) {
		switch r.Header.Get("X-BB-API-Key") {
		case "key-1":
			return "p1", nil
		case "key-2":
			return "p2", nil
		}
		return "", contract.ErrUnauthorized
	}
	srv := httptest.NewServer(s.Public())
	t.Cleanup(srv.Close)
	return s, srv.URL, addr
}

func call(t *testing.T, method, u, key, body string, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("X-BB-API-Key", key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(res.Body)
	if ct := res.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s %s: content type %q", method, u, ct)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, u, err, data)
		}
	}
	return res.StatusCode
}

type envelope struct {
	StatusCode int    `json:"statusCode"`
	Error      string `json:"error"`
	Message    string `json:"message"`
}

func TestRESTFlow(t *testing.T) {
	_, base, addr := startHTTP(t)
	var b store.Inbox
	if c := call(t, "POST", base+"/v1/x/inboxes", "key-1", `{"ttlSeconds":3600}`, &b); c != 201 || b.ProjectID != "p1" || !strings.HasSuffix(b.Address, "@inbox.test") {
		t.Fatalf("create: %d %+v", c, b)
	}
	var none store.Inbox
	if c := call(t, "POST", base+"/v1/x/inboxes", "key-1", "", &none); c != 201 || none.Address == "" {
		t.Fatalf("create without body: %d", c)
	}
	var got store.Inbox
	if c := call(t, "GET", base+"/v1/x/inboxes/"+url.PathEscape(b.Address), "key-1", "", &got); c != 200 || got.ID != b.ID {
		t.Fatalf("get by address: %d %+v", c, got)
	}
	if err := send(addr, "x@app.test", []string{b.Address}, verifyMail); err != nil {
		t.Fatal(err)
	}
	var page struct {
		Messages []map[string]any `json:"messages"`
	}
	if c := call(t, "GET", base+"/v1/x/inboxes/"+b.ID+"/messages?wait=5&subject=verify", "key-1", "", &page); c != 200 || len(page.Messages) != 1 {
		t.Fatalf("messages: %d %+v", c, page)
	}
	m := page.Messages[0]
	for _, k := range []string{"id", "inboxId", "receivedAt", "from", "to", "subject", "text", "html", "links", "size"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("message lacks %q: %v", k, m)
		}
	}
	since := m["receivedAt"].(string)
	page.Messages = nil
	if c := call(t, "GET", base+"/v1/x/inboxes/"+b.ID+"/messages?since="+url.QueryEscape(since), "key-1", "", &page); c != 200 || page.Messages == nil || len(page.Messages) != 0 {
		t.Fatalf("since: %d %+v", c, page)
	}
}

func TestRESTErrors(t *testing.T) {
	_, base, _ := startHTTP(t)
	var b store.Inbox
	call(t, "POST", base+"/v1/x/inboxes", "key-1", "{}", &b)
	cases := []struct {
		method, path, key, body string
		code                    int
	}{
		{"POST", "/v1/x/inboxes", "", "", 401},
		{"POST", "/v1/x/inboxes", "wrong", "", 401},
		{"POST", "/v1/x/inboxes", "key-1", `{"ttlSeconds":10}`, 400},
		{"POST", "/v1/x/inboxes", "key-1", `{"ttlSeconds":999999999999999}`, 400},
		{"POST", "/v1/x/inboxes", "key-1", `{"ttl":60}`, 400},
		{"POST", "/v1/x/inboxes", "key-1", `[`, 400},
		{"GET", "/v1/x/inboxes/" + b.ID, "key-2", "", 404},
		{"GET", "/v1/x/inboxes/nope@inbox.test", "key-1", "", 404},
		{"GET", "/v1/x/inboxes/" + b.ID + "/messages?wait=121", "key-1", "", 400},
		{"GET", "/v1/x/inboxes/" + b.ID + "/messages?wait=abc", "key-1", "", 400},
		{"GET", "/v1/x/inboxes/" + b.ID + "/messages?since=yesterday", "key-1", "", 400},
		{"GET", "/v1/x/inboxes/" + b.ID + "/messages?limit=0", "key-1", "", 400},
		{"DELETE", "/v1/x/inboxes/" + b.ID, "key-1", "", 405},
		{"GET", "/v1/x/inboxes", "key-1", "", 405},
	}
	for _, c := range cases {
		var e envelope
		got := call(t, c.method, base+c.path, c.key, c.body, &e)
		if got != c.code || e.StatusCode != c.code || e.Error != http.StatusText(c.code) || e.Message == "" {
			t.Errorf("%s %s: %d %+v, want %d", c.method, c.path, got, e, c.code)
		}
	}
}
