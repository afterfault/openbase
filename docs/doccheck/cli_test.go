// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package doccheck

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
)

// buildOpenBase builds cmd/openbase into dir and returns the binary's path.
func buildOpenBase(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "openbase")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/openbase")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/openbase: %v\n%s", err, out)
	}
	return bin
}

// sandboxEnv is the environment the doc checks run openbase in: a fresh
// HOME, no server or key, and local mode.
func sandboxEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "HOME" || k == "USERPROFILE" || k == "XDG_CONFIG_HOME" || k == "XDG_RUNTIME_DIR" ||
			strings.HasPrefix(k, "OPENBASE_") || strings.HasPrefix(k, "BROWSERBASE_") ||
			strings.HasPrefix(k, "CLAUDE") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+home, "USERPROFILE="+home, "OPENBASE_MODE=local")
}

// cliHelp is what the real binary says about its commands.
type cliHelp struct {
	commands map[string]bool            // top-level commands
	flags    map[string]map[string]bool // command -> flag names, without dashes
	subs     map[string]map[string]bool // command -> subcommands its help names
	words    map[string]string          // command -> its whole help text
}

var (
	helpOnce sync.Once
	help     *cliHelp
	helpErr  string
)

var (
	helpFlagRe = regexp.MustCompile(`(?:^|[\s\[(|,=])--?([a-zA-Z][a-zA-Z0-9-]*)`)
	wordRe     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// loadHelp runs openbase, openbase CMD --help for every command (openbase b
// help for b) and openbase modal image|sweep --help, in a sandbox.
func loadHelp(t *testing.T) *cliHelp {
	t.Helper()
	helpOnce.Do(func() {
		dir, err := os.MkdirTemp("", "doccheck-help-")
		if err != nil {
			helpErr = err.Error()
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		bin := buildOpenBase(t, dir)
		home := filepath.Join(dir, "home")
		if err := os.Mkdir(home, 0o700); err != nil {
			helpErr = err.Error()
			return
		}
		// A key and an address nothing answers on let commands that want a
		// server reach their own usage text; nothing is sent anywhere.
		env := append(sandboxEnv(home), "OPENBASE_URL=http://127.0.0.1:1", "OPENBASE_API_KEY=doccheck")
		run := func(args ...string) string {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env, cmd.Dir = env, home
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		top := run()
		line, _, _ := strings.Cut(top, "\n")
		usage, ok := strings.CutPrefix(line, "usage: openbase ")
		if !ok {
			helpErr = "openbase with no arguments printed no usage line:\n" + top
			return
		}
		h := &cliHelp{commands: map[string]bool{}, flags: map[string]map[string]bool{}, subs: map[string]map[string]bool{}, words: map[string]string{}}
		for _, alt := range strings.Split(usage, " | ") {
			f := strings.Fields(alt)
			if len(f) == 0 {
				continue
			}
			c := f[0]
			h.commands[c] = true
			text := alt + "\n"
			switch c {
			case "b":
				text += run("b", "help")
			case "modal":
				text += run("modal", "--help") + run("modal", "image", "--help") + run("modal", "sweep", "--help")
			default:
				text += run(c, "--help")
			}
			h.words[c] += text
			if len(f) > 1 && regexp.MustCompile(`^[a-z][a-z|-]*$`).MatchString(f[1]) {
				for _, s := range strings.Split(f[1], "|") {
					h.addSub(c, s)
				}
			}
		}
		for c, text := range h.words {
			if h.flags[c] == nil {
				h.flags[c] = map[string]bool{}
			}
			for _, m := range helpFlagRe.FindAllStringSubmatch(text, -1) {
				h.flags[c][m[1]] = true
			}
			prefix := "openbase " + c + " "
			for _, l := range strings.Split(text, "\n") {
				i := strings.Index(l, prefix)
				if i < 0 {
					continue
				}
				for j, part := range strings.Split(l[i+len(prefix):], " | ") {
					f := strings.Fields(part)
					if len(f) > 0 && wordRe.MatchString(f[0]) && (j == 0 || len(f) == 1) {
						h.addSub(c, f[0])
					}
				}
			}
		}
		help = h
	})
	if helpErr != "" {
		t.Fatal(helpErr)
	}
	return help
}

func (h *cliHelp) addSub(c, s string) {
	if h.subs[c] == nil {
		h.subs[c] = map[string]bool{}
	}
	h.subs[c][s] = true
}

// command is one openbase command line found in the docs.
type command struct {
	where string
	args  []token // after "openbase"
}

// isAssign reports whether a word is an environment assignment (NAME=value).
var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// simpleCommands splits tokens at operators into simple commands, dropping
// leading NAME=value assignments.
func simpleCommands(toks []token) [][]token {
	var out [][]token
	var cur []token
	for _, tk := range toks {
		if tk.op {
			if len(cur) > 0 {
				out = append(out, cur)
			}
			cur = nil
			continue
		}
		if len(cur) == 0 && !tk.quoted && assignRe.MatchString(tk.s) {
			continue
		}
		cur = append(cur, tk)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// openbaseCommands finds openbase invocations in a simple command: the
// command itself, or a later "openbase CMD" (after --, docker compose exec,
// sudo and the like) where CMD is a known command.
func openbaseCommands(sc []token, known map[string]bool) [][]token {
	var out [][]token
	for i, tk := range sc {
		if tk.quoted || tk.s != "openbase" {
			continue
		}
		rest := sc[i+1:]
		if i == 0 || (len(rest) > 0 && !rest[0].quoted && known[rest[0].s]) {
			out = append(out, rest)
			if i == 0 {
				break
			}
		}
	}
	return out
}

// docCommands collects openbase commands from shell blocks and from inline
// code that starts with "openbase ".
func docCommands(d *doc, known map[string]bool) []command {
	var out []command
	for _, b := range d.blocks {
		if !isShell(b.lang) {
			continue
		}
		for _, l := range logicalLines(b.body) {
			for _, sc := range simpleCommands(shellTokens(l)) {
				for _, c := range openbaseCommands(sc, known) {
					out = append(out, command{where: d.path + ":" + strconv.Itoa(b.line) + " (" + l + ")", args: c})
				}
			}
		}
	}
	for i, l := range d.lines {
		if d.inCode[i] {
			continue
		}
		for _, m := range inlineCodeRe.FindAllStringSubmatch(l, -1) {
			if !strings.HasPrefix(m[1], "openbase ") {
				continue
			}
			for _, sc := range simpleCommands(shellTokens(m[1])) {
				for _, c := range openbaseCommands(sc, known) {
					out = append(out, command{where: d.path + ":" + strconv.Itoa(i+1) + " (" + m[1] + ")", args: c})
				}
			}
		}
	}
	return out
}

func flagName(tk token) (string, bool) {
	s := tk.s
	if tk.quoted || len(s) < 2 || s[0] != '-' || s == "--" {
		return "", false
	}
	n := strings.TrimLeft(s, "-")
	n, _, _ = strings.Cut(n, "=")
	if n == "" || !unicode.IsLetter(rune(n[0])) {
		return "", false
	}
	return n, true
}

// historical documents describe a past release and keep the commands it had.
func historical(p string) bool { return strings.HasPrefix(p, "docs/releases/") }

// TestDocCLIFlags checks every openbase command the docs show against the
// real binary's help: the command exists, its subcommand is one the help
// names, and every flag appears in that command's help.
func TestDocCLIFlags(t *testing.T) {
	h := loadHelp(t)
	n := 0
	for _, f := range docFiles(t) {
		if historical(f) {
			continue
		}
		d := parseDoc(t, f)
		for _, c := range docCommands(d, h.commands) {
			n++
			if len(c.args) == 0 {
				continue
			}
			name := c.args[0].s
			if !h.commands[name] {
				if wordRe.MatchString(name) {
					t.Errorf("%s: openbase has no command %q", c.where, name)
				}
				continue
			}
			if len(c.args) > 1 {
				sub := c.args[1]
				if _, isFlag := flagName(sub); !isFlag && !sub.quoted && wordRe.MatchString(sub.s) {
					if name == "b" {
						if !regexp.MustCompile(`(^|[^a-z-])` + regexp.QuoteMeta(sub.s) + `($|[^a-z-])`).MatchString(h.words["b"]) {
							t.Errorf("%s: openbase b help names no command %q", c.where, sub.s)
						}
					} else if subs := h.subs[name]; len(subs) > 0 && !subs[sub.s] {
						t.Errorf("%s: openbase %s has no subcommand %q (its help names %v)", c.where, name, sub.s, keys(subs))
					}
				}
			}
			for _, a := range c.args[1:] {
				if fl, ok := flagName(a); ok && !h.flags[name][fl] {
					helpCmd := name + " --help"
					if name == "b" {
						helpCmd = "b help"
					}
					t.Errorf("%s: openbase %s does not list %s", c.where, helpCmd, a.s)
				}
			}
		}
	}
	t.Logf("checked %d openbase commands", n)
	if n < 20 {
		t.Fatalf("found only %d openbase commands in the docs; the extractor is broken", n)
	}
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var (
	makeTargetRe = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+(?:[ \t]+[A-Za-z0-9_.-]+)*)[ \t]*:([^=]|$)`)
	testNameRe   = regexp.MustCompile(`^\^?(Test[A-Za-z0-9_]+)\$?$`)
)

// TestDocShellCommands checks the repository-local parts of shell blocks:
// make targets exist in the Makefile, scripts and paths that a command runs
// or builds exist (following cd), and go test -run names a test that exists.
func TestDocShellCommands(t *testing.T) {
	mk, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for _, m := range makeTargetRe.FindAllStringSubmatch(string(mk), -1) {
		for _, tg := range strings.Fields(m[1]) {
			targets[tg] = true
		}
	}
	exists := func(cwd, p string) bool {
		_, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(path.Join(cwd, p))))
		return err == nil
	}
	local := func(p string) bool {
		return p != "" && !strings.ContainsAny(p, "$~<>*") && !strings.HasPrefix(p, "/") && !strings.Contains(p, "://")
	}
	for _, f := range docFiles(t) {
		if historical(f) {
			continue
		}
		d := parseDoc(t, f)
		for _, b := range d.blocks {
			if !isShell(b.lang) {
				continue
			}
			cwd, known := ".", true // the repository root until a cd says otherwise
			for _, l := range logicalLines(b.body) {
				where := f + ":" + strconv.Itoa(b.line) + " (" + l + ")"
				for _, sc := range simpleCommands(shellTokens(l)) {
					if !known {
						break
					}
					w := make([]string, len(sc))
					for i, tk := range sc {
						w[i] = tk.s
					}
					switch {
					case w[0] == "cd" && len(w) > 1:
						if local(w[1]) && exists(cwd, w[1]) {
							cwd = path.Join(cwd, w[1])
						} else {
							known = false // a directory the block made, or one outside the repository
						}
					case w[0] == "make":
						for _, a := range w[1:] {
							if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && !targets[a] {
								t.Errorf("%s: the Makefile has no target %q", where, a)
							}
						}
					case strings.Contains(w[0], "/") && local(w[0]):
						if !exists(cwd, w[0]) {
							t.Errorf("%s: %s does not exist (from %s)", where, w[0], cwd)
						}
					case w[0] == "go" && len(w) > 2 && (w[1] == "test" || w[1] == "build" || w[1] == "run"):
						checkGo(t, where, cwd, w[2:], exists)
					case (w[0] == "kubectl" || w[0] == "docker" || w[0] == "helm"):
						for i, a := range w[1:] {
							if a == "-f" && i+2 < len(w) && local(w[i+2]) && w[i+2] != "-" && !exists(cwd, w[i+2]) {
								t.Errorf("%s: %s does not exist (from %s)", where, w[i+2], cwd)
							}
						}
						if w[0] == "helm" && len(w) > 3 && w[1] == "install" && local(w[3]) && !exists(cwd, w[3]) {
							t.Errorf("%s: chart %s does not exist (from %s)", where, w[3], cwd)
						}
					}
				}
			}
		}
	}
}

// checkGo checks the package paths of go test/build/run and the names
// go test -run picks.
func checkGo(t *testing.T, where, cwd string, args []string, exists func(string, string) bool) {
	var pkgs, run []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-run" && i+1 < len(args):
			run = strings.Split(args[i+1], "|")
			i++
		case strings.HasPrefix(a, "-run="):
			run = strings.Split(strings.TrimPrefix(a, "-run="), "|")
		case a == "-o" || a == "-tags" || a == "-timeout" || a == "-count" || a == "-bench" || a == "-p":
			i++
		case strings.HasPrefix(a, "./"):
			pkgs = append(pkgs, a)
		}
	}
	var dirs []string
	for _, p := range pkgs {
		p = strings.TrimSuffix(strings.TrimSuffix(p, "/..."), "/")
		if !exists(cwd, p) {
			t.Errorf("%s: package %s does not exist (from %s)", where, p, cwd)
			continue
		}
		dirs = append(dirs, filepath.Join(repoRoot, filepath.FromSlash(path.Join(cwd, p))))
	}
	for _, r := range run {
		m := testNameRe.FindStringSubmatch(r)
		if m == nil || len(dirs) == 0 {
			continue
		}
		found := false
		for _, dir := range dirs {
			files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err == nil && bytes.Contains(b, []byte("func "+m[1]+"(")) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s: no test %s in %v", where, m[1], pkgs)
		}
	}
}
