// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestJudge(t *testing.T) {
	doc := func(status int, headers ...string) Document {
		h := map[string]string{}
		for i := 0; i+1 < len(headers); i += 2 {
			h[headers[i]] = headers[i+1]
		}
		return Document{Seq: 1, Status: status, Headers: h}
	}
	cases := []struct {
		name string
		s    PageSignals
		want Verdict
	}{
		{"ok", PageSignals{Doc: doc(200), Title: "Hacker News"}, VerdictOK},
		{"hn 503", PageSignals{Doc: doc(503), Text: "Sorry, we're not able to serve your requests this quickly."}, VerdictRateLimited},
		{"429", PageSignals{Doc: doc(429, "Retry-After", "5")}, VerdictRateLimited},
		{"cf-mitigated", PageSignals{Doc: doc(403, "cf-mitigated", "challenge", "Server", "cloudflare"), Title: "Just a moment..."}, VerdictChallenge},
		{"cf title", PageSignals{Doc: doc(403, "CF-RAY", "8f1-LHR"), Title: "Verifying you are human"}, VerdictChallenge},
		{"cf title over 503", PageSignals{Doc: doc(503, "server", "cloudflare"), Title: "Just a moment..."}, VerdictChallenge},
		{"title alone", PageSignals{Doc: doc(200), Title: "Just a moment, loading"}, VerdictOK},
		{"401", PageSignals{Doc: doc(401)}, VerdictLoginWall},
		{"redirected to sign-in", PageSignals{Doc: doc(200), URL: "https://app.test/login?next=/billing", Requested: "https://app.test/billing", Password: true}, VerdictLoginWall},
		{"asked for sign-in", PageSignals{Doc: doc(200), URL: "https://app.test/login", Requested: "https://app.test/login", Password: true}, VerdictOK},
		{"404", PageSignals{Doc: doc(404)}, VerdictHTTPError},
		{"500", PageSignals{Doc: doc(500)}, VerdictHTTPError},
		{"plain 403", PageSignals{Doc: doc(403)}, VerdictHTTPError},
		{"no response", PageSignals{Doc: Document{Seq: 1, Failure: "net::ERR_NAME_NOT_RESOLVED"}}, VerdictOK},
	}
	for _, c := range cases {
		if got, why := Judge(c.s); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
}

