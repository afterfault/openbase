// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localdisplay"
	"github.com/afterfault/openbase/internal/safefile"
)

// Usage lists the browse commands.
const Usage = `openbase b: drive a browser on this machine from the shell. Each caller gets
its own browser context and tabs in a shared local browser.

Navigate   goto <url> | back | forward | reload | url | title
Read       snapshot [-i] [-c] [-C] [-d N] [-D] [-a] [-o <png>] [-s <selector>]
           text [@eN|selector] | html [@eN|selector] | diff <url1> <url2>
Act        click <@eN|@cN|selector> | fill <@eN|selector> <text> | type <text>
           press <key> | select <@eN|selector> <value>... | hover <@eN|selector>
           scroll [up|down|top|bottom|@eN|selector] | upload <@eN|selector> <file>...
           wait <selector|ms|--load|--networkidle> [--timeout <ms>]
Dialogs    dialog [accept [text] | dismiss | --clear]  (default: accept as they open)
Script     js "<expression>" | eval <file.js>
Capture    screenshot [path] [--full] [--viewport WxH] [--el @eN|selector]
           responsive [dir|prefix] | pdf [path]
Inspect    console [--errors] [--warnings] [--clear] | network [--failed] [--clear]
           perf | cookies [--values] | storage [--values] | links | forms
           attrs <@eN|selector> | css <@eN|selector> <property>...
           is <visible|hidden|enabled|disabled|checked|editable|focused> <@eN|selector>
Logins     cookies import <file> [--domain d]  (JSON or Netscape cookies.txt)
           cookies import --from chrome|edge|brave [--domain d]  (asks the person first)
           handoff [url] [--timeout 10m] | handback
Approve    pending [--all] | approve <id> [--reason text] | reject <id> [--reason text]
           (requests a safe-action session holds for a person's decision)
Tabs       tabs | tab <n> | newtab [url] | closetab [n]
Session    viewport <WxH|reset> | header <name>:<value> | header --clear
           useragent [<ua>|reset] | status | stop
Several    chain '<command>' '<command>'...  (or one command per line on stdin)

Flags      --session <name> (or OPENBASE_SESSION) picks the session; --json prints JSON;
           --profile <name> keeps the session's logins in a saved profile.
Refs       snapshot prints @e1, @e2... (and @c1... with -C); they work until the page navigates.
`

// commandTimeout bounds one command, browser start included; waiting for a
// person (handoff, a consent page) gets longer.
const (
	commandTimeout = 3 * time.Minute
	personTimeout  = 70 * time.Minute
)

// Main runs "openbase b ARGS" and returns the process's exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "error: "+format+"\n", a...)
		return code
	}
	var flag, login string
	jsonOut := false
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json":
			jsonOut = true
		case a == "--session" || a == "--profile":
			if i+1 >= len(args) {
				return fail(2, "%s needs a name", a)
			}
			if a == "--session" {
				flag = args[i+1]
			} else {
				login = args[i+1]
			}
			i++
		case strings.HasPrefix(a, "--session="):
			flag = strings.TrimPrefix(a, "--session=")
		case strings.HasPrefix(a, "--profile="):
			login = strings.TrimPrefix(a, "--profile=")
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) == 0 {
		_, _ = fmt.Fprint(stderr, Usage)
		return 2
	}
	if cmd := rest[0]; cmd == "help" || cmd == "--help" || cmd == "-h" {
		_, _ = fmt.Fprint(stdout, Usage)
		return 0
	}
	caller, err := Identify(flag, os.Getenv)
	if err != nil {
		return fail(2, "%v", err)
	}
	display, err := localdisplay.FromEnv()
	if err != nil {
		return fail(2, "%v", err)
	}
	headed, offscreen := display != localdisplay.Headless, display == localdisplay.Offscreen
	base := local.RunRequest{Session: caller.Session, Why: caller.Why, Anchor: caller.Anchor, JSON: jsonOut,
		Profile: os.Getenv("OPENBASE_LOCAL_PROFILE"), Headed: headed, Offscreen: offscreen, Login: login, TestClick: os.Getenv("OPENBASE_TEST_CLICK")}
	if rest[0] == "chain" {
		return runChain(ctx, base, caller, rest[1:], stdout, stderr)
	}
	return runOne(ctx, base, caller, rest, stdout, stderr)
}

