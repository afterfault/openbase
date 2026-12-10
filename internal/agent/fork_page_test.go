// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// forkApp is the test site's page. Its own first script reads IndexedDB
// before anything else and records what it found, so a fork shows whether
// its databases were in place before the page's code ran. With ?hostile it
// then replaces what a capture or restore script might use in its world, and
// named elements shadow document's methods in every world.
const forkApp = `<!doctype html><html><head><meta charset=utf-8><title>app</title><script>
(function () {
  const root = document.documentElement;
  const done = (v) => {
    root.dataset.firstRead = v;
    if (location.search.includes("hostile")) {
      JSON.stringify = function () { throw new Error("page JSON"); };
      JSON.parse = function () { throw new Error("page JSON"); };
      Array.prototype.push = function () { throw new Error("page push"); };
      Array.prototype.map = function () { throw new Error("page map"); };
      Array.prototype.includes = function () { throw new Error("page includes"); };
      Array.from = function () { throw new Error("page from"); };
      Object.keys = function () { throw new Error("page keys"); };
      Object.defineProperty(Object.prototype, "toJSON", { value: function () { return "page"; }, configurable: true });
      Object.defineProperty(Object.prototype, "t", { get() { throw new Error("page t"); }, configurable: true });
      Object.defineProperty(window, "indexedDB", { get() { throw new Error("page idb"); }, configurable: true });
      Promise.prototype.then = function () { throw new Error("page then"); };
      window.scrollTo = function () {};
    }
    root.dataset.state = "ready";
  };
  (async () => {
    try {
      const list = await indexedDB.databases();
      if (!list.some((d) => d.name === "app")) return done("empty");
      const db = await new Promise((ok, no) => { const r = indexedDB.open("app"); r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
      const v = await new Promise((ok, no) => { const r = db.transaction("auth").objectStore("auth").get("u1"); r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
      db.close();
      done(v ? "found:" + v.email : "missing");
    } catch (e) { done("error:" + e); }
  })();
})();
</script></head><body style="height:6000px">
<form id="f" name="querySelectorAll"><input id="name" name="name"><textarea name="note"></textarea>
<select name="size"><option>s</option><option>m</option><option>l</option></select>
<input type="checkbox" name="agree"><input type="password" name="pw"><input type="hidden" name="csrf" value="csrf-value-xyz">
<input name="dup"><input name="dup"></form><img name="readyState"><form name="querySelector"></form>
</body></html>`

// writeAppState is the test's own script (isolated world) that fills the
// source: databases with every kind of value and odd names, typed fields
// and a scroll offset.
const writeAppState = `(async () => {
  const open = (name, v, up) => new Promise((ok, no) => { const r = indexedDB.open(name, v); r.onupgradeneeded = () => up(r.result); r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
  const db = await open("app", 3, (db) => {
    const auth = db.createObjectStore("auth", { keyPath: "uid" });
    auth.createIndex("byEmail", "email", { unique: true });
    db.createObjectStore("vals", { autoIncrement: true });
    db.createObjectStore('odd "store"/✓ __proto__');
  });
  const tx = db.transaction(["auth", "vals", 'odd "store"/✓ __proto__'], "readwrite");
  tx.objectStore("auth").put({ uid: "u1", email: "a@b.test", token: "tok-1" });
  const shared = { s: 1 };
  const cyc = { name: "cyc" }; cyc.self = cyc;
  const sparse = [1, , 3]; sparse[10] = "x";
  const values = {
    undef: undefined, nan: NaN, negz: -0, inf: Infinity, ninf: -Infinity, big: 12345678901234567890n,
    date: new Date(86400000), bad: new Date(NaN), re: /a.b/gi, ab: new Uint8Array([1, 2, 255]).buffer,
    u8: new Uint8Array([9, 8, 7]), f64: new Float64Array([1.5, -2]), dv: new DataView(new Uint8Array([4, 5]).buffer),
    b64: new BigInt64Array([-5n]), blob: new Blob(["hi"], { type: "text/plain" }), file: new File(["f"], "n.txt", { type: "text/x", lastModified: 1000 }),
    map: new Map([[{ k: 1 }, new Set([1, "a"])]]), set: new Set([shared, { s: 2 }]), sparse, cyc, pair: [shared, shared],
    proto: JSON.parse('{"__proto__": {"polluted": true}, "constructor": 1}'), nested: { a: [new Map([["d", new Date(7)]])] },
  };
  const vals = tx.objectStore("vals");
  for (const [k, v] of Object.entries(values)) vals.put(v, k);
  vals.put(new Boolean(false), "unsupported-box");
  const extra = [1]; extra.x = 2; vals.put(extra, "unsupported-extra");
  vals.put("date-key", new Date(5)); vals.put("array-key", [1, "a", [2]]); vals.put("binary-key", new Uint8Array([1, 2]));
  tx.objectStore('odd "store"/✓ __proto__').put("v", "__proto__");
  await new Promise((ok, no) => { tx.oncomplete = ok; tx.onerror = () => no(tx.error); });
  db.close();
  const db2 = await open('a/b"c ✓ __proto__', 1, (db) => db.createObjectStore("s", { keyPath: ["a", "b"] }));
  const tx2 = db2.transaction("s", "readwrite");
  tx2.objectStore("s").put({ a: 1, b: "x", v: "two" });
  await new Promise((ok) => { tx2.oncomplete = ok; });
  db2.close();
  const set = (sel, v) => { const el = document.querySelector(sel); el.value = v; };
  set("#name", "Ada"); set("textarea", "multi\nline ✓"); set("input[type=password]", "secret-password");
  document.querySelector("select").selectedIndex = 2;
  document.querySelector("input[type=checkbox]").checked = true;
  const dup = document.querySelectorAll("input[name=dup]"); dup[0].value = "one"; dup[1].value = "two";
  window.scrollTo(0, 1234);
  return "ok";
})()`