func TestParseStatusFilter(t *testing.T) {
	req := func(status int, failure string) *Request { return &Request{Status: status, Failure: failure} }
	cases := []struct {
		spec     string
		in, out  []*Request
		rejected bool
	}{
		{spec: "404", in: []*Request{req(404, "")}, out: []*Request{req(200, ""), req(403, "")}},
		{spec: "4xx", in: []*Request{req(400, ""), req(499, "")}, out: []*Request{req(500, ""), req(399, "")}},
		{spec: ">=400", in: []*Request{req(400, ""), req(503, "")}, out: []*Request{req(304, "")}},
		{spec: "< 300", in: []*Request{req(204, "")}, out: []*Request{req(0, "net::ERR_FAILED"), req(301, "")}},
		{spec: "failed", in: []*Request{req(0, "net::ERR_FAILED"), req(500, "")}, out: []*Request{req(200, "")}},
		{spec: "6xx", rejected: true},
		{spec: "abc", rejected: true},
		{spec: ">=99", rejected: true},
	}
	for _, c := range cases {
		f, err := ParseStatusFilter(c.spec)
		if c.rejected {
			if err == nil {
				t.Errorf("%q accepted", c.spec)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		for _, r := range c.in {
			if !f(r) {
				t.Errorf("%q leaves out %+v", c.spec, *r)
			}
		}
		for _, r := range c.out {
			if f(r) {
				t.Errorf("%q keeps %+v", c.spec, *r)
			}
		}
	}
	if f, err := ParseStatusFilter(""); f != nil || err != nil {
		t.Fatal("an empty filter filters")
	}
}

// netEvent feeds the browser one Network event of tab t1.
func netEvent(b *Browser, method string, params map[string]any) {
	raw, _ := json.Marshal(params)
	b.handle(event{session: "S1", method: method, params: raw})
}

// load plays a main-frame document load and one subresource, the way
// Chromium reports them.
func load(b *Browser, id, url string, status int, headers map[string]any) {
	netEvent(b, "Network.requestWillBeSent", map[string]any{"requestId": id, "type": "Document", "frameId": "T1",
		"request": map[string]any{"url": url, "method": "GET"}})
	netEvent(b, "Network.responseReceived", map[string]any{"requestId": id, "response": map[string]any{"status": status, "headers": headers}})
	netEvent(b, "Network.loadingFinished", map[string]any{"requestId": id})
	sub := id + "-js"
	netEvent(b, "Network.requestWillBeSent", map[string]any{"requestId": sub, "type": "Script", "frameId": "T1",
		"request": map[string]any{"url": url + "app.js", "method": "GET"}})
	netEvent(b, "Network.responseReceived", map[string]any{"requestId": sub, "response": map[string]any{"status": 404}})
	netEvent(b, "Network.loadingFinished", map[string]any{"requestId": sub})
}

func testBrowser() *Browser {
	tab := &Tab{ID: "t1", TargetID: "T1", session: "S1", inflight: map[string]bool{}}
	return &Browser{tabs: []*Tab{tab}, active: tab, pending: map[string]*Request{}, attached: map[string]bool{}}
}

// The tab keeps its document request, so a load can be judged by its HTTP
// status, and requests can be read from the last navigation on.
func TestDocumentAndRequestsSinceNavigation(t *testing.T) {
	b := testBrowser()
	load(b, "1", "https://first.test/", 200, nil)
	load(b, "2", "https://news.test/", 503, map[string]any{"Retry-After": "2"})
	d, ok := b.Document("")
	if !ok || d.Status != 503 || d.URL != "https://news.test/" || d.Header("retry-after") != "2" {
		t.Fatalf("document = %+v %v", d, ok)
	}
	since := b.NavStart("")
	list, _ := b.Requests(NetworkFilter{Since: since})
	if len(list) != 2 || list[0].URL != "https://news.test/" {
		t.Fatalf("since navigation: %+v", list)
	}
	all, _ := b.Requests(NetworkFilter{})
	if len(all) != 4 {
		t.Fatalf("all: %d", len(all))
	}
	notFound, _ := ParseStatusFilter("404")
	scripts, _ := b.Requests(NetworkFilter{Type: "script", Status: notFound})
	if len(scripts) != 2 || scripts[0].Type != "Script" {
		t.Fatalf("type and status filter: %+v", scripts)
	}
	// A redirect keeps the navigation's start and moves the document on.
	netEvent(b, "Network.requestWillBeSent", map[string]any{"requestId": "3", "type": "Document", "frameId": "T1",
		"request": map[string]any{"url": "https://old.test/", "method": "GET"}})
	start := b.NavStart("")
	netEvent(b, "Network.requestWillBeSent", map[string]any{"requestId": "3", "type": "Document", "frameId": "T1",
		"request": map[string]any{"url": "https://new.test/", "method": "GET"}, "redirectResponse": map[string]any{"status": 301}})
	if b.NavStart("") != start {
		t.Fatal("a redirect counted as a new navigation")
	}
	if d, _ := b.Document(""); d.URL != "https://new.test/" {
		t.Fatalf("document after redirect: %+v", d)
	}
	// An iframe's document is not the tab's.
	netEvent(b, "Network.requestWillBeSent", map[string]any{"requestId": "4", "type": "Document", "frameId": "F2",
		"request": map[string]any{"url": "https://ads.test/", "method": "GET"}})
	if d, _ := b.Document(""); d.URL != "https://new.test/" {
		t.Fatalf("iframe took the document: %+v", d)
	}
}

// recordingCDP is a CDP endpoint that answers every command with the fields
// the driver reads and records the commands' methods and params.
type recordingCDP struct {
	srv  *httptest.Server
	mu   sync.Mutex
	sent []string
}

func newRecordingCDP(t *testing.T) *recordingCDP {
	t.Helper()
	f := &recordingCDP{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			f.mu.Lock()
			f.sent = append(f.sent, m.Method+" "+string(m.Params))
			f.mu.Unlock()
			if m.Method == "Accessibility.getFullAXTree" {
				continue // a crashed renderer never answers
			}
			result := json.RawMessage(`{"sessionId":"S1","targetId":"T1","targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`)
			if m.Method == "Page.navigate" && strings.Contains(string(m.Params), "empty-error") {
				result = json.RawMessage(`{"frameId":"F1","errorText":"net::ERR_HTTP_RESPONSE_CODE_FAILURE"}`)
			}
			if m.Method == "Runtime.evaluate" {
				result = json.RawMessage(`{"result":{"type":"string","value":"complete"}}`)
			}
			out, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
			if c.Write(context.Background(), websocket.MessageText, out) != nil {
				return
			}
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *recordingCDP) commands(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sent {
		if strings.HasPrefix(s, prefix) {
			out = append(out, s)
		}
	}
	return out
}

// A renderer crash, out of memory included, is reported on the next call
// with its reason, and the tab is loaded again at the URL it was on.
func TestRecoverReloadsCrashedTabs(t *testing.T) {
	f := newRecordingCDP(t)
	endpoint := "ws" + strings.TrimPrefix(f.srv.URL, "http")
	d := NewDriver(func(context.Context, string) (string, string, error) { return endpoint, "token", nil }, nil)
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if notes := b.Recover(ctx); len(notes) != 0 {
		t.Fatalf("notes without a crash: %v", notes)
	}
	info, _ := json.Marshal(map[string]any{"targetInfo": map[string]any{"targetId": "T1", "type": "page", "url": "https://news.test/item?id=1", "title": "Item"}})
	b.handle(event{method: "Target.targetInfoChanged", params: info})
	crash, _ := json.Marshal(map[string]any{"targetId": "T1", "status": "oom", "errorCode": -1})
	b.handle(event{method: "Target.targetCrashed", params: crash})
	notes := b.Recover(ctx)
	if len(notes) != 1 || !strings.Contains(notes[0], "tab t1 crashed (ran out of memory (oom)") || !strings.Contains(notes[0], "reloaded https://news.test/item?id=1") {
		t.Fatalf("notes = %v", notes)
	}
	if navs := f.commands("Page.navigate "); len(navs) != 1 || !strings.Contains(navs[0], "https://news.test/item?id=1") {
		t.Fatalf("navigations = %v", navs)
	}
	if again := b.Recover(ctx); len(again) != 0 {
		t.Fatalf("a crash was reported twice: %v", again)
	}
	// A crash seen only on the page's own session counts too.
	b.handle(event{session: "S1", method: "Inspector.targetCrashed", params: json.RawMessage("{}")})
	if notes := b.Recover(ctx); len(notes) != 1 || !strings.Contains(notes[0], "crashed (crashed)") {
		t.Fatalf("inspector crash: %v", notes)
	}
}

// A call waiting on a renderer that dies ends with the crash instead of
// waiting forever: Chromium never answers it.
func TestCallEndsWhenTheTabCrashes(t *testing.T) {
	f := newRecordingCDP(t)
	endpoint := "ws" + strings.TrimPrefix(f.srv.URL, "http")
	d := NewDriver(func(context.Context, string) (string, string, error) { return endpoint, "token", nil }, nil)
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := b.Snapshot(ctx, "", SnapshotOptions{})
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	b.handle(event{session: "S1", method: "Inspector.targetCrashed", params: json.RawMessage("{}")})
	select {
	case err := <-done:
		if !errors.Is(err, ErrCrashed) || !strings.Contains(err.Error(), "tab t1 crashed during this call") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the call still waits on a crashed tab")
	}
	if notes := b.Recover(ctx); len(notes) != 1 {
		t.Fatalf("notes = %v", notes)
	}
}

// An error status with an empty body is a page the site sent, not a failed
// navigation: Chromium only declines to render it.
func TestNavigateTakesAnEmptyErrorResponse(t *testing.T) {
	f := newRecordingCDP(t)
	endpoint := "ws" + strings.TrimPrefix(f.srv.URL, "http")
	d := NewDriver(func(context.Context, string) (string, string, error) { return endpoint, "token", nil }, nil)
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	note, err := b.Navigate(ctx, "", "https://site.test/empty-error", 5*time.Second)
	if err != nil || !strings.Contains(note, "an error status and an empty page (net::ERR_HTTP_RESPONSE_CODE_FAILURE)") {
		t.Fatalf("note %q, err %v", note, err)
	}
	if _, err := b.Navigate(ctx, "", "https://site.test/fine", 5*time.Second); err != nil {
		t.Fatal(err)
	}
}

// Links show where they go, so an agent can list URLs without clicking.
func TestSnapshotShowsLinkTargets(t *testing.T) {
	long := "https://news.test/" + strings.Repeat("a", 200)
	tree := testTree(t, "["+strings.Join([]string{node("1", "RootWebArea", "News", 1, "2", "3", "4"),
		linkNode("2", "Show HN: a thing", 10, "https://example.test/thing"), linkNode("3", "long", 11, long), urlLinkNode("4", "Item", 12, "https://news.test/item?id=7")}, ",")+"]")
	for _, compact := range []bool{false, true} {
		out := render(tree, compact)
		if !strings.Contains(out, "-> example.test/thing") {
			t.Errorf("compact %v: no href in\n%s", compact, out)
		}
		if !strings.Contains(out, "-> news.test/item?id=7") {
			t.Errorf("compact %v: no href from the url property in\n%s", compact, out)
		}
		if strings.Contains(out, long[8:]) || !strings.Contains(out, "…") {
			t.Errorf("compact %v: long href not clipped\n%s", compact, out)
		}
	}
}

func linkNode(id, name string, backend int, url string) string {
	n := node(id, "link", name, backend)
	u, _ := json.Marshal(url)
	return strings.TrimSuffix(n, "}") + `,"value":{"type":"string","value":` + string(u) + "}}"
}

// urlLinkNode is a link as newer Chromium reports it: the URL only in its
// url property.
func urlLinkNode(id, name string, backend int, url string) string {
	n := node(id, "link", name, backend)
	u, _ := json.Marshal(url)
	return strings.TrimSuffix(n, "}") + `,"properties":[{"name":"url","value":{"type":"string","value":` + string(u) + "}}]}"
}

func TestSoftIdleNote(t *testing.T) {
	if got := softIdleNote(10*time.Second, 3, "complete"); !strings.HasPrefix(got, "network not idle after 10s (3 requests still open); the page's DOM is loaded") {
		t.Fatalf("note = %q", got)
	}
	if got := softIdleNote(10*time.Second, 1, "loading"); !strings.Contains(got, "still loading") {
		t.Fatalf("note = %q", got)
	}
}

func TestNoMatchErrorListsCandidates(t *testing.T) {
	e := &NoMatchError{Selector: "#missing", Candidates: []string{"main", "h1", "nav"}}
	if got := e.Error(); got != `no element matches selector "#missing"; selectors that match on this page: main, h1, nav (or take a snapshot and use a ref)` {
		t.Fatalf("error = %q", got)
	}
	if got := (&NoMatchError{Selector: "x"}).Error(); !strings.Contains(got, "use a ref") {
		t.Fatalf("error = %q", got)
	}
}
