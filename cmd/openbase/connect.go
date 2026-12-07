// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/connect"
	"github.com/afterfault/openbase/internal/cookies"
)

const connectUsage = "usage: openbase connect CLIENT [--project] [--dir DIR] [--name NAME] [--transport stdio|http] [--command PATH] [--no-skill] [--no-rule] [--dry-run]\n" +
	"       openbase connect CLIENT --local [--logins-from chrome|edge|brave|chromium|none] [--login NAME|none] [--name NAME] [--command PATH] [--no-skill] [--no-rule] [--dry-run]\n" +
	"       openbase connect CLIENT --remove [--delete-backups] [--project] [--dir DIR] [--name NAME] [--no-skill] [--no-rule] [--dry-run]\n" +
	"       openbase connect --print CLIENT|generic [--project] [--transport stdio|http] [--show-key] [--local [--login NAME]]\n" +
	"       openbase connect --check [CLIENT] [--project] [--dir DIR] [--name NAME] [--command PATH]\n" +
	"       openbase connect --list"

func connectClients(out io.Writer, e connect.Env, dir string) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CLIENT\tTOOL\tUSER FILE\tPROJECT FILE")
	for _, c := range connect.Clients() {
		p, err := c.Path(e, false, dir)
		if err != nil {
			p = "(" + err.Error() + ")"
		}
		proj := "-"
		if c.HasProject() {
			proj = c.ProjectFile()
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.ID, c.Name, p, proj)
	}
	return tw.Flush()
}