// Hooks overridden only by unit tests in this package.
var (
	dialDaemon  = local.Dial
	findBrowser = local.Find
)

// chainRunner reuses the daemon socket, state directory and browser discovery
// across the commands of a single `openbase b chain` invocation.
type chainRunner struct {
	dir          string
	dirOK        bool
	browser      string
	browserErr   string
	browserFound bool
	client       *local.Client
}

func (r *chainRunner) close() {
	if r.client != nil {
		r.client.Close()
		r.client = nil
	}
}

// runOne runs one command.
func runOne(ctx context.Context, base local.RunRequest, caller Caller, rest []string, stdout, stderr io.Writer) int {
	var r chainRunner
	defer r.close()
	return r.run(ctx, base, caller, rest, stdout, stderr)
}

func (r *chainRunner) run(ctx context.Context, base local.RunRequest, caller Caller, rest []string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "error: "+format+"\n", a...)
		return code
	}
	cmd := rest[0]
	if _, ok := commands[cmd]; !ok && !hostCommand(cmd) {
		return fail(2, "unknown command %q; run `openbase b help` for the list", cmd)
	}
	req := base
	var err error
	if req.Args, req.Script, err = prepare(rest, os.TempDir()); err != nil {
		return fail(2, "%v", err)
	}
	if !r.dirOK {
		dir, derr := local.Dir()
		if derr != nil {
			return fail(1, "%v", derr)
		}
		r.dir, r.dirOK = dir, true
	}
	inspect := cmd == "stop" || cmd == "status" || cmd == "handback" || safeCommands[cmd]
	if !inspect {
		if !r.browserFound {
			if f, ferr := findBrowser(); ferr != nil {
				r.browserErr = ferr.Error()
			} else {
				r.browser = f.Path
			}
			r.browserFound = true
		}
		req.Browser = r.browser
		req.BrowserError = r.browserErr
	}
	timeout := commandTimeout
	if cmd == "handoff" || cmd == "cookies" && len(rest) > 1 && rest[1] == "import" {
		timeout = personTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.client == nil || !r.client.Alive() {
		r.close()
		c, derr := dialDaemon(ctx, local.ClientOptions{Dir: r.dir, NoSpawn: inspect, Progress: func(msg string) { _, _ = fmt.Fprintln(stderr, "openbase: "+msg) }})
		if derr != nil {
			if cmd == "handback" {
				return fail(1, "no handoff is waiting: the local browser daemon is not running")
			}
			if cmd == "approve" || cmd == "reject" {
				return fail(1, "no request is held: the local browser daemon is not running")
			}
			if cmd == "pending" {
				_, _ = fmt.Fprintln(stdout, "Nothing is waiting for a decision: the local browser daemon is not running.")
				return 0
			}
			if inspect {
				return notRunning(cmd, caller, stdout)
			}
			return fail(1, "%v", derr)
		}
		r.client = c
	}
	c := r.client
	rep, err := c.Run(ctx, &req)
	if cmd == "stop" {
		r.close()
	}
	if err != nil {
		if !c.Alive() {
			r.close()
		}
		if strings.Contains(err.Error(), "unknown op") || strings.Contains(err.Error(), "does not run browse commands") {
			pid := 0
			if st, serr := c.Status(ctx); serr == nil {
				pid = st.Pid
			}
			return fail(1, "the local browser daemon running now (pid %d) is from an older openbase and cannot run browse commands: restart the apps that run openbase mcp with the older openbase, or run openbase browser stop to end it, then run the command again (it also exits by itself a minute after its last client leaves)", pid)
		}
		return fail(1, "%v", err)
	}
	for _, f := range rep.Files {
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o750); err != nil {
			return fail(1, "write %s: %v", f.Path, err)
		}
		if err := safefile.WriteAtomic(f.Path, f.Data, 0o644); err != nil {
			return fail(1, "write %s: %v", f.Path, err)
		}
	}
	if rep.Output != "" {
		_, _ = fmt.Fprintln(stdout, strings.TrimRight(rep.Output, "\n"))
	}
	if rep.Error != "" {
		return fail(1, "%s", rep.Error)
	}
	return 0
}

