// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/dockertest"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway"
	"github.com/coder/websocket"
)

func command(ctx context.Context, dir string, env []string, input, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	// Pass only the toolchain and Docker settings these fixtures actually use.
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN", "BUN_INSTALL_CACHE_DIR", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "XDG_RUNTIME_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(input)
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func mustRun(t *testing.T, dir string, env []string, bin string, args ...string) string {
	t.Helper()
	out, err := command(t.Context(), dir, env, "", bin, args...)
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", bin, err, out)
	}
	return out
}

type stack struct {
	root, net, pg, image, site, token, signingKey, apiKey string
}

func cleanup(t *testing.T, args ...string) {
	t.Helper()
	t.Cleanup(func() {
		// Containers and networks can already be going away; dockertest
		// treats that as removed instead of failing the test.
		switch {
		case args[0] == "rm":
			dockertest.RemoveContainers(t, args[len(args)-1])
			return
		case len(args) > 2 && args[0] == "network" && args[1] == "rm":
			dockertest.RemoveNetworks(t, args[2:]...)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := command(ctx, "", nil, "", "docker", args...); err != nil {
			t.Errorf("Docker cleanup: %v %s", err, out)
		}
	})
}

func (s *stack) launch(t *testing.T, env []string, args ...string) string {
	t.Helper()
	name := "openbase-b-" + strings.ToLower(rand.Text()[:14])
	base := []string{"run", "-d", "--name", name, "--label", "openbase.test.track=browser-agent"}
	mustRun(t, "", env, "docker", append(base, args...)...)
	cleanup(t, "rm", "-f", "-v", name)
	return name
}

func newStack(t *testing.T) *stack {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	s := &stack{root: root, net: "openbase-b-" + strings.ToLower(rand.Text()[:14]),
		token: rand.Text(), signingKey: rand.Text(), apiKey: rand.Text(), image: os.Getenv("OPENBASE_TEST_BROWSER_IMAGE")}
	if s.image == "" {
		s.image = "openbase/browser:b-test"
		_, present := command(t.Context(), "", nil, "", "docker", "image", "inspect", "--format", "{{.Id}}", s.image)
		mustRun(t, root, nil, "make", "image", "BROWSER_IMAGE="+s.image)
		if present != nil {
			cleanup(t, "image", "rm", s.image)
		}
	}
	mustRun(t, "", nil, "docker", "network", "create", "--internal", s.net)
	cleanup(t, "network", "rm", s.net)
	pgImage := "postgres:17-alpine"
	if _, err := command(t.Context(), "", nil, "", "docker", "image", "inspect", "--format", "{{.Id}}", pgImage); err != nil {
		mustRun(t, "", nil, "docker", "pull", pgImage)
		cleanup(t, "image", "rm", pgImage)
	}
	s.pg = s.launch(t, nil, "--network", "none", "--memory", "256m", "--pids-limit", "96", "--tmpfs",
		"/var/lib/postgresql/data:rw,nosuid,nodev,size=120m", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", pgImage)
	until(t, 45*time.Second, func() bool {
		out, err := s.sql(t.Context(), "select version();")
		if err == nil {
			t.Log(out)
		}
		return err == nil
	})
	_, err = s.sql(t.Context(), fmt.Sprintf("CREATE TABLE sessions (id text primary key, signing text, running bool); INSERT INTO sessions VALUES ('%s','%s',true),('%s','',false);", digest("live"), digest(s.signingKey), digest("finished")))
	if err != nil {
		t.Fatal(err)
	}
	sitePath := filepath.Join(t.TempDir(), "fixture-server")
	mustRun(t, root, []string{"CGO_ENABLED=0", "GOOS=linux"}, "go", "build", "-o", sitePath, "./internal/gateway/testdata/site")
	s.launch(t, []string{"FIXTURE_TOKEN=" + s.token}, "--network", s.net, "--network-alias", "site", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--mount", "type=bind,src="+sitePath+",dst=/fixture-server,readonly", "-e", "FIXTURE_TOKEN", "--entrypoint", "/fixture-server", s.image)
	s.site = "http://site:8080"
	return s
}

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func (s *stack) sql(ctx context.Context, query string) (string, error) {
	return command(ctx, "", nil, query, "docker", "exec", "-i", s.pg, "psql", "-h", "127.0.0.1", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres")
}

type directory struct {
	s      *stack
	target contract.SessionTarget
}

func (d directory) lookup(ctx context.Context, column, key string, missing error) (contract.SessionTarget, error) {
	// Only digest values and one of two fixed column names reach the SQL fixture.
	value, err := d.s.sql(ctx, "SELECT running FROM sessions WHERE "+column+"='"+digest(key)+"';")
	switch {
	case err != nil:
		return contract.SessionTarget{}, err
	case value == "":
		return contract.SessionTarget{}, missing
	case value == "f":
		return contract.SessionTarget{}, contract.ErrNotRunning
	default:
		return d.target, nil
	}
}
func (d directory) ResolveSigningKey(ctx context.Context, key string) (contract.SessionTarget, error) {
	return d.lookup(ctx, "signing", key, contract.ErrUnauthorized)
}
func (d directory) ResolveAPIKey(ctx context.Context, key, id string) (contract.SessionTarget, error) {
	if key != d.s.apiKey {
		return contract.SessionTarget{}, contract.ErrUnauthorized
	}
	return d.lookup(ctx, "id", id, contract.ErrNotFound)
}

type browser struct{ name, addr string }

func (s *stack) browser(t *testing.T, cfg contract.SessionConfig, extra ...string) browser {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--network", s.net, "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--security-opt", "seccomp=" + filepath.Join(s.root, "images/browser/seccomp-chromium.json"), "--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,noexec,mode=1777,size=512m", "--shm-size", "256m", "--memory", "1g", "--memory-swap", "1g", "--pids-limit", "256", "--cpus", "2",
		"-e", contract.EnvSessionID, "-e", contract.EnvAgentToken, "-e", contract.EnvControlURL, "-e", contract.EnvSessionConfig}
	name := s.launch(t, []string{contract.EnvSessionID + "=live", contract.EnvAgentToken + "=" + s.token, contract.EnvControlURL + "=" + s.site, contract.EnvSessionConfig + "=" + string(data)}, append(append(args, extra...), s.image)...)
	ip := mustRun(t, "", nil, "docker", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	return browser{name, "http://" + ip + ":" + strconv.Itoa(contract.AgentPort)}
}

func (s *stack) request(ctx context.Context, b browser, path, token string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, b.addr+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var body bytes.Buffer
	_, err = body.ReadFrom(resp.Body)
	return resp.StatusCode, body.Bytes(), err
}

func until(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("condition did not hold within %v", d)
		}
		time.Sleep(60 * time.Millisecond)
	}
}
func (s *stack) ready(t *testing.T, b browser) {
	t.Helper()
	until(t, 25*time.Second, func() bool {
		status, _, _ := s.request(t.Context(), b, contract.AgentPathHealth, s.token)
		if status != 200 && mustRun(t, "", nil, "docker", "inspect", "--format", "{{.State.Running}}", b.name) == "false" {
			t.Fatalf("agent exited before readiness: %s", s.logs(t, b))
		}
		return status == 200
	})
}
func (s *stack) logs(t *testing.T, b browser) string {
	t.Helper()
	out := mustRun(t, "", nil, "docker", "logs", b.name)
	for _, secret := range []string{s.token, s.signingKey, s.apiKey} {
		if strings.Contains(out, secret) {
			t.Fatal("credential in agent log")
		}
	}
	return out
}
func (s *stack) waitExit(t *testing.T, b browser, want int, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	out, err := command(ctx, "", nil, "", "docker", "wait", b.name)
	if err != nil || out != strconv.Itoa(want) {
		t.Fatalf("docker wait = %q %v, want %d; %s", out, err, want, s.logs(t, b))
	}
	t.Logf("agent exit %d", want)
}
func (s *stack) gateway(t *testing.T, b browser, idle time.Duration, observer contract.ConnectionObserver, logs contract.LogSink) (*gateway.Gateway, string) {
	t.Helper()
	g := gateway.New(gateway.Options{Directory: directory{s, contract.SessionTarget{SessionID: "live", AgentURL: b.addr, AgentToken: s.token}}, Observer: observer, Logs: logs, IdleTimeout: idle})
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	return g, "ws" + strings.TrimPrefix(server.URL, "http")
}
func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, nil) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		t.Fatalf("CDP handshake failed (status %d)", websocket.CloseStatus(err))
	}
	c.SetReadLimit(256 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}
