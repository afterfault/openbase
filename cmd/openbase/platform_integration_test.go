// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/webhook"
)

// fixtureServer is the target the platform tests fetch, invoke against and
// deliver webhooks to. It runs in its own container on the session network,
// so the egress policy allows exactly its /32 and nothing on the host.
const fixtureServer = `
const http = require("http");
const hooks = [];
let flaky = 0;
http.createServer((q, s) => {
  const chunks = [];
  q.on("data", (c) => chunks.push(c));
  q.on("end", () => {
    const u = q.url;
    if (u === "/page") {
      s.setHeader("content-type", "text/html; charset=utf-8");
      s.setHeader("x-fixture", "yes");
      s.end("<html><head><title>Fixture page</title></head><body><h1>Hello fixture</h1><p>Some <a href=\"/next\">linked</a> text.</p></body></html>");
    } else if (u === "/loop") {
      s.writeHead(302, { location: "/loop" }); s.end();
    } else if (u === "/hop") {
      s.writeHead(302, { location: "/page" }); s.end();
    } else if (u === "/big") {
      s.setHeader("content-type", "text/plain"); s.end("a".repeat(3 << 20));
    } else if (u === "/slow") {
      setTimeout(() => s.end("late"), 60000);
    } else if (u === "/json") {
      s.setHeader("content-type", "application/json"); s.end("{\"from\":\"fixture\"}");
    } else if (u.startsWith("/hook/")) {
      hooks.push({ path: u, headers: q.headers, body: Buffer.concat(chunks).toString() });
      if (u === "/hook/flaky" && flaky++ === 0) { s.statusCode = 500; s.end("try again"); } else { s.end("ok"); }
    } else if (u === "/hooks") {
      s.setHeader("content-type", "application/json"); s.end(JSON.stringify(hooks));
    } else { s.statusCode = 404; s.end("missing"); }
  });
}).listen(8000);
`

// functionSource is the project "openbase functions deploy" uploads.
const functionSource = `import { defineFn } from "@browserbasehq/sdk-functions";
import { chromium } from "playwright-core";
import { createHash } from "node:crypto";
import net from "node:net";
import { z } from "zod";

defineFn("visit", async (ctx, params) => {
  const browser = await chromium.connectOverCDP(ctx.session.connectUrl);
  const context = browser.contexts()[0] ?? (await browser.newContext());
  const page = context.pages()[0] ?? (await context.newPage());
  await page.goto(params.url);
  const title = await page.title();
  const fetched = await (await fetch(params.json)).json();
  console.log("visited " + params.url + " with token " + ctx.secrets.TOKEN);
  return { title, fetched, session: ctx.session.id, token: createHash("sha256").update(ctx.secrets.TOKEN ?? "").digest("hex") };
}, { parametersSchema: z.object({ url: z.string(), json: z.string() }) });

defineFn("leak", async (ctx) => {
  const pem = ctx.secrets.PEM ?? "";
  console.log(pem);
  console.error("as json " + JSON.stringify({ key: pem }));
  console.log("as base64 " + Buffer.from(pem).toString("base64"));
  console.log("as url https://x.example/?k=" + encodeURIComponent(pem));
  const big = "é🙂漢字".repeat(60000);
  return { big, size: big.length };
});

defineFn("boom", async () => { throw new TypeError("kaboom"); });

defineFn("hang", async () => { await new Promise(() => setInterval(() => {}, 1000)); });

defineFn("hog", async () => {
  const keep = [];
  for (;;) { keep.push(Buffer.alloc(32 << 20, 1)); await new Promise((r) => setImmediate(r)); }
});

defineFn("probe", async (_ctx, params) => {
  const out = [];
  for (const url of params.urls) {
    try {
      const r = await fetch(url, { signal: AbortSignal.timeout(8000) });
      out.push({ url, ok: r.ok, status: r.status });
    } catch (e) {
      out.push({ url, ok: false, error: String(e) });
    }
  }
  const direct = await new Promise((resolve) => {
    const s = net.connect({ host: params.host, port: params.port, timeout: 3000 });
    s.on("connect", () => { s.destroy(); resolve(true); });
    s.on("error", () => resolve(false));
    s.on("timeout", () => { s.destroy(); resolve(false); });
  });
  const allowed = await fetch(params.allowed).then((r) => r.status, (e) => String(e));
  return { out, direct, allowed };
});
`

