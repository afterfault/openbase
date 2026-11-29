// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/dockertest"
	"github.com/afterfault/openbase/internal/secret"
	"github.com/afterfault/openbase/internal/verify"
)

const (
	verifyToken  = "vt_9fQ2mX7pL4sK1wZ8cR5nB3dH6jT0yUe"
	verifyHeader = "zzsecretheadervalue-41d2"
)

// verifySite serves the pages the verify checks open: a form whose submit
// only works with JavaScript (it posts the typed token as a bearer header),
// and a broken page that logs an error and requests a missing file.
func verifySite(t *testing.T, host string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>Verify fixture</title><link rel="icon" href="data:,">
<h1>Welcome</h1>
<form id="f"><input id="name"><input id="token" type="password"><button type="submit">Send</button></form>
<p id="out"></p>
<script>
document.getElementById("f").addEventListener("submit", (e) => {
  e.preventDefault()
  fetch("/api/hello", {method: "POST", headers: {Authorization: "Bearer " + document.getElementById("token").value}, body: document.getElementById("name").value})
    .then(r => r.text()).then(t => { document.getElementById("out").textContent = t })
})
</script>`)
	})
	mux.HandleFunc("POST /api/hello", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+verifyToken {
			http.Error(w, "wrong token", http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
		_, _ = io.WriteString(w, "Hello "+string(b))
	})
	mux.HandleFunc("GET /broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>Broken</title><link rel="icon" href="data:,"><p>Broken page</p>
<script>console.error("boom from the page"); fetch("/missing.json", {headers: {"X-Api-Token": "`+verifyHeader+`"}})</script>`)
	})
	// /app is a signed-in page: the sid cookie names the user, localStorage
	// holds the theme, and the items come from /api/me.
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		who := "nobody"
		if c, err := r.Cookie("sid"); err == nil {
			who = html.EscapeString(c.Value)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><title>App</title><link rel="icon" href="data:,">
<p id="who">Signed in as `+who+`</p><p id="theme"></p><nav id="nav">Menu</nav><ul id="items"></ul><button>Sign out</button>
<script>
document.getElementById("theme").textContent = "Theme " + (localStorage.getItem("theme") || "none")
document.getElementById("nav").dataset.layout = innerWidth < 600 ? "mobile" : "desktop"
const user = new URLSearchParams(location.search).get("user") || "anon"
fetch("/api/me?user=" + encodeURIComponent(user)).then(r => r.json()).then(d => {
  for (const i of d.items) { const li = document.createElement("li"); li.className = "item"; li.textContent = d.user.name + " " + i; document.getElementById("items").append(li) }
})
</script>`)
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]string{"name": r.URL.Query().Get("user")}, "items": []int{1, 2, 3}})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5e9}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

func writeCheck(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "check.yml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// noSecrets fails when any file in the proof folder holds a credential.
func noSecrets(t *testing.T, dir string, secrets ...string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			if s != "" && bytes.Contains(b, []byte(s)) {
				t.Errorf("%s holds a credential", p)
			}
		}
		if bytes.Contains(b, []byte("signingKey=")) && !bytes.Contains(b, []byte("signingKey=%5Bredacted%5D")) && !bytes.Contains(b, []byte("signingKey=[redacted]")) {
			t.Errorf("%s holds an unmasked signing key", p)
		}
		if k := verify.SecretsIn(string(b)); len(k) > 0 && !strings.HasSuffix(p, ".png") {
			t.Errorf("%s looks secret: %v", p, k)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readManifest(t *testing.T, dir string) verify.Manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m verify.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func isPNG(t *testing.T, p string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 1000 || !bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("%s is not a screenshot (%d bytes)", p, len(b))
	}
}

func TestVerify(t *testing.T) {
	network := "openbase-verify-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=verify", network)
	// Registered before any setup that can fail, so the network never leaks.
	t.Cleanup(func() {
		sweepSessions(t, network, true)
		dockertest.RemoveNetworks(t, network)
	})
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := verifySite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	// Matrix runs hold several sessions at once.
	if os.Getenv("OPENBASE_TEST_DEFAULT_CONCURRENCY") == "" {
		t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "5")
	}
	f := newStackOn(t, network)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("VERIFY_TOKEN", verifyToken)
	const sha = "0123456789abcdef0123456789abcdef01234567"

	t.Run("pass", func(t *testing.T) {
		check := writeCheck(t, `name: Fixture form
failOn: {consoleErrors: true, failedRequests: true}
notShown: [Firefox]
steps:
  - claim: The form page opens
    goto: /
  - expect: {text: Welcome}
  - screenshot: form
  - claim: Sending the form greets the user
    fill: {selector: "#name", value: Ada}
  - fill: {selector: "#token", env: VERIFY_TOKEN}
  - click: "button[type=submit]"
  - expect: {selector: "#out", text: Hello Ada}
  - screenshot: greeted
  - claim: A script reaches the session over CDP
    script: {run: [sh, -c, 'test -n "$OPENBASE_CDP_URL" && echo "cdp $OPENBASE_CDP_URL" && test -z "$OPENBASE_API_KEY$VERIFY_TOKEN"']}
`)
		out := filepath.Join(t.TempDir(), "proof")
		var stdout bytes.Buffer
		err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha,
			"--env", "VERIFY_TOKEN", "--allow-scripts", "--export-recording", "--json"}, &stdout)
		if err != nil {
			t.Fatalf("%v\n%s", err, stdout.String())
		}
		var res verify.Result
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || !res.OK || len(res.Steps) != 9 || res.TotalMS <= 0 {
			t.Fatalf("result %v: %s", err, stdout.String())
		}
		for _, name := range []string{"manifest.json", "steps.json", "timings.json", "console-errors.json", "network-failures.json", "scripts/step-09.log", "video.mp4", "network.har", "trace.json"} {
			if _, err := os.Stat(filepath.Join(out, name)); err != nil {
				t.Error(err)
			}
		}
		isPNG(t, filepath.Join(out, "form.png"))
		isPNG(t, filepath.Join(out, "greeted.png"))
		if _, err := os.Stat(filepath.Join(out, "failure.png")); err == nil {
			t.Error("a passing run saved failure.png")
		}
		m := readManifest(t, out)
		if m.SHA != sha || m.Timings != "timings.json" || len(m.Claims) != 5 || m.SessionID != res.SessionID || len(m.NotShown) != 1 ||
			m.Recording == nil || !strings.Contains(m.Recording.URL, "/dashboard/#/p/") || !strings.HasSuffix(m.Recording.URL, "/s/"+res.SessionID) {
			t.Fatalf("manifest %+v, recording %+v, result session %s", m, m.Recording, res.SessionID)
		}
		for _, c := range m.Claims {
			if c.Result != "pass" || len(c.Evidence) == 0 {
				t.Errorf("claim %+v", c)
			}
			for _, e := range c.Evidence {
				if _, err := os.Stat(filepath.Join(out, e)); err != nil {
					t.Errorf("evidence %s: %v", e, err)
				}
			}
		}
		if m.Recording.File != "" {
			if _, err := os.Stat(filepath.Join(out, m.Recording.File)); err != nil {
				t.Error(err)
			}
		}
		var tm verify.Timings
		b, _ := os.ReadFile(filepath.Join(out, "timings.json"))
		if err := json.Unmarshal(b, &tm); err != nil || tm.TotalMS <= 0 || tm.SessionCreateMS <= 0 || len(tm.Steps) != 9 || len(tm.Metrics) == 0 {
			t.Fatalf("timings %v: %s", err, b)
		}
		for _, name := range []string{"console-errors.json", "network-failures.json"} {
			if b, _ := os.ReadFile(filepath.Join(out, name)); strings.TrimSpace(string(b)) != "[]" {
				t.Errorf("%s: %s", name, b)
			}
		}
		log, _ := os.ReadFile(filepath.Join(out, "scripts/step-09.log"))
		if !strings.Contains(string(log), "cdp ws") {
			t.Errorf("script log %s", log)
		}
		isMP4(t, filepath.Join(out, "video.mp4"))
		har := readHAR(t, filepath.Join(out, "network.har"))
		if !har["POST /api/hello"] {
			t.Errorf("network.har lacks the form post: %v", har)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "trace.json")); !bytes.Contains(b, []byte("traceEvents")) {
			t.Error("trace.json is not a trace")
		}
		if _, err := verify.CheckProof(out, nil); err != nil {
			t.Fatal(err)
		}
		noSecrets(t, out, f.key, verifyToken)
		var s struct{ Status string }
		f.json(t.Context(), "GET", "/v1/sessions/"+res.SessionID, f.key, "").expect(t, 200, &s)
		if s.Status != "COMPLETED" {
			t.Errorf("session left %s", s.Status)
		}
		var md bytes.Buffer
		if err := run(t.Context(), []string{"verify", "comment", "--proof", out, "--id", "it"}, &md); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(md.String(), verify.Marker("it")) || !strings.Contains(md.String(), "(passed)") || strings.Contains(md.String(), f.key) {
			t.Fatalf("comment:\n%s", md.String())
		}
	})

	t.Run("fail", func(t *testing.T) {
		check := writeCheck(t, `name: Broken page
failOn: {consoleErrors: true, failedRequests: true}
steps:
  - goto: /broken
  - expect: {text: Broken page}
  - claim: The done banner shows
    expect: {text: Never shown}
    timeout: 2s
  - screenshot: after
`)
		out := filepath.Join(t.TempDir(), "proof")
		var stdout bytes.Buffer
		err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha}, &stdout)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != verifyFailed {
			t.Fatalf("want exit 1, got %v\n%s", err, stdout.String())
		}
		if !strings.Contains(stdout.String(), "[FAIL] The done banner shows") {
			t.Errorf("output %s", stdout.String())
		}
		isPNG(t, filepath.Join(out, "failure.png"))
		if _, err := os.Stat(filepath.Join(out, "after.png")); err == nil {
			t.Error("a step after the failure ran")
		}
		m := readManifest(t, out)
		got := map[string]string{}
		for _, c := range m.Claims {
			got[c.Claim] = c.Result
		}
		if got["Broken page: every step passes"] != "pass" || got["The done banner shows"] != "fail" ||
			got["The page logged no console errors"] != "fail" || got["No request failed"] != "fail" {
			t.Fatalf("claims %+v", m.Claims)
		}
		ce, _ := os.ReadFile(filepath.Join(out, "console-errors.json"))
		if !strings.Contains(string(ce), "boom from the page") {
			t.Errorf("console errors %s", ce)
		}
		nf, _ := os.ReadFile(filepath.Join(out, "network-failures.json"))
		if !strings.Contains(string(nf), "/missing.json") || !strings.Contains(string(nf), "404") || strings.Contains(string(nf), verifyHeader) {
			t.Errorf("network failures %s", nf)
		}
		noSecrets(t, out, f.key, verifyHeader)
	})

	t.Run("refused", func(t *testing.T) {
		leak := "ghp_" + strings.Repeat("Q", 36)
		check := writeCheck(t, "name: Leaky script\nsteps:\n  - goto: /\n  - script: {run: [sh, -c, 'echo token "+leak+"; echo token "+leak+" > \"$OPENBASE_PROOF_DIR/out.txt\"']}\n")
		parent := t.TempDir()
		out := filepath.Join(parent, "proof")
		var stdout bytes.Buffer
		err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha, "--allow-scripts"}, &stdout)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != verifyRefused || strings.Contains(ee.msg, leak) {
			t.Fatalf("want exit 4 without the token, got %v", err)
		}
		left, _ := os.ReadDir(parent)
		if len(left) != 0 {
			t.Fatalf("a refused proof left %v", left)
		}
	})
	// Two viewports x two users: four sessions in parallel, each with its
	// own folder, video, HAR and trace, and network and DOM assertions.
	var matrixOut string
	proofs := t.TempDir() // outlives the subtest, for the tamper test
	t.Run("matrix", func(t *testing.T) {
		check := writeCheck(t, `name: App
viewports: [desktop, mobile]
matrix:
  - name: ada
    vars: {user: ada}
  - name: bob
    vars: {user: bob}
steps:
  - claim: The app loads {{user}}'s items
    goto: /app?user={{user}}
  - expect: {request: {method: GET, url: "/api/me?user={{user}}", status: 200, json: {path: user.name, equals: "{{user}}"}}}
  - expect: {selector: li.item, count: 3}
  - claim: The sign-out button is there
    expect: {role: button, name: Sign out}
  - expect: {role: dialog, absent: true}
  - expect: {selector: "#nav", attribute: {name: data-layout}}
  - screenshot: app
`)
		matrixOut = filepath.Join(proofs, "matrix")
		var stdout bytes.Buffer
		start := time.Now()
		err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", matrixOut, "--sha", sha, "--parallel", "4", "--json"}, &stdout)
		if err != nil {
			t.Fatalf("%v\n%s", err, stdout.String())
		}
		t.Logf("4 cells in %s", time.Since(start).Round(time.Millisecond))
		var res verify.Result
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || !res.OK || len(res.Cells) != 4 {
			t.Fatalf("result %v: %s", err, stdout.String())
		}
		m := readManifest(t, matrixOut)
		if len(m.Cells) != 4 || len(m.Digests) == 0 || len(m.NotShown) != 0 {
			t.Fatalf("manifest cells %+v, not shown %v", m.Cells, m.NotShown)
		}
		sessions := map[string]bool{}
		for _, c := range m.Cells {
			sessions[c.SessionID] = true
			dir := filepath.Join(matrixOut, filepath.FromSlash(c.Dir))
			want := 1280
			if strings.HasPrefix(c.Name, "mobile-") {
				want = 780 // 390 CSS pixels at a device scale of 2
			}
			if w := pngWidth(t, filepath.Join(dir, "app.png")); w != want {
				t.Errorf("%s: screenshot %d wide, want %d", c.Name, w, want)
			}
			isMP4(t, filepath.Join(dir, "video.mp4"))
			if har := readHAR(t, filepath.Join(dir, "network.har")); !har["GET /api/me"] {
				t.Errorf("%s: network.har lacks /api/me: %v", c.Name, har)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "trace.json")); !bytes.Contains(b, []byte("traceEvents")) {
				t.Errorf("%s: trace.json is not a trace", c.Name)
			}
			for _, name := range []string{"steps.json", "timings.json", "console-errors.json", "network-failures.json"} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Error(err)
				}
			}
		}
		if len(sessions) != 4 || m.Cells[0].Name != "desktop-ada" || m.Cells[3].Name != "mobile-bob" {
			t.Fatalf("cells %+v", m.Cells)
		}
		if _, err := verify.CheckProof(matrixOut, nil); err != nil {
			t.Fatal(err)
		}
		noSecrets(t, matrixOut, f.key)
		var md bytes.Buffer
		if err := run(t.Context(), []string{"verify", "comment", "--proof", matrixOut, "--id", "it"}, &md); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(md.String(), "| mobile-bob | mobile 390x844 mobile | pass |") {
			t.Fatalf("comment:\n%s", md.String())
		}
	})

	t.Run("tampered proof", func(t *testing.T) {
		if matrixOut == "" {
			t.Skip("the matrix run failed")
		}
		var stdout bytes.Buffer
		if err := run(t.Context(), []string{"verify", "check-proof", matrixOut}, &stdout); err != nil {
			t.Fatalf("untouched proof: %v", err)
		}
		p := filepath.Join(matrixOut, "cells", "mobile-ada", "network.har")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, bytes.Replace(b, []byte("/api/me"), []byte("/api/xx"), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		err = run(t.Context(), []string{"verify", "check-proof", matrixOut}, &stdout)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != verifyFailed || !strings.Contains(ee.msg, "cells/mobile-ada/network.har") {
			t.Fatalf("a changed HAR: want exit 1 naming it, got %v", err)
		}

		// A signed proof: changing the manifest itself is caught too.
		pub, priv, _ := ed25519.GenerateKey(nil)
		c, err := verify.Parse([]byte("name: Signed\nsteps:\n  - goto: /\n  - expect: {text: Welcome}\n"))
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "proof")
		if _, err := verify.Run(t.Context(), verify.Options{Base: f.base, Key: secret.New(f.key), Check: c, Target: site + "/", Out: out, SHA: sha,
			Signer: verify.Ed25519Signer{Key: priv, KeyID: "it"}}); err != nil {
			t.Fatal(err)
		}
		if res, err := verify.CheckProof(out, verify.Ed25519Verifier{Key: pub}); err != nil || !res.SignatureChecked {
			t.Fatalf("signed proof: %+v %v", res, err)
		}
		keyFile := filepath.Join(t.TempDir(), "pub.b64")
		if err := os.WriteFile(keyFile, []byte(base64.StdEncoding.EncodeToString(pub)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), []string{"verify", "check-proof", out, "--public-key", keyFile}, &stdout); err != nil {
			t.Fatalf("check-proof --public-key on a signed proof: %v", err)
		}
		mp := filepath.Join(out, "manifest.json")
		mb, _ := os.ReadFile(mp)
		forged := bytes.Replace(mb, []byte(`"result": "pass"`), []byte(`"result": "fail"`), 1)
		if bytes.Equal(forged, mb) {
			forged = bytes.Replace(mb, []byte(`"result":"pass"`), []byte(`"result":"fail"`), 1)
		}
		if bytes.Equal(forged, mb) {
			t.Fatalf("no claim result in %s", mb)
		}
		if err := os.WriteFile(mp, forged, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := verify.CheckProof(out, verify.Ed25519Verifier{Key: pub}); !errors.Is(err, verify.ErrTampered) {
			t.Fatalf("a changed manifest: %v", err)
		}
		err = run(t.Context(), []string{"verify", "check-proof", out, "--public-key", keyFile}, &stdout)
		if !errors.As(err, &ee) || ee.code != verifyFailed || !strings.Contains(ee.msg, "signature does not match") {
			t.Fatalf("check-proof --public-key on a changed manifest: want exit 1, got %v", err)
		}
	})

	t.Run("assertions fail", func(t *testing.T) {
		check := writeCheck(t, `name: Wrong expectations
steps:
  - goto: /app?user=ada
  - claim: The API names bob
    expect: {request: {url: /api/me, json: {path: user.name, equals: bob}}}
    timeout: 3s
`)
		for _, tc := range []struct{ step, want string }{
			{"", "user.name"},
			{"  - claim: Four items\n    expect: {selector: li.item, count: 4}\n    timeout: 2s\n", "3"},
			{"  - claim: A dialog shows\n    expect: {role: dialog}\n    timeout: 2s\n", "dialog"},
			{"  - claim: The layout is tablet\n    expect: {selector: \"#nav\", attribute: {name: data-layout, value: tablet}}\n    timeout: 2s\n", "desktop"},
		} {
			body, _ := os.ReadFile(check)
			p := check
			if tc.step != "" {
				p = writeCheck(t, strings.Replace(string(body), "  - claim: The API names bob\n    expect: {request: {url: /api/me, json: {path: user.name, equals: bob}}}\n    timeout: 3s\n", tc.step, 1))
			}
			out := filepath.Join(t.TempDir(), "proof")
			var stdout bytes.Buffer
			err := run(t.Context(), []string{"verify", p, "--url", site + "/", "--out", out, "--sha", sha, "--json"}, &stdout)
			var ee *exitError
			if !errors.As(err, &ee) || ee.code != verifyFailed {
				t.Fatalf("%q: want exit 1, got %v\n%s", tc.step, err, stdout.String())
			}
			var res verify.Result
			_ = json.Unmarshal(stdout.Bytes(), &res)
			failed := ""
			for _, c := range res.Claims {
				if c.Result == "fail" {
					failed += c.Claim + ": " + c.Error + "\n"
				}
			}
			if !strings.Contains(failed, tc.want) {
				t.Errorf("%q: failed claims %q lack %q", tc.step, failed, tc.want)
			}
		}
	})

	t.Run("context and storage state", func(t *testing.T) {
		var made struct{ ID string }
		f.json(t.Context(), "POST", "/v1/contexts", f.key, "{}").expect(t, 201, &made)
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"context":{"id":"`+made.ID+`","persist":true}}}`)
		conn := dial(t, b.ConnectURL)
		cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{{
			"name": "sid", "value": "ctx-user", "url": site + "/", "expires": float64(time.Now().Add(24 * time.Hour).Unix()),
		}}}, "", nil)
		_ = conn.CloseNow()
		time.Sleep(2 * time.Second)
		f.release(t, f.key, b.ID)
		waitUnlocked(t, f, made.ID)

		check := writeCheck(t, "name: Saved login\ncontext: {id: "+made.ID+"}\nsteps:\n  - goto: /app\n  - expect: {text: Signed in as ctx-user}\n")
		out := filepath.Join(t.TempDir(), "proof")
		var stdout bytes.Buffer
		if err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha}, &stdout); err != nil {
			t.Fatalf("context: %v\n%s", err, stdout.String())
		}
		// The check reads the context and never writes it back.
		waitUnlocked(t, f, made.ID)

		const stateCookie, stateTheme = "state-cookie-7Qx2", "dusk-theme-4Rw9"
		dir := t.TempDir()
		state := `{"cookies":[{"name":"sid","value":"` + stateCookie + `","domain":"` + strings.TrimPrefix(strings.Split(site, ":")[1], "//") + `","path":"/"}],
"origins":[{"origin":"` + site + `","localStorage":[{"name":"theme","value":"` + stateTheme + `"}]}]}`
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
		check = filepath.Join(dir, "check.yml")
		if err := os.WriteFile(check, []byte("name: Storage state\nstorageState: state.json\nsteps:\n  - goto: /app\n  - expect: {text: Signed in as "+stateCookie+"}\n  - expect: {text: Theme "+stateTheme+"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out = filepath.Join(t.TempDir(), "proof")
		if err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha}, &stdout); err != nil {
			t.Fatalf("storage state: %v\n%s", err, stdout.String())
		}
		// The state's values are credentials: masked like the API key.
		noSecrets(t, out, f.key, stateCookie, stateTheme)
	})

	t.Run("strict resource map", func(t *testing.T) {
		recordCheck := writeCheck(t, "name: Record\nresourceMap: {mode: record}\nsteps:\n  - goto: /app?user=ada\n  - expect: {selector: li.item, count: 3}\n")
		out := filepath.Join(t.TempDir(), "proof")
		var stdout bytes.Buffer
		if err := run(t.Context(), []string{"verify", recordCheck, "--url", site + "/", "--out", out, "--sha", sha, "--json"}, &stdout); err != nil {
			t.Fatalf("record: %v\n%s", err, stdout.String())
		}
		var res verify.Result
		_ = json.Unmarshal(stdout.Bytes(), &res)
		var m struct{ ID string }
		f.json(t.Context(), "POST", "/v1/x/resource-maps", f.key, `{"sessionId":"`+res.SessionID+`","name":"verify fixture"}`).expect(t, 201, &m)

		strict := writeCheck(t, "name: Pinned\nresourceMap: {id: "+m.ID+"}\nsteps:\n  - goto: /app?user=ada\n  - expect: {selector: li.item, count: 3}\n")
		out = filepath.Join(t.TempDir(), "proof")
		stdout.Reset()
		if err := run(t.Context(), []string{"verify", strict, "--url", site + "/", "--out", out, "--sha", sha}, &stdout); err != nil {
			t.Fatalf("strict: %v\n%s", err, stdout.String())
		}
		if !strings.Contains(stdout.String(), "[PASS] Every request was answered from resource map "+m.ID) {
			t.Fatalf("output %s", stdout.String())
		}
		if _, err := os.Stat(filepath.Join(out, "resource-map.json")); err != nil {
			t.Fatal(err)
		}
		// A page that asks for something the map lacks fails the claim.
		miss := writeCheck(t, "name: Off the map\nresourceMap: {id: "+m.ID+"}\nsteps:\n  - goto: /app?user=zed\n")
		out = filepath.Join(t.TempDir(), "proof")
		stdout.Reset()
		err := run(t.Context(), []string{"verify", miss, "--url", site + "/", "--out", out, "--sha", sha}, &stdout)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != verifyFailed || !strings.Contains(stdout.String(), "[FAIL] Every request was answered from resource map "+m.ID) {
			t.Fatalf("off the map: %v\n%s", err, stdout.String())
		}
	})

	t.Run("fork from a session", func(t *testing.T) {
		src := f.create(t, f.key, `{"keepAlive":true}`)
		defer f.release(t, f.key, src.ID)
		conn := dial(t, src.ConnectURL)
		cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{{
			"name": "sid", "value": "forked-user", "url": site + "/", "expires": float64(time.Now().Add(24 * time.Hour).Unix()),
		}}}, "", nil)
		_ = conn.CloseNow()
		check := writeCheck(t, "name: Forked\nviewports: [desktop, mobile]\nsteps:\n  - goto: /app\n  - expect: {text: Signed in as forked-user}\n")
		out := filepath.Join(t.TempDir(), "proof")
		var stdout bytes.Buffer
		if err := run(t.Context(), []string{"verify", check, "--url", site + "/", "--out", out, "--sha", sha, "--fork-from", src.ID, "--json"}, &stdout); err != nil {
			t.Fatalf("%v\n%s", err, stdout.String())
		}
		var res verify.Result
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || len(res.Cells) != 2 {
			t.Fatalf("result %v: %s", err, stdout.String())
		}
		var s struct{ Status string }
		f.json(t.Context(), "GET", "/v1/sessions/"+src.ID, f.key, "").expect(t, 200, &s)
		if s.Status != "RUNNING" {
			t.Errorf("the source session is %s", s.Status)
		}
		for _, c := range res.Cells {
			f.json(t.Context(), "GET", "/v1/sessions/"+c.SessionID, f.key, "").expect(t, 200, &s)
			if s.Status != "COMPLETED" {
				t.Errorf("fork %s left %s", c.SessionID, s.Status)
			}
		}
	})
	t.Run("mcp verify_run", func(t *testing.T) {
		a := connectHTTP(t, f, f.key)
		out, _ := a.call("verify_run", map[string]any{"url": site + "/", "sha": sha,
			"check": "name: Via MCP\nviewports: [desktop, mobile]\nsteps:\n  - goto: /app?user=ada\n  - expect: {selector: li.item, count: 3}\n"})
		if !strings.Contains(out, "verify passed: Via MCP") || !strings.Contains(out, "run mobile (mobile 390x844 mobile): pass") {
			t.Fatalf("verify_run:\n%s", out)
		}
		code, _, body := fetch(t, linkWith(t, out, "/v1/x/artifacts/"))
		if code != 200 {
			t.Fatalf("proof download: HTTP %d", code)
		}
		dir := untarGz(t, body)
		if _, err := verify.CheckProof(filepath.Join(dir, "proof"), nil); err != nil {
			t.Fatal(err)
		}
		isMP4(t, filepath.Join(dir, "proof", "cells", "desktop", "video.mp4"))
		noSecrets(t, dir, f.key)
		for check, want := range map[string]string{
			"name: x\nsteps:\n  - goto: /\n  - script: {run: [\"true\"]}\n": "script steps",
			"name: x\nsteps:\n  - fill: {selector: \"#name\", env: HOME}\n": "fill.env",
			"name: x\nstorageState: state.json\nsteps:\n  - goto: /\n":      "storageState",
		} {
			if msg := a.fail("verify_run", map[string]any{"check": check, "url": site + "/", "sha": sha}); !strings.Contains(msg, want) {
				t.Errorf("%q: %s", want, msg)
			}
		}
		if msg := a.fail("verify_run", map[string]any{"check": "name: x\nsteps:\n  - goto: /\n", "url": site + "/", "sha": "HEAD"}); !strings.Contains(msg, "sha") {
			t.Errorf("a bad sha: %s", msg)
		}
		if msg := a.fail("verify_run", map[string]any{"check": "name: x\nsteps:\n  - goto: /\n", "url": site + "/", "sha": sha, "parallel": 9}); !strings.Contains(msg, "between 1 and 8") {
			t.Errorf("parallel 9: %s", msg)
		}
		var many strings.Builder
		many.WriteString("name: x\nviewports: [desktop, tablet, mobile]\nmatrix:\n")
		for i := range 11 {
			fmt.Fprintf(&many, "  - {name: m%d, vars: {}}\n", i)
		}
		many.WriteString("steps:\n  - goto: /\n")
		if msg := a.fail("verify_run", map[string]any{"check": many.String(), "url": site + "/", "sha": sha}); !strings.Contains(msg, "at most 30") {
			t.Errorf("33 runs: %s", msg)
		}

		// With no url argument, each run's target is the check's url with
		// its matrix entry filled in.
		host := strings.TrimPrefix(site, "http://")
		out, _ = a.call("verify_run", map[string]any{"sha": sha,
			"check": "name: Filled\nurl: http://{{host}}/\nmatrix:\n  - {name: gw, vars: {host: \"" + host + "\"}}\nsteps:\n  - goto: /app?user=ada\n  - expect: {selector: li.item, count: 3}\n"})
		if !strings.Contains(out, "verify passed: Filled") {
			t.Fatalf("verify_run with a placeholder in url:\n%s", out)
		}
	})
}

