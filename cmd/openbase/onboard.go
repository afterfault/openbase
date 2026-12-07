// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/cookies"
	"github.com/afterfault/openbase/internal/login"
	obstack "github.com/afterfault/openbase/internal/stack"
)

const (
	upUsage       = "usage: openbase up [--name NAME] [--port PORT] [--smtp-port PORT] [--image IMAGE] [--browser-image IMAGE]"
	downUsage     = "usage: openbase down [--name NAME] [--volumes]"
	loginUsage    = "usage: openbase login URL [--context NAME|ID] [--no-open] [--wait DURATION] [--import-from chrome --domain DOMAIN [--profile DIR] [--yes]]"
	contextsUsage = "usage: openbase contexts list | openbase contexts delete NAME|ID"
)

func cliFlags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

// parse accepts flags before and after positional arguments.
func parseArgs(f *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		if f.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, f.Arg(0))
		args = f.Args()[1:]
	}
}

func upCommand(ctx context.Context, args []string, out io.Writer) error {
	f := cliFlags("up")
	var o obstack.Options
	f.StringVar(&o.Name, "name", "", "stack name")
	f.IntVar(&o.Port, "port", 0, "API port")
	f.IntVar(&o.SMTPPort, "smtp-port", 0, "test inbox SMTP port")
	f.StringVar(&o.Image, "image", "", "control plane image")
	f.StringVar(&o.BrowserImage, "browser-image", "", "browser image")
	if pos, err := parseArgs(f, args); err != nil || len(pos) != 0 {
		return errors.New(upUsage)
	}
	o.Out = os.Stderr
	fmt.Fprintln(os.Stderr, "Starting OpenBase (control plane, Postgres, browser image) with Docker...")
	r, err := obstack.Up(ctx, o)
	if err != nil {
		return err
	}
	nameFlag := ""
	if r.Name != "openbase" {
		nameFlag = " --name " + r.Name
	}
	_, err = fmt.Fprintf(out, `
OpenBase is running (%s, ready in %.1f s).

  API URL     %s
  API key     %s
  Dashboard   %s
  Admin key   %s  (dashboard sign-in)

The CLI saved this key; for SDKs and agents export it:

  export OPENBASE_API_KEY=%s
  export BROWSERBASE_API_KEY=%s BROWSERBASE_BASE_URL=%s

Next: openbase login https://example.com/login   (sign in once, reuse the profile)
Stop: openbase down%s   (data is kept; add --volumes to delete it)

Safe actions: each session chooses its own holds, so an agent with the API key
can leave them off. To require them in every session, set the project's
minimum hold policy with the admin key (docs/safe-actions.md#project-minimum).
`, r.Project, r.Elapsed.Seconds(), r.APIURL, r.APIKey, r.DashboardURL, orElse(r.AdminKey, "(not available)"),
		r.APIKey, r.APIKey, r.APIURL, nameFlag)
	return err
}

func orElse(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

func downCommand(ctx context.Context, args []string, out io.Writer) error {
	f := cliFlags("down")
	var o obstack.Options
	f.StringVar(&o.Name, "name", "", "stack name")
	f.BoolVar(&o.Volumes, "volumes", false, "also delete the stack's data")
	if pos, err := parseArgs(f, args); err != nil || len(pos) != 0 {
		return errors.New(downUsage)
	}
	o.Out = os.Stderr
	if err := obstack.Down(ctx, o); err != nil {
		return err
	}
	msg := "OpenBase stopped. Data is kept; openbase up starts it again."
	if o.Volumes {
		msg = "OpenBase stopped and its data deleted."
	}
	_, err := fmt.Fprintln(out, msg)
	return err
}

func apiClient() (*login.Client, error) {
	c, err := config.LoadClient()
	if err != nil {
		return nil, err
	}
	return &login.Client{Base: c.URL, Key: c.APIKey.Reveal()}, nil
}

// openBrowser shows a URL in the user's default browser.
func openBrowser(ctx context.Context, u string) error {
	name, args := "xdg-open", []string{u}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", u}
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no display")
		}
	}
	opener, err := safeexec.Fixed(name)
	if err != nil {
		return err
	}
	return opener.Command(ctx, args...).Start() // the URL is one argument, no shell
}