// checkAppState runs in the fork (isolated world) and lists what differs.
const checkAppState = `(async () => {
  const errs = [];
  const want = (ok, what) => { if (!ok) errs.push(what); };
  const req = (r) => new Promise((ok, no) => { r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
  const db = await req(indexedDB.open("app"));
  want(db.version === 3, "version " + db.version);
  const tx = db.transaction(["auth", "vals", 'odd "store"/✓ __proto__']);
  const auth = tx.objectStore("auth");
  want(auth.keyPath === "uid" && auth.index("byEmail").unique, "auth schema");
  want((await req(auth.get("u1"))).token === "tok-1", "auth record");
  const vals = tx.objectStore("vals");
  want(vals.autoIncrement && vals.keyPath === null, "vals schema");
  const keys = await req(vals.getAllKeys()), all = await req(vals.getAll());
  const v = {};
  keys.forEach((k, i) => { if (typeof k === "string") v[k] = all[i]; });
  want("undef" in v && v.undef === undefined, "undefined");
  want(Number.isNaN(v.nan), "NaN"); want(Object.is(v.negz, -0), "-0");
  want(v.inf === Infinity && v.ninf === -Infinity, "Infinity");
  want(v.big === 12345678901234567890n, "bigint");
  want(v.date instanceof Date && v.date.getTime() === 86400000, "Date");
  want(v.bad instanceof Date && Number.isNaN(v.bad.getTime()), "invalid Date");
  want(v.re instanceof RegExp && v.re.source === "a.b" && v.re.flags === "gi", "RegExp");
  want(v.ab instanceof ArrayBuffer && new Uint8Array(v.ab).join() === "1,2,255", "ArrayBuffer");
  want(v.u8 instanceof Uint8Array && v.u8.join() === "9,8,7", "Uint8Array");
  want(v.f64 instanceof Float64Array && v.f64.join() === "1.5,-2", "Float64Array");
  want(v.dv instanceof DataView && v.dv.getUint8(1) === 5, "DataView");
  want(v.b64 instanceof BigInt64Array && v.b64[0] === -5n, "BigInt64Array");
  want(v.blob instanceof Blob && !(v.blob instanceof File) && v.blob.type === "text/plain" && (await v.blob.text()) === "hi", "Blob");
  want(v.file instanceof File && v.file.name === "n.txt" && v.file.lastModified === 1000 && (await v.file.text()) === "f", "File");
  const [[mk, mv]] = [...v.map];
  want(v.map instanceof Map && mk.k === 1 && mv instanceof Set && mv.has(1) && mv.has("a"), "Map");
  want(v.set instanceof Set && v.set.size === 2, "Set");
  want(v.sparse.length === 11 && !(1 in v.sparse) && v.sparse[2] === 3 && v.sparse[10] === "x", "sparse array");
  want(v.cyc.self === v.cyc, "cycle");
  want(v.pair[0] === v.pair[1] && v.pair[0].s === 1, "shared reference");
  want(Object.getPrototypeOf(v.proto) === Object.prototype && Object.getOwnPropertyDescriptor(v.proto, "__proto__").value.polluted === true && v.proto.constructor === 1 && ({}).polluted === undefined, "__proto__ key");
  want(v.nested.a[0].get("d").getTime() === 7, "nested");
  want(!("unsupported-box" in v) && !("unsupported-extra" in v), "unsupported values left out");
  const vs = () => db.transaction("vals").objectStore("vals");
  want((await req(vs().get(new Date(5)))) === "date-key", "Date key");
  want((await req(vs().get([1, "a", [2]]))) === "array-key", "array key");
  want((await req(vs().get(new Uint8Array([1, 2])))) === "binary-key", "binary key");
  const odd = 'odd "store"/✓ __proto__';
  want((await req(db.transaction(odd).objectStore(odd).get("__proto__"))) === "v", "odd store");
  db.close();
  const db2 = await req(indexedDB.open('a/b"c ✓ __proto__'));
  want((await req(db2.transaction("s").objectStore("s").get([1, "x"]))).v === "two", "compound key path");
  db2.close();
  const q = (s) => document.querySelector(s);
  want(q("#name").value === "Ada", "input " + q("#name").value);
  want(q("textarea").value === "multi\nline ✓", "textarea");
  want(q("select").selectedIndex === 2, "select");
  want(q("input[type=checkbox]").checked, "checkbox");
  want(q("input[type=password]").value === "", "password carried");
  const dup = document.querySelectorAll("input[name=dup]");
  want(dup[0].value === "one" && dup[1].value === "two", "duplicate names");
  want(Math.abs(window.scrollY - 1234) < 2, "scroll " + window.scrollY);
  want(document.documentElement.dataset.firstRead === "found:a@b.test", "first read " + document.documentElement.dataset.firstRead);
  return errs.length ? errs.join("; ") : "ok";
})()`

