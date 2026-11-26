// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/runtime/modal"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// TestModalControlPlane runs the control plane on the Modal runtime and goes
// through the public API: a session, a refused setting, and the experimental
// checkpoint and fork. It needs a Modal token, a published browser image
// (openbase modal image) and this machine's public address; CI has none of
// them and skips it with the reason.
func TestModalControlPlane(t *testing.T) {
	for _, k := range []string{"MODAL_TOKEN_ID", "OPENBASE_TEST_MODAL_IMAGE", "OPENBASE_TEST_MODAL_INBOUND"} {
		if os.Getenv(k) == "" {
			t.Skipf("Modal control-plane test skipped: %s is not set (needs a Modal token, a published browser image and this machine's public CIDR)", k)
		}
	}
	f := newModalStack(t)

	t.Run("session over the Modal tunnel", func(t *testing.T) {
		b := f.create(t, f.key, "{}")
		c := dial(t, b.ConnectURL)
		var v struct{ Product string }
		cdp(t, c, "Browser.getVersion", map[string]any{}, "", &v)
		if !strings.Contains(v.Product, "Chrome") {
			t.Fatalf("product %q", v.Product)
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
		f.release(t, f.key, b.ID)
	})

	t.Run("setting the runtime cannot enforce is a 400", func(t *testing.T) {
		r := f.json(t.Context(), "POST", "/v1/sessions", f.key, `{"proxies":[{"type":"external","server":"http://10.1.2.3:3128"}]}`)
		r.expect(t, 400, nil)
		var e struct{ Message string }
		_ = json.Unmarshal(r.data, &e)
		if !strings.Contains(e.Message, "private") {
			t.Fatalf("message %q does not say why", e.Message)
		}
	})

	t.Run("checkpoint and fork 5", func(t *testing.T) {
		src := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"recordSession":false}}`)
		c := dial(t, src.ConnectURL)
		page := attachPage(t, c, "https://example.com/")
		evalString(t, c, page, `window.counter = 41; document.cookie = "fork=yes; max-age=3600"; localStorage.setItem("fork", "kept"); "ok"`)
		_ = c.Close(websocket.StatusNormalClosure, "")

		var ck struct {
			ID          string
			SessionID   string
			SourceEnded bool
		}
		t0 := time.Now()
		f.json(t.Context(), "POST", "/v1/x/sessions/"+src.ID+"/checkpoint", f.key, "").expect(t, 201, &ck)
		t.Logf("checkpoint %v", time.Since(t0))
		if ck.ID == "" || ck.SessionID != src.ID || !ck.SourceEnded {
			t.Fatalf("checkpoint %+v", ck)
		}
		f.waitStatus(t, src, store.Completed, "", 30*time.Second)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+src.ID+"/checkpoint", f.key, "").expect(t, 409, nil)

		f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck.ID+"/fork", f.key, `{"count":0}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", "/v1/x/checkpoints/ckpt_missing/fork", f.key, `{"count":1}`).expect(t, 404, nil)
		f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck.ID+"/fork", f.otherKey, `{"count":1}`).expect(t, 404, nil)

		var forks struct {
			Sessions []browser
			Failed   int
		}
		t1 := time.Now()
		f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck.ID+"/fork", f.key, `{"count":5}`).expect(t, 201, &forks)
		t.Logf("fork-5 running %v", time.Since(t1))
		if len(forks.Sessions) != 5 || forks.Failed != 0 {
			t.Fatalf("forks %d failed %d", len(forks.Sessions), forks.Failed)
		}
		conns := make([]*websocket.Conn, 5)
		pages := make([]string, 5)
		for i, b := range forks.Sessions {
			if b.Status != store.Running || b.ID == src.ID {
				t.Fatalf("fork %d: %+v", i, b)
			}
			conns[i] = dial(t, b.ConnectURL)
			pages[i] = attachPage(t, conns[i], "")
			if got := evalString(t, conns[i], pages[i], `[window.counter, document.cookie, localStorage.getItem("fork")].join("|")`); got != "41|fork=yes|kept" {
				t.Fatalf("fork %d state %q", i, got)
			}
			evalString(t, conns[i], pages[i], fmt.Sprintf(`window.counter = %d; localStorage.setItem("fork", "f%d"); "ok"`, 100+i, i))
		}
		for i := range conns {
			want := fmt.Sprintf("%d|f%d", 100+i, i)
			if got := evalString(t, conns[i], pages[i], `window.counter + "|" + localStorage.getItem("fork")`); got != want {
				t.Errorf("fork %d after diverging: %q, want %q", i, got, want)
			}
		}
		var view struct{ Forks []string }
		f.json(t.Context(), "GET", "/v1/x/checkpoints/"+ck.ID, f.key, "").expect(t, 200, &view)
		if len(view.Forks) != 5 {
			t.Fatalf("checkpoint lists %d forks", len(view.Forks))
		}
		f.json(t.Context(), "GET", "/v1/x/checkpoints/"+ck.ID, f.otherKey, "").expect(t, 404, nil)
		f.json(t.Context(), "DELETE", "/v1/x/checkpoints/"+ck.ID, f.otherKey, "").expect(t, 404, nil)
		for i, b := range forks.Sessions {
			_ = conns[i].Close(websocket.StatusNormalClosure, "")
			f.release(t, f.key, b.ID)
		}
		f.json(t.Context(), "DELETE", "/v1/x/checkpoints/"+ck.ID, f.key, "").expect(t, 204, nil)
		f.json(t.Context(), "GET", "/v1/x/checkpoints/"+ck.ID, f.key, "").expect(t, 404, nil)
		f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck.ID+"/fork", f.key, `{"count":1}`).expect(t, 404, nil)
		f.json(t.Context(), "DELETE", "/v1/x/checkpoints/"+ck.ID, f.key, "").expect(t, 404, nil)
	})
}

