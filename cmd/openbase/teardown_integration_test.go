// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestTeardownLeavesNothing checks that a session leaves nothing behind for
// the next one: its sandbox wrote nothing outside its memory-backed scratch
// space, the sandbox and its network are removed when it ends, and the next
// session, from a warm pool refilled meanwhile, gets a different sandbox
// with none of the first one's files, downloads, cookies or site storage.
func TestTeardownLeavesNothing(t *testing.T) {
	network := "openbase-teardown-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=teardown", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>page</title><link rel=icon href=data:,>")
	})
	mux.HandleFunc("GET /file", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="teardown-marker.txt"`)
		_, _ = io.WriteString(w, "a downloaded file")
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	site := "http://" + ln.Addr().String()
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	t.Setenv("OPENBASE_WARM_POOLS", "default:size=1")
	f := newStackOn(t, network)
	waitFor(t, "a ready warm sandbox", 90*time.Second, func() bool { return len(f.readyWarm(t)) == 1 })

	inSandbox := func(t *testing.T, name, script string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "docker", "exec", name, "sh", "-c", script).CombinedOutput() // #nosec G204 -- a test-created sandbox and a fixed script
		if err != nil {
			t.Fatalf("docker exec %s: %v: %s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const find = `find /tmp /home/openbase -name '*teardown-marker*' 2>/dev/null; true`

	// The first session signs in, in effect: a cookie, site storage, a
	// download and a file in its scratch space.
	a := f.create(t, f.key, "{}")
	if v := f.extraOf(t, f.key, a.ID); v.StartPath != "warm" {
		t.Fatalf("start path %q, want warm", v.StartPath)
	}
	first := "openbase-session-" + a.ID
	firstID := command(t, "inspect", "--format", "{{.Id}}", first)
	firstNet := command(t, "inspect", "--format", "{{.HostConfig.NetworkMode}}", first)
	c := dial(t, a.ConnectURL)
	s := openPage(t, c)
	if _, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": site + "/page"}, s); msg != "" {
		t.Fatal(msg)
	}
	set := `new Promise((done) => { const tick = () => document.title === "page" ? (document.cookie = "teardown-marker=1; max-age=3600", localStorage.setItem("teardown-marker", "1"), done(document.cookie)) : setTimeout(tick, 50); tick() })`
	if got := evaluate(t, c, 4, s, set); !strings.Contains(got, "teardown-marker=1") {
		t.Fatalf("cookie not set: %q", got)
	}
	_, _ = cdpTry(t, c, 5, "Page.navigate", map[string]any{"url": site + "/file"}, s)
	waitFor(t, "the download in the sandbox", 20*time.Second, func() bool {
		return strings.Contains(inSandbox(t, first, find), "teardown-marker.txt")
	})
	inSandbox(t, first, "echo x > /tmp/teardown-marker-scratch && echo x > $HOME/teardown-marker-home")
	// The root filesystem is read-only: nothing lands in the container's
	// own layer, so nothing outside the memory-backed mounts can outlive it.
	if out, err := exec.CommandContext(t.Context(), "docker", "exec", first, "sh", "-c", "echo x > /teardown-marker-root").CombinedOutput(); err == nil { // #nosec G204 -- a test-created sandbox
		t.Fatalf("the sandbox wrote to its root filesystem: %s", out)
	}
	if diff := layerChanges(command(t, "diff", first), command(t, "inspect", "-f", "{{range $k, $v := .HostConfig.Tmpfs}}{{$k}} {{end}}{{range .Mounts}}{{.Destination}} {{end}}", first)); len(diff) != 0 {
		t.Fatalf("the sandbox changed its image layer:\n%s", strings.Join(diff, "\n"))
	}
	_ = c.CloseNow()
	f.release(t, f.key, a.ID)

	// Its sandbox and network are removed.
	waitFor(t, "the first sandbox removed", 30*time.Second, func() bool {
		return exec.CommandContext(t.Context(), "docker", "inspect", firstID).Run() != nil // #nosec G204 -- a container ID from docker
	})
	if strings.HasPrefix(firstNet, "openbase-") {
		waitFor(t, "the first session's network removed", 30*time.Second, func() bool {
			return exec.CommandContext(t.Context(), "docker", "network", "inspect", firstNet).Run() != nil // #nosec G204 -- a network name from docker
		})
	}

	// The next session gets the refilled pool's sandbox: a different one,
	// with nothing of the first.
	waitFor(t, "the pool refilled", 90*time.Second, func() bool { return len(f.readyWarm(t)) == 1 })
	b := f.create(t, f.key, "{}")
	defer f.release(t, f.key, b.ID)
	if v := f.extraOf(t, f.key, b.ID); v.StartPath != "warm" {
		t.Fatalf("start path %q, want warm", v.StartPath)
	}
	second := "openbase-session-" + b.ID
	if id := command(t, "inspect", "--format", "{{.Id}}", second); id == firstID {
		t.Fatal("the second session got the first one's sandbox")
	}
	if got := inSandbox(t, second, find); got != "" {
		t.Fatalf("the second sandbox holds the first one's files: %s", got)
	}
	c2 := dial(t, b.ConnectURL)
	defer func() { _ = c2.CloseNow() }()
	var cookies struct{ Cookies []struct{ Name string } }
	cdp(t, c2, "Storage.getCookies", map[string]any{}, "", &cookies)
	for _, ck := range cookies.Cookies {
		if ck.Name == "teardown-marker" {
			t.Fatal("the second browser has the first one's cookie")
		}
	}
	s2 := openPage(t, c2)
	if _, msg := cdpTry(t, c2, 3, "Page.navigate", map[string]any{"url": site + "/page"}, s2); msg != "" {
		t.Fatal(msg)
	}
	get := `new Promise((done) => { const tick = () => document.title === "page" ? done(String(localStorage.getItem("teardown-marker")) + "|" + document.cookie) : setTimeout(tick, 50); tick() })`
	if got := evaluate(t, c2, 4, s2, get); got != "null|" {
		t.Fatalf("the second browser sees the first one's site data: %q", got)
	}
}

// layerChanges lists the lines of docker diff output that are not the
// container's own mount points or the directories above them: Docker adds an
// empty directory to the layer for a mount point the image lacks, and what is
// written below one lands in the mount, not the layer.
func layerChanges(diff, mounts string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(diff), "\n") {
		kind, path, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		allowed := false
		for _, m := range strings.Fields(mounts) {
			if kind == "A" && path == m || kind == "C" && strings.HasPrefix(m+"/", strings.TrimSuffix(path, "/")+"/") {
				allowed = true
			}
		}
		if !allowed {
			out = append(out, line)
		}
	}
	return out
}
