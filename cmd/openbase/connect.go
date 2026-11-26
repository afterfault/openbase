package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/connect"
)

const connectUsage = "usage: openbase connect CLIENT [--project] [--dir DIR] [--name NAME] [--transport stdio|http] [--command PATH] [--dry-run] [--remove]\n" +
	"       openbase connect --print CLIENT|generic [--project] [--transport stdio|http]\n" +
	"       openbase connect --check CLIENT [--project] [--dir DIR] [--name NAME]\n" +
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
	var project, dryRun, remove, printOnly, check, list bool
	var dir, name, transport, command string
	f.BoolVar(&project, "project", false, "write the project's file instead of the user's")
	f.StringVar(&dir, "dir", "", "project root (default: the current directory)")
	f.StringVar(&name, "name", "openbase", "server name in the tool's config")
	f.StringVar(&transport, "transport", "stdio", "stdio (openbase mcp, no key in the file) or http")
	f.StringVar(&command, "command", "", "openbase binary the tool starts (default: this one)")
	f.BoolVar(&dryRun, "dry-run", false, "show the change without writing it")
	f.BoolVar(&remove, "remove", false, "remove the OpenBase server")
	f.BoolVar(&printOnly, "print", false, "print the config snippet instead of writing it")
	f.BoolVar(&check, "check", false, "start the configured server and open and release a session through it")
	f.BoolVar(&list, "list", false, "list the clients and their config files")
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
	if len(pos) != 1 || transport != "stdio" && transport != "http" || boolCount(printOnly, check, remove) > 1 ||
		dryRun && (check || printOnly) {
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
		return connectCheck(ctx, req, out)
	}
	if remove {
		return connectWrite(req, dryRun, false, out)
	}
	srv, secret, err := connectServer(ctx, transport, command, project, !printOnly && !dryRun)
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
		_, err = fmt.Fprintf(out, "# %s: merge into %s (key %q)\n%s", c.Name, where, c.Key(project), snippet)
		return err
	}
	return connectWrite(req, dryRun, secret, out)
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
	fromEnv := !ok || saved.APIKey != cl.APIKey || saved.URL != cl.URL
	if probe {
		if err = probeKey(ctx, cl); err != nil {
			return connect.Server{}, false, err
		}
	}
	if transport == "http" {
		if project {
			return connect.Server{}, false, errors.New("--transport http writes the API key into the file, and project files are usually committed; use the default stdio transport, or connect without --project")
		}
		return connect.Server{URL: strings.TrimRight(cl.URL, "/") + "/mcp", Headers: map[string]string{"Authorization": "Bearer " + cl.APIKey}}, true, nil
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
		s.Env = map[string]string{"OPENBASE_URL": cl.URL, "OPENBASE_API_KEY": cl.APIKey}
		return s, true, nil
	}
	return s, false, nil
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
	if p, err := exec.LookPath("openbase"); err == nil {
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
	req.Header.Set("X-BB-API-Key", c.APIKey)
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

func connectWrite(req connect.Request, dryRun, secret bool, out io.Writer) error {
	ch, err := connect.Plan(req)
	if err != nil {
		return err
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
		_, err = fmt.Fprintf(out, "%s\nDry run: %s was not changed.\n", connect.Diff(ch), ch.Path)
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
	}
	if secret {
		msg += "\nThe file holds your OpenBase API key; keep it private."
	}
	if !req.Remove {
		msg += fmt.Sprintf("\n%s\nCheck it: openbase connect --check %s%s", c.After, c.ID, scopeFlag(req))
	}
	_, err = fmt.Fprintln(out, msg)
	return err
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

func connectCheck(ctx context.Context, req connect.Request, out io.Writer) error {
	s, path, err := connect.Lookup(req)
	if err != nil {
		return err
	}
	how := "stdio: " + strings.Join(append([]string{s.Command}, s.Args...), " ")
	if s.HTTP() {
		how = "Streamable HTTP: " + s.URL
	}
	_, _ = fmt.Fprintf(out, "%s: %q in %s (%s)\n", req.Client.Name, req.Name, path, how)
	r, err := connect.Check(ctx, s)
	if err != nil {
		return fmt.Errorf("check failed: %w", err)
	}
	_, err = fmt.Fprintf(out, "ok: %d tools; opened and released a browser session (%s)\n", r.Tools, orElse(r.SessionID, "no ID in the reply"))
	return err
}
