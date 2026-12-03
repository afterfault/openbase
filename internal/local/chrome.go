// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/safeexec"
)

// Chrome is a browser process the daemon started.
type Chrome struct {
	Path     string
	Profile  string
	Headed   bool
	Endpoint string // ws://127.0.0.1:<port>/devtools/browser/<id>
	Pid      int
	Started  time.Time

	cmd  *exec.Cmd
	done chan struct{} // closed when the process exits
	err  error         // its exit status, once done
}

// startWait bounds how long a browser has to open its debugging port.
var startWait = 30 * time.Second

// chromeArgs are the flags local browsers run with: debugging on loopback
// only (Chrome binds 127.0.0.1 unless told otherwise) on a port it picks,
// the profile's own user data directory, and none of the first-run and
// background work a person's browser does.
func chromeArgs(profileDir string, headed bool) []string {
	args := []string{
		"--remote-debugging-port=0",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-sync",
		"--disable-features=Translate,MediaRouter,OptimizationHints",
		"--password-store=basic",
		"--use-mock-keychain",
	}
	if !headed {
		args = append(args, "--headless=new", "--hide-scrollbars", "--mute-audio")
	}
	// Chrome refuses to run as root with its sandbox (containers, CI).
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		args = append(args, "--no-sandbox")
	}
	return append(args, "about:blank")
}

// Launch starts a browser on profileDir and waits for its CDP endpoint.
func Launch(ctx context.Context, path, profile, profileDir string, headed bool, log io.Writer) (*Chrome, error) {
	if err := ensureDir(profileDir); err != nil {
		return nil, fmt.Errorf("profile directory: %w", err)
	}
	portFile := filepath.Join(profileDir, "DevToolsActivePort")
	_ = os.Remove(portFile)
	// The process outlives ctx: it runs until Close.
	prog, err := safeexec.Abs(path) // the browser Find chose or OPENBASE_CHROME named
	if err != nil {
		return nil, err
	}
	cmd := prog.Command(context.WithoutCancel(ctx), chromeArgs(profileDir, headed)...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", path, err)
	}
	c := &Chrome{Path: path, Profile: profile, Headed: headed, Pid: cmd.Process.Pid, Started: time.Now(), cmd: cmd, done: make(chan struct{})}
	go func() {
		c.err = cmd.Wait()
		close(c.done)
	}()
	deadline := time.NewTimer(startWait)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if ep, ok := readPortFile(portFile); ok {
			c.Endpoint = ep
			return c, nil
		}
		select {
		case <-c.done:
			return nil, fmt.Errorf("%s exited as it started (%w); a profile in use by another browser, or missing system libraries, can cause this: see the daemon log", path, c.err)
		case <-deadline.C:
			c.kill()
			return nil, fmt.Errorf("%s did not open its debugging port within %s", path, startWait)
		case <-ctx.Done():
			c.kill()
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// readPortFile reads the port and browser path Chrome writes once its
// debugging server listens.
func readPortFile(path string) (string, bool) {
	f, err := os.Open(path) //nolint:gosec // inside the profile directory
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() {
		lines = append(lines, strings.TrimSpace(sc.Text()))
	}
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "/devtools/browser/") {
		return "", false
	}
	if p, err := strconv.Atoi(lines[0]); err != nil || p <= 0 || p > 65535 {
		return "", false
	}
	return "ws://127.0.0.1:" + lines[0] + lines[1], true
}

// Alive reports whether the process still runs.
func (c *Chrome) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// Done is closed when the process exits.
func (c *Chrome) Done() <-chan struct{} { return c.done }

// Close asks the browser to quit, so it closes its windows and helper
// processes itself, and kills it if it has not within a few seconds.
func (c *Chrome) Close() {
	if !c.Alive() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if ws, err := wsrelay.Dial(ctx, c.Endpoint, "", nil); err == nil {
		_ = ws.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.close"}`))
		select {
		case <-c.done:
		case <-ctx.Done():
		}
		_ = ws.CloseNow()
	}
	c.kill()
}

func (c *Chrome) kill() {
	if c.Alive() {
		_ = c.cmd.Process.Kill()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// errNoDaemon means no daemon answers on the socket.
var errNoDaemon = errors.New("no local browser daemon is running")