type fetched struct {
	ID, Content, ContentType, Encoding, Screenshot string
	StatusCode                                     int
	Headers                                        map[string]string
}

type invocation struct {
	ID, Status, SessionID, VersionID string
	Results                          json.RawMessage
	Cause                            *struct{ Code, Message string }
}

type hook struct {
	Path    string
	Headers map[string]string
	Body    string
}

type delivered struct {
	ID, Type string
	Data     map[string]any
}

func (h hook) event() (e delivered) {
	_ = json.Unmarshal([]byte(h.Body), &e)
	return e
}

// fakePEM is a PEM block with a random body, shaped like a private key, for
// checking that a multi-line secret never reaches function logs.
func fakePEM(t *testing.T) string {
	t.Helper()
	body := make([]byte, 900)
	if _, err := rand.Read(body); err != nil {
		t.Fatal(err)
	}
	enc := base64.StdEncoding.EncodeToString(body)
	var b strings.Builder
	b.WriteString("-----BEGIN PRIVATE KEY-----\n")
	for len(enc) > 64 {
		b.WriteString(enc[:64] + "\n")
		enc = enc[64:]
	}
	b.WriteString(enc + "\n-----END PRIVATE KEY-----\n")
	return b.String()
}

func dockerIP(t *testing.T, id string) string {
	t.Helper()
	return command(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id)
}

func waitHTTP(t *testing.T, raw string, wait time.Duration) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		resp, err := http.Get(raw) // #nosec G107 -- test fixture address.
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s did not come up", raw)
}

