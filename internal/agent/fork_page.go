// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Page state a live fork carries beyond cookies, tabs and DOM storage: the
// top frame's IndexedDB, form fields and scroll position (contract.Carry*).
// The agent reads and writes them with scripts, under three rules that keep
// "nothing of the site's code is run or trusted by the agent":
//   - every script runs in an isolated world (Page.createIsolatedWorld), so
//     whatever the page did to its own globals (indexedDB, JSON, prototypes)
//     is not what the script sees, and the page cannot see the script;
//   - the scripts are the constants below, never built from page data; data
//     goes in as a call argument and comes back as a JSON string the agent
//     reads as data only;
//   - DOM objects that a page can shadow with named elements (document,
//     form) are read through the prototypes' own accessors.
// File and hidden inputs are never read, nor are fields that may hold a
// secret: passwords, fields whose autocomplete names a password, one-time
// code or card or is off, fields marked data-openbase-skip, and the form of
// a password a show-password toggle revealed. Values IndexedDB holds
// that JSON cannot (undefined, NaN, -0, bigint, Date, RegExp, ArrayBuffer,
// typed arrays, Blob, File, Map, Set, sparse arrays, shared and circular
// references) have a typed encoding and come back as the same type; any other
// value is left out and reported, never changed.

// pageWorld is the isolated world's name, as DevTools shows it.
const pageWorld = "openbase-fork"

// Bounds on the scripts' time in a page. A page whose main thread is busy
// does not answer; its state is left out (timeout) rather than holding the
// fork or the source.
const (
	// pageCaptureTimeout bounds reading one tab's page state; tabs are read
	// pageCaptureParallel at a time, and none past the snapshot's own
	// deadline less captureMargin.
	pageCaptureTimeout  = 3 * time.Second
	pageCaptureParallel = 4
	captureMargin       = 500 * time.Millisecond
	// scriptMargin is how much sooner than the agent the capture script
	// stops, so what it read in time comes back.
	scriptMargin = 300 * time.Millisecond
	// formsLoadWait is how long a fork's tab may take to load before its
	// fields are set; formsSettle how long fields that a script renders
	// after the load may take to appear.
	formsLoadWait = 5 * time.Second
	formsSettle   = time.Second
)