func loginCommand(ctx context.Context, args []string, out io.Writer, in io.Reader) error {
	f := cliFlags("login")
	var o login.Options
	var noOpen, yes bool
	var importFrom, domain, profile string
	f.StringVar(&o.Context, "context", "", "context name or ID")
	f.BoolVar(&noOpen, "no-open", false, "print the sign-in link only")
	f.DurationVar(&o.Wait, "wait", 30*time.Minute, "how long to wait for Done")
	f.StringVar(&importFrom, "import-from", "", "experimental: import cookies from a local browser (chrome, edge, brave or chromium)")
	f.StringVar(&domain, "domain", "", "the site whose cookies to import")
	f.StringVar(&profile, "profile", "", "browser profile directory")
	f.BoolVar(&yes, "yes", false, "import without asking")
	pos, err := parseArgs(f, args)
	if err != nil || len(pos) != 1 || o.Wait < time.Minute {
		return errors.New(loginUsage)
	}
	o.URL, o.Out = pos[0], out
	if _, err = login.Target(o.URL); err != nil {
		return err
	}
	if importFrom == "" && (domain != "" || profile != "" || yes) {
		return errors.New("--domain, --profile and --yes go with --import-from")
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	if importFrom != "" {
		if err = secureForCookies(c.Base); err != nil {
			return err
		}
		if o.Cookies, err = importCookies(ctx, importFrom, domain, profile, yes, out, in); err != nil || o.Cookies == nil {
			return err
		}
	} else if !noOpen {
		o.Open = func(u string) error { return openBrowser(ctx, u) }
	}
	r, err := login.Run(ctx, c, o)
	if err != nil {
		return err
	}
	what := "Signed in and saved"
	if importFrom != "" {
		what = fmt.Sprintf("Imported %d cookies into", r.Imported)
	}
	_, err = fmt.Fprintf(out, "\n%s context %s (%s).\n\n%s", what, r.Name, r.ContextID, login.Snippet(r.ContextID))
	return err
}

// secureForCookies refuses to send imported cookie values to a server over
// plain HTTP, unless the server is on this machine.
func secureForCookies(base string) error {
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("invalid OPENBASE_URL: %w", err)
	}
	if u.Scheme == "https" {
		return nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); u.Scheme == "http" && (strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("--import-from sends cookie values to the server, so it needs an https:// OPENBASE_URL or a server on this machine (got %s://%s)", u.Scheme, u.Host)
}

// importCookies reads and shows the cookies, and returns nil when the user
// declines. It never prints a value.
func importCookies(ctx context.Context, browser, domain, profile string, yes bool, out io.Writer, in io.Reader) ([]map[string]any, error) {
	if domain == "" {
		return nil, errors.New("--import-from needs --domain, the site whose cookies to import (example.com includes its subdomains)")
	}
	d, err := cookies.Domain(domain)
	if err != nil {
		return nil, err
	}
	if profile == "" {
		if profile, err = cookies.DefaultProfile(browser); err != nil {
			return nil, err
		}
	}
	_, _ = fmt.Fprintf(out, "Experimental: reading %s cookies for %s and its subdomains from %s\n", browser, d, profile)
	list, err := cookies.Read(ctx, cookies.Source{Browser: browser, Profile: profile}, d)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("the profile has no unexpired cookies for %s; sign in there first, or use openbase login without --import-from", d)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DOMAIN\tNAME\tPATH\tEXPIRES\tFLAGS")
	for _, c := range list {
		exp := "session"
		if !c.Expires.IsZero() {
			exp = c.Expires.Local().Format("2006-01-02")
		}
		var fl []string
		if c.Secure {
			fl = append(fl, "secure")
		}
		if c.HTTPOnly {
			fl = append(fl, "httponly")
		}
		if c.SameSite != "" {
			fl = append(fl, "samesite="+strings.ToLower(c.SameSite))
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.Domain, c.Name, c.Path, exp, strings.Join(fl, ","))
	}
	if err = tw.Flush(); err != nil {
		return nil, err
	}
	if !yes {
		_, _ = fmt.Fprintf(out, "Import these %d cookies into an OpenBase context? Values are not shown. The server stores them encrypted with a key derived from its OPENBASE_SECRET_KEY, so whoever holds that secret and the server's data can read them. [y/N] ", len(list))
		line, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			_, err = fmt.Fprintln(out, "Nothing imported.")
			return nil, err
		}
	}
	return cookies.Params(list), nil
}

func contextsCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(contextsUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	switch {
	case args[0] == "list" && len(args) == 1:
		list, err := c.Contexts(ctx, "")
		if err != nil {
			return err
		}
		if len(list) == 0 {
			_, err = fmt.Fprintln(out, "No contexts yet. openbase login URL creates one.")
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tUPDATED\tSAVED\tIN USE")
		for _, x := range list {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", x.ID, x.DisplayName(), x.UpdatedAt.Local().Format("2006-01-02 15:04"), yesNo(x.Saved), yesNo(x.InUse))
		}
		return tw.Flush()
	case args[0] == "delete" && len(args) == 2:
		x, err := c.Resolve(ctx, args[1])
		if err != nil {
			return err
		}
		if err = c.DeleteContext(ctx, x.ID); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Deleted context %s (%s).\n", x.DisplayName(), x.ID)
		return err
	}
	return errors.New(contextsUsage)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
