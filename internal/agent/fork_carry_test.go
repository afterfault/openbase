// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// openTab opens url in a new tab of the browser and waits for its page to
// say it is ready.
func openTab(ctx context.Context, t *testing.T, endpoint, url string) testTab {
	t.Helper()
	c := browserConn(ctx, t, endpoint)
	var created struct{ TargetID string }
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		t.Fatal(err)
	}
	var attach struct{ SessionID string }
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attach); err != nil {
		t.Fatal(err)
	}
	tt := testTab{c: c, session: attach.SessionID, target: created.TargetID}
	tt.open(ctx, t, url)
	return tt
}

// carrySite serves the pages of the carry tests.
func carrySite(t *testing.T) *httptest.Server {
	t.Helper()
	ready := `<script>document.documentElement.dataset.state = "ready"</script>`
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/plain":
			_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><body>plain<script>localStorage.setItem("k", location.search || "plain")</script>`+ready)
		case "/spin":
			// A page that holds a readwrite transaction on its database
			// for good: a capture's read of that store never finishes.
			_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><body>spin<script>
localStorage.setItem("k", "spin");
const r = indexedDB.open("busy", 1);
r.onupgradeneeded = () => r.result.createObjectStore("s");
r.onsuccess = () => {
  const os = r.result.transaction("s", "readwrite").objectStore("s");
  const spin = () => { os.put(1, "k").onsuccess = spin; };
  spin();
  document.documentElement.dataset.state = "ready";
};
</script>`)
		case "/secrets":
			_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><body>
<form id="login"><input name="user" id="user"><input type="password" name="password" id="pw" autocomplete="current-password"></form>
<form id="signup"><input name="email" id="email"><input name="new_password" id="newpw"></form>
<input name="otp" id="otp" autocomplete="one-time-code">
<input name="card" id="card" autocomplete="billing cc-number"><input name="cvc" id="cvc" autocomplete="CC-CSC">
<input name="code" id="code" autocomplete="off">
<form autocomplete="off"><input name="inoff" id="inoff"><input name="override" id="override" autocomplete="name"></form>
<input name="marked" id="marked" data-openbase-skip>
<input name="plain" id="plain">
`+ready)
		case "/events":
			// Records the events restored fields fire, and what the other
			// fields held when the first one came.
			_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><body><form>
<input name="otp" id="otp"><textarea name="note" id="note"></textarea>
<select name="acct" id="acct"><option>a</option><option>b</option></select><input type="checkbox" name="optin" id="optin">
</form><script>
const log = [];
for (const type of ["input", "change", "focus", "blur", "submit", "click"]) {
  document.addEventListener(type, (e) => {
    log.push(type + ":" + (e.target.name || "?"));
    if (log.length === 1) document.documentElement.dataset.first = [otp.value, note.value, acct.selectedIndex, optin.checked].join("|");
    document.documentElement.dataset.log = log.join(",");
  }, true);
}
</script>`+ready)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

// Tabs whose page state cannot be read in time (a database held by a
// readwrite transaction) keep their URL and storage and are reported
// timeout; the other tabs (another origin) are read in full, and the
// snapshot ends well inside its 10 s.
func TestForkSnapshotKeepsSlowTabs(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	src := startTestChromium(t, "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost")
	site := carrySite(t)
	other := strings.Replace(site.URL, "127.0.0.1", "localhost", 1)
	urls := []string{site.URL + "/spin", site.URL + "/spin?2", site.URL + "/spin?3", other + "/plain", site.URL + "/spin?4", other + "/plain?b", other + "/plain?c"}
	first := pageTab(ctx, t, src, "")
	first.open(ctx, t, urls[0])
	for _, u := range urls[1:] {
		openTab(ctx, t, src, u)
	}
	snapCtx, snapCancel := context.WithTimeout(ctx, 10*time.Second) // as the snapshot handler
	defer snapCancel()
	began := time.Now()
	seed, err := takeSnapshot(snapCtx, src, contract.DefaultCarry)
	took := time.Since(began)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot of %d tabs in %s; skipped %+v", len(seed.Tabs), took.Round(time.Millisecond), seed.Skipped)
	if len(seed.Tabs) != len(urls) {
		t.Fatalf("%d tabs in the seed, want %d", len(seed.Tabs), len(urls))
	}
	if took > 6*time.Second {
		t.Fatalf("snapshot took %s", took)
	}
	for i, tab := range seed.Tabs {
		spin := strings.Contains(tab.URL, "/spin")
		if len(tab.Local) != 1 {
			t.Errorf("tab %d (%s): localStorage %v", i, tab.URL, tab.Local)
		}
		n := 0
		for _, s := range seed.Skipped {
			if s.Tab == i && s.Reason == "timeout" {
				n++
			}
		}
		if spin && n == 0 || !spin && n != 0 {
			t.Errorf("tab %d (%s): %d timeouts", i, tab.URL, n)
		}
	}
}