// pageScriptPrelude is shared by the scripts: the typed encoding and the
// accessors read from prototypes. It is a constant.
const pageScriptPrelude = `
  const own = (p, k) => Object.getOwnPropertyDescriptor(p, k);
  const getter = (p, k) => own(p, k).get;
  const call = (f, self, ...a) => Reflect.apply(f, self, a);
  const D = Document.prototype, E = Element.prototype, N = Node.prototype;
  const qsa = own(D, "querySelectorAll").value, qs = own(D, "querySelector").value;
  const readyState = getter(D, "readyState"), parentEl = getter(N, "parentElement");
  const prevEl = getter(E, "previousElementSibling"), localName = getter(E, "localName"), elId = getter(E, "id");
  const dispatch = own(EventTarget.prototype, "dispatchEvent").value;
  const toStr = Object.prototype.toString, hasOwn = Object.prototype.hasOwnProperty;
  const VIEWS = ["Int8Array", "Uint8Array", "Uint8ClampedArray", "Int16Array", "Uint16Array", "Int32Array", "Uint32Array",
    "Float16Array", "Float32Array", "Float64Array", "BigInt64Array", "BigUint64Array", "DataView"];
  const TOO_LARGE = new Error("too_large"), UNSUPPORTED = new Error("unsupported");
  const b64 = (u8) => {
    let s = "";
    for (let i = 0; i < u8.length; i += 0x8000) s += String.fromCharCode.apply(null, u8.subarray(i, i + 0x8000));
    return btoa(s);
  };
  const unb64 = (s) => {
    const b = atob(s), u = new Uint8Array(b.length);
    for (let i = 0; i < b.length; i++) u[i] = b.charCodeAt(i);
    return u;
  };
  // enc encodes v; st counts its size (st.n, against st.max) and the object
  // references met so far, and collects Blobs to read (st.blobs).
  const enc = (v, st) => {
    if ((st.n += 8) > st.max) throw TOO_LARGE;
    switch (typeof v) {
      case "string": if ((st.n += v.length) > st.max) throw TOO_LARGE; return v;
      case "boolean": return v;
      case "number":
        if (v !== v) return { t: "n", v: "NaN" };
        if (v === Infinity) return { t: "n", v: "Infinity" };
        if (v === -Infinity) return { t: "n", v: "-Infinity" };
        if (v === 0 && 1 / v < 0) return { t: "n", v: "-0" };
        return v;
      case "undefined": return { t: "u" };
      case "bigint": return { t: "bi", v: v.toString() };
      case "object": break;
      default: throw UNSUPPORTED;
    }
    if (v === null) return null;
    if (st.seen.has(v)) return { t: "r", v: st.seen.get(v) };
    st.seen.set(v, st.seen.size);
    const k = call(toStr, v).slice(8, -1);
    switch (k) {
      case "Date": { const ms = v.getTime(); return { t: "d", v: ms === ms ? ms : null }; }
      case "RegExp": return { t: "re", s: v.source, f: v.flags };
      case "ArrayBuffer":
        if ((st.n += v.byteLength * 4 / 3) > st.max) throw TOO_LARGE;
        return { t: "ab", v: b64(new Uint8Array(v)) };
      case "Blob": case "File": {
        if ((st.n += v.size * 4 / 3) > st.max) throw TOO_LARGE;
        const n = k === "File" ? { t: "f", name: v.name, type: v.type, lm: v.lastModified, v: "" } : { t: "b", type: v.type, v: "" };
        st.blobs.push([n, v]);
        return n;
      }
      case "Map": {
        const n = { t: "m", v: [] };
        for (const [a, b] of v) n.v.push([enc(a, st), enc(b, st)]);
        return n;
      }
      case "Set": {
        const n = { t: "s", v: [] };
        for (const a of v) n.v.push(enc(a, st));
        return n;
      }
      case "Array": {
        if (v.length > st.max) throw TOO_LARGE;
        const n = { t: "a", v: [] };
        let items = 0;
        for (let i = 0; i < v.length; i++) {
          if (call(hasOwn, v, i)) { items++; n.v.push(enc(own(v, i).value, st)); } else { st.n += 8; n.v.push({ t: "h" }); }
          if (st.n > st.max) throw TOO_LARGE;
        }
        // Properties other than indexes would be lost.
        if (Object.keys(v).length !== items) throw UNSUPPORTED;
        return n;
      }
      case "Object": {
        const p = Object.getPrototypeOf(v);
        if (p !== Object.prototype && p !== null) throw UNSUPPORTED;
        const n = { t: "o", v: [] };
        for (const key of Object.keys(v)) {
          st.n += key.length;
          n.v.push([key, enc(own(v, key).value, st)]);
        }
        return n;
      }
    }
    if (ArrayBuffer.isView(v) && VIEWS.includes(k)) {
      if ((st.n += v.byteLength * 4 / 3) > st.max) throw TOO_LARGE;
      return { t: "ta", k, v: b64(new Uint8Array(v.buffer, v.byteOffset, v.byteLength)) };
    }
    throw UNSUPPORTED;
  };
  const CTORS = {};
  for (const name of VIEWS) if (typeof globalThis[name] === "function") CTORS[name] = globalThis[name];
  const define = (o, k, v) => Object.defineProperty(o, k, { value: v, writable: true, enumerable: true, configurable: true });
  // dec decodes what enc wrote; objs lists the objects made, in enc's order.
  const dec = (n, objs) => {
    if (n === null || typeof n !== "object") return n;
    switch (n.t) {
      case "u": return undefined;
      case "n": return n.v === "NaN" ? NaN : n.v === "Infinity" ? Infinity : n.v === "-Infinity" ? -Infinity : n.v === "-0" ? -0 : (() => { throw UNSUPPORTED; })();
      case "bi": return BigInt(n.v);
      case "r": if (typeof n.v !== "number" || !(n.v >= 0 && n.v < objs.length)) throw UNSUPPORTED; return objs[n.v];
      case "d": { const d = new Date(typeof n.v === "number" ? n.v : NaN); objs.push(d); return d; }
      case "re": { const r = new RegExp(String(n.s), String(n.f)); objs.push(r); return r; }
      case "ab": { const b = unb64(n.v).buffer; objs.push(b); return b; }
      case "ta": {
        const C = call(hasOwn, CTORS, n.k) ? CTORS[n.k] : null;
        if (!C) throw UNSUPPORTED;
        const u = unb64(n.v);
        const x = n.k === "DataView" ? new DataView(u.buffer) : new C(u.buffer, 0, u.byteLength / C.BYTES_PER_ELEMENT);
        objs.push(x);
        return x;
      }
      case "b": { const b = new Blob([unb64(n.v)], { type: String(n.type) }); objs.push(b); return b; }
      case "f": { const f = new File([unb64(n.v)], String(n.name), { type: String(n.type), lastModified: Number(n.lm) }); objs.push(f); return f; }
      case "m": { const m = new Map(); objs.push(m); for (const [a, b] of n.v) m.set(dec(a, objs), dec(b, objs)); return m; }
      case "s": { const s = new Set(); objs.push(s); for (const a of n.v) s.add(dec(a, objs)); return s; }
      case "a": {
        const a = new Array(n.v.length);
        objs.push(a);
        for (let i = 0; i < n.v.length; i++) {
          const e = n.v[i];
          if (!(e !== null && typeof e === "object" && e.t === "h")) define(a, i, dec(e, objs));
        }
        return a;
      }
      case "o": { const o = {}; objs.push(o); for (const [k, v] of n.v) define(o, String(k), dec(v, objs)); return o; }
    }
    throw UNSUPPORTED;
  };
  const req = (r) => new Promise((ok, fail) => { r.onsuccess = () => ok(r.result); r.onerror = () => fail(r.error); });
  const clip = (s) => String(s).slice(0, 200);
  // jsonBytes is the size of JSON text as the seed sends it: UTF-8, with
  // the line and paragraph separators escaped.
  const jsonBytes = (s) => {
    let n = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      if (c < 0x80) n += 1;
      else if (c < 0x800) n += 2;
      else if (c >= 0xd800 && c < 0xdc00 && i + 1 < s.length) { n += 4; i++; }
      else if (c === 0x2028 || c === 0x2029) n += 6;
      else n += 3;
    }
    return n;
  };
  // BATCH is how many records the capture reads at a time.
  const BATCH = 500;
`