// chainInput reads the commands chain runs when none are given as
// arguments.
var chainInput io.Reader = os.Stdin

// runChain runs several commands in one call, in order, and stops at the
// first that fails. Each argument is one command line; with none, the
// lines of stdin are (# starts a comment), or a JSON array of argument
// arrays.
func runChain(ctx context.Context, base local.RunRequest, caller Caller, lines []string, stdout, stderr io.Writer) int {
	var cmds [][]string
	if len(lines) == 0 {
		b, err := io.ReadAll(io.LimitReader(chainInput, 1<<20))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "error: read the commands: %v\n", err)
			return 2
		}
		if t := strings.TrimSpace(string(b)); strings.HasPrefix(t, "[") {
			if err := json.Unmarshal([]byte(t), &cmds); err != nil {
				_, _ = fmt.Fprintln(stderr, "error: chain's JSON input is an array of commands, each an array of strings: [[\"goto\",\"example.com\"],[\"snapshot\",\"-i\"]]")
				return 2
			}
		} else {
			lines = strings.Split(t, "\n")
		}
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		words, err := splitWords(l)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %q: %v\n", l, err)
			return 2
		}
		cmds = append(cmds, words)
	}
	if len(cmds) == 0 {
		_, _ = fmt.Fprintln(stderr, "error: usage: openbase b chain '<command>' '<command>'... (or one command per line on stdin)")
		return 2
	}
	var runner chainRunner
	defer runner.close()
	for i, words := range cmds {
		if len(words) == 0 || words[0] == "chain" {
			_, _ = fmt.Fprintf(stderr, "error: command %d is empty or a chain\n", i+1)
			return 2
		}
		if !base.JSON {
			_, _ = fmt.Fprintf(stdout, "> %s\n", strings.Join(words, " "))
		}
		if code := runner.run(ctx, base, caller, words, stdout, stderr); code != 0 {
			if len(cmds) > i+1 {
				_, _ = fmt.Fprintf(stderr, "chain stopped at command %d of %d; the rest did not run\n", i+1, len(cmds))
			}
			return code
		}
	}
	return 0
}

// splitWords splits a command line as a shell would: spaces separate
// words, quotes group them, and a backslash escapes the next character
// outside single quotes.
func splitWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	in, quote, escaped := false, rune(0), false
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped, in = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 || escaped {
		return nil, errors.New("unclosed quote or trailing backslash")
	}
	if in {
		words = append(words, cur.String())
	}
	return words, nil
}

// notRunning answers stop and status when no daemon runs.
func notRunning(cmd string, caller Caller, out io.Writer) int {
	if cmd == "stop" {
		_, _ = fmt.Fprintln(out, "Nothing to stop: the local browser daemon is not running.")
		return 0
	}
	_, _ = fmt.Fprintf(out, "session: %s (from %s)\n", caller.Session, caller.Why)
	if f, err := local.Find(); err != nil {
		_, _ = fmt.Fprintf(out, "browser: none found: %v\n", err)
	} else {
		_, _ = fmt.Fprintf(out, "browser: %s (%s), not running\n", f.Path, f.Kind)
	}
	_, _ = fmt.Fprintln(out, "daemon: not running (the first page command starts it)")
	return 0
}