// obj renders a JSON request body from Go values.
func obj(t *testing.T, v map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fixtureHooks(t *testing.T, base string, want func([]hook) bool) []hook {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		resp, err := http.Get(base + "/hooks") // #nosec G107 -- test fixture address.
		if err != nil {
			t.Fatal(err)
		}
		var got []hook
		err = json.NewDecoder(resp.Body).Decode(&got)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if want(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("webhook deliveries never arrived: %d recorded", len(got))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func TestPlatform(t *testing.T) {
	fnImage := config.IntegrationFunctionImage()
	command(t, "image", "inspect", "--format", "{{.Id}}", fnImage)
	network := "openbase-p4-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=p4", network)
	fixture := command(t, "run", "-d", "--name", "openbase-p4-fixture-"+uuid.NewString()[:8], "--label", "openbase.network="+network,
		"--network", network, "--read-only", "--cap-drop", "ALL", "--user", "10001:10001", "--memory", "128m", "--entrypoint", "node", fnImage, "-e", fixtureServer)
	ip := dockerIP(t, fixture)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	base := "http://" + net.JoinHostPort(ip, "8000")
	internal := "http://" + net.JoinHostPort(gw, "8081")
	waitHTTP(t, base+"/json", 30*time.Second)
	env := map[string]string{
		"OPENBASE_EGRESS_ALLOW": ip + "/32", "OPENBASE_FUNCTION_IMAGE": fnImage, "OPENBASE_FUNCTION_MEMORY": "256m",
		"OPENBASE_FUNCTION_MAX_DURATION": "40s", "OPENBASE_FETCH_MAX_BYTES": "1m", "OPENBASE_WEBHOOK_ALLOW_HTTP": "true", "OPENBASE_FUNCTIONS_ENABLED": "true",
		"OPENBASE_WEBHOOK_RETRY_BASE": "1s", "OPENBASE_WEBHOOK_MAX_ATTEMPTS": "3", "OPENBASE_SEARCH_URL": "",
	}
	searx := os.Getenv("OPENBASE_TEST_SEARXNG_IMAGE")
	if searx != "" {
		root, err := filepath.Abs("../../deploy/compose/searxng")
		if err != nil {
			t.Fatal(err)
		}
		id := command(t, "run", "-d", "--name", "openbase-p4-searxng-"+uuid.NewString()[:8], "--label", "openbase.network="+network, "--network", network,
			"--memory", "512m", "-e", "SEARXNG_SECRET="+uuid.NewString(), "-v", root+":/etc/searxng:ro", searx)
		env["OPENBASE_SEARCH_URL"] = "http://" + net.JoinHostPort(dockerIP(t, id), "8080")
		waitHTTP(t, env["OPENBASE_SEARCH_URL"]+"/healthz", 90*time.Second)
	}
	// The fixtures are containers on the session network, which a session on
	// a network of its own cannot reach (docs/security-model.md).
	env["OPENBASE_SESSION_NETWORKS"] = "shared"
	for k, v := range env {
		t.Setenv(k, v)
	}
	f := newStackOn(t, network)
	_, publicPort, _ := net.SplitHostPort(strings.TrimPrefix(f.base, "http://"))
	post := func(t *testing.T, path, key string, body map[string]any, code int, dst any) result {
		t.Helper()
		r := f.json(t.Context(), "POST", path, key, obj(t, body))
		r.expect(t, code, dst)
		return r
	}

	t.Run("fetch over http", func(t *testing.T) {
		var res fetched
		r := post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/page", "engine": "http", "format": "markdown"}, 200, &res)
		if res.StatusCode != 200 || r.header.Get("X-OpenBase-Engine") != "http" || r.header.Get("X-OpenBase-Final-Url") != base+"/page" || res.Headers["x-fixture"] != "yes" || !strings.Contains(res.Content, "# Hello fixture") ||
			!strings.Contains(res.Content, "[linked]("+base+"/next)") || uuid.Validate(res.ID) != nil {
			t.Fatalf("markdown fetch = %+v", res)
		}
		post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/hop", "engine": "http"}, 200, &res)
		if res.StatusCode != 302 || res.Headers["location"] != "/page" {
			t.Fatalf("allowRedirects false followed the redirect: %d", res.StatusCode)
		}
		r = post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/hop", "engine": "http", "allowRedirects": true, "format": "text"}, 200, &res)
		if res.StatusCode != 200 || r.header.Get("X-OpenBase-Final-Url") == base+"/hop" || !strings.Contains(res.Content, "Hello fixture") || strings.Contains(res.Content, "<h1>") {
			t.Fatalf("followed text fetch = %+v", res)
		}
		for _, c := range []struct {
			body map[string]any
			code int
		}{
			{map[string]any{"url": base + "/loop", "engine": "http", "allowRedirects": true}, 502},
			{map[string]any{"url": base + "/big", "engine": "http"}, 502},
			{map[string]any{"url": base + "/slow", "engine": "http", "timeout": 2}, 504},
			{map[string]any{"url": internal + "/healthz", "engine": "http"}, 400},
			{map[string]any{"url": "http://127.0.0.1:" + publicPort + "/healthz", "engine": "http"}, 400},
			{map[string]any{"url": "http://169.254.169.254/latest/meta-data/", "engine": "http"}, 400},
			{map[string]any{"url": "file:///etc/passwd"}, 400},
			{map[string]any{"url": base + "/page", "format": "json"}, 501},
			{map[string]any{"url": base + "/page", "bogus": true}, 400},
		} {
			post(t, "/v1/fetch", f.key, c.body, c.code, nil)
		}
	})

	t.Run("fetch in a browser", func(t *testing.T) {
		var res fetched
		r := post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/page", "format": "text", "screenshot": true}, 200, &res)
		if res.StatusCode != 200 || r.header.Get("X-OpenBase-Engine") != "browser" || !strings.Contains(res.Content, "Hello fixture") || res.Headers["x-fixture"] != "yes" {
			t.Fatalf("browser fetch = %+v", res)
		}
		png, err := base64.StdEncoding.DecodeString(res.Screenshot)
		if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
			t.Fatal("screenshot is not a PNG")
		}
		// Without allowRedirects the browser engine, like the http engine,
		// returns the redirect itself.
		post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/hop"}, 200, &res)
		if res.StatusCode != 302 || res.Headers["location"] != "/page" || strings.Contains(res.Content, "Hello fixture") {
			t.Fatalf("browser fetch with allowRedirects false = %+v", res)
		}
		post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/hop", "allowRedirects": true, "format": "text"}, 200, &res)
		if res.StatusCode != 200 || !strings.Contains(res.Content, "Hello fixture") {
			t.Fatalf("browser fetch following the redirect = %+v", res)
		}
		post(t, "/v1/fetch", f.key, map[string]any{"url": internal + "/healthz"}, 400, nil)
		post(t, "/v1/fetch", f.key, map[string]any{"url": base + "/slow", "timeout": 3}, 504, nil)
	})

	var secret, mainHook, flakyHook string
	t.Run("webhook endpoints", func(t *testing.T) {
		var w struct {
			ID, Endpoint, Secret string
			EventTypes           []string
		}
		post(t, "/v1/webhooks", f.key, map[string]any{"endpoint": base + "/hook/main", "eventTypes": []string{"session.created", "session.ended",
			"functions.builds.completed", "function.invocation.completed", "functions.invocations.failed", "run.completed"}}, 201, &w)
		if !strings.HasPrefix(w.Secret, "whsec_") || len(w.EventTypes) != 6 || w.EventTypes[3] != "functions.invocations.completed" {
			t.Fatalf("webhook = %+v", w)
		}
		mainHook, secret = w.ID, w.Secret
		post(t, "/v1/webhooks", f.key, map[string]any{"endpoint": base + "/hook/flaky", "eventTypes": []string{"session.created"}}, 201, &w)
		flakyHook = w.ID
		for _, body := range []map[string]any{
			{"endpoint": "ftp://example.com/", "eventTypes": []string{"session.created"}},
			{"endpoint": base + "/hook/x", "eventTypes": []string{}},
			{"endpoint": base + "/hook/x", "eventTypes": []string{"nope"}},
			{"endpoint": internal + "/", "eventTypes": []string{"session.created"}},
		} {
			post(t, "/v1/webhooks", f.key, body, 400, nil)
		}
		var list struct {
			Data       []map[string]any
			Limit      int
			NextCursor *string
		}
		f.json(t.Context(), "GET", "/v1/webhooks?limit=1", f.key, "").expect(t, 200, &list)
		if len(list.Data) != 1 || list.NextCursor == nil || list.Data[0]["secret"] != nil {
			t.Fatalf("webhook page = %+v", list)
		}
		f.json(t.Context(), "GET", "/v1/webhooks/"+mainHook, f.otherKey, "").expect(t, 404, nil)
		var rotated struct{ Secret string }
		post(t, "/v1/webhooks/"+flakyHook+"/secret", f.key, map[string]any{}, 200, &rotated)
		post(t, "/v1/webhooks/"+flakyHook+"/secret", f.key, map[string]any{}, 429, nil)
		post(t, "/v1/webhooks/"+flakyHook+"/secret", f.key, map[string]any{"revokeImmediately": true}, 200, &rotated)
		if !strings.HasPrefix(rotated.Secret, "whsec_") {
			t.Fatal("rotation returned no secret")
		}
	})

	t.Run("webhook delivery, signature and retry", func(t *testing.T) {
		b := f.create(t, f.key, "{}")
		f.release(t, f.key, b.ID)
		ofSession := func(h hook) bool {
			e := h.event()
			return e.Data["sessionId"] == b.ID || e.Data["id"] == b.ID
		}
		got := fixtureHooks(t, base, func(hs []hook) bool {
			seen := map[string]bool{}
			for _, h := range hs {
				if ofSession(h) {
					seen[h.Path+" "+h.event().Type] = true
				}
			}
			return seen["/hook/main session.created"] && seen["/hook/main session.ended"] && seen["/hook/flaky session.created"]
		})
		for _, h := range got {
			if h.Path != "/hook/main" {
				continue
			}
			hdr := http.Header{}
			for k, v := range h.Headers {
				hdr.Set(k, v)
			}
			if err := webhook.Verify(secret, hdr, []byte(h.Body), 10*time.Minute, time.Now()); err != nil {
				t.Fatalf("delivery does not verify: %v", err)
			}
			if webhook.Verify(secret, hdr, []byte(strings.Replace(h.Body, "session", "sessiom", 1)), 10*time.Minute, time.Now()) == nil {
				t.Fatal("a tampered body verified")
			}
			if e := h.event(); ofSession(h) && e.Type == "session.ended" && e.Data["reason"] == "" {
				t.Fatal("session.ended has no reason")
			}
		}
		// The flaky endpoint answered 500 once; the retry delivered.
		var log struct {
			Data []struct {
				ID, Status, EventType string
				Attempts              int
				LastStatusCode        int
				Payload               json.RawMessage
			}
			Enabled             *bool
			ConsecutiveFailures *int
		}
		var first struct {
			ID       string
			Attempts int
			Last     int
		}
		deadline := time.Now().Add(30 * time.Second)
		for first.ID == "" {
			f.json(t.Context(), "GET", "/v1/x/webhooks/"+flakyHook+"/deliveries", f.key, "").expect(t, 200, &log)
			for _, d := range log.Data {
				if strings.Contains(string(d.Payload), b.ID) && d.Status == "delivered" {
					first.ID, first.Attempts, first.Last = d.ID, d.Attempts, d.LastStatusCode
				}
			}
			if first.ID == "" && time.Now().After(deadline) {
				t.Fatalf("flaky delivery log = %+v", log.Data)
			}
			time.Sleep(500 * time.Millisecond)
		}
		if first.Attempts != 2 || first.Last != 200 {
			t.Fatalf("retried delivery = %+v", first)
		}
		if log.Enabled == nil || !*log.Enabled || log.ConsecutiveFailures == nil || *log.ConsecutiveFailures != 0 {
			t.Fatalf("endpoint state after a recovered delivery: enabled=%v failures=%v", log.Enabled, log.ConsecutiveFailures)
		}
		count := func(hs []hook) (n int) {
			for _, h := range hs {
				if h.Path == "/hook/flaky" && ofSession(h) {
					n++
				}
			}
			return n
		}
		before := count(got)
		f.json(t.Context(), "POST", "/v1/x/webhooks/"+flakyHook+"/deliveries/"+first.ID+"/redeliver", f.key, "").expect(t, 202, nil)
		fixtureHooks(t, base, func(hs []hook) bool { return count(hs) > before })
	})

	t.Run("run.completed webhook", func(t *testing.T) {
		var run struct{ ID string }
		post(t, "/v1/x/runs", f.key, map[string]any{"task": "p4 webhook check"}, 201, &run)
		f.json(t.Context(), "PATCH", "/v1/x/runs/"+run.ID, f.key, obj(t, map[string]any{"status": "passed", "outcome": "ok"})).expect(t, 200, nil)
		// Ending it again is refused and must not emit a second event.
		f.json(t.Context(), "PATCH", "/v1/x/runs/"+run.ID, f.key, obj(t, map[string]any{"status": "failed"})).expect(t, 409, nil)
		ofRun := func(h hook) bool {
			e := h.event()
			return h.Path == "/hook/main" && e.Type == "run.completed" && e.Data["runId"] == run.ID
		}
		fixtureHooks(t, base, func(hs []hook) bool { return slices.ContainsFunc(hs, ofRun) })
		time.Sleep(2 * time.Second) // time for a wrongly emitted second event to land
		got := fixtureHooks(t, base, func([]hook) bool { return true })
		n := 0
		for _, h := range got {
			if ofRun(h) {
				n++
				if e := h.event(); e.Data["status"] != "passed" || e.Data["outcome"] != "ok" || e.Data["endedAt"] == nil {
					t.Fatalf("run.completed data = %v", e.Data)
				}
			}
		}
		if n != 1 {
			t.Fatalf("run.completed delivered %d times, want 1", n)
		}
	})

	var tokenID, pemID string
	const token = "tok-very-secret-value-123"
	pemKey := fakePEM(t)
	t.Run("secrets", func(t *testing.T) {
		var kp struct{ ID, PublicKey string }
		f.json(t.Context(), "GET", "/v1/secrets/keypair", f.key, "").expect(t, 200, &kp)
		raw, err := base64.StdEncoding.DecodeString(kp.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		pk, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(raw)
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), nil, []byte(token))
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"secretKey": "TOKEN", "sealedSecretValue": base64.StdEncoding.EncodeToString(sealed), "keypairId": kp.ID}
		var s struct{ ID, SecretKey string }
		r := post(t, "/v1/secrets", f.key, body, 201, &s)
		if s.SecretKey != "TOKEN" || bytes.Contains(r.data, []byte(token)) || bytes.Contains(r.data, []byte("sealed")) {
			t.Fatalf("secret response = %s", r.data)
		}
		tokenID = s.ID
		post(t, "/v1/secrets", f.key, body, 409, nil)
		post(t, "/v1/secrets", f.key, map[string]any{"secretKey": "OTHER", "sealedSecretValue": body["sealedSecretValue"], "keypairId": uuid.NewString()}, 400, nil)
		post(t, "/v1/secrets", f.key, map[string]any{"secretKey": "OTHER", "sealedSecretValue": "bm90IHNlYWxlZA==", "keypairId": kp.ID}, 400, nil)
		pemSealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), nil, []byte(pemKey))
		if err != nil {
			t.Fatal(err)
		}
		var ps struct{ ID string }
		post(t, "/v1/secrets", f.key, map[string]any{"secretKey": "PEM", "sealedSecretValue": base64.StdEncoding.EncodeToString(pemSealed), "keypairId": kp.ID}, 201, &ps)
		pemID = ps.ID
		f.json(t.Context(), "GET", "/v1/secrets/"+s.ID, f.otherKey, "").expect(t, 404, nil)
		list := f.json(t.Context(), "GET", "/v1/secrets", f.key, "")
		list.expect(t, 200, nil)
		if bytes.Contains(list.data, []byte(token)) || !bytes.Contains(list.data, []byte(s.ID)) {
			t.Fatal("secret list leaks the value or misses the secret")
		}
	})

	var fns map[string]string
	t.Run("deploy functions with the CLI", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(functionSource), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "junk"), 0o750); err != nil {
			t.Fatal(err)
		}
		t.Setenv("OPENBASE_URL", f.base)
		t.Setenv("OPENBASE_API_KEY", f.key)
		var out bytes.Buffer
		if err := run(t.Context(), []string{"functions", "deploy", "--dir", dir, "--entrypoint", "index.ts"}, &out); err != nil {
			t.Fatalf("deploy: %v (%s)", err, out.String())
		}
		fns = map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
			id, name, _ := strings.Cut(line, "\t")
			fns[name] = id
		}
		if len(fns) != 6 || fns["visit"] == "" || fns["leak"] == "" {
			t.Fatalf("deployed functions = %v", fns)
		}
		var list struct {
			Data  []struct{ ID, Name string }
			Total int
		}
		f.json(t.Context(), "GET", "/v1/functions", f.key, "").expect(t, 200, &list)
		if list.Total != 6 {
			t.Fatalf("function list = %+v", list)
		}
		f.json(t.Context(), "GET", "/v1/functions", f.otherKey, "").expect(t, 200, &list)
		if list.Total != 0 {
			t.Fatal("another project sees the functions")
		}
		post(t, "/v1/functions/"+fns["visit"]+"/secrets", f.key, map[string]any{"secretId": tokenID}, 204, nil)
		post(t, "/v1/functions/"+fns["leak"]+"/secrets", f.key, map[string]any{"secretId": pemID}, 204, nil)
	})
	if fns == nil {
		t.Fatal("no functions deployed")
	}

	invoke := func(t *testing.T, name string, params map[string]any, wait time.Duration) invocation {
		t.Helper()
		var inv invocation
		post(t, "/v1/functions/"+fns[name]+"/invoke", f.key, map[string]any{"params": params}, 202, &inv)
		if inv.Status != "PENDING" || inv.SessionID == "" {
			t.Fatalf("invocation = %+v", inv)
		}
		deadline := time.Now().Add(wait)
		for inv.Status == "PENDING" || inv.Status == "RUNNING" {
			if time.Now().After(deadline) {
				t.Fatalf("%s still %s", name, inv.Status)
			}
			time.Sleep(500 * time.Millisecond)
			f.json(t.Context(), "GET", "/v1/functions/invocations/"+inv.ID, f.key, "").expect(t, 200, &inv)
		}
		return inv
	}
	// released fails if the invocation's session is still running: every
	// outcome, failures included, gives the session back.
	released := func(t *testing.T, inv invocation) {
		t.Helper()
		var s struct{ Status string }
		deadline := time.Now().Add(20 * time.Second)
		for {
			r := f.json(t.Context(), "GET", "/v1/sessions/"+inv.SessionID, f.key, "")
			if r.status == 404 {
				return
			}
			r.expect(t, 200, &s)
			if s.Status != "RUNNING" && s.Status != "PENDING" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the session of %s invocation %s is still %s", inv.Status, inv.ID, s.Status)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	t.Run("invoke success with a browser and a secret", func(t *testing.T) {
		inv := invoke(t, "visit", map[string]any{"url": base + "/page", "json": base + "/json"}, 90*time.Second)
		if inv.Status != "COMPLETED" {
			t.Fatalf("visit = %+v", inv)
		}
		var res struct {
			Title, Session, Token string
			Fetched               map[string]string
		}
		if err := json.Unmarshal(inv.Results, &res); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(token))
		if res.Title != "Fixture page" || res.Fetched["from"] != "fixture" || res.Session != inv.SessionID || res.Token != hex.EncodeToString(sum[:]) {
			t.Fatalf("visit results = %s", inv.Results)
		}
		logs := f.json(t.Context(), "GET", "/v1/functions/invocations/"+inv.ID+"/logs", f.key, "")
		logs.expect(t, 200, nil)
		if !bytes.Contains(logs.data, []byte("visited")) || bytes.Contains(logs.data, []byte(token)) || !bytes.Contains(logs.data, []byte("[REDACTED]")) {
			t.Fatalf("invocation logs = %s", logs.data)
		}
		released(t, inv)
		bad := invoke(t, "visit", map[string]any{"url": 1}, 60*time.Second)
		if bad.Status != "FAILED" || bad.Cause == nil {
			t.Fatalf("invalid params = %+v", bad)
		}
		released(t, bad)
	})
	t.Run("large unicode results; secrets redacted in every form", func(t *testing.T) {
		inv := invoke(t, "leak", map[string]any{}, 90*time.Second)
		if inv.Status != "COMPLETED" {
			t.Fatalf("leak = %+v", inv)
		}
		var res struct {
			Big  string
			Size int
		}
		if err := json.Unmarshal(inv.Results, &res); err != nil {
			t.Fatal(err)
		}
		if res.Size != 300000 || res.Big != strings.Repeat("é🙂漢字", 60000) {
			t.Fatalf("result came back changed: %d bytes, size %d", len(res.Big), res.Size)
		}
		logs := f.json(t.Context(), "GET", "/v1/functions/invocations/"+inv.ID+"/logs", f.key, "")
		logs.expect(t, 200, nil)
		out := string(logs.data)
		var forms []string
		for l := range strings.SplitSeq(strings.TrimSpace(pemKey), "\n") {
			if !strings.HasPrefix(l, "-----") {
				forms = append(forms, l)
			}
		}
		enc := base64.StdEncoding.EncodeToString([]byte(pemKey))
		uri := strings.ReplaceAll(url.QueryEscape(pemKey), "+", "%20")
		forms = append(forms, enc[8:72], uri[40:100])
		for _, s := range forms {
			if strings.Contains(out, s) {
				t.Fatalf("secret fragment %q leaked in the logs:\n%s", s, out)
			}
		}
		for _, want := range []string{"[REDACTED]", "as json", "as base64", "as url"} {
			if !strings.Contains(out, want) {
				t.Fatalf("logs miss %q:\n%s", want, out)
			}
		}
		released(t, inv)
	})
	t.Run("invoke thrown error", func(t *testing.T) {
		inv := invoke(t, "boom", map[string]any{}, 60*time.Second)
		if inv.Status != "FAILED" || inv.Cause == nil || inv.Cause.Code != "WORKLOAD_ERROR" || !strings.Contains(inv.Cause.Message, "kaboom") {
			t.Fatalf("boom = %+v", inv)
		}
		released(t, inv)
	})
	t.Run("invoke timeout", func(t *testing.T) {
		inv := invoke(t, "hang", map[string]any{}, 90*time.Second)
		if inv.Status != "FAILED" || inv.Cause == nil || inv.Cause.Code != "TIMED_OUT" {
			t.Fatalf("hang = %+v", inv)
		}
		released(t, inv)
	})
	t.Run("invoke memory limit", func(t *testing.T) {
		inv := invoke(t, "hog", map[string]any{}, 90*time.Second)
		if inv.Status != "FAILED" || inv.Cause == nil || inv.Cause.Code != "WORKLOAD_ERROR" || !strings.Contains(strings.ToLower(inv.Cause.Message), "memory") {
			t.Fatalf("hog = %+v", inv)
		}
	})
	t.Run("functions cannot reach control-plane internals", func(t *testing.T) {
		inv := invoke(t, "probe", map[string]any{
			"urls": []string{internal + "/healthz", "http://" + net.JoinHostPort(gw, publicPort) + "/healthz",
				"http://169.254.169.254/latest/meta-data/", "http://openbase-internal.invalid/"},
			"host": gw, "port": 8081, "allowed": base + "/json",
		}, 90*time.Second)
		if inv.Status != "COMPLETED" {
			t.Fatalf("probe = %+v", inv)
		}
		var res struct {
			Out []struct {
				URL string
				OK  bool
			}
			Direct  bool
			Allowed any
		}
		if err := json.Unmarshal(inv.Results, &res); err != nil {
			t.Fatal(err)
		}
		for _, o := range res.Out {
			if o.OK {
				t.Errorf("function reached %s", o.URL)
			}
		}
		if len(res.Out) != 4 || res.Direct || res.Allowed != float64(200) {
			t.Fatalf("probe = %s", inv.Results)
		}
	})
	t.Run("invocation history and webhooks", func(t *testing.T) {
		var list struct {
			Results []invocation
			Total   int
		}
		f.json(t.Context(), "GET", "/v1/x/functions/invocations?limit=100", f.key, "").expect(t, 200, &list)
		if list.Total < 6 {
			t.Fatalf("invocation history has %d entries", list.Total)
		}
		var version string
		for _, inv := range list.Results {
			if inv.Status == "FAILED" {
				version = inv.VersionID
			}
		}
		f.json(t.Context(), "GET", "/v1/functions/versions/"+version+"/invocations?status=FAILED", f.key, "").expect(t, 200, &list)
		if list.Total == 0 {
			t.Fatal("no failed invocations listed")
		}
		for _, inv := range list.Results {
			if inv.Status != "FAILED" || inv.VersionID != version {
				t.Fatal("status or version filter ignored")
			}
		}
		fixtureHooks(t, base, func(hs []hook) bool {
			seen := map[string]bool{}
			for _, h := range hs {
				seen[h.event().Type] = true
			}
			return seen["functions.builds.completed"] && seen["functions.invocations.completed"] && seen["functions.invocations.failed"]
		})
		f.json(t.Context(), "DELETE", "/v1/webhooks/"+flakyHook, f.key, "").expect(t, 204, nil)
		f.json(t.Context(), "GET", "/v1/webhooks/"+flakyHook, f.key, "").expect(t, 404, nil)
	})

	t.Run("search", func(t *testing.T) {
		if searx == "" {
			t.Skip("OPENBASE_TEST_SEARXNG_IMAGE is not set")
		}
		var res struct {
			RequestID, Query string
			Results          []struct{ ID, URL, Title string }
		}
		post(t, "/v1/search", f.key, map[string]any{"query": "Alan Turing", "numResults": 5}, 200, &res)
		if uuid.Validate(res.RequestID) != nil || res.Query != "Alan Turing" || len(res.Results) == 0 || len(res.Results) > 5 {
			t.Fatalf("search = %+v", res)
		}
		for _, r := range res.Results {
			if u, err := url.Parse(r.URL); err != nil || u.Host == "" || r.Title == "" || r.ID == "" {
				t.Fatalf("result = %+v", r)
			}
		}
		post(t, "/v1/search", f.key, map[string]any{"query": "x", "provider": "exa"}, 400, nil)
		post(t, "/v1/search", f.key, map[string]any{"query": "x", "numResults": 26}, 400, nil)
		var health struct {
			Search struct{ Backend string }
		}
		f.json(t.Context(), "GET", "/healthz", f.key, "").expect(t, 200, &health)
		if health.Search.Backend != "searxng" {
			t.Fatalf("healthz search = %+v", health.Search)
		}
	})
}