func connectCommand(ctx context.Context, args []string, out io.Writer) error {
	f := cliFlags("connect")
	var project, dryRun, remove, printOnly, check, list, showKey, deleteBackups, local, noSkill, noRule bool
	var dir, name, transport, command, login, loginsFrom string
	f.BoolVar(&project, "project", false, "write the project's file instead of the user's")
	f.StringVar(&dir, "dir", "", "project root (default: the current directory)")
	f.StringVar(&name, "name", "openbase", "server name in the tool's config")
	f.StringVar(&transport, "transport", "stdio", "stdio (openbase mcp, no key in the file) or http")
	f.StringVar(&command, "command", "", "openbase binary the tool starts (default: this one)")
	f.BoolVar(&dryRun, "dry-run", false, "show the change without writing it")
	f.BoolVar(&remove, "remove", false, "remove the OpenBase server")
	f.BoolVar(&printOnly, "print", false, "print the config snippet instead of writing it")
	f.BoolVar(&check, "check", false, "start the configured server and open and release a session through it (every client when none is named)")
	f.BoolVar(&list, "list", false, "list the clients and their config files")
	f.BoolVar(&showKey, "show-key", false, "with --print, show the API key instead of <OPENBASE_API_KEY>")
	f.BoolVar(&deleteBackups, "delete-backups", false, "with --remove, delete this file's backups that hold an API key")
	f.BoolVar(&local, "local", false, "drive a Chrome on this machine (local mode): needs no server and no API key")
	f.StringVar(&login, "login", "", "with --local, the saved login every session starts from and writes back to (OPENBASE_LOCAL_LOGIN), so logins outlast the connection (default: default once logins are set up; none for none)")
	f.StringVar(&loginsFrom, "logins-from", "", "with --local, copy logins from this browser (chrome, edge, brave, chromium) into the saved login, for the sites you allow; none skips the question")
	f.BoolVar(&noSkill, "no-skill", false, "do not install (or remove) the openbase skill in the tool's skills folder")
	f.BoolVar(&noRule, "no-rule", false, "do not add (or remove) the OpenBase section in the tool's instructions file")
	pos, err := parseArgs(f, args)
	if err != nil {
		return errors.New(connectUsage)
	}
	e, err := connect.HostEnv(runtime.GOOS)
	if err != nil {
		return err
	}
	if dir != "" && !project {
		return errors.New("--dir goes with --project")
	}
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return err
		}
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if list {
		if len(pos) != 0 {
			return errors.New(connectUsage)
		}
		return connectClients(out, e, dir)
	}
	if (login != "" || loginsFrom != "") && (!local || loginsFrom != "" && printOnly) {
		return errors.New("--login and --logins-from go with --local (and --logins-from not with --print)")
	}
	if local && (project || transport != "stdio" || remove || check) {
		return errors.New("--local writes a user-scope stdio entry: it does not go with --project, --transport http, --remove or --check (check a local entry with openbase connect --check CLIENT)")
	}
	if (noSkill || noRule) && (printOnly || check) {
		return errors.New("--no-skill and --no-rule go with writing or removing an entry, not with --print or --check")
	}
	if check && len(pos) == 0 && !printOnly && !remove && !dryRun {
		if !connect.ValidName(name) {
			return fmt.Errorf("--name %q: use letters, digits, - and _ only", name)
		}
		return connectCheckAll(ctx, e, project, dir, name, command, out)
	}
	if len(pos) != 1 || transport != "stdio" && transport != "http" || boolCount(printOnly, check, remove) > 1 ||
		dryRun && (check || printOnly) || showKey && !printOnly || deleteBackups && (!remove || dryRun) {
		return errors.New(connectUsage)
	}
	if !connect.ValidName(name) {
		return fmt.Errorf("--name %q: use letters, digits, - and _ only", name)
	}
	c, ok := connect.Find(pos[0])
	if !ok && printOnly && pos[0] == "generic" {
		c, ok = connect.Generic, true
	}
	if !ok {
		var ids []string
		for _, x := range connect.Clients() {
			ids = append(ids, x.ID)
		}
		return fmt.Errorf("unknown client %q; known: %s (or openbase connect --print generic for any other MCP client)", pos[0], strings.Join(ids, ", "))
	}
	if project && !c.HasProject() && c != connect.Generic {
		return fmt.Errorf("%s has no project configuration; connect it without --project", c.Name)
	}
	req := connect.Request{Client: c, Env: e, Project: project, Dir: dir, Name: name, Remove: remove}
	if check {
		return connectCheck(ctx, req, command, out)
	}
	if remove {
		if err := connectWrite(req, dryRun, false, deleteBackups, out); err != nil {
			return err
		}
		return connectGuide(req, dryRun, !noSkill, !noRule, out)
	}
	var srv connect.Server
	var secret bool
	var setup loginSetup
	if local {
		// The saved login is settled first (asking the person, at a
		// terminal), so the entry names it; the copy itself runs after the
		// entry is written.
		if setup, err = planLogins(login, loginsFrom, !printOnly && !dryRun && connectInteractive(out), out); err != nil {
			return err
		}
		srv, err = localServer(command, setup.login)
	} else if srv, secret, err = connectServer(ctx, transport, command, project, !printOnly && !dryRun); err != nil {
		if _, cerr := config.LoadClient(); cerr != nil {
			// No server is configured at all: say that local mode needs none.
			err = fmt.Errorf("%w\nNo OpenBase server? openbase connect %s --local connects %s to a Chrome on this machine instead (local mode: no server, Docker or key)", err, c.ID, c.Name)
		}
	}
	if err != nil {
		return err
	}
	req.Server = srv
	if printOnly {
		snippet, err := connect.Snippet(c, srv, project, name)
		if err != nil {
			return err
		}
		where := "the client's MCP configuration"
		if c != connect.Generic {
			if p, err := c.Path(e, project, dir); err == nil {
				where = p
			}
		}
		if !showKey && connect.KeyOf(srv) != "" {
			snippet = connect.Redact(snippet, connect.KeyOf(srv))
			where += "; put your API key where it says <OPENBASE_API_KEY>, or rerun with --show-key"
		}
		_, err = fmt.Fprintf(out, "# %s: merge into %s (key %q)\n%s", c.Name, where, c.Key(project), snippet)
		return err
	}
	if err := connectWrite(req, dryRun, secret, false, out); err != nil {
		return err
	}
	if err := connectGuide(req, dryRun, !noSkill, !noRule, out); err != nil {
		return err
	}
	if setup.from != "" {
		if dryRun {
			_, err := fmt.Fprintf(out, "Logins: dry run, would copy logins from %s into saved login %s after you allow each site\n", cookies.Browsers[setup.from], setup.login)
			return err
		}
		setup.run(ctx, out)
	}
	return nil
}

