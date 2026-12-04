// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package doccheck

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runnable lists the shell blocks that run as written on a machine with
// nothing but the openbase binary, a Chrome and the tools in needs: local
// mode, no server, no network beyond localhost. The block is the one in
// file whose first line is first. Blocks that need a server (openbase up),
// Docker, a cloud account or a person stay out; the cheap checks cover
// their flags and paths.
var runnable = []struct {
	file, first string
	needs       []string          // tools on PATH, else the block is skipped
	env         map[string]string // what the doc around the block says to set
	site        string            // serve signInPage on this address while it runs
}{
	{file: "docs/cli-browse.md", first: "openbase b goto localhost:3000", site: "127.0.0.1:3000"},
	{file: "docs/local-mode.md", first: "claude mcp add openbase -- openbase mcp", needs: []string{"claude"}},
	{file: "docs/mcp.md", first: "claude mcp add --transport http openbase", needs: []string{"claude"}, env: map[string]string{"OB_KEY": "doccheck"}},
	{file: "docs/mcp.md", first: "claude mcp add openbase --env", needs: []string{"claude"}, env: map[string]string{"OB_KEY": "doccheck"}},
}

// signInPage is the page docs/cli-browse.md shows a snapshot of.
const signInPage = `<!doctype html><title>Sign in</title>
<h1>Sign in</h1>
<form onsubmit="event.preventDefault(); document.querySelector('output').textContent = 'Signed in as ' + this.email.value">
<label>Email <input name="email" type="email"></label>
<label>Password <input name="password" type="password"></label>
<button>Sign in</button>
</form>
<output></output>`

// TestDocBlocksRun runs the runnable blocks, each in a fresh HOME with the
// openbase built from this tree first on PATH, local mode and
// OPENBASE_CHROME set to OPENBASE_TEST_CHROME. It starts real browsers, so
// it runs only with OPENBASE_DOCCHECK_RUN=1.
func TestDocBlocksRun(t *testing.T) {
	if os.Getenv("OPENBASE_DOCCHECK_RUN") != "1" {
		t.Skip("set OPENBASE_DOCCHECK_RUN=1 (and OPENBASE_TEST_CHROME) to run the doc blocks")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the doc blocks are POSIX shell")
	}
	chrome := os.Getenv("OPENBASE_TEST_CHROME")
	if chrome == "" {
		t.Fatal("OPENBASE_TEST_CHROME must name a Chrome or Chromium executable")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	buildOpenBase(t, bin)
	docs := map[string]*doc{}
	for i, r := range runnable {
		if docs[r.file] == nil {
			docs[r.file] = parseDoc(t, r.file)
		}
		var body []string
		for _, b := range docs[r.file].blocks {
			if isShell(b.lang) && len(b.body) > 0 && strings.HasPrefix(strings.TrimSpace(b.body[0]), r.first) {
				body = b.body
				break
			}
		}
		name := strings.TrimSuffix(filepath.Base(r.file), ".md") + "-" + strings.Fields(r.first)[0] + "-" + strconv.Itoa(i)
		t.Run(name, func(t *testing.T) {
			if body == nil {
				t.Fatalf("%s has no shell block starting %q any more: update the runnable list", r.file, r.first)
			}
			for _, tool := range r.needs {
				if _, err := exec.LookPath(tool); err != nil {
					t.Skipf("needs %s on PATH", tool)
				}
			}
			dir := filepath.Join(root, name)
			home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
			// The daemon's socket lives under HOME, and a Unix socket path
			// holds at most 104-108 bytes: under a long TMPDIR use /tmp.
			if len(home+"/.openbase/local/openbase.sock") > 100 {
				short, err := os.MkdirTemp("/tmp", "obdoc-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(short) })
				home = filepath.Join(short, "home")
			}
			for _, d := range []string{home, work} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			// The daemon and the browser outlive the block by a minute; stop
			// every process that runs from this directory's binaries or profiles.
			t.Cleanup(func() { killUnder(root, home) })
			if r.site != "" {
				serveSite(t, r.site)
			}
			script := filepath.Join(dir, "block.sh")
			if err := os.WriteFile(script, []byte(strings.Join(body, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-eo", "pipefail", script)
			cmd.Dir = work
			cmd.Env = append(sandboxEnv(home), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "OPENBASE_CHROME="+chrome)
			for k, v := range r.env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			out, err := cmd.CombinedOutput()
			t.Logf("%s:\n%s", r.file, out)
			if err != nil {
				t.Fatalf("the block in %s failed: %v", r.file, err)
			}
		})
	}
}

// serveSite serves signInPage on addr until the test ends.
func serveSite(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the block opens %s as written, and it is busy: %v", addr, err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(signInPage))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// killUnder kills the processes whose command line names a path under one
// of dirs (Linux: /proc), so no daemon or browser outlives the test.
func killUnder(dirs ...string) {
	procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range procs {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		cl := string(b)
		for _, d := range dirs {
			if strings.Contains(cl, d) {
				n, err := strconv.Atoi(filepath.Base(filepath.Dir(p)))
				if err != nil {
					break
				}
				if pr, err := os.FindProcess(n); err == nil && pr.Pid != os.Getpid() {
					_ = pr.Kill()
				}
				break
			}
		}
	}
}