// captureScript reads a page's state. Its argument: {idb, forms, scroll}
// (what to read), limits, and ms, the time it may take: it stops between
// object stores and between batches of records once that has passed, so a
// capture the agent gave up on ends in the page too. It returns a JSON
// string. Sizes are counted in the UTF-8 bytes of the JSON the seed sends.
const captureScript = `async function (o) {` + pageScriptPrelude + `
  const L = o.limits, end = Date.now() + Math.max(0, Number(o.ms) || 0), out = { origin: location.origin, href: location.href, skipped: [] };
  const late = () => Date.now() >= end;
  const skip = (item, what, reason, count) => out.skipped.push({ item, what: clip(what), reason, count: count || 1 });
  const getAttr = own(E, "getAttribute").value, hasAttr = own(E, "hasAttribute").value;
  if (o.idb) {
    const dbs = [];
    let budget = L.idbBytes, list = [];
    try { list = await indexedDB.databases(); } catch (e) { skip("indexeddb", "", "failed"); }
    for (const info of list) {
      const name = String(info.name);
      if (late()) { skip("indexeddb", name, "timeout"); continue; }
      if (dbs.length >= L.databases) { skip("indexeddb", name, "limit"); continue; }
      let db;
      try {
        db = await new Promise((ok, fail) => {
          const r = indexedDB.open(name);
          // The database went away since it was listed: opening it must not
          // create it in the source.
          r.onupgradeneeded = () => r.transaction.abort();
          r.onsuccess = () => ok(r.result);
          r.onerror = () => fail(r.error);
        });
      } catch (e) { skip("indexeddb", name, "failed"); continue; }
      // The page's own upgrade or delete of the database goes first.
      db.onversionchange = () => db.close();
      try {
        const d = { name, version: db.version, stores: [] };
        budget -= jsonBytes(JSON.stringify(name)) + 64;
        for (const sn of Array.from(db.objectStoreNames)) {
          const what = name + "/" + sn;
          if (late()) { skip("indexeddb", what, "timeout"); continue; }
          let os = db.transaction(sn, "readonly").objectStore(sn);
          const s = { name: sn, keyPath: os.keyPath, autoIncrement: os.autoIncrement, indexes: [], records: [] };
          for (const iname of Array.from(os.indexNames)) {
            const ix = os.index(iname);
            s.indexes.push({ name: iname, keyPath: ix.keyPath, unique: ix.unique, multiEntry: ix.multiEntry });
          }
          budget -= jsonBytes(JSON.stringify(s)) + 2;
          const count = await req(os.count());
          let tooLarge = 0, unsupported = 0, over = 0, read = 0, timedOut = false, range = null;
          while (read < L.records) {
            if (late()) { timedOut = true; break; }
            os = db.transaction(sn, "readonly").objectStore(sn);
            const want = Math.min(BATCH, L.records - read);
            const [keys, values] = await Promise.all([req(os.getAllKeys(range, want)), req(os.getAll(range, want))]);
            if (!keys.length) break;
            read += keys.length;
            range = IDBKeyRange.lowerBound(keys[keys.length - 1], true);
            for (let i = 0; i < keys.length; i++) {
              const st = { n: 0, max: Math.min(L.valueBytes, budget), seen: new Map(), blobs: [] };
              try {
                const rec = [enc(values[i], st)];
                if (os.keyPath === null) { st.seen = new Map(); rec.push(enc(keys[i], st)); }
                for (const [n, b] of st.blobs) n.v = b64(new Uint8Array(await b.arrayBuffer()));
                const size = jsonBytes(JSON.stringify(rec)) + 1;
                if (size > L.valueBytes) throw TOO_LARGE;
                if (size > budget) { over++; continue; }
                s.records.push(rec);
                budget -= size;
              } catch (e) {
                if (e === UNSUPPORTED) unsupported++;
                else if (e === TOO_LARGE && st.max < L.valueBytes) over++;
                else if (e === TOO_LARGE) tooLarge++;
                else unsupported++;
              }
            }
            if (keys.length < want) break;
          }
          const left = Math.max(0, count - read);
          if (tooLarge) skip("indexeddb", what, "too_large", tooLarge);
          if (unsupported) skip("indexeddb", what, "unsupported", unsupported);
          if (timedOut) skip("indexeddb", what, "timeout", Math.max(left, 1));
          if (over + (timedOut ? 0 : left) > 0) skip("indexeddb", what, "limit", over + (timedOut ? 0 : left));
          d.stores.push(s);
        }
        dbs.push(d);
      } catch (e) {
        skip("indexeddb", name, "failed");
      } finally {
        db.close();
      }
    }
    out.idb = dbs;
  }
  if (o.forms) {
    const SKIP = ["file", "hidden", "submit", "button", "reset", "image"];
    const PW = /pass|pwd|^pw$/i;
    const attr = (el, k) => call(getAttr, el, k);
    // Fields a page marks as secret: autocomplete names a password, a
    // one-time code or a card, or is off (on the field, or on its form
    // when the field does not say).
    const secretAC = (el) => {
      const a = attr(el, "autocomplete");
      if (a !== null && a.trim() !== "") {
        const t = a.toLowerCase().split(/\s+/);
        return t.some((x) => x === "off" || x === "current-password" || x === "new-password" || x === "one-time-code" || x.startsWith("cc-"));
      }
      const f = el.form, fa = f ? attr(f, "autocomplete") : null;
      return fa !== null && fa.trim().toLowerCase() === "off";
    };
    // A password a show-password toggle turned into text looks like any
    // text field: its whole form stays behind.
    const revealed = new Set();
    for (const el of call(qsa, document, "input")) {
      if (String(el.type) === "text" && attr(el, "autocomplete") === null &&
          [el.name, call(elId, el), attr(el, "placeholder"), attr(el, "aria-label")].some((x) => x && PW.test(String(x)))) revealed.add(el.form || el);
    }
    const ids = new Map();
    for (const el of call(qsa, document, "[id]")) { const id = call(elId, el); ids.set(id, (ids.get(id) || 0) + 1); }
    const path = (el) => {
      const id = call(elId, el);
      if (id && ids.get(id) === 1) return "#" + CSS.escape(id);
      const parts = [];
      for (let e = el; e && call(parentEl, e); e = call(parentEl, e)) {
        const tag = call(localName, e);
        let i = 1;
        for (let s = call(prevEl, e); s; s = call(prevEl, s)) if (call(localName, s) === tag) i++;
        parts.unshift(CSS.escape(tag) + ":nth-of-type(" + i + ")");
      }
      return ":root > " + parts.join(" > ");
    };
    const fields = [];
    let bytes = 0, limit = 0, secret = 0;
    for (const el of call(qsa, document, "input, textarea, select")) {
      const tag = call(localName, el), type = tag === "input" ? String(el.type) : tag;
      if (SKIP.includes(type)) continue;
      if (type === "password" || secretAC(el) || call(hasAttr, el, "data-openbase-skip") || revealed.has(el) || (el.form && revealed.has(el.form))) { secret++; continue; }
      let f;
      if (type === "checkbox" || type === "radio") {
        if (!el.checked && !el.defaultChecked) continue;
        f = { c: !!el.checked };
      } else if (tag === "select") {
        const sel = [];
        for (let i = 0; i < el.options.length; i++) if (el.options[i].selected) sel.push(i);
        f = { s: sel };
      } else {
        const v = String(el.value);
        if (v === "" && String(el.defaultValue) === "") continue;
        if (v.length > L.fieldBytes || jsonBytes(JSON.stringify(v)) > L.fieldBytes) { skip("forms", el.name || call(elId, el) || type, "too_large"); continue; }
        f = { v };
      }
      if (fields.length >= L.fields) { limit++; continue; }
      f.p = path(el); f.tag = tag; f.type = type; f.name = String(el.name || "");
      const size = jsonBytes(JSON.stringify(f)) + 1;
      if (bytes + size + 2 > L.formBytes) { limit++; continue; }
      bytes += size;
      fields.push(f);
    }
    if (secret) skip("forms", "", "sensitive", secret);
    if (limit) skip("forms", "", "limit", limit);
    out.forms = fields;
  }
  if (o.scroll && (window.scrollX || window.scrollY)) out.scroll = [window.scrollX, window.scrollY];
  return JSON.stringify(out);
}`