// attachPage attaches to the first page (navigating it when url is set) and
// returns the CDP session ID.
func attachPage(t *testing.T, c *websocket.Conn, url string) string {
	t.Helper()
	var targets struct {
		TargetInfos []struct{ TargetID, Type string }
	}
	cdp(t, c, "Target.getTargets", map[string]any{}, "", &targets)
	for _, ti := range targets.TargetInfos {
		if ti.Type != "page" {
			continue
		}
		var attach struct{ SessionID string }
		cdp(t, c, "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, "", &attach)
		if url != "" {
			cdp(t, c, "Page.navigate", map[string]any{"url": url}, attach.SessionID, nil)
			for deadline := time.Now().Add(30 * time.Second); evalString(t, c, attach.SessionID, "document.readyState") != "complete"; {
				if time.Now().After(deadline) {
					t.Fatal("page did not load")
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		return attach.SessionID
	}
	t.Fatal("no page target")
	return ""
}

func evalString(t *testing.T, c *websocket.Conn, session, expr string) string {
	t.Helper()
	var r struct {
		Result struct{ Value any }
	}
	cdp(t, c, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, session, &r)
	return fmt.Sprint(r.Result.Value)
}

// freePort finds a free local port in the range the shared test host
// reserves for this runtime's runs (18900-18999), or any port elsewhere.
func freePort(t *testing.T) string {
	t.Helper()
	lc := net.ListenConfig{}
	for p := 18900; p < 19000; p++ {
		ln, err := lc.Listen(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			addr := ln.Addr().String()
			_ = ln.Close()
			return addr
		}
	}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

func newModalStack(t *testing.T) *stack {
	t.Helper()
	db, dsn := storetest.Postgres(t)
	addr, internal := freePort(t), ""
	for internal == "" || internal == addr {
		internal = freePort(t)
		if internal == addr {
			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr) // hold addr while finding another
			if err != nil {
				t.Fatal(err)
			}
			internal = freePort(t)
			_ = ln.Close()
		}
	}
	f := &stack{ctx: t.Context(), db: db, dsn: dsn, base: "http://" + addr, secret: uuid.NewString()}
	var err error
	if f.key, err = auth.NewAPIKey(); err != nil {
		t.Fatal(err)
	}
	run := "itest-cp-" + uuid.NewString()[:8]
	app := envOr("OPENBASE_TEST_MODAL_APP", "openbase-itest") // a separate app keeps a run's cost visible in modal billing report
	for k, v := range map[string]string{
		"OPENBASE_RUNTIME": "modal", "OPENBASE_MODAL_IMAGE": os.Getenv("OPENBASE_TEST_MODAL_IMAGE"),
		"OPENBASE_MODAL_INBOUND_CIDRS": os.Getenv("OPENBASE_TEST_MODAL_INBOUND"), "OPENBASE_MODAL_SNAPSHOTS": "true",
		"OPENBASE_MODAL_ENVIRONMENT": os.Getenv("OPENBASE_TEST_MODAL_ENVIRONMENT"), "OPENBASE_MODAL_APP": app,
		"OPENBASE_MODAL_INSTALLATION": "openbase-itest", "OPENBASE_MODAL_RUN": run, "OPENBASE_MODAL_MAX_LIFETIME": "15m",
		// Sessions here never call back, so the internal URL need not resolve.
		"OPENBASE_INTERNAL_URL": "https://control.openbase.invalid", "OPENBASE_INTERNAL_LISTEN_ADDR": internal,
		"OPENBASE_LISTEN_ADDR": addr, "OPENBASE_PUBLIC_URL": f.base, "OPENBASE_CONNECT_URL": "",
		"OPENBASE_DATABASE_URL": dsn, "OPENBASE_BOOTSTRAP_API_KEY": f.key, "OPENBASE_SECRET_KEY": f.secret,
		"OPENBASE_BLOB_DIR": t.TempDir(), "OPENBASE_DEFAULT_CONCURRENCY": envOr("OPENBASE_TEST_MODAL_CONCURRENCY", "8"), "OPENBASE_DISCONNECT_GRACE": "800ms",
	} {
		t.Setenv(k, v)
	}
	t.Cleanup(func() {
		if f.stop != nil {
			f.stop()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		api, err := modal.Connect(ctx, os.Getenv("OPENBASE_TEST_MODAL_ENVIRONMENT"), app, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer api.Close()
		if n, err := modal.Sweep(ctx, api, "openbase-itest", run); err != nil || n > 0 {
			t.Logf("cleanup swept %d sandboxes (error %v)", n, err)
		}
	})
	f.start(t)
	p, err := db.Authenticate(t.Context(), auth.Digest(f.key))
	if err != nil {
		t.Fatal(err)
	}
	f.project = p.ID
	f.otherProject = cli(t, "projects", "create", "--name", "second")
	f.otherKey = cli(t, "keys", "create", "--project", f.otherProject, "--name", "second")
	return f
}
