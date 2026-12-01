// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/dockertest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

type stack struct {
	ctx                                                         context.Context
	base, network, key, otherKey, project, otherProject, secret string
	dsn                                                         string
	blobs                                                       string // the blob directory
	db                                                          *store.Store
	stop                                                        func()
}

// liveEmbedOrigin is the stack's OPENBASE_LIVE_ALLOWED_ORIGINS entry.
const liveEmbedOrigin = "https://embed.example.com"

func command(t *testing.T, args ...string) string {
	t.Helper()
	args = withTestRunLabel(args)
	// A loaded CI host can take tens of seconds to start a container.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// withTestRunLabel puts the CI job's test-run label (dockertest.RunEnv) on
// what docker run, docker create and docker network create make, so the job's
// last step removes them even when a timed-out test binary never ran its
// cleanups.
func withTestRunLabel(args []string) []string {
	n := 0
	switch {
	case len(args) > 0 && (args[0] == "run" || args[0] == "create"):
		n = 1
	case len(args) > 1 && args[0] == "network" && args[1] == "create":
		n = 2
	}
	label := dockertest.LabelArgs()
	if n == 0 || label == nil {
		return args
	}
	return slices.Concat(args[:n], label, args[n:])
}

// removeContainer removes a container that the control plane may be
// removing at the same moment: Docker then answers "removal ... is already in
// progress" or "No such container", and the container is waited out instead.
func removeContainer(t *testing.T, id string) {
	t.Helper()
	dockertest.RemoveContainers(t, id)
}
func cli(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(t.Context(), args, &out); err != nil {
		t.Fatal(err)
	}
	value := strings.TrimSuffix(out.String(), "\n")
	if value == "" || strings.ContainsAny(value, "\r\n") {
		t.Fatal("CLI did not return exactly one value")
	}
	return value
}

// stackPostgres gives a new stack its database; the chaos gate swaps in one
// it can restart.
var stackPostgres = storetest.Postgres

func newStack(t *testing.T) *stack {
	t.Helper()
	return newStackOn(t, "openbase-a-"+uuid.NewString())
}

// newStackOn starts a control plane whose sessions join network, which may
// already exist (the platform tests put fixture containers on it first).
func newStackOn(t *testing.T, network string) *stack {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	db, dsn := stackPostgres(t)
	// The control plane runs as a role that does not own the schema, as
	// compose sets it up, so every test also checks it needs nothing more
	// than store.GrantApp gives it.
	appDSN := strings.Replace(dsn, "postgres://postgres@", "postgres://openbase_app@", 1)
	if admin, err := pgx.Connect(t.Context(), dsn); err != nil {
		t.Fatal(err)
	} else {
		_, err = admin.Exec(t.Context(), "CREATE ROLE openbase_app LOGIN")
		_ = admin.Close(t.Context())
		if err != nil {
			t.Fatal(err)
		}
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err = ln.Close(); err != nil {
		t.Fatal(err)
	}
	f := &stack{ctx: t.Context(), db: db, dsn: dsn, blobs: t.TempDir(), base: "http://" + addr, network: network, secret: uuid.NewString()}
	f.key, err = auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	image := config.IntegrationImage()
	command(t, "image", "inspect", "--format", "{{.Id}}", image)
	for k, v := range map[string]string{
		"OPENBASE_LISTEN_ADDR": addr, "OPENBASE_PUBLIC_URL": f.base, "OPENBASE_CONNECT_URL": "",
		"OPENBASE_INTERNAL_LISTEN_ADDR": "", "OPENBASE_INTERNAL_URL": "", "OPENBASE_SESSION_NETWORK": f.network,
		"OPENBASE_DATABASE_URL": appDSN, "OPENBASE_DATABASE_MIGRATE_URL": dsn, "OPENBASE_BOOTSTRAP_API_KEY": f.key, "OPENBASE_SECRET_KEY": f.secret, "OPENBASE_BROWSER_IMAGE": image,
		"OPENBASE_BLOB_DIR": f.blobs, "OPENBASE_DEFAULT_CONCURRENCY": envOr("OPENBASE_TEST_DEFAULT_CONCURRENCY", "2"), "OPENBASE_DISCONNECT_GRACE": "800ms",
		"OPENBASE_SESSION_MEMORY": envOr("OPENBASE_TEST_SESSION_MEMORY", "384m"), "OPENBASE_SESSION_SHM": "128m", "OPENBASE_SESSION_START_TIMEOUT": envOr("OPENBASE_TEST_SESSION_START_TIMEOUT", "30s"),
		"OPENBASE_LIVE_ALLOWED_ORIGINS": liveEmbedOrigin,
		// The server's sessions and warm browsers carry the CI job's test-run
		// label too; "" (no extra labels) outside CI.
		"OPENBASE_SESSION_LABELS": dockertest.RunLabel(),
		// Tests share one host and size their own load: admission caps only
		// where a test sets them (auto derives them from the host).
		"OPENBASE_MAX_SESSIONS": envOr("OPENBASE_MAX_SESSIONS", "0"), "OPENBASE_MAX_STARTING": envOr("OPENBASE_MAX_STARTING", "0"),
	} {
		t.Setenv(k, v)
	}
	t.Cleanup(func() {
		if f.stop != nil {
			f.stop()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ids, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=openbase.network="+f.network).Output()
		if err != nil {
			t.Error(err)
			return
		}
		for _, id := range strings.Fields(string(ids)) {
			removeContainer(t, id)
		}
		// The per-session networks a stopped control plane left.
		if nets, err := exec.CommandContext(ctx, "docker", "network", "ls", "-q", "--filter", "label=openbase.network="+f.network).Output(); err == nil && len(bytes.TrimSpace(nets)) != 0 {
			dockertest.RemoveNetworks(t, strings.Fields(string(nets))...)
		}
		network, _ := exec.CommandContext(ctx, "docker", "network", "ls", "-q", "--filter", "name=^"+f.network+"$").Output()
		if len(bytes.TrimSpace(network)) != 0 {
			dockertest.RemoveNetworks(t, f.network)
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
func (f *stack) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	go func() { done <- serve(ctx) }()
	deadline := time.NewTimer(40 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("start control plane: %v", err)
		case <-deadline.C:
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("control plane readiness timed out: %v", err)
			}
			t.Fatal("control plane readiness timed out")
		case <-time.After(80 * time.Millisecond):
		}
		req, err := http.NewRequestWithContext(ctx, "GET", f.base+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == 200 {
			break
		}
	}
	f.stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop control plane: %v", err)
		}
		f.stop = nil
	}
}

type result struct {
	status int
	data   []byte
	err    error
	header http.Header
}

func (f *stack) call(ctx context.Context, method, path, key string, body io.Reader, headers map[string]string) result {
	req, err := http.NewRequestWithContext(ctx, method, f.base+path, body)
	if err != nil {
		return result{err: err}
	}
	if key != "" {
		req.Header.Set("X-BB-API-Key", key)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return result{status: resp.StatusCode, data: b, err: err, header: resp.Header}
}
func (f *stack) json(ctx context.Context, method, path, key, body string) result {
	return f.call(ctx, method, path, key, strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
}
func (r result) expect(t *testing.T, code int, dst any) {
	t.Helper()
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.status != code {
		var e struct{ Message string }
		_ = json.Unmarshal(r.data, &e)
		t.Fatalf("HTTP %d, want %d (%s)", r.status, code, e.Message)
	}
	if code >= 400 {
		var e map[string]any
		if json.Unmarshal(r.data, &e) != nil || len(e) != 3 || e["statusCode"] != float64(code) || e["error"] != http.StatusText(code) || e["message"] == "" {
			t.Fatal("invalid Browserbase error envelope")
		}
	}
	if dst != nil {
		if err := json.Unmarshal(r.data, dst); err != nil {
			t.Fatal(err)
		}
	}
}

type browser struct {
	ID, Status, ConnectURL, SigningKey, SeleniumRemoteURL, ProjectID string
	KeepAlive                                                        bool
}

func (f *stack) create(t *testing.T, key, body string) browser {
	t.Helper()
	var b browser
	f.json(t.Context(), "POST", "/v1/sessions", key, body).expect(t, 201, &b)
	if b.ID == "" || b.Status != store.Running || b.ConnectURL == "" || b.SigningKey == "" || b.SeleniumRemoteURL != f.base+"/webdriver" {
		t.Fatal("invalid running session shape")
	}
	return b
}
func (f *stack) release(t *testing.T, key, id string) {
	t.Helper()
	var b browser
	f.json(t.Context(), "POST", "/v1/sessions/"+id, key, `{"status":"REQUEST_RELEASE"}`).expect(t, 200, &b)
	if b.Status != store.Completed {
		t.Fatalf("release: %s", b.Status)
	}
}
func (f *stack) keyFor(b browser) string {
	if b.ProjectID == f.otherProject {
		return f.otherKey
	}
	return f.key
}
func (f *stack) waitStatus(t *testing.T, b browser, status string, reason contract.FailureReason, wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	var last struct {
		Status        string
		FailureReason contract.FailureReason
		EndedAt       *time.Time
	}
	for ctx.Err() == nil {
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID, f.keyFor(b), "").expect(t, 200, &last)
		if last.Status == status {
			if last.FailureReason != reason || last.EndedAt == nil {
				t.Fatalf("end status %s, reason %s, ended=%v", last.Status, last.FailureReason, last.EndedAt != nil)
			}
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("last status %s (%s), want %s (%s)", last.Status, last.FailureReason, status, reason)
}
func extension(t *testing.T) ([]byte, []byte, string) {
	t.Helper()
	var archive, body bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, contents := range map[string]string{"addon/manifest.json": `{"manifest_version":3,"name":"OpenBase fixture","version":"1.0","content_scripts":[{"matches":["http://*/*"],"js":["marker.js"]}]}`, "addon/marker.js": `document.documentElement.dataset.openbaseExtension="loaded";`} {
		entry, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(entry, contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	m := multipart.NewWriter(&body)
	part, err := m.CreateFormFile("file", "addon.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes(), body.Bytes(), m.FormDataContentType()
}

func TestControlPlane(t *testing.T) {
	f := newStack(t)
	t.Run("authentication and bad requests", func(t *testing.T) {
		ctx := t.Context()
		f.json(ctx, "GET", "/v1/projects", "", "").expect(t, 401, nil)
		f.json(ctx, "GET", "/v1/projects", "wrong", "").expect(t, 401, nil)
		var projects []store.Project
		f.call(ctx, "GET", "/v1/projects", "", nil, map[string]string{"Authorization": "Bearer " + f.key}).expect(t, 200, &projects)
		if len(projects) != 1 || projects[0].ID != f.project {
			t.Fatal("incorrect project access")
		}
		f.json(ctx, "GET", "/v1/projects/"+f.project, f.otherKey, "").expect(t, 404, nil)
		f.json(ctx, "GET", "/v1/sessions?projectId="+f.otherProject, f.key, "").expect(t, 401, nil)
		f.json(ctx, "POST", "/v1/sessions", f.key, fmt.Sprintf(`{"projectId":%q}`, f.otherProject)).expect(t, 401, nil)
		for _, body := range []string{`{"timeout":59}`, `{"userMetadata":[]}`, `{"browserSettings":{"viewport":{"height":4321}}}`, `{"proxies":true}`, `{"browserSettings":{"context":{"id":"x"}}}`} {
			f.json(ctx, "POST", "/v1/sessions", f.key, body).expect(t, 400, nil)
		}
		f.json(ctx, "GET", "/v1/sessions?q=x", f.key, "").expect(t, 400, nil)
		f.json(ctx, "GET", "/", "", "").expect(t, 404, nil)
		f.json(ctx, "GET", "/internal/v1/sessions/one/extensions/two", f.key, "").expect(t, 404, nil)
		f.json(ctx, "POST", "/webdriver/session", f.key, "{}").expect(t, 501, nil)
		// Functions run customer code, so on Docker's default runc runtime
		// they stay off unless OPENBASE_FUNCTIONS_ENABLED turns them on.
		if rt := os.Getenv("OPENBASE_DOCKER_RUNTIME"); (rt == "" || rt == "runc") && os.Getenv("OPENBASE_FUNCTIONS_ENABLED") == "" {
			f.json(ctx, "POST", "/v1/functions/builds", f.key, "{}").expect(t, 501, nil)
		}
	})
	t.Run("extension delivery and project boundaries", func(t *testing.T) {
		archive, body, content := extension(t)
		var ext store.Extension
		f.call(t.Context(), "POST", "/v1/extensions", f.key, bytes.NewReader(body), map[string]string{"Content-Type": content}).expect(t, 200, &ext)
		if ext.FileName != "addon.zip" || ext.ProjectID != f.project {
			t.Fatal("wrong extension metadata")
		}
		f.json(t.Context(), "GET", "/v1/extensions/"+ext.ID, f.key, "").expect(t, 200, nil)
		f.json(t.Context(), "GET", "/v1/extensions/"+ext.ID, f.otherKey, "").expect(t, 404, nil)
		f.json(t.Context(), "DELETE", "/v1/extensions/"+ext.ID, f.otherKey, "").expect(t, 404, nil)
		input := fmt.Sprintf(`{"browserSettings":{"extensionId":%q},"keepAlive":true,"userMetadata":{"case":"extension"},"labels":["test"]}`, ext.ID)
		f.json(t.Context(), "POST", "/v1/sessions", f.otherKey, input).expect(t, 404, nil)
		b := f.create(t, f.key, input)
		verifyHardening(t, f, b)
		for _, path := range []string{"/v1/sessions/" + b.ID, "/v1/sessions/" + b.ID + "/debug", "/v1/sessions/" + b.ID + "/logs", "/v1/x/sessions/" + b.ID} {
			f.json(t.Context(), "GET", path, f.otherKey, "").expect(t, 404, nil)
		}
		f.json(t.Context(), "POST", "/v1/sessions/"+b.ID, f.otherKey, `{"status":"REQUEST_RELEASE"}`).expect(t, 404, nil)
		verifyExtension(t, f, b, ext.ID, archive)
		f.call(t.Context(), "DELETE", "/v1/extensions/"+ext.ID, f.key, nil, nil).expect(t, 204, nil)
		f.json(t.Context(), "GET", "/v1/extensions/"+ext.ID, f.key, "").expect(t, 404, nil)
		f.release(t, f.key, b.ID)
		f.release(t, f.key, b.ID)
		f.json(t.Context(), "GET", "/v1/sessions/"+b.ID+"/debug", f.key, "").expect(t, 409, nil)
	})
	t.Run("parallel admission and replay after release", func(t *testing.T) {
		results := make(chan result, 8)
		var wg sync.WaitGroup
		for range cap(results) {
			wg.Go(func() { results <- f.json(t.Context(), "POST", "/v1/sessions", f.key, `{"keepAlive":true}`) })
		}
		wg.Wait()
		close(results)
		var admitted []browser
		for r := range results {
			if r.status == 429 {
				r.expect(t, 429, nil)
				continue
			}
			var b browser
			r.expect(t, 201, &b)
			admitted = append(admitted, b)
		}
		if len(admitted) != 2 {
			t.Fatalf("admitted %d sessions", len(admitted))
		}
		for _, b := range admitted {
			f.release(t, f.key, b.ID)
		}
		headers := map[string]string{"Idempotency-Key": uuid.NewString(), "Content-Type": "application/json"}
		create := func() result {
			return f.call(t.Context(), "POST", "/v1/sessions", f.key, strings.NewReader("{}"), headers)
		}
		first := create()
		var b browser
		first.expect(t, 201, &b)
		f.release(t, f.key, b.ID)
		second := create()
		second.expect(t, 201, nil)
		if !bytes.Equal(first.data, second.data) {
			t.Fatal("idempotent response changed after release")
		}
	})
	t.Run("disconnect reconnect and gateway logs", func(t *testing.T) { testDisconnect(t, f) })
	t.Run("browser and container failures", func(t *testing.T) { testFailures(t, f) })
	t.Run("idle sleep, usage ledger and watchdog", func(t *testing.T) { testIdleSleep(t, f) })
	t.Run("a persisting session ended asleep keeps its context", func(t *testing.T) { testIdleSave(t, f) })
	t.Run("restart reattaches and reconciles", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		lost := f.create(t, f.key, "{}")
		f.stop()
		if command(t, "inspect", "-f", "{{.State.Running}}", "openbase-session-"+b.ID) != "true" {
			t.Fatal("shutdown stopped the browser")
		}
		dockertest.RemoveContainers(t, "openbase-session-"+lost.ID)
		orphan := command(t, "run", "-d", "--network", f.network, "--label", "openbase.managed=true", "--label", "openbase.session_id="+uuid.NewString(), "--label", "openbase.network="+f.network, "--entrypoint", "sleep", "postgres:17", "90")
		// Created and never started, as a create whose answer came too late
		// leaves it.
		created := command(t, "create", "--network", f.network, "--label", "openbase.managed=true", "--label", "openbase.session_id="+uuid.NewString(), "--label", "openbase.network="+f.network, "--entrypoint", "sleep", "postgres:17", "90")
		f.start(t)
		f.waitStatus(t, lost, store.Failed, contract.FailureLost, 5*time.Second)
		if command(t, "ps", "-aq", "--filter", "id="+orphan) != "" {
			t.Fatal("orphan retained")
		}
		if command(t, "ps", "-aq", "--filter", "id="+created) != "" {
			t.Fatal("created, never started orphan retained")
		}
		conn := dial(t, b.ConnectURL)
		_ = conn.CloseNow()
		f.release(t, f.key, b.ID)
	})
	t.Run("absolute expiration survives restart", func(t *testing.T) {
		b := f.create(t, f.key, `{"timeout":60}`)
		keep := f.create(t, f.key, `{"keepAlive":true,"timeout":60}`)
		abandoned := f.create(t, f.otherKey, "{}")
		rejoined := f.create(t, f.otherKey, "{}")
		f.stop()
		f.start(t)
		// Start reattaches before it serves, so every reattached session must
		// end by now + ReattachWindow + DisconnectGrace unless a client rejoins.
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		abandonedBy := time.Now().Add(session.ReattachWindow + cfg.DisconnectGrace + 10*time.Second)
		conn := dial(t, rejoined.ConnectURL)
		stopReading := keepReading(conn)
		f.waitStatus(t, b, store.TimedOut, "", 65*time.Second)
		f.waitStatus(t, keep, store.TimedOut, "", 10*time.Second)
		f.waitStatus(t, abandoned, store.Completed, "", max(time.Until(abandonedBy), 8*time.Second))
		if err := stopReading(); err != nil {
			t.Fatalf("rejoined connection failed while waiting: %v", err)
		}
		cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
		f.release(t, f.otherKey, rejoined.ID)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, _, err := conn.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("release did not close the live gateway connection")
		}

	})
	t.Run("start failure", func(t *testing.T) {
		f.stop()
		t.Setenv("OPENBASE_BROWSER_IMAGE", "openbase/missing:control-a-test")
		f.start(t)
		f.json(t.Context(), "POST", "/v1/sessions", f.key, "{}").expect(t, 503, nil)
		list, err := f.db.List(t.Context(), f.project, store.Failed)
		if err != nil || len(list) == 0 || list[0].FailureReason != contract.FailureBrowserStart {
			t.Fatal("missing image did not record browser_start_failed")
		}
	})
}

func verifyHardening(t *testing.T, f *stack, b browser) {
	t.Helper()
	out := command(t, "inspect", "-f", "{{json .HostConfig}}", "openbase-session-"+b.ID)
	var h struct {
		NetworkMode, Runtime                 string
		CapDrop, SecurityOpt                 []string
		ReadonlyRootfs                       bool
		Tmpfs                                map[string]string
		PortBindings                         map[string]any
		Memory, NanoCPUs, PidsLimit, ShmSize int64
	}
	if err := json.Unmarshal([]byte(out), &h); err != nil {
		t.Fatal(err)
	}
	if (h.NetworkMode != f.network && !strings.HasPrefix(h.NetworkMode, f.network+"-")) || h.Runtime != "runc" || !h.ReadonlyRootfs || len(h.CapDrop) != 1 || h.CapDrop[0] != "ALL" || len(h.PortBindings) != 0 || h.Tmpfs["/tmp"] == "" || h.Memory != 384<<20 || h.NanoCPUs != 2e9 || h.PidsLimit != 1024 || h.ShmSize != 128<<20 {
		t.Fatal("session hardening differs from configuration")
	}
	if !strings.Contains(strings.Join(h.SecurityOpt, " "), "no-new-privileges") || !strings.Contains(strings.Join(h.SecurityOpt, " "), "seccomp=") {
		t.Fatal("missing security option")
	}
}
func verifyExtension(t *testing.T, f *stack, b browser, id string, archive []byte) {
	t.Helper()
	host := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", f.network)
	priv := "http://" + net.JoinHostPort(host, "8081") + "/internal/v1/sessions/" + b.ID + "/extensions/"
	get := func(token, ext string) (int, []byte) {
		req, err := http.NewRequestWithContext(t.Context(), "GET", priv+ext, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		buf, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, buf
	}
	token := auth.NewSigner(f.secret).AgentToken(b.ID)
	if code, blob := get(token, id); code != 200 || !bytes.Equal(blob, archive) {
		t.Fatal("private archive differs")
	}
	if code, _ := get(auth.NewSigner(f.secret).AgentToken(uuid.NewString()), id); code != 401 {
		t.Fatal("cross-session token accepted")
	}
	if code, _ := get(token, uuid.NewString()); code != 404 {
		t.Fatal("unattached extension returned")
	}
	// Check the unzipped fixture in the real session container.
	if command(t, "exec", "openbase-session-"+b.ID, "sh", "-ec", "find /tmp -name marker.js -type f -exec cat {} +") != `document.documentElement.dataset.openbaseExtension="loaded";` {
		t.Fatal("agent did not receive the extension")
	}
}