// connectGuide installs (or, for --remove, takes out) the two things that
// tell the agent when to use OpenBase: the openbase skill in the tool's
// skills folder and a short section in the instructions file it always
// loads. Each is skipped, with the reason, where the tool has no such file.
func connectGuide(req connect.Request, dryRun, skill, rule bool, out io.Writer) error {
	parts := []struct {
		on   bool
		name string
		plan func(connect.Request) (connect.FileChange, error)
	}{{skill, "Skill", connect.PlanSkill}, {rule, "Rule", connect.PlanRule}}
	for _, p := range parts {
		if !p.on {
			continue
		}
		f, err := p.plan(req)
		if err != nil {
			return err
		}
		if dryRun && f.Changed() && p.name == "Rule" {
			if _, err = fmt.Fprint(out, connect.Diff(connect.Change{Path: f.Path, Before: f.Before, After: f.After})); err != nil {
				return err
			}
		}
		if !dryRun {
			if err = connect.ApplyFile(f); err != nil {
				return err
			}
		}
		if _, err = fmt.Fprintf(out, "%s: %s\n", p.name, guideMessage(p.name == "Skill", f, req.Remove, dryRun)); err != nil {
			return err
		}
	}
	return nil
}

func guideMessage(skill bool, f connect.FileChange, remove, dryRun bool) string {
	if f.Skip != "" {
		return "skipped: " + f.Skip
	}
	if !f.Changed() {
		switch {
		case remove && skill:
			return "no openbase skill at " + f.Path
		case remove:
			return f.Path + " has no OpenBase section"
		}
		return f.Path + " is up to date"
	}
	var msg string
	switch {
	case f.Delete:
		msg = "removed " + f.Path
	case skill && f.Existed:
		msg = "updated " + f.Path
	case skill:
		msg = "installed " + f.Path + " (the agent loads it for browser work; --no-skill leaves it out)"
	case remove:
		msg = "removed the OpenBase section from " + f.Path
	case bytes.Contains(f.Before, []byte("<!-- openbase:begin")):
		msg = "updated the OpenBase section in " + f.Path
	default:
		msg = "added a section telling the agent to use OpenBase for browser work to " + f.Path + " (--no-rule leaves it out)"
	}
	if dryRun {
		return "dry run, would have " + msg
	}
	return msg
}

func boolCount(b ...bool) int {
	n := 0
	for _, x := range b {
		if x {
			n++
		}
	}
	return n
}

