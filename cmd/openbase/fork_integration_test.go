// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// forkPage keeps its sign-in in IndexedDB, like apps that use Firebase
// Auth. Its first script reads IndexedDB before anything else: on a page
// that has none it writes it (the source); otherwise it records what it
// found (a fork), so the fork shows whether its databases were there before
// the page's own code first read them.
const forkPage = `<!doctype html><html><head><meta charset=utf-8><title>fork</title><script>
(async () => {
  const root = document.documentElement;
  const req = (r) => new Promise((ok, no) => { r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });
  try {
    const list = await indexedDB.databases();
    if (list.some((d) => d.name === "app")) {
      const db = await req(indexedDB.open("app"));
      const tx = db.transaction(["auth", "vals", "rows"]);
      const user = await req(tx.objectStore("auth").get("u1"));
      const v = {};
      const keys = await req(tx.objectStore("vals").getAllKeys()), all = await req(tx.objectStore("vals").getAll());
      keys.forEach((k, i) => { v[k] = all[i]; });
      const rows = await req(tx.objectStore("rows").count());
      root.dataset.types = [user.at instanceof Date && user.at.getTime() === 5, v.bytes instanceof Uint8Array && v.bytes[2] === 3,
        v.map instanceof Map && v.map.get("k") === "v", v.big === 5n, "undef" in v && v.undef === undefined, rows === 200].join();
      root.dataset.firstRead = "found:" + user.email;
      db.close();
    } else {
      root.dataset.firstRead = "empty";
      const open = indexedDB.open("app", 2);
      open.onupgradeneeded = () => {
        open.result.createObjectStore("auth", { keyPath: "uid" });
        open.result.createObjectStore("vals");
        open.result.createObjectStore("rows", { autoIncrement: true });
      };
      const db = await req(open);
      const tx = db.transaction(["auth", "vals", "rows"], "readwrite");
      tx.objectStore("auth").put({ uid: "u1", email: "a@b.test", at: new Date(5) });
      const vals = tx.objectStore("vals");
      vals.put(new Uint8Array([1, 2, 3]), "bytes"); vals.put(new Map([["k", "v"]]), "map"); vals.put(5n, "big"); vals.put(undefined, "undef");
      for (let i = 0; i < 200; i++) tx.objectStore("rows").put({ i, text: "row " + i });
      await new Promise((ok) => { tx.oncomplete = ok; });
      db.close();
    }
  } catch (e) { root.dataset.firstRead = "error:" + e; }
  root.dataset.state = "ready";
})();
</script></head><body style="height:5000px"><input id="q" name="q"><textarea name="t"></textarea><input type="checkbox" name="c"></body></html>`

type forkAnswer struct {
	SourceID string
	Sessions []struct {
		browser
		Carried *struct {
			Cookies   int
			IndexedDB *struct{ Databases, Records int }
			Forms     *struct{ Fields int }
			Scroll    *struct{ Tabs int }
			Skipped   []map[string]any
		}
	}
	Failed int
	Error  string
}