// restoreIDBScript writes a seed's databases in the fork's page of their
// origin, before the tab loads its real URL. Arguments: the expected
// origin, and the databases as the capture script's JSON text.
const restoreIDBScript = `async function (origin, text) {` + pageScriptPrelude + `
  const out = { databases: 0, records: 0, skipped: [] };
  const skip = (what, reason, count) => out.skipped.push({ item: "indexeddb", what: clip(what), reason, count: count || 1 });
  if (location.origin !== origin) return JSON.stringify({ error: "origin_changed" });
  const dbs = JSON.parse(text);
  if (!Array.isArray(dbs)) return JSON.stringify({ error: "invalid" });
  const have = new Set((await indexedDB.databases()).map((d) => d.name));
  for (const d of dbs) {
    const name = String(d.name);
    if (have.has(name)) { skip(name, "exists"); continue; }
    let db;
    try {
      db = await new Promise((ok, fail) => {
        const r = indexedDB.open(name, d.version);
        r.onupgradeneeded = () => {
          for (const s of d.stores) {
            const os = r.result.createObjectStore(String(s.name), { keyPath: s.keyPath, autoIncrement: !!s.autoIncrement });
            for (const ix of s.indexes) os.createIndex(String(ix.name), ix.keyPath, { unique: !!ix.unique, multiEntry: !!ix.multiEntry });
          }
        };
        r.onsuccess = () => ok(r.result);
        r.onerror = () => fail(r.error);
        r.onblocked = () => fail(new Error("blocked"));
      });
    } catch (e) { skip(name, "failed"); continue; }
    out.databases++;
    for (const s of d.stores) {
      if (!s.records.length) continue;
      let ok = 0, bad = 0;
      try {
        const tx = db.transaction(String(s.name), "readwrite"), os = tx.objectStore(String(s.name));
        for (const rec of s.records) {
          try {
            const v = dec(rec[0], []);
            const r = rec.length > 1 ? os.put(v, dec(rec[1], [])) : os.put(v);
            r.onsuccess = () => { ok++; };
            r.onerror = (e) => { e.preventDefault(); bad++; };
          } catch (e) { bad++; }
        }
        await new Promise((done) => { tx.oncomplete = done; tx.onabort = () => { bad += ok; ok = 0; done(); }; });
      } catch (e) { bad = s.records.length; ok = 0; }
      out.records += ok;
      if (bad) skip(name + "/" + s.name, "failed", bad);
    }
    db.close();
  }
  return JSON.stringify(out);
}`