// testTab is a page target of a test browser with one isolated world of
// the test's own.
type testTab struct {
	c       *cdpConn
	session string
	target  string
}

func browserConn(ctx context.Context, t *testing.T, endpoint string) *cdpConn {
	t.Helper()
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(64 << 20)
	return &cdpConn{conn: conn}
}

// pageTab attaches to the browser's page target whose URL has prefix (the
// first page when prefix is empty).
func pageTab(ctx context.Context, t *testing.T, endpoint, prefix string) testTab {
	t.Helper()
	c := browserConn(ctx, t, endpoint)
	var targets struct {
		TargetInfos []struct{ TargetID, Type, URL string } `json:"targetInfos"`
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if err := c.call(ctx, "", "Target.getTargets", map[string]any{}, &targets); err != nil {
			t.Fatal(err)
		}
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" && strings.HasPrefix(ti.URL, prefix) {
				var attach struct{ SessionID string }
				if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, &attach); err != nil {
					t.Fatal(err)
				}
				return testTab{c: c, session: attach.SessionID, target: ti.TargetID}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no page at %q: %+v", prefix, targets.TargetInfos)
		}
	}
}

// eval runs expr (which yields a string) in a new isolated world: the
// test's view of the page, untouched by what the page did to its globals.
func (tt testTab) eval(ctx context.Context, t *testing.T, expr string) string {
	t.Helper()
	w, err := tt.c.world(ctx, tt.session)
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Result           struct{ Value any }
		ExceptionDetails json.RawMessage
	}
	if err := tt.c.call(ctx, tt.session, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": w, "awaitPromise": true, "returnByValue": true}, &res); err != nil {
		t.Fatal(err)
	}
	if res.ExceptionDetails != nil {
		t.Fatalf("test script failed: %s", res.ExceptionDetails)
	}
	return fmt.Sprint(res.Result.Value)
}

func (tt testTab) open(ctx context.Context, t *testing.T, url string) {
	t.Helper()
	if err := tt.c.call(ctx, tt.session, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		t.Fatal(err)
	}
	tt.waitReady(ctx, t)
}