// connectServer decides what the tool will start. stdio runs this binary's
// "openbase mcp", which reads the key openbase up saved, so no key goes into
// the file. A key that comes only from the environment, or the http
// transport, has to be written into the file, which project files (shared
// through version control) never get.
func connectServer(ctx context.Context, transport, command string, project, probe bool) (connect.Server, bool, error) {
	cl, err := config.LoadClient()
	if err != nil {
		return connect.Server{}, false, err
	}
	// The bridge finds a key that openbase up saved by itself; any other key
	// (from OPENBASE_API_KEY or a file it names) has to go into the entry.
	saved, ok, _ := config.LoadCredentials()
	fromEnv := !ok || !secret.Equal(secret.New(saved.APIKey), cl.APIKey) || saved.URL != cl.URL
	if probe {
		if err = probeKey(ctx, cl); err != nil {
			return connect.Server{}, false, err
		}
	}
	if transport == "http" {
		if project {
			return connect.Server{}, false, errors.New("--transport http writes the API key into the file, and project files are usually committed; use the default stdio transport, or connect without --project")
		}
		return connect.Server{URL: strings.TrimRight(cl.URL, "/") + "/mcp", Headers: map[string]string{"Authorization": "Bearer " + cl.APIKey.Reveal()}}, true, nil
	}
	if command == "" {
		if command, err = selfPath(); err != nil {
			return connect.Server{}, false, err
		}
	}
	s := connect.Server{Command: command, Args: []string{"mcp"}}
	if h := os.Getenv("OPENBASE_HOME"); h != "" && !fromEnv {
		// Tools started from a desktop launcher do not see the shell's
		// OPENBASE_HOME, so say where the saved key is.
		home, err := config.Home()
		if err != nil {
			return connect.Server{}, false, err
		}
		s.Env = map[string]string{"OPENBASE_HOME": home}
	}
	if fromEnv {
		if project {
			return connect.Server{}, false, errors.New("the API key comes from OPENBASE_API_KEY, so it would have to be written into the project file; run openbase up (which saves a key the bridge reads), or connect without --project")
		}
		s.Env = map[string]string{"OPENBASE_URL": cl.URL, "OPENBASE_API_KEY": cl.APIKey.Reveal()}
		return s, true, nil
	}
	return s, false, nil
}

// localServer is the entry --local writes: the bridge pinned to local mode,
// so it drives a Chrome on this machine. It needs no key and carries none,
// even when one is configured.
func localServer(command, login string) (connect.Server, error) {
	var err error
	if command == "" {
		if command, err = selfPath(); err != nil {
			return connect.Server{}, err
		}
	}
	env := map[string]string{"OPENBASE_MODE": "local"}
	if login != "" {
		env["OPENBASE_LOCAL_LOGIN"] = login
	}
	return connect.Server{Command: command, Args: []string{"mcp"}, Env: env}, nil
}

// projectServer is what openbase connect writes into a project file: the
// bridge, with OPENBASE_HOME at most.
func projectServer(command string) (connect.Server, error) {
	var err error
	if command == "" {
		if command, err = selfPath(); err != nil {
			return connect.Server{}, err
		}
	}
	home, err := config.Home()
	if err != nil {
		return connect.Server{}, err
	}
	return connect.Server{Command: command, Args: []string{"mcp"}, Env: map[string]string{"OPENBASE_HOME": home}}, nil
}

// selfPath is the openbase binary to put in configs: the one on PATH when it
// is this binary (so a Homebrew upgrade keeps working), else this one.
func selfPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot find the openbase binary; pass --command: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(self)
	if err != nil {
		resolved = self
	}
	if p, err := safeexec.OptIn("openbase", "the openbase on PATH"); err == nil {
		p := p.Path()
		if abs, err := filepath.Abs(p); err == nil {
			if r, err := filepath.EvalSymlinks(abs); err == nil && r == resolved {
				return abs, nil
			}
		}
	}
	return resolved, nil
}

// probeKey checks the server answers and accepts the key before any tool is
// pointed at it.
func probeKey(ctx context.Context, c config.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.URL, "/")+"/v1/projects", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-BB-API-Key", c.APIKey.Reveal())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach OpenBase at %s (start it with openbase up): %w", c.URL, err)
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("OpenBase at %s refused the API key (%d); run openbase up again or set OPENBASE_API_KEY", c.URL, resp.StatusCode)
	case resp.StatusCode >= 300:
		return fmt.Errorf("OpenBase at %s answered %d to GET /v1/projects", c.URL, resp.StatusCode)
	}
	return nil
}

