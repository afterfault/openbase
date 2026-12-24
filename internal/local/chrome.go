// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/localdisplay"
	"github.com/afterfault/openbase/internal/safeexec"
)

// Chrome is a browser process the daemon started.
type Chrome struct {
	Path    string
	Profile string
	Headed  bool
	// Offscreen: headed, with its windows kept off the screen.
	Offscreen bool
	Pid       int
	Started   time.Time

	cmd  *exec.Cmd
	mux  *cdpMux       // the debugging pipe, shared by the daemon's clients
	done chan struct{} // closed when the process exits
	err  error         // its exit status, once done
}

// getenv reads the environment; tests replace it.
var getenv = os.Getenv

// startWait bounds how long a browser has to answer on its debugging pipe.
var startWait = 30 * time.Second

// chromeArgs is what a local browser starts with: chromeFlags, then how it
// starts. A headless or off-screen browser starts on about:blank. One on
// the screen starts with no window: every page it shows is in a browser
// context of its own, which opens its own window, so a start window would
// only sit beside it, blank (a handoff showed two windows).
func chromeArgs(profileDir string, headed, offscreen bool) []string {
	if headed && !offscreen {
		return append(chromeFlags(profileDir, headed, offscreen), "--no-startup-window")
	}
	return append(chromeFlags(profileDir, headed, offscreen), "about:blank")
}

// chromeFlags are the flags local browsers run with: the profile's own user
// data directory, and none of the first-run and background work a person's
// browser does. Debugging goes over a pipe (debugPipe adds its flags): the
// browser opens no debugging port. An offscreen browser is headed, with
// its windows off the screen (localdisplay.Offscreen).
//
// A local browser acts for the person running it, so sites see it as they
// see that person's Chrome: no navigator.webdriver (the AutomationControlled
// Blink feature sets it for a browser under remote debugging), and a
// headless one has a desktop-sized window and screen in place of headless
// Chrome's 800x600 (presentAsChrome does the user agent). Its scrollbars
// stay hidden, as overlay scrollbars are on a Mac, so screenshots of a
// page are as wide as its viewport.
func chromeFlags(profileDir string, headed, offscreen bool) []string {
	features := "Translate,MediaRouter,OptimizationHints"
	if offscreen {
		headed = true
		features += "," + localdisplay.OcclusionFeature
	}
	args := []string{
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-sync",
		"--disable-features=" + features,
		"--disable-blink-features=AutomationControlled",
		"--password-store=basic",
		"--use-mock-keychain",
	}
	if !headed {
		args = append(args, "--headless=new", "--hide-scrollbars", "--mute-audio",
			"--window-size="+headlessScreen.w+","+headlessScreen.h, "--screen-info={"+headlessScreen.w+"x"+headlessScreen.h+"}")
	}
	// OPENBASE_BROWSER_WEBMCP gives every page document.modelContext, as
	// it does for server sessions (docs/webmcp.md).
	if on, _ := strconv.ParseBool(getenv("OPENBASE_BROWSER_WEBMCP")); on {
		args = append(args, "--enable-features=WebMCP")
	}
	if offscreen {
		args = append(args, localdisplay.OffscreenArgs()...)
	}
	// Chrome refuses to run as root with its sandbox (containers, CI).
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		args = append(args, "--no-sandbox")
	}
	return args
}

// startLogLimit is how much of a starting browser's stderr is kept: what a
// browser says before it exits at once comes first (a start that works
// writes a few KiB of complaints before that).
const startLogLimit = 64 << 10

// startLog is the stderr of a browser. All of it goes on to the daemon's
// log, as if the browser wrote there itself; the first startLogLimit bytes
// are kept for startFailure, which reads them once the browser has exited.
type startLog struct {
	out  io.Writer
	kept []byte
}

func (l *startLog) Write(p []byte) (int, error) {
	if room := startLogLimit - len(l.kept); room > 0 {
		l.kept = append(l.kept, p[:min(room, len(p))]...)
	}
	return l.out.Write(p)
}

// headlessScreen is a headless browser's screen and window: the most common
// desktop screen, with the window maximized on it.
var headlessScreen = struct{ w, h string }{"1920", "1080"}