func (tt testTab) waitReady(ctx context.Context, t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); tt.eval(ctx, t, `document.readyState + "/" + (document.documentElement.dataset.state || "")`) != "complete/ready"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("page did not get ready")
		}
	}
}

// startHeartbeat measures the longest gap of the page's main thread from
// now on; gap reads it.
const startHeartbeat = `(() => { let last = performance.now(); document.documentElement.dataset.gap = "0";
  setInterval(() => { const n = performance.now(); const g = Math.max(Number(document.documentElement.dataset.gap), n - last); document.documentElement.dataset.gap = String(g); last = n; }, 5);
  return "ok"; })()`

func forkSite(t *testing.T) *httptest.Server {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/app":
			_, _ = fmt.Fprint(w, forkApp)
		case "/big":
			var sb strings.Builder
			sb.WriteString(`<!doctype html><html><head><meta charset=utf-8><script>document.documentElement.dataset.state = "ready"</script></head><body><form>`)
			for i := range 5000 {
				fmt.Fprintf(&sb, `<input name="f%d">`, i)
			}
			sb.WriteString(`<textarea name="huge"></textarea></form></body></html>`)
			_, _ = fmt.Fprint(w, sb.String())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

func skipped(c []contract.CarrySkip, item, what, reason string) int {
	n := 0
	for _, s := range c {
		if s.Item == item && (what == "" || s.What == what) && s.Reason == reason {
			n += s.Count
		}
	}
	return n
}

// A fork's browser gets the source tab's IndexedDB (every kind of value,
// odd names), typed fields and scroll position; its databases are there
// before the page's first script reads them; the page's changes to its own
// world do not reach the scripts; passwords and hidden fields stay behind.
func TestForkCarriesPageState(t *testing.T) {
	for _, hostile := range []bool{false, true} {
		t.Run(fmt.Sprintf("hostile=%v", hostile), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			src, dst := startTestChromium(t), startTestChromium(t)
			site := forkSite(t)
			page := site.URL + "/app"
			if hostile {
				page += "?hostile=1"
			}
			tab := pageTab(ctx, t, src, "")
			tab.open(ctx, t, page)
			if got := tab.eval(ctx, t, `document.documentElement.dataset.firstRead`); got != "empty" {
				t.Fatalf("source's first read %q", got)
			}
			if got := tab.eval(ctx, t, writeAppState); got != "ok" {
				t.Fatal(got)
			}
			tab.eval(ctx, t, startHeartbeat)
			time.Sleep(50 * time.Millisecond)
			began := time.Now()
			seed, err := takeSnapshot(ctx, src, contract.CarryItems)
			took := time.Since(began)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(30 * time.Millisecond)
			t.Logf("snapshot %s, source main-thread longest gap %s ms", took.Round(time.Millisecond), tab.eval(ctx, t, `document.documentElement.dataset.gap`))
			raw, err := contract.MarshalSeed(seed)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"secret-password", "csrf-value-xyz"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("the seed holds %s", secret)
				}
			}
			var back contract.Seed
			if err := json.Unmarshal(raw, &back); err != nil || back.Validate() != nil {
				t.Fatalf("seed does not survive the control plane: %v, %v", err, back.Validate())
			}
			if n := skipped(back.Skipped, "indexeddb", "app/vals", "unsupported"); n != 2 {
				t.Fatalf("unsupported values reported %d, want 2: %+v", n, back.Skipped)
			}
			began = time.Now()
			carried, err := applySeed(ctx, dst, back)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("seed applied in %s, %d bytes: %+v", time.Since(began).Round(time.Millisecond), len(raw), carried)
			if carried.IndexedDB == nil || carried.IndexedDB.Databases != 2 || carried.IndexedDB.Records != 29 ||
				carried.Forms == nil || carried.Forms.Fields != 6 || carried.Scroll == nil || carried.Scroll.Tabs != 1 {
				t.Fatalf("carried %+v", carried)
			}
			fork := pageTab(ctx, t, dst, site.URL+"/app")
			fork.waitReady(ctx, t)
			if got := fork.eval(ctx, t, checkAppState); got != "ok" {
				t.Fatalf("fork differs: %s", got)
			}
		})
	}
}

