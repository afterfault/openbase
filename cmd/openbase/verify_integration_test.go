// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/dockertest"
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
	t.Cleanup(func() { dockertest.RemoveNetworks(t, network) })
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := verifySite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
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
		for _, name := range []string{"manifest.json", "steps.json", "timings.json", "console-errors.json", "network-failures.json", "scripts/step-09.log"} {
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
}