// Launch starts a browser on profileDir and waits until it answers on its
// debugging pipe. offscreen keeps a headed browser's windows off the screen.
func Launch(ctx context.Context, path, profile, profileDir string, headed, offscreen bool, log io.Writer) (*Chrome, error) {
	headed = headed || offscreen
	if err := ensureDir(profileDir); err != nil {
		return nil, fmt.Errorf("profile directory: %w", err)
	}
	// The process outlives ctx: it runs until Close.
	prog, err := safeexec.Abs(path) // the browser Find chose or OPENBASE_CHROME named
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe() // commands: the daemon writes, the browser reads
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe() // replies and events: the browser writes
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return nil, err
	}
	cmd := prog.Command(context.WithoutCancel(ctx))
	cmd.Args = append(cmd.Args, append(debugPipe(cmd, inR, outW), chromeArgs(profileDir, headed, offscreen)...)...)
	// What the browser says on stderr as it starts tells why it may exit
	// at once.
	stderr := &startLog{out: log}
	cmd.Stdout, cmd.Stderr = log, stderr
	// A helper the browser leaves behind can hold its stderr open: Wait
	// stops waiting for it soon after the browser itself exits.
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Start()
	// The browser holds its own ends now.
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		_, _ = inW.Close(), outR.Close()
		return nil, fmt.Errorf("start %s: %w", path, err)
	}
	c := &Chrome{Path: path, Profile: profile, Headed: headed, Offscreen: offscreen, Pid: cmd.Process.Pid, Started: time.Now(), cmd: cmd, done: make(chan struct{})}
	c.mux = newCDPMux(inW, outR)
	go func() {
		c.err = cmd.Wait()
		_, _ = inW.Close(), outR.Close()
		close(c.done)
	}()
	wctx, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	ready := make(chan error, 1)
	go func() {
		_, err := c.mux.call(wctx, "Browser.getVersion", nil)
		ready <- err
	}()
	select {
	case err := <-ready:
		if err == nil {
			if !headed {
				// Without it the browser still works; it says HeadlessChrome.
				if err := presentAsChrome(wctx, c.mux); err != nil {
					_, _ = fmt.Fprintf(log, "openbase: the headless browser keeps its own user agent: %v\n", err)
				}
			}
			return c, nil
		}
		select {
		case <-c.done:
			return nil, startFailure(ctx, path, string(stderr.kept), c.err)
		case <-time.After(time.Second):
		}
		c.kill()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s did not answer on its debugging pipe within %s (%w)", path, startWait, err)
	case <-c.done:
		return nil, startFailure(ctx, path, string(stderr.kept), c.err)
	}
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

// answers reports whether the browser runs and its debugging pipe is still
// open. The pipe ends as the browser dies, but Alive can say true for a
// while after: the exit shows once Wait returns, and Wait also waits for the
// browser's helper processes to close the log output they share with it.
// A browser whose pipe closed can serve no one, so the daemon starts a new
// one instead of handing it out.
func (c *Chrome) answers() bool {
	select {
	case <-c.mux.done:
		return false
	default:
		return c.Alive()
	}
}

// responds asks the browser a question and reports whether it says anything
// within wait. A browser can freeze with its process alive and its pipe open
// (seen on Windows when the display driver restarted: Chrome waits for a GPU
// process that never comes up), and then every session on it hangs. Any
// message counts, so a browser that is only slow is not taken for a frozen
// one, and nor is one asked by a caller that gave up.
func (c *Chrome) responds(ctx context.Context, wait time.Duration) bool {
	if !c.answers() {
		return false
	}
	before := c.mux.heard.Load()
	cctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	answered := make(chan error, 1)
	// On its own goroutine: writing to a frozen browser blocks once the pipe
	// is full, until the browser is killed.
	go func() {
		_, err := c.mux.call(cctx, "Browser.getVersion", nil)
		answered <- err
	}()
	select {
	case err := <-answered:
		if err == nil {
			return true
		}
	case <-cctx.Done():
	}
	if ctx.Err() != nil {
		return true
	}
	return c.answers() && c.mux.heard.Load() != before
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
	go func() { _, _ = c.mux.call(ctx, "Browser.close", nil) }()
	select {
	case <-c.done:
	case <-ctx.Done():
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