// probeScript tells whether the fork's tab has loaded its page.
const probeScript = `function () {
  const rs = Reflect.apply(Object.getOwnPropertyDescriptor(Document.prototype, "readyState").get, document, []);
  return JSON.stringify({ state: rs, origin: location.origin, path: location.pathname });
}`

// restoreFormsScript sets the fields still to do and the scroll position.
// Arguments: the fields, the indexes still to do and the scroll position
// (or null); it returns the indexes it did not find.
const restoreFormsScript = `function (fields, todo, scroll) {` + pageScriptPrelude + `
  const left = [];
  let set = 0;
  // Every value is set before any event: a handler that acts on one field
  // (an auto-submit) sees the others in place. Only typed text gets an
  // event, input, as typing sends; no change, focus, blur or submit.
  const typed = [];
  const fire = (el) => { if (call(localName, el) === "textarea" || (call(localName, el) === "input" && el.type !== "checkbox" && el.type !== "radio")) typed.push(el); };
  for (const i of todo) {
    const f = fields[i];
    let el = null;
    try { el = call(qs, document, String(f.p)); } catch (e) { el = null; }
    const tag = el ? call(localName, el) : "";
    if (!el || tag !== f.tag || (tag === "input" ? String(el.type) : tag) !== f.type || String(el.name || "") !== f.name) { left.push(i); continue; }
    if ("c" in f) {
      if (el.checked !== !!f.c) { el.checked = !!f.c; fire(el); }
    } else if ("s" in f) {
      const want = new Set(Array.isArray(f.s) ? f.s : []);
      let changed = false;
      for (let j = 0; j < el.options.length; j++) {
        const on = want.has(j);
        if (el.options[j].selected !== on) { el.options[j].selected = on; changed = true; }
      }
      if (changed) fire(el);
    } else if (String(el.value) !== String(f.v)) {
      el.value = String(f.v);
      fire(el);
    }
    set++;
  }
  for (const el of typed) call(dispatch, el, new Event("input", { bubbles: true }));
  let scrolled = false;
  if (scroll) {
    window.scrollTo(Number(scroll[0]), Number(scroll[1]));
    scrolled = Math.abs(window.scrollX - scroll[0]) < 2 && Math.abs(window.scrollY - scroll[1]) < 2;
  }
  return JSON.stringify({ left, set, scrolled });
}`