// imageExt reports a path that names an image file.
func imageExt(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

// prepare reads what the daemon cannot (eval's file) and turns output paths
// into absolute ones, filling in defaults under tmp, so files land where
// the caller means them to.
func prepare(args []string, tmp string) ([]string, string, error) {
	abs := func(p string) (string, error) { return filepath.Abs(p) }
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "eval":
		if len(rest) != 1 {
			return nil, "", usage("eval <file.js>")
		}
		b, err := os.ReadFile(rest[0])
		if err != nil {
			return nil, "", err
		}
		if len(strings.TrimSpace(string(b))) == 0 {
			return nil, "", fmt.Errorf("%s is empty", rest[0])
		}
		return args, string(b), nil
	case "screenshot":
		out := []string{cmd}
		path := ""
		for i := 0; i < len(rest); i++ {
			a, next := rest[i], ""
			if i+1 < len(rest) {
				next = rest[i+1]
			}
			switch {
			case a == "--full":
				out = append(out, a)
			case a == "--viewport":
				// --viewport alone (viewport only) is the default capture.
				if strings.Contains(next, "x") && !imageExt(next) {
					out = append(out, a, next)
					i++
				}
			case a == "--el" || a == "--selector":
				if next == "" {
					return nil, "", fmt.Errorf("%s needs an element: @eN or a selector", a)
				}
				out = append(out, "--el", next)
				i++
			case strings.HasPrefix(a, "--"):
				return nil, "", fmt.Errorf("unknown flag %s", a)
			case imageExt(a) && path == "":
				path = a
			default:
				out = append(out, "--el", a)
			}
		}
		if path == "" {
			path = filepath.Join(tmp, "openbase-screenshot.png")
		}
		p, err := abs(path)
		return append(out, "--out", p), "", err
	case "snapshot":
		out := []string{cmd}
		path, annotate := "", false
		for i := 0; i < len(rest); i++ {
			a, next := rest[i], ""
			if i+1 < len(rest) {
				next = rest[i+1]
			}
			switch a {
			case "-o", "--output":
				if next == "" {
					return nil, "", errors.New("-o needs a path")
				}
				path = next
				i++
			case "-a", "--annotate":
				annotate = true
			default:
				out = append(out, a)
			}
		}
		if path == "" && annotate {
			path = filepath.Join(tmp, "openbase-annotated.png")
		}
		if path != "" {
			if !imageExt(path) {
				return nil, "", fmt.Errorf("%s: an annotated screenshot is a .png, .jpg or .webp", path)
			}
			p, err := abs(path)
			if err != nil {
				return nil, "", err
			}
			out = append(out, "-o", p)
		}
		return out, "", nil
	case "responsive":
		if len(rest) > 1 {
			return nil, "", usage("responsive [dir|prefix]")
		}
		base := filepath.Join(tmp, "openbase-responsive")
		if len(rest) == 1 {
			base = rest[0]
		}
		tmpl := base + "-{name}.png"
		if fi, err := os.Stat(base); err == nil && fi.IsDir() || strings.HasSuffix(base, "/") || strings.HasSuffix(base, string(filepath.Separator)) {
			tmpl = filepath.Join(base, "{name}.png")
		}
		p, err := abs(tmpl)
		return []string{cmd, "--out", p}, "", err
	case "upload":
		if len(rest) < 2 {
			return nil, "", usage("upload <@eN|selector> <file>...")
		}
		out := []string{cmd, rest[0]}
		for _, f := range rest[1:] {
			p, err := abs(f)
			if err != nil {
				return nil, "", err
			}
			if fi, err := os.Stat(p); err != nil || fi.IsDir() {
				return nil, "", fmt.Errorf("upload: no such file: %s", f)
			}
			out = append(out, p)
		}
		return out, "", nil
	case "cookies":
		if len(rest) == 0 || rest[0] != "import" {
			return args, "", nil
		}
		out := []string{cmd, "import"}
		script := ""
		for i := 1; i < len(rest); i++ {
			a := rest[i]
			switch a {
			case "--from", "--domain", "--browser-profile", "--timeout", "--user-data-dir":
				next := rest[i+1:]
				if len(next) == 0 {
					return nil, "", fmt.Errorf("%s needs a value", a)
				}
				v := next[0]
				if a == "--user-data-dir" {
					p, err := abs(v)
					if err != nil {
						return nil, "", err
					}
					v = p
				}
				out = append(out, a, v)
				i++
			default:
				if strings.HasPrefix(a, "-") || script != "" {
					return nil, "", usage("cookies import <file> [--domain d] | cookies import --from chrome|edge|brave [--domain d]")
				}
				b, err := os.ReadFile(a) //nolint:gosec // the file the caller named
				if err != nil {
					return nil, "", err
				}
				if len(b) > 16<<20 {
					return nil, "", fmt.Errorf("%s is too large for a cookie file", a)
				}
				script = string(b)
				out = append(out, filepath.Base(a))
			}
		}
		return out, script, nil
	case "pdf":
		if len(rest) > 1 {
			return nil, "", usage("pdf [path]")
		}
		path := filepath.Join(tmp, "openbase-page.pdf")
		if len(rest) == 1 {
			path = rest[0]
		}
		p, err := abs(path)
		return []string{cmd, "--out", p}, "", err
	}
	return args, "", nil
}