// An origin whose IndexedDB is over the 8 MiB budget, in text a JSON
// encoder likes to grow (HTML, CJK, separators, control characters): the
// source carries what fits, measured as the seed sends it; the rest is
// reported; the seed passes every hop's checks unchanged.
func TestForkIndexedDBOverItsBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	src := startTestChromium(t)
	site := carrySite(t)
	tab := pageTab(ctx, t, src, "")
	tab.open(ctx, t, site.URL+"/plain")
	if got := tab.eval(ctx, t, `(async () => {
	  const db = await new Promise((ok, no) => { const r = indexedDB.open("big", 1); r.onupgradeneeded = () => r.result.createObjectStore("text"); r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
	  const unit = "<i>&amp;</i>漢字テキスト  \u0001\u001f\"\\";
	  const tx = db.transaction("text", "readwrite");
	  for (let i = 0; i < 40; i++) tx.objectStore("text").put(unit.repeat(9000), i);
	  await new Promise((ok) => { tx.oncomplete = ok; });
	  db.close();
	  return "ok";
	})()`); got != "ok" {
		t.Fatal(got)
	}
	seed, err := takeSnapshot(ctx, src, []string{contract.CarryIndexedDB})
	if err != nil {
		t.Fatal(err)
	}
	idb := len(seed.Tabs[0].IndexedDB)
	var dbs []struct {
		Stores []struct{ Records []json.RawMessage } `json:"stores"`
	}
	if err := json.Unmarshal(seed.Tabs[0].IndexedDB, &dbs); err != nil || len(dbs) != 1 {
		t.Fatalf("idb %d bytes: %v", idb, err)
	}
	records := len(dbs[0].Stores[0].Records)
	t.Logf("carried %d of 40 records, %d bytes; skipped %+v", records, idb, seed.Skipped)
	if records < 10 || records >= 40 || idb > contract.MaxCarryIndexedDBBytes || skipped(seed.Skipped, "indexeddb", "big/text", "limit") != 40-records {
		t.Fatalf("carried %d records in %d bytes, skipped %+v", records, idb, seed.Skipped)
	}
	// Source agent -> control plane -> fork agent: the same bytes.
	hop := seed
	for i := range 2 {
		b, err := contract.MarshalSeed(hop)
		if err != nil {
			t.Fatal(err)
		}
		var next contract.Seed
		if err := json.Unmarshal(b, &next); err != nil {
			t.Fatal(err)
		}
		if err := next.Validate(); err != nil || len(next.Tabs[0].IndexedDB) != idb {
			t.Fatalf("hop %d: %d bytes: %v", i, len(next.Tabs[0].IndexedDB), err)
		}
		hop = next
	}
}