// pageLimits are the capture script's limits.
type pageLimits struct {
	Records    int `json:"records"`
	ValueBytes int `json:"valueBytes"`
	IDBBytes   int `json:"idbBytes"`
	Databases  int `json:"databases"`
	Fields     int `json:"fields"`
	FieldBytes int `json:"fieldBytes"`
	FormBytes  int `json:"formBytes"`
}

// capturedPage is the capture script's answer. IndexedDB and Forms stay
// the script's JSON, carried as data.
type capturedPage struct {
	Origin    string               `json:"origin"`
	Href      string               `json:"href"`
	IndexedDB json.RawMessage      `json:"idb"`
	Forms     json.RawMessage      `json:"forms"`
	Scroll    *[2]float64          `json:"scroll"`
	Skipped   []contract.CarrySkip `json:"skipped"`
}

// pageConn is a CDP connection of its own, attached to one tab, for scripts
// that may wait on a page: when ctx ends the connection closes, and the
// browser-level connection the snapshot or seed uses is not affected.
type pageConn struct {
	*cdpConn
	session string
}

func dialPage(ctx context.Context, endpoint, target string) (*pageConn, error) {
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(2 * seedLimit)
	c := &cdpConn{conn: conn}
	var attach struct{ SessionID string }
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &attach); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	return &pageConn{cdpConn: c, session: attach.SessionID}, nil
}

func (p *pageConn) close() { _ = p.conn.CloseNow() }

// world makes an isolated world in the session's top frame.
func (c *cdpConn) world(ctx context.Context, session string) (int, error) {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := c.call(ctx, session, "Page.getFrameTree", map[string]any{}, &tree); err != nil {
		return 0, err
	}
	var w struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	err := c.call(ctx, session, "Page.createIsolatedWorld", map[string]any{"frameId": tree.FrameTree.Frame.ID, "worldName": pageWorld}, &w)
	return w.ExecutionContextID, err
}

// run calls one of the constant scripts in world with args (passed by
// value) and reads its answer, a JSON string, into out.
func (c *cdpConn) run(ctx context.Context, session string, world int, script string, out any, args ...any) error {
	argv := make([]map[string]any, len(args))
	for i, a := range args {
		argv[i] = map[string]any{"value": a}
	}
	var res struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := c.call(ctx, session, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": script, "executionContextId": world,
		"arguments": argv, "awaitPromise": true, "returnByValue": true, "silent": true}, &res); err != nil {
		return err
	}
	if res.ExceptionDetails != nil || res.Result.Type != "string" {
		return errors.New("page script failed")
	}
	var text string
	if err := json.Unmarshal(res.Result.Value, &text); err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), out)
}

// carrySkip makes a CarrySkip, its what made short text (contract.ClipWhat).
func carrySkip(item string, tab int, what, reason string, count int) contract.CarrySkip {
	return contract.CarrySkip{Item: item, Tab: tab, What: contract.ClipWhat(what), Reason: reason, Count: max(count, 1)}
}