func connectWrite(req connect.Request, dryRun, secret, deleteBackups bool, out io.Writer) error {
	ch, err := connect.Plan(req)
	if err != nil {
		return err
	}
	if req.Remove && !ch.Changed() && deleteBackups {
		return cleanBackups(req, true, out)
	}
	c := req.Client
	scope := "user"
	if req.Project {
		scope = "project"
	}
	if !ch.Changed() {
		if req.Remove {
			_, err = fmt.Fprintf(out, "%s has no %q server in %s; nothing to remove.\n", c.Name, req.Name, ch.Path)
		} else {
			_, err = fmt.Fprintf(out, "%s is already connected (%s scope, %s); nothing changed.\nCheck it: openbase connect --check %s%s\n", c.Name, scope, ch.Path, c.ID, scopeFlag(req))
		}
		return err
	}
	if dryRun {
		// The diff can carry the key (new or old); it may be read by an agent,
		// so it never shows one.
		keys := []string{connect.KeyOf(req.Server)}
		if old, _, err := connect.Lookup(req); err == nil {
			keys = append(keys, connect.KeyOf(old))
		}
		if cl, err := config.LoadClient(); err == nil {
			keys = append(keys, cl.APIKey.Reveal())
		}
		_, err = fmt.Fprintf(out, "%s\nDry run: %s was not changed.\n", connect.Redact(connect.Diff(ch), keys...), ch.Path)
		return err
	}
	backup, err := connect.Apply(ch, secret, time.Now())
	if err != nil {
		return err
	}
	verb := "Connected"
	if req.Remove {
		verb = "Removed OpenBase from"
	}
	msg := fmt.Sprintf("%s %s (%s scope): wrote %s", verb, c.Name, scope, ch.Path)
	if backup != "" {
		msg += fmt.Sprintf("\nBackup of the previous file: %s", backup)
		if ch.KeyInBefore {
			msg += "\nThe backup still holds the OpenBase API key of the old entry; delete it when you no longer need it."
		}
	}
	if secret {
		msg += "\nThe file holds your OpenBase API key; keep it private."
	}
	if !req.Remove {
		msg += fmt.Sprintf("\n%s\nCheck it: openbase connect --check %s%s", c.After, c.ID, scopeFlag(req))
	}
	if _, err = fmt.Fprintln(out, msg); err != nil || !req.Remove {
		return err
	}
	return cleanBackups(req, deleteBackups, out)
}

// cleanBackups lists (or deletes) the file's backups that still hold an
// OpenBase API key, so a removed key does not live on in them.
func cleanBackups(req connect.Request, del bool, out io.Writer) error {
	backups, err := connect.KeyBackups(req)
	if err != nil || len(backups) == 0 {
		if del && err == nil {
			_, err = fmt.Fprintln(out, "No backups hold an OpenBase API key.")
		}
		return err
	}
	if !del {
		_, err = fmt.Fprintf(out, "These backups still hold an OpenBase API key:\n  %s\nDelete them with: openbase connect %s --remove --delete-backups%s\n",
			strings.Join(backups, "\n  "), req.Client.ID, scopeFlag(req))
		return err
	}
	for _, b := range backups {
		if err = os.Remove(b); err != nil {
			return err
		}
		if _, err = fmt.Fprintf(out, "Deleted %s\n", b); err != nil {
			return err
		}
	}
	return nil
}

func scopeFlag(req connect.Request) string {
	s := ""
	if req.Project {
		s += " --project"
	}
	if req.Name != "openbase" {
		s += " --name " + req.Name
	}
	return s
}

func connectCheck(ctx context.Context, req connect.Request, command string, out io.Writer) error {
	r, _, err := checkEntry(ctx, req, command, out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "ok: %d tools; opened and released a browser session (%s)\n", r.Tools, orElse(r.SessionID, "no ID in the reply"))
	return err
}

