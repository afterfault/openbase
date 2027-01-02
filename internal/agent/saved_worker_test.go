// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An extension's service worker answers in every session of a saved
// context. Saved without its script, it was missing in every second one.
func TestSavedContextKeepsExtensionWorker(t *testing.T) {
	bin := os.Getenv("OPENBASE_TEST_CHROME")
	if bin == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("no Chromium on CI: set OPENBASE_TEST_CHROME")
		}
		t.Skip("set OPENBASE_TEST_CHROME to run the real-browser tests")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ext := t.TempDir()
	for name, body := range map[string]string{
		// The key keeps the extension's id the same in every session.
		"manifest.json": fmt.Sprintf(`{"manifest_version":3,"name":"Test","version":"1.0","key":%q,"background":{"service_worker":"bg.js"},
			"content_scripts":[{"matches":["http://127.0.0.1/*"],"js":["c.js"]}]}`, base64.StdEncoding.EncodeToString(der)),
		"bg.js": `chrome.runtime.onMessage.addListener((m, s, reply) => { reply("pong") })`,
		"c.js":  `chrome.runtime.sendMessage("ping").then((r) => { document.title = r })`,
	} {
		if err := os.WriteFile(filepath.Join(ext, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	answered := make(chan struct{}, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pong" {
			answered <- struct{}{}
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<title>waiting</title><script>const t = setInterval(() => { if (document.title === "pong") { clearInterval(t); fetch("/pong") } }, 20)
			// The first page can load before the extension does.
			setTimeout(() => { if (document.title !== "pong") location.reload() }, 1000)</script>`)
	}))
	defer srv.Close()

	var saved bytes.Buffer
	for session := 1; session <= 3; session++ {
		dir, err := os.MkdirTemp("", "openbase-chrome-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if session > 1 {
			if err := untar(&saved, dir); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--remote-debugging-port=0", // #nosec G204 -- the test's own Chromium
			"--user-data-dir="+dir, "--load-extension="+ext, "--disable-extensions-except="+ext, srv.URL)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
		select {
		case <-answered:
		case <-exited:
			t.Fatalf("session %d: Chromium exited", session)
		case <-time.After(15 * time.Second):
			t.Errorf("session %d: the extension's worker did not answer", session)
		}
		port, _ := os.ReadFile(filepath.Join(dir, "DevToolsActivePort")) // #nosec G304 -- the test's own profile
		l := strings.Split(strings.TrimSpace(string(port)), "\n")
		if len(l) != 2 {
			t.Fatalf("session %d: no DevTools port", session)
		}
		closeBrowser("ws://127.0.0.1:" + l[0] + l[1])
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			t.Fatalf("session %d: Chromium did not close", session)
		}
		saved.Reset()
		if err := writeProfile(&saved, dir); err != nil {
			t.Fatal(err)
		}
	}
}