// One huge database, store, value or form cannot stall a fork: what does
// not fit is left out and reported.
func TestForkPageStateLimits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	src, dst := startTestChromium(t), startTestChromium(t)
	site := forkSite(t)
	tab := pageTab(ctx, t, src, "")
	tab.open(ctx, t, site.URL+"/big")
	if got := tab.eval(ctx, t, `(async () => {
	  const db = await new Promise((ok, no) => { const r = indexedDB.open("big", 1); r.onupgradeneeded = () => { r.result.createObjectStore("many"); r.result.createObjectStore("huge"); }; r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
	  const tx = db.transaction(["many", "huge"], "readwrite");
	  for (let i = 0; i < 10000; i++) tx.objectStore("many").put({ i, s: "x".repeat(20) }, i);
	  tx.objectStore("huge").put("y".repeat(5 << 20), "five-mb");
	  tx.objectStore("huge").put("small", "small");
	  await new Promise((ok) => { tx.oncomplete = ok; });
	  db.close();
	  const inputs = document.querySelectorAll("input");
	  for (let i = 0; i < inputs.length; i++) inputs[i].value = "v" + i;
	  document.querySelector("textarea").value = "z".repeat(1 << 20);
	  return "ok";
	})()`); got != "ok" {
		t.Fatal(got)
	}
	tab.eval(ctx, t, startHeartbeat)
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	seed, err := takeSnapshot(ctx, src, contract.CarryItems)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot %s, source main-thread longest gap %s ms", time.Since(began).Round(time.Millisecond), tab.eval(ctx, t, `document.documentElement.dataset.gap`))
	for _, c := range []struct {
		item, what, reason string
		n                  int
	}{
		{"indexeddb", "big/many", "limit", 10000 - contract.MaxCarryRecords},
		{"indexeddb", "big/huge", "too_large", 1},
		{"forms", "huge", "too_large", 1},
		{"forms", "", "limit", 5000 - contract.MaxCarryFields},
	} {
		if n := skipped(seed.Skipped, c.item, c.what, c.reason); n != c.n {
			t.Errorf("%s %s %s: %d reported, want %d (%+v)", c.item, c.what, c.reason, n, c.n, seed.Skipped)
		}
	}
	began = time.Now()
	carried, err := applySeed(ctx, dst, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seed applied in %s", time.Since(began).Round(time.Millisecond))
	if carried.IndexedDB.Records != contract.MaxCarryRecords+1 || carried.Forms.Fields != contract.MaxCarryFields {
		t.Fatalf("carried %+v", carried)
	}
}

// A tab that moved to another origin after its URL was read gives up its
// page state; a fork whose page lands on another origin or page gets no
// fields or scroll, while IndexedDB goes only under the snapshot's origin.
func TestForkPageStateOriginChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	other := forkSite(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/app", http.StatusFound)
		case "/moved":
			http.Redirect(w, r, "/app", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, forkApp)
		}
	}))
	defer site.Close()
	rules := "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost"
	src, dst := startTestChromium(t, rules), startTestChromium(t, rules)

	tab := pageTab(ctx, t, src, "")
	tab.open(ctx, t, site.URL+"/app")
	if got := tab.eval(ctx, t, writeAppState); got != "ok" {
		t.Fatal(got)
	}
	page, err := capturePage(ctx, src, tab.target, 0, site.URL+"/app", "http://other.test", contract.CarryItems, contract.MaxCarryIndexedDBBytes, contract.MaxCarryFormBytes)
	if err != nil || page.IndexedDB != nil || page.Forms != nil || page.Scroll != nil || skipped(page.Skipped, "page", "", "origin_changed") != 1 {
		t.Fatalf("capture under another origin: %+v, %v", page, err)
	}
	page, err = capturePage(ctx, src, tab.target, 0, site.URL+"/elsewhere", strings.TrimSuffix(site.URL, "/"), contract.CarryItems, contract.MaxCarryIndexedDBBytes, contract.MaxCarryFormBytes)
	if err != nil || page.IndexedDB == nil || page.Forms != nil || page.Scroll != nil || skipped(page.Skipped, "page", "", "page_changed") != 1 {
		t.Fatalf("capture of another page: %+v, %v", page, err)
	}
	page, err = capturePage(ctx, src, tab.target, 0, site.URL+"/app", site.URL, contract.CarryItems, contract.MaxCarryIndexedDBBytes, contract.MaxCarryFormBytes)
	if err != nil || page.Forms == nil || page.Scroll == nil {
		t.Fatalf("capture: %+v, %v", page, err)
	}
	seed := contract.Seed{Carry: contract.CarryItems, Tabs: []contract.SeedTab{
		{URL: site.URL + "/away", IndexedDB: page.IndexedDB, Forms: page.Forms, Scroll: page.Scroll},
		{URL: site.URL + "/moved", Forms: page.Forms, Scroll: page.Scroll},
	}}
	carried, err := applySeed(ctx, dst, seed)
	if err != nil {
		t.Fatal(err)
	}
	if carried.IndexedDB.Databases != 2 || carried.Forms.Fields != 0 || carried.Scroll.Tabs != 0 ||
		skipped(carried.Skipped, "forms", "", "origin_changed") == 0 || skipped(carried.Skipped, "forms", "", "page_changed") == 0 ||
		skipped(carried.Skipped, "scroll", "", "origin_changed") != 1 || skipped(carried.Skipped, "scroll", "", "page_changed") != 1 {
		t.Fatalf("carried %+v", carried)
	}
	away := pageTab(ctx, t, dst, strings.Replace(other.URL, "127.0.0.1", "localhost", 1))
	away.waitReady(ctx, t)
	if got := away.eval(ctx, t, `document.documentElement.dataset.firstRead + "/" + document.querySelector("#name").value`); got != "empty/" {
		t.Fatalf("the other origin's page: %s", got)
	}
}