// capturePage reads a tab's page state (carry) under origin, the tab's
// origin when its URL was read, by ctx's deadline. Its IndexedDB may use up
// idbBudget bytes and its fields formBudget. State read from another origin
// than origin (the tab moved on meanwhile) is dropped; fields and scroll
// read from another page of it too. IndexedDB and Forms come back in
// contract.CanonicalJSON form, their size the size the seed sends.
func capturePage(ctx context.Context, endpoint, target string, tab int, rawURL, origin string, carry []string, idbBudget, formBudget int) (capturedPage, error) {
	var out capturedPage
	p, err := dialPage(ctx, endpoint, target)
	if err != nil {
		return out, err
	}
	defer p.close()
	w, err := p.world(ctx, p.session)
	if err != nil {
		return out, err
	}
	ms := int64(10 * time.Second / time.Millisecond)
	if dl, ok := ctx.Deadline(); ok {
		ms = max(0, time.Until(dl.Add(-scriptMargin)).Milliseconds())
	}
	opts := map[string]any{
		"ms":  ms,
		"idb": slices.Contains(carry, contract.CarryIndexedDB), "forms": slices.Contains(carry, contract.CarryForms), "scroll": slices.Contains(carry, contract.CarryScroll),
		"limits": pageLimits{Records: contract.MaxCarryRecords, ValueBytes: contract.MaxCarryValueBytes, IDBBytes: idbBudget, Databases: contract.MaxCarryDatabases,
			Fields: contract.MaxCarryFields, FieldBytes: contract.MaxCarryFieldBytes, FormBytes: formBudget},
	}
	if err := p.run(ctx, p.session, w, captureScript, &out, opts); err != nil {
		return out, err
	}
	if len(out.Skipped) > contract.MaxCarrySkips {
		out.Skipped = out.Skipped[:contract.MaxCarrySkips]
	}
	for i, s := range out.Skipped {
		out.Skipped[i] = carrySkip(s.Item, tab, s.What, s.Reason, s.Count)
	}
	if out.Origin != origin {
		out = capturedPage{Skipped: []contract.CarrySkip{carrySkip("page", tab, "", "origin_changed", 1)}}
		return out, nil
	}
	if !samePage(out.Href, rawURL) {
		out.Skipped = append(out.Skipped, carrySkip("page", tab, "", "page_changed", 1))
		out.Forms, out.Scroll = nil, nil
	}
	if !jsonList(out.IndexedDB) || !jsonList(out.Forms) {
		return capturedPage{}, errors.New("invalid page state")
	}
	for _, raw := range []*json.RawMessage{&out.IndexedDB, &out.Forms} {
		if len(*raw) > 0 {
			if *raw, err = contract.CanonicalJSON(*raw); err != nil {
				return capturedPage{}, err
			}
		}
	}
	if isEmptyList(out.IndexedDB) {
		out.IndexedDB = nil
	}
	if isEmptyList(out.Forms) {
		out.Forms = nil
	}
	return out, nil
}

func jsonList(raw json.RawMessage) bool {
	return len(raw) == 0 || (raw[0] == '[' && json.Valid(raw))
}

func isEmptyList(raw json.RawMessage) bool { return string(raw) == "[]" }

// samePage compares two URLs without their fragments.
func samePage(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	ua.Fragment, ub.Fragment, ua.RawFragment, ub.RawFragment = "", "", "", ""
	return ua.String() == ub.String()
}

// restoredIDB is restoreIDBScript's answer.
type restoredIDB struct {
	Error     string               `json:"error"`
	Databases int                  `json:"databases"`
	Records   int                  `json:"records"`
	Skipped   []contract.CarrySkip `json:"skipped"`
}

// restoreIndexedDB writes a tab's databases in its session, which shows the
// agent's own page of origin.
func (c *cdpConn) restoreIndexedDB(ctx context.Context, session, origin string, tab int, dbs json.RawMessage, r *carriedReport) error {
	w, err := c.world(ctx, session)
	if err != nil {
		return err
	}
	var out restoredIDB
	if err := c.run(ctx, session, w, restoreIDBScript, &out, origin, string(dbs)); err != nil {
		return err
	}
	if out.Error != "" {
		r.skip(carrySkip(contract.CarryIndexedDB, tab, "", out.Error, 1))
		return nil
	}
	r.addIDB(out.Databases, out.Records)
	for _, s := range out.Skipped {
		r.skip(carrySkip(s.Item, tab, s.What, s.Reason, s.Count))
	}
	return nil
}

// formsTab is a fork's tab whose fields and scroll position are set once it
// loaded.
type formsTab struct {
	index  int
	target string
	url    string
	fields []json.RawMessage
	scroll *[2]float64
}