// untarGz unpacks a proof download into a new folder.
func untarGz(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return dir
		}
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsLocal(h.Name) {
			t.Fatalf("archive entry %q", h.Name)
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(p, 0o750); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func isMP4(t *testing.T, p string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 1000 || !bytes.Equal(b[4:8], []byte("ftyp")) {
		t.Fatalf("%s is not an MP4 (%d bytes)", p, len(b))
	}
}

func pngWidth(t *testing.T, p string) int {
	t.Helper()
	fh, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	cfg, err := png.DecodeConfig(fh)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width
}

// readHAR checks network.har is HAR 1.2 and returns its "METHOD /path" set.
func readHAR(t *testing.T, p string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var h struct {
		Log struct {
			Version string
			Entries []struct {
				Request struct{ Method, URL string }
			}
		}
	}
	if err := json.Unmarshal(b, &h); err != nil || h.Log.Version != "1.2" {
		t.Fatalf("%s: %v version %q", p, err, h.Log.Version)
	}
	out := map[string]bool{}
	for _, e := range h.Log.Entries {
		u := e.Request.URL
		if i := strings.Index(u, "://"); i >= 0 {
			if j := strings.IndexByte(u[i+3:], '/'); j >= 0 {
				u = u[i+3+j:]
			}
		}
		u, _, _ = strings.Cut(u, "?")
		out[e.Request.Method+" "+u] = true
	}
	return out
}