// TestLiveForkQueueStreamCarry: a fork larger than the start cap waits for
// slots and starts whole in one call; a streamed fork answers each fork as
// it is ready; a fork carries the source's IndexedDB (in place before the
// page's first read), typed form text and scroll position. It logs the fork
// call's time with and without the page state and the source's longest
// main-thread gap during a fork.
func TestLiveForkQueueStreamCarry(t *testing.T) {
	network := "openbase-fork-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=fork", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	site := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, forkPage)
	})}
	go func() { _ = site.Serve(ln) }()
	t.Cleanup(func() { _ = site.Close() })
	page := "http://" + ln.Addr().String() + "/app"
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "40")
	t.Setenv("OPENBASE_MAX_STARTING", "3")
	pool := 10
	t.Setenv("OPENBASE_WARM_POOL_SIZE", fmt.Sprint(pool))
	f := newStackOn(t, network)

	src := f.create(t, f.key, `{"keepAlive":true}`)
	defer f.release(t, f.key, src.ID)
	conn := dial(t, src.ConnectURL)
	session := attachPage(t, conn, page)
	waitPageReady(t, conn, session)
	if got := evalString(t, conn, session, "document.documentElement.dataset.firstRead"); got != "empty" {
		t.Fatalf("source's first read: %s", got)
	}
	evalString(t, conn, session, `(() => { document.querySelector("#q").value = "half-typed query"; document.querySelector("textarea").value = "draft\nline two";
		document.querySelector("input[type=checkbox]").checked = true; window.scrollTo(0, 2100); return "ok"; })()`)
	heartbeat := func() {
		evalString(t, conn, session, `(() => { window.__gap = 0; let last = performance.now(); clearInterval(window.__beat);
			window.__beat = setInterval(() => { const n = performance.now(); window.__gap = Math.max(window.__gap, n - last); last = n; }, 5); return "ok"; })()`)
	}

	fork := func(t *testing.T, body string) (forkAnswer, time.Duration) {
		t.Helper()
		var out forkAnswer
		began := time.Now()
		f.json(t.Context(), "POST", "/v1/sessions/"+src.ID+"/fork", f.key, body).expect(t, 201, &out)
		return out, time.Since(began)
	}
	releaseAll := func(t *testing.T, ids []string) {
		t.Helper()
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Go(func() {
				r := f.json(context.WithoutCancel(t.Context()), "POST", "/v1/sessions/"+id, f.key, `{"status":"REQUEST_RELEASE"}`)
				if r.err != nil || r.status != 200 {
					t.Errorf("release %s: HTTP %d %v", id, r.status, r.err)
				}
			})
		}
		wg.Wait()
	}
	ids := func(a forkAnswer) []string {
		out := make([]string, len(a.Sessions))
		for i, s := range a.Sessions {
			out[i] = s.ID
		}
		return out
	}

	// By default a fork carries IndexedDB and scroll; form fields only
	// when asked for.
	for _, c := range []struct{ name, body, q, note, box string }{
		{"default carry", `{"count":1}`, "", "", "false"},
		{"with forms", `{"count":1,"carry":["indexeddb","forms","scroll"]}`, "half-typed query", "draft\nline two", "true"},
	} {
		t.Run("a fork carries IndexedDB and scroll: "+c.name, func(t *testing.T) {
			waitWarm(t, f, 1)
			out, took := fork(t, c.body)
			defer releaseAll(t, ids(out))
			if len(out.Sessions) != 1 || out.Failed != 0 {
				t.Fatalf("fork: %+v", out)
			}
			cr := out.Sessions[0].Carried
			if cr == nil || cr.IndexedDB == nil || cr.IndexedDB.Databases != 1 || cr.IndexedDB.Records != 205 || cr.Scroll == nil || cr.Scroll.Tabs != 1 ||
				(c.q == "") != (cr.Forms == nil) || (cr.Forms != nil && cr.Forms.Fields != 3) {
				t.Fatalf("carried %+v", cr)
			}
			t.Logf("fork(1) %s answered in %s", c.name, took.Round(time.Millisecond))
			fc := dial(t, out.Sessions[0].ConnectURL)
			fs := attachPrefix(t, fc, page)
			waitPageReady(t, fc, fs)
			for expr, want := range map[string]string{
				"document.documentElement.dataset.firstRead":                     "found:a@b.test",
				"document.documentElement.dataset.types":                         "true,true,true,true,true,true",
				`document.querySelector("#q").value`:                             c.q,
				`document.querySelector("textarea").value`:                       c.note,
				`String(document.querySelector("input[type=checkbox]").checked)`: c.box,
				"String(Math.round(window.scrollY))":                             "2100",
			} {
				if got := evalString(t, fc, fs, expr); got != want {
					t.Errorf("fork: %s = %q, want %q", expr, got, want)
				}
			}
		})
	}

	t.Run("fork time with and without page state", func(t *testing.T) {
		for _, n := range []int{1, 10} {
			for _, carry := range []string{`[]`, `null`} {
				waitWarm(t, f, n)
				heartbeat()
				out, took := fork(t, fmt.Sprintf(`{"count":%d,"carry":%s}`, n, carry))
				gap := evalString(t, conn, session, "String(Math.round(window.__gap))")
				if len(out.Sessions) != n || out.Failed != 0 {
					t.Fatalf("fork(%d) carry %s: %+v", n, carry, out)
				}
				label := carry
				if carry == "null" {
					label = "default"
				}
				t.Logf("fork(%d) carry=%s from a warm pool: answered in %s; source longest main-thread gap %s ms", n, label, took.Round(time.Millisecond), gap)
				releaseAll(t, ids(out))
			}
		}
	})

	t.Run("a streamed fork answers each fork as it is ready", func(t *testing.T) {
		waitWarm(t, f, pool)
		n := pool + 4
		req, err := http.NewRequestWithContext(t.Context(), "POST", f.base+"/v1/sessions/"+src.ID+"/fork", strings.NewReader(fmt.Sprintf(`{"count":%d,"carry":[]}`, n)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-BB-API-Key", f.key)
		req.Header.Set("Accept", "application/x-ndjson")
		began := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != 201 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatalf("HTTP %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		var at []time.Duration
		var started, connects []string
		var summary map[string]any
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Fatalf("line %q: %v", sc.Text(), err)
			}
			if _, ok := m["sourceId"]; ok {
				summary = m
				continue
			}
			if m["status"] != "RUNNING" || m["connectUrl"] == nil || m["carried"] == nil {
				t.Fatalf("fork line %v", m)
			}
			at = append(at, time.Since(began))
			started = append(started, m["id"].(string))
			connects = append(connects, m["connectUrl"].(string))
		}
		defer releaseAll(t, started)
		if len(started) != n || summary == nil || summary["failed"] != float64(0) || summary["sourceId"] != src.ID {
			t.Fatalf("%d forks streamed, summary %v", len(started), summary)
		}
		t.Logf("stream of %d (pool %d, start cap 3): first fork at %s, last at %s", n, pool, at[0].Round(time.Millisecond), at[n-1].Round(time.Millisecond))
		if at[0] > at[n-1]/2 {
			t.Fatalf("first fork at %s, last at %s: the warm forks waited for the cold ones", at[0], at[n-1])
		}
		// Each streamed fork is usable at once.
		c := dial(t, connects[0])
		cdp(t, c, "Browser.getVersion", map[string]any{}, "", nil)
	})

	t.Run("a fork above the start cap waits for slots", func(t *testing.T) {
		// The default waitSec (30 s).
		out, took := fork(t, `{"count":20,"carry":[]}`)
		releaseAll(t, ids(out))
		t.Logf("fork(20) under OPENBASE_MAX_STARTING=3 (pool %d): one call, %s, %d started, %d failed", pool, took.Round(time.Millisecond), len(out.Sessions), out.Failed)
		if len(out.Sessions) != 20 || out.Failed != 0 || out.Error != "" {
			t.Fatalf("fork(20) under OPENBASE_MAX_STARTING=3: %d started, %d failed (%s)", len(out.Sessions), out.Failed, out.Error)
		}
		// Without a wait, the answer is as before: the forks the cap refuses fail.
		out, _ = fork(t, `{"count":12,"carry":[],"waitSec":0}`)
		releaseAll(t, ids(out))
		if out.Failed == 0 || len(out.Sessions)+out.Failed != 12 || !strings.Contains(out.Error, "starting") {
			t.Fatalf("waitSec 0: %d started, %d failed (%s)", len(out.Sessions), out.Failed, out.Error)
		}
	})
	// The source is still up. A new connection: the first one was not read
	// while the forks above ran, so the gateway's keepalive may have closed it.
	cdp(t, dial(t, src.ConnectURL), "Browser.getVersion", map[string]any{}, "", nil)
	f.json(t.Context(), "POST", "/v1/sessions/"+src.ID+"/fork", f.key, `{"carry":["heap"]}`).expect(t, 400, nil)
	f.json(t.Context(), "POST", "/v1/sessions/"+src.ID+"/fork", f.key, `{"waitSec":301}`).expect(t, 400, nil)
}

func waitPageReady(t *testing.T, c *websocket.Conn, session string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); evalString(t, c, session, "document.documentElement.dataset.state") != "ready"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("page did not get ready")
		}
	}
}

// attachPrefix attaches to the page target whose URL starts with prefix.
func attachPrefix(t *testing.T, c *websocket.Conn, prefix string) string {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var targets struct {
			TargetInfos []struct{ TargetID, Type, URL string }
		}
		cdp(t, c, "Target.getTargets", map[string]any{}, "", &targets)
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" && strings.HasPrefix(ti.URL, prefix) {
				var attach struct{ SessionID string }
				cdp(t, c, "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, "", &attach)
				return attach.SessionID
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no page at %s: %+v", prefix, targets.TargetInfos)
		}
	}
}

// waitWarm waits until the warm pool has n ready browsers.
func waitWarm(t *testing.T, f *stack, n int) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		var ready int
		if err := db.QueryRow(t.Context(), "SELECT count(*) FROM warm_sandboxes WHERE state='ready'").Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("warm pool has %d ready, want %d", ready, n)
		}
	}
}