func TestFitSeedKeepsTheSeedUnderItsLimit(t *testing.T) {
	big := json.RawMessage(`["` + strings.Repeat("a", 7<<20) + `"]`)
	seed := contract.Seed{Tabs: []contract.SeedTab{
		{URL: "https://a.test/", Local: [][2]string{{"k", strings.Repeat("l", 6<<20)}}, IndexedDB: big},
		{URL: "https://b.test/", IndexedDB: json.RawMessage(`["` + strings.Repeat("b", 4<<20) + `"]`), Forms: json.RawMessage(`[]`)},
	}}
	fitSeed(&seed)
	b, _ := json.Marshal(seed)
	if len(b) > seedLimit || seed.Tabs[0].IndexedDB != nil || seed.Tabs[1].IndexedDB == nil || len(seed.Tabs[0].Local) != 1 {
		t.Fatalf("fitted seed: %d bytes, tab 0 idb %d, tab 1 idb %d", len(b), len(seed.Tabs[0].IndexedDB), len(seed.Tabs[1].IndexedDB))
	}
	if len(seed.Skipped) != 1 || seed.Skipped[0] != (contract.CarrySkip{Item: "indexeddb", Tab: 0, Reason: "limit", Count: 1}) {
		t.Fatalf("skipped %+v", seed.Skipped)
	}
}

func TestCarrySkipIsShortValidText(t *testing.T) {
	s := carrySkip("forms", 2, strings.Repeat("✓", 100)+"\xff", "too_large", 0)
	if len(s.What) > 200 || !utf8.ValidString(s.What) || s.Count != 1 || s.Tab != 2 {
		t.Fatalf("%+v", s)
	}
	if !samePage("https://a.test/x?q=1#top", "https://a.test/x?q=1") || samePage("https://a.test/x", "https://a.test/y") || samePage("%zz", "%zz") {
		t.Fatal("samePage")
	}
	r := newCarriedReport(contract.Seed{Carry: []string{"forms"}, Tabs: []contract.SeedTab{{Local: [][2]string{{"a", "b"}}, Session: [][2]string{{"c", "d"}, {"e", "f"}}}},
		Skipped: []contract.CarrySkip{{Item: "indexeddb", Reason: "limit", Count: 3}}}, 4)
	for range contract.MaxCarrySkips + 5 {
		r.skip(contract.CarrySkip{Item: "forms", Reason: "missing", Count: 1})
	}
	c := r.result()
	if c.Cookies != 4 || c.Tabs != 1 || c.LocalStorage != 1 || c.SessionStorage != 2 || c.Forms == nil || c.IndexedDB != nil || c.Scroll != nil ||
		len(c.Skipped) != contract.MaxCarrySkips || c.Skipped[0].Item != "indexeddb" || !slices.ContainsFunc(c.Skipped, func(s contract.CarrySkip) bool { return s.Item == "forms" }) {
		t.Fatalf("%+v", c)
	}
}