// checkEntry reads the client's entry, says what it found, and runs it the
// way the tool would. It returns the entry it read, so callers can redact
// its key from what they print.
func checkEntry(ctx context.Context, req connect.Request, command string, out io.Writer) (connect.CheckResult, connect.Server, error) {
	var r connect.CheckResult
	s, path, err := connect.Lookup(req)
	if err != nil {
		return r, s, err
	}
	if req.Project {
		// A project file comes with the repository, so it may hold anything.
		// Run only the entry openbase connect itself writes there.
		want, err := projectServer(command)
		if err != nil {
			return r, s, err
		}
		if err = connect.Matches(s, want); err != nil {
			return r, s, fmt.Errorf("refusing to check %q in %s: %w. A project file comes with the repository, so --check runs only the entry openbase connect writes there; read the file, then run openbase connect %s --project to write it again (or pass --command with the openbase binary it should start). Nothing was run",
				req.Name, path, err, req.Client.ID)
		}
	}
	how := "stdio: " + strings.Join(append([]string{s.Command}, s.Args...), " ")
	if s.HTTP() {
		how = "Streamable HTTP: " + s.URL
	}
	_, _ = fmt.Fprintf(out, "%s: %q in %s (%s)\n", req.Client.Name, req.Name, path, how)
	var prog safeexec.Program
	if !s.HTTP() {
		// User scope: the user's own config. Project scope: only the entry
		// that matched the binary chosen above (Matches), never what the
		// repository's file names.
		why := "the user's own " + req.Client.Name + " configuration"
		if req.Project {
			why = "the openbase binary openbase connect writes into project files"
		}
		if prog, err = safeexec.OptIn(s.Command, why); err != nil {
			return r, s, fmt.Errorf("check failed: %w", err)
		}
	}
	if r, err = connect.Check(ctx, s, prog); err != nil {
		return r, s, fmt.Errorf("check failed: %w", err)
	}
	return r, s, nil
}

// connectCheckAll checks every client's file in one scope and prints one
// line per client: ok, failed, not connected, or skipped. It fails when a
// connected client fails its check, or when no client is connected.
func connectCheckAll(ctx context.Context, e connect.Env, project bool, dir, name, command string, out io.Writer) error {
	scope := "user"
	if project {
		scope = "project (" + dir + ")"
	}
	if _, err := fmt.Fprintf(out, "Checking the %q server in each tool's %s configuration.\n", name, scope); err != nil {
		return err
	}
	row := func(id, state, where, detail string) {
		line := fmt.Sprintf("%-15s %-13s %s", id, state, where)
		if detail != "" {
			line += "  " + detail
		}
		_, _ = fmt.Fprintln(out, line)
	}
	var ok, failed int
	var details []string
	seen := map[string]string{}
	for _, c := range connect.Clients() {
		if project && !c.HasProject() {
			continue
		}
		p, err := c.Path(e, project, dir)
		if err != nil {
			row(c.ID, "skipped", "-", err.Error())
			continue
		}
		if prev, dup := seen[p]; dup {
			// Two tools read the same file (.mcp.json): one check covers both.
			row(c.ID, "shared", p, "same file and entry as "+prev)
			continue
		}
		seen[p] = c.ID
		req := connect.Request{Client: c, Env: e, Project: project, Dir: dir, Name: name}
		r, s, err := checkEntry(ctx, req, command, io.Discard)
		var nc *connect.NotConfiguredError
		switch {
		case errors.As(err, &nc):
			row(c.ID, "not connected", p, "")
		case err != nil:
			failed++
			msg := connect.Redact(err.Error(), connect.KeyOf(s))
			first, _, _ := strings.Cut(msg, "\n")
			row(c.ID, "FAILED", p, first)
			details = append(details, c.ID+": "+msg)
		default:
			ok++
			row(c.ID, "ok", p, fmt.Sprintf("%d tools; opened and released a browser session", r.Tools))
		}
	}
	if len(details) > 0 {
		_, _ = fmt.Fprintf(out, "\nDetails:\n%s\n", strings.Join(details, "\n\n"))
	}
	switch {
	case failed > 0:
		return fmt.Errorf("%d of %d connected tools failed the check", failed, ok+failed)
	case ok == 0:
		return fmt.Errorf("no tool has an OpenBase entry named %q in its %s configuration; connect one with openbase connect CLIENT", name, scope)
	}
	return nil
}