// restoreForms waits (formsLoadWait) for the tab to load its page, then
// sets its fields and scroll position, trying again for formsSettle while
// fields are missing or the page is too short to scroll. Nothing is set on
// a page of another origin or path than the source's.
func restoreForms(ctx context.Context, endpoint string, t formsTab, r *carriedReport) {
	ctx, cancel := context.WithTimeout(ctx, formsLoadWait+formsSettle+time.Second)
	defer cancel()
	fail := func(reason string) {
		if len(t.fields) > 0 {
			r.skip(carrySkip(contract.CarryForms, t.index, "", reason, len(t.fields)))
		}
		if t.scroll != nil {
			r.skip(carrySkip(contract.CarryScroll, t.index, "", reason, 1))
		}
	}
	want, err := url.Parse(t.url)
	if err != nil {
		fail("failed")
		return
	}
	p, err := dialPage(ctx, endpoint, t.target)
	if err != nil {
		fail("timeout")
		return
	}
	defer p.close()
	loadBy := time.Now().Add(formsLoadWait)
	w := 0
	for {
		var probe struct{ State, Origin, Path string }
		if w == 0 {
			if w, err = p.world(ctx, p.session); err != nil {
				fail("timeout")
				return
			}
		}
		if err := p.run(ctx, p.session, w, probeScript, &probe); err != nil {
			// The world went with the document it was made in.
			w = 0
		}
		loaded := w != 0 && probe.Path != seedPath && probe.Origin != "null" && probe.State == "complete"
		if loaded || (w != 0 && time.Now().After(loadBy) && probe.State != "loading" && probe.Path != seedPath) {
			if probe.Origin != want.Scheme+"://"+want.Host {
				fail("origin_changed")
				return
			}
			if probe.Path != want.EscapedPath() && (probe.Path != "/" || want.EscapedPath() != "") {
				fail("page_changed")
				return
			}
			break
		}
		if time.Now().After(loadBy) {
			fail("timeout")
			return
		}
		select {
		case <-ctx.Done():
			fail("timeout")
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	todo := make([]int, len(t.fields))
	for i := range todo {
		todo[i] = i
	}
	settleBy := time.Now().Add(formsSettle)
	scrolled := false
	for {
		var res struct {
			Left     []int `json:"left"`
			Set      int   `json:"set"`
			Scrolled bool  `json:"scrolled"`
		}
		var scroll any
		if t.scroll != nil && !scrolled {
			scroll = t.scroll
		}
		if err := p.run(ctx, p.session, w, restoreFormsScript, &res, t.fields, todo, scroll); err != nil {
			break
		}
		r.addFields(res.Set)
		todo = slices.DeleteFunc(res.Left, func(i int) bool { return i < 0 || i >= len(t.fields) })
		if res.Scrolled {
			scrolled = true
		}
		if (len(todo) == 0 && (t.scroll == nil || scrolled)) || time.Now().After(settleBy) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(todo) > 0 {
		r.skip(carrySkip(contract.CarryForms, t.index, "", "missing", len(todo)))
	}
	if t.scroll != nil {
		if scrolled {
			r.addScroll()
		} else {
			r.skip(carrySkip(contract.CarryScroll, t.index, "", "missing", 1))
		}
	}
}

// carriedReport collects a seed's Carried from goroutines.
type carriedReport struct {
	mu sync.Mutex
	c  contract.Carried
}

func newCarriedReport(seed contract.Seed, cookies int) *carriedReport {
	r := &carriedReport{c: contract.Carried{Cookies: cookies, Tabs: len(seed.Tabs), Skipped: []contract.CarrySkip{}}}
	for _, t := range seed.Tabs {
		r.c.LocalStorage += len(t.Local)
		r.c.SessionStorage += len(t.Session)
	}
	for _, item := range seed.Carry {
		switch item {
		case contract.CarryIndexedDB:
			r.c.IndexedDB = &contract.CarriedIDB{}
		case contract.CarryForms:
			r.c.Forms = &contract.CarriedFields{}
		case contract.CarryScroll:
			r.c.Scroll = &contract.CarriedScroll{}
		}
	}
	for _, s := range seed.Skipped {
		r.skip(s)
	}
	return r
}

func (r *carriedReport) skip(s contract.CarrySkip) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.c.Skipped) < contract.MaxCarrySkips {
		r.c.Skipped = append(r.c.Skipped, s)
	}
}

func (r *carriedReport) addIDB(dbs, records int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c.IndexedDB == nil {
		r.c.IndexedDB = &contract.CarriedIDB{}
	}
	r.c.IndexedDB.Databases += dbs
	r.c.IndexedDB.Records += records
}

func (r *carriedReport) addFields(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c.Forms == nil {
		r.c.Forms = &contract.CarriedFields{}
	}
	r.c.Forms.Fields += n
}

func (r *carriedReport) addScroll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c.Scroll == nil {
		r.c.Scroll = &contract.CarriedScroll{}
	}
	r.c.Scroll.Tabs++
}

func (r *carriedReport) result() contract.Carried {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.c
}