// Fields that may hold a secret are never read: passwords, revealed or
// not, one-time codes, card fields, autocomplete off on the field or its
// form, fields marked data-openbase-skip, and every field of a form whose
// password a toggle revealed. They are counted, without names or values.
func TestForkSkipsSensitiveFields(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	src := startTestChromium(t)
	site := carrySite(t)
	tab := pageTab(ctx, t, src, "")
	tab.open(ctx, t, site.URL+"/secrets")
	if got := tab.eval(ctx, t, `(() => {
	  const set = (id, v) => { document.getElementById(id).value = v; };
	  set("user", "ada"); set("pw", "hunter2-secret"); document.getElementById("pw").type = "text";
	  set("email", "signup-mail@x.test"); set("newpw", "revealed-secret");
	  set("otp", "123456"); set("card", "4111111111111111"); set("cvc", "737"); set("code", "off-secret");
	  set("inoff", "form-off-secret"); set("override", "Ada Lovelace"); set("marked", "marked-secret"); set("plain", "plain value");
	  return "ok";
	})()`); got != "ok" {
		t.Fatal(got)
	}
	seed, err := takeSnapshot(ctx, src, []string{contract.CarryForms})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := contract.MarshalSeed(seed)
	for _, secret := range []string{"hunter2", "revealed-secret", "signup-mail", "123456", "4111", "737", "off-secret", "form-off-secret", "marked-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the seed holds %q", secret)
		}
	}
	for _, kept := range []string{"ada", "Ada Lovelace", "plain value"} {
		if !strings.Contains(string(raw), kept) {
			t.Errorf("the seed lacks %q", kept)
		}
	}
	// pw, email, newpw, otp, card, cvc, code, inoff, marked.
	if n := skipped(seed.Skipped, "forms", "", "sensitive"); n != 9 {
		t.Errorf("%d sensitive fields reported, want 9: %+v", n, seed.Skipped)
	}
	for _, s := range seed.Skipped {
		if s.Reason == "sensitive" && s.What != "" {
			t.Errorf("a sensitive field is named: %+v", s)
		}
	}
}

// Restored fields get every value before any event, and only typed text
// fires one, input: no change, focus, blur, click or submit, and nothing
// for selects and checkboxes.
func TestForkRestoreFiresOnlyInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	src, dst := startTestChromium(t), startTestChromium(t)
	site := carrySite(t)
	tab := pageTab(ctx, t, src, "")
	tab.open(ctx, t, site.URL+"/events")
	if got := tab.eval(ctx, t, `(() => { otp.value = "123456"; note.value = "hi"; acct.selectedIndex = 1; optin.checked = true; return "ok"; })()`); got != "ok" {
		t.Fatal(got)
	}
	seed, err := takeSnapshot(ctx, src, []string{contract.CarryForms})
	if err != nil {
		t.Fatal(err)
	}
	carried, err := applySeed(ctx, dst, seed)
	if err != nil || carried.Forms == nil || carried.Forms.Fields != 4 {
		t.Fatalf("carried %+v: %v", carried, err)
	}
	fork := pageTab(ctx, t, dst, site.URL+"/events")
	fork.waitReady(ctx, t)
	log := fork.eval(ctx, t, `document.documentElement.dataset.log || ""`)
	first := fork.eval(ctx, t, `document.documentElement.dataset.first || ""`)
	if log != "input:otp,input:note" || first != "123456|hi|1|true" {
		t.Fatalf("events %q, fields at the first event %q", log, first)
	}
}

// The restore script writes IndexedDB only in a page of the origin it was
// given, whatever page it finds itself in.
func TestRestoreIndexedDBChecksTheOrigin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	dst := startTestChromium(t)
	site := carrySite(t)
	tab := pageTab(ctx, t, dst, "")
	tab.open(ctx, t, site.URL+"/plain")
	dbs := json.RawMessage(`[{"name":"planted","version":1,"stores":[{"name":"s","keyPath":null,"autoIncrement":false,"indexes":[],"records":[["v","k"]]}]}]`)
	r := newCarriedReport(contract.Seed{Carry: []string{contract.CarryIndexedDB}}, 0)
	if err := tab.c.restoreIndexedDB(ctx, tab.session, "http://other.test", 0, dbs, r); err != nil {
		t.Fatal(err)
	}
	got := r.result()
	if skipped(got.Skipped, "indexeddb", "", "origin_changed") != 1 || got.IndexedDB.Databases != 0 {
		t.Fatalf("carried %+v", got)
	}
	if names := tab.eval(ctx, t, `indexedDB.databases().then((l) => l.map((d) => d.name).join(","))`); names != "" {
		t.Fatalf("databases written under another origin: %q", names)
	}
	// The same call with the page's origin writes it.
	if err := tab.c.restoreIndexedDB(ctx, tab.session, strings.TrimSuffix(site.URL, "/"), 0, dbs, r); err != nil {
		t.Fatal(err)
	}
	if names := tab.eval(ctx, t, `indexedDB.databases().then((l) => l.map((d) => d.name).join(","))`); names != "planted" {
		t.Fatalf("databases %q", names)
	}
}
