// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package stack

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/afterfault/openbase/deploy/compose"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/version"
)

// fakeDocker answers like docker; FAKE_MODE picks a failure and every call
// is appended to FAKE_LOG.
const fakeDocker = `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
case "$1 $2" in
"info --format")
	case "$FAKE_MODE" in
	down) echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?" >&2; exit 1 ;;
	denied) echo "permission denied while trying to connect to the Docker daemon socket" >&2; exit 1 ;;
	esac
	echo 29.1.3 ;;
"compose version")
	[ "$FAKE_MODE" = nocompose ] && { echo "docker: 'compose' is not a docker command." >&2; exit 1; }
	echo 2.40.3 ;;
"image inspect") echo sha256:abc ;;
"ps --all") echo "s1 s2" ;;
"volume ls") echo "fn1" ;;
"network ls") echo "n1" ;;
compose*)
	case "$*" in
	*" ps "*) echo "$FAKE_RUNNING" ;;
	*" exec "*) echo admin-key-value ;;
	esac ;;
esac
exit 0
`

func fake(t *testing.T, mode string) (docker, log string) {
	t.Helper()
	d := t.TempDir()
	docker = filepath.Join(d, "docker")
	if err := os.WriteFile(docker, []byte(fakeDocker), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	log = filepath.Join(d, "log")
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_MODE", mode)
	return docker, log
}

func TestPreflight(t *testing.T) {
	if _, err := Preflight(t.Context(), filepath.Join(t.TempDir(), "docker")); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("missing docker: %v", err)
	}
	for mode, want := range map[string]string{"down": "not running", "denied": "permission denied", "nocompose": "Compose v2", "": ""} {
		docker, _ := fake(t, mode)
		_, err := Preflight(t.Context(), docker)
		if want == "" {
			if err != nil {
				t.Fatalf("healthy docker: %v", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("mode %s: got %v, want %q", mode, err, want)
		}
	}
}

func TestComposeFile(t *testing.T) {
	f := string(ComposeFile())
	if strings.Contains(f, "build:") || strings.Contains(f, "dockerfile:") {
		t.Fatal("the build block needs a source checkout and must be stripped")
	}
	for _, want := range []string{"image: ${OPENBASE_IMAGE", "postgres:", "OPENBASE_BOOTSTRAP_API_KEY", "name: ${OPENBASE_SESSION_NETWORK",
		// Search is on by default; an empty OPENBASE_SEARCH_URL turns it off.
		"OPENBASE_SEARCH_URL: ${OPENBASE_SEARCH_URL-http://searxng:8080}", "./searxng:/etc/searxng:ro",
		"OPENBASE_WARM_POOL_SIZE: ${OPENBASE_WARM_POOL_SIZE:-2}"} {
		if !strings.Contains(f, want) {
			t.Errorf("compose file lost %q", want)
		}
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string][2]string{"": {"openbase", "openbase-sessions-openbase"}, "openbase": {"openbase", "openbase-sessions-openbase"}, "dev": {"openbase-dev", "openbase-sessions-dev"}} {
		if _, p, n, err := names(in); err != nil || p != want[0] || n != want[1] {
			t.Errorf("names(%q) = %s %s %v", in, p, n, err)
		}
	}
	for _, bad := range []string{"Dev", "-x", "a b", "a/b", strings.Repeat("a", 32)} {
		if _, _, _, err := names(bad); err == nil {
			t.Errorf("accepted stack name %q", bad)
		}
	}
}

func TestUpIsIdempotentAndDownKeepsData(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBASE_HOME", home)
	docker, log := fake(t, "")
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("X-BB-API-Key"))
		w.WriteHeader(200)
	}))
	defer srv.Close()
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	// The fake reports the stack as running, so its port being taken is fine.
	t.Setenv("FAKE_RUNNING", "c1")
	o := Options{Name: "onboard-unit", Port: port, SMTPPort: 18899, Image: "openbase/server:onboard", BrowserImage: "openbase/browser:onboard", Docker: docker}
	first, err := Up(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if first.Project != "openbase-onboard-unit" || first.Network != "openbase-sessions-onboard-unit" || first.AdminKey != "admin-key-value" ||
		first.APIURL != srv.URL || first.DashboardURL != srv.URL+"/dashboard/" || first.APIKey == "" {
		t.Fatalf("result %+v", first)
	}
	d := filepath.Join(home, "stacks", "onboard-unit")
	envFile, err := os.ReadFile(filepath.Join(d, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	// The searxng service mounts ./searxng; SearXNG reads it as another user.
	settings := filepath.Join(d, "searxng", "settings.yml")
	if got, err := os.ReadFile(settings); err != nil || !bytes.Equal(got, compose.SearXNGSettings) { //nolint:gosec // test file
		t.Fatalf("searxng settings not written: %v", err)
	}
	for p, want := range map[string]os.FileMode{filepath.Dir(settings): 0o755, settings: 0o644} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Fatalf("%s: %v; want mode %v", p, err, want)
		}
	}
	for _, want := range []string{"OPENBASE_PORT=" + portText, "OPENBASE_SESSION_NETWORK=openbase-sessions-onboard-unit", "OPENBASE_IMAGE=openbase/server:onboard",
		"OPENBASE_BOOTSTRAP_API_KEY=" + first.APIKey, "OPENBASE_WARM_POOL_SIZE=2"} {
		if !strings.Contains(string(envFile), want) {
			t.Errorf(".env lacks %s", want)
		}
	}
	for _, f := range []string{".env", "stack.json"} {
		if st, err := os.Stat(filepath.Join(d, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s must be private: %v", f, err)
		}
	}
	// A re-run without flags starts the same stack with the same key.
	again, err := Up(t.Context(), Options{Name: "onboard-unit", Docker: docker})
	if err != nil {
		t.Fatal(err)
	}
	if again.APIKey != first.APIKey || again.Settings != first.Settings {
		t.Fatalf("re-run changed the stack: %+v vs %+v", again.Settings, first.Settings)
	}
	c, ok, err := config.LoadCredentials()
	if err != nil || !ok || c.URL != srv.URL || c.APIKey != first.APIKey {
		t.Fatalf("credentials %+v %v %v", c, ok, err)
	}
	if len(keys) == 0 || keys[0] != first.APIKey {
		t.Fatal("up did not check the API key against the server")
	}
	calls, _ := os.ReadFile(log) //nolint:gosec // test file
	if !strings.Contains(string(calls), "compose --project-name openbase-onboard-unit --file docker-compose.yml --env-file .env up --detach --wait") {
		t.Fatalf("no compose up in %s", calls)
	}
	if err = os.Truncate(log, 0); err != nil {
		t.Fatal(err)
	}
	if err = Down(t.Context(), Options{Name: "onboard-unit", Docker: docker}); err != nil {
		t.Fatal(err)
	}
	calls, _ = os.ReadFile(log) //nolint:gosec // test file
	got := string(calls)
	stop := strings.Index(got, "compose --project-name openbase-onboard-unit --file docker-compose.yml --env-file .env stop")
	rm := strings.Index(got, "rm --force --volumes s1 s2")
	down := strings.Index(got, ".env down --remove-orphans")
	if stop < 0 || rm < stop || down < rm || strings.Contains(got, "--volumes\n") || strings.Contains(got, "volume rm") {
		t.Fatalf("down must stop the control plane, remove its sessions, then keep volumes:\n%s", got)
	}
	if nets := strings.Index(got, "network rm n1"); nets < down || !strings.Contains(got, "network ls --quiet --filter label=openbase.network=openbase-sessions-onboard-unit") {
		t.Fatalf("down must remove the per-session networks the control plane left:\n%s", got)
	}
	if _, err = os.Stat(filepath.Join(d, "stack.json")); err != nil {
		t.Fatal("down without --volumes must keep the stack settings")
	}
	if err = Down(t.Context(), Options{Name: "onboard-unit", Docker: docker, Volumes: true}); err != nil {
		t.Fatal(err)
	}
	calls, _ = os.ReadFile(log) //nolint:gosec // test file
	if !strings.Contains(string(calls), "down --remove-orphans --volumes") || !strings.Contains(string(calls), "volume rm --force fn1") {
		t.Fatalf("down --volumes kept data:\n%s", calls)
	}
	if err = Down(context.Background(), Options{Name: "never-started", Docker: docker}); err == nil {
		t.Fatal("down of an unknown stack succeeded")
	}
}

func TestUpgradeFollowsTheCLI(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "v0.3.0"
	saved := Settings{Port: 1, SMTPPort: 2, APIKey: "k", Version: "v0.2.0",
		Image: imageRepo + "v0.2.0", BrowserImage: "registry.example/browser:mine", CustomBrowserImage: true}
	var out strings.Builder
	got, err := upgrade(saved, &out)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v0.3.0" || got.Image != imageRepo+"v0.3.0" || got.BrowserImage != "registry.example/browser:mine" || !strings.Contains(out.String(), "v0.2.0") {
		t.Fatalf("upgrade = %+v, said %q", got, out.String())
	}
	// A stack written before versions were recorded keeps images from
	// elsewhere and bumps the release ones.
	legacy := Settings{Image: imageRepo + "latest", BrowserImage: "openbase/browser:onboard"}
	if got, err = upgrade(legacy, io.Discard); err != nil || got.Image != imageRepo+"v0.3.0" || got.BrowserImage != "openbase/browser:onboard" || !got.CustomBrowserImage {
		t.Fatalf("legacy upgrade = %+v, %v", got, err)
	}
	// A newer stack is refused with the way to upgrade.
	if _, err = upgrade(Settings{Version: "v0.10.0", Image: "x", BrowserImage: "y"}, io.Discard); err == nil || !strings.Contains(err.Error(), "install.sh") {
		t.Fatalf("newer stack: %v", err)
	}
	same := Settings{Version: "v0.3.0", Image: "pinned", BrowserImage: "pinned"}
	if got, err = upgrade(same, io.Discard); err != nil || got != same {
		t.Fatalf("same release changed the stack: %+v %v", got, err)
	}
	for _, c := range [][3]string{{"v1.0.0", "v0.9.9", "y"}, {"v0.10.0", "v0.9.0", "y"}, {"v1.0.0", "v1.0.0-rc.1", "y"}, {"v1.0.0-rc.1", "v1.0.0", "n"}, {"dev", "v1.0.0", "n"}, {"v1.0.0", "dev", "n"}} {
		if newer(c[0], c[1]) != (c[2] == "y") {
			t.Errorf("newer(%s, %s) = %v", c[0], c[1], c[2] != "y")
		}
	}
}

func TestUpRefusesBusyPort(t *testing.T) {
	t.Setenv("OPENBASE_HOME", t.TempDir())
	docker, _ := fake(t, "")
	t.Setenv("FAKE_RUNNING", "")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port
	_, err = Up(t.Context(), Options{Name: "onboard-busy", Port: port, SMTPPort: 18898, Docker: docker})
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("busy port: %v", err)
	}
	if _, err = Up(t.Context(), Options{Name: "onboard-busy", Port: 18897, SMTPPort: 18897, Docker: docker}); err == nil {
		t.Fatal("accepted the same port twice")
	}
}
