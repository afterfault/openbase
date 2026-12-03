// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/safefile"
)

// Usage lists the browse commands.
const Usage = `openbase b: drive a browser on this machine from the shell. Each caller gets
its own browser context and tabs in a shared local browser.

Navigate   goto <url> | back | forward | reload | url | title
Read       snapshot [-i] [-c] [-D] [-a] [-o <png>] [-s <selector>]
           text [@eN|selector] | html [@eN|selector]
Act        click <@eN|selector> | fill <@eN|selector> <text> | type <text>
           press <key> | select <@eN|selector> <value>... | hover <@eN|selector>
           scroll [up|down|top|bottom|@eN|selector]
           wait <selector|ms|--load|--networkidle> [--timeout <ms>]
Script     js "<expression>" | eval <file.js>
Capture    screenshot [path] [--full] [--viewport WxH] [--el @eN|selector]
           responsive [dir|prefix] | pdf [path]
Inspect    console [--errors] [--warnings] [--clear] | network [--failed] [--clear]
           perf | cookies [--values]
Tabs       tabs | tab <n> | newtab [url] | closetab [n]
Session    viewport <WxH|reset> | status | stop

Flags      --session <name> (or OPENBASE_SESSION) picks the session; --json prints JSON.
Refs       snapshot prints @e1, @e2...; they work until the page navigates.
`

// commandTimeout bounds one command, browser start included.
const commandTimeout = 3 * time.Minute

// Main runs "openbase b ARGS" and returns the process's exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "error: "+format+"\n", a...)
		return code
	}
	var flag string
	jsonOut := false
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json":
			jsonOut = true
		case a == "--session":
			if i+1 >= len(args) {
				return fail(2, "--session needs a name")
			}
			flag = args[i+1]
			i++
		case strings.HasPrefix(a, "--session="):
			flag = strings.TrimPrefix(a, "--session=")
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
	cmd := rest[0]
	if _, ok := commands[cmd]; !ok && cmd != "stop" && cmd != "status" {
		return fail(2, "unknown command %q; run `openbase b help` for the list", cmd)
	}
	caller, err := Identify(flag, os.Getenv)
	if err != nil {
		return fail(2, "%v", err)
	}
	headed, err := headedSetting()
	if err != nil {
		return fail(2, "%v", err)
	}
	req := &local.RunRequest{Session: caller.Session, Why: caller.Why, Anchor: caller.Anchor, JSON: jsonOut,
		Profile: os.Getenv("OPENBASE_LOCAL_PROFILE"), Headed: headed}
	if req.Args, req.Script, err = prepare(rest, os.TempDir()); err != nil {
		return fail(2, "%v", err)
	}
	dir, err := local.Dir()
	if err != nil {
		return fail(1, "%v", err)
	}
	inspect := cmd == "stop" || cmd == "status"
	if !inspect {
		if f, ferr := local.Find(); ferr != nil {
			req.BrowserError = ferr.Error()
		} else {
			req.Browser = f.Path
		}
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	c, err := local.Dial(ctx, local.ClientOptions{Dir: dir, NoSpawn: inspect})
	if err != nil {
		if inspect {
			return notRunning(cmd, caller, stdout)
		}
		return fail(1, "%v", err)
	}
	defer c.Close()
	rep, err := c.Run(ctx, req)
	if err != nil {
		if strings.Contains(err.Error(), "unknown op") || strings.Contains(err.Error(), "does not run browse commands") {
			pid := 0
			if st, serr := c.Status(ctx); serr == nil {
				pid = st.Pid
			}
			return fail(1, "the local browser daemon running now (pid %d) is from an older openbase and cannot run browse commands: end it (it also exits by itself a minute after its last client leaves), then run the command again", pid)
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

func headedSetting() (bool, error) {
	switch v := os.Getenv("OPENBASE_LOCAL_HEADED"); v {
	case "", "0", "false", "no":
		return false, nil
	case "1", "true", "yes":
		return true, nil
	default:
		return false, fmt.Errorf("OPENBASE_LOCAL_HEADED must be true or false, not %q", v)
	}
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
