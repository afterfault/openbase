// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/cookies"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localcli"
	"github.com/afterfault/openbase/internal/logins"
)

// defaultLogin is the saved login connect --local sets up unless --login
// names another.
const defaultLogin = "default"

// setupSession is the openbase b session the setup signs in through.
const setupSession = "openbase-connect"

// Hooks overridden by tests: where the setup's questions are answered,
// whether a person is there to answer them, and how it runs openbase b.
var (
	connectStdin       io.Reader = os.Stdin
	connectInteractive           = func(out io.Writer) bool { return isTerminal(os.Stdin) && isTerminal(out) }
	connectBrowse                = localcli.Main
	installedBrowsers            = cookies.Installed
	browserProfile               = cookies.DefaultProfile
	censusCookies                = cookies.Census
)

// loginSetup is connect --local's optional step that signs the agent's
// browser in: the saved login the entry names, and the browser to copy
// the person's logins from into it.
type loginSetup struct {
	login string // "" for none: sessions start signed out
	from  string // a key of cookies.Browsers; "" copies nothing
	ask   bool   // a person answers at the terminal
	in    *bufio.Reader
}

// planLogins decides the saved login and the browser to copy from: from
// --login and --logins-from, else by asking the person at the terminal.
// A saved login left from an earlier setup stays named in the entry.
func planLogins(login, from string, ask bool, out io.Writer) (loginSetup, error) {
	s := loginSetup{ask: ask, in: bufio.NewReader(connectStdin)}
	if login == "none" {
		if from != "" && from != "none" {
			return s, errors.New("--login none keeps the agent signed out: it does not go with --logins-from")
		}
		return s, nil
	}
	if login != "" {
		if err := logins.Valid(login); err != nil {
			return s, fmt.Errorf("--login %q: use 1-40 lowercase letters, digits, - and _ (or none)", login)
		}
	}
	switch {
	case from == "none":
		s.ask = false
	case from != "":
		if _, ok := cookies.Browsers[from]; !ok {
			return s, fmt.Errorf("--logins-from %s: use chrome, edge, brave, chromium or none", from)
		}
		s.from = from
	case ask:
		var err error
		if s.from, err = s.chooseBrowser(out); err != nil {
			return s, err
		}
	}
	s.login = login
	if s.login == "" && (s.from != "" || savedLoginExists(defaultLogin)) {
		s.login = defaultLogin
	}
	return s, nil
}

func savedLoginExists(name string) bool {
	dir, err := local.Dir()
	if err != nil {
		return false
	}
	_, err = os.Stat(logins.Path(dir, name))
	return err == nil
}

// chooseBrowser asks which installed browser to copy logins from; "" skips.
func (s loginSetup) chooseBrowser(out io.Writer) (string, error) {
	found := installedBrowsers()
	if len(found) == 0 {
		return "", nil
	}
	_, _ = fmt.Fprint(out, "\nSign the agent in to your sites? OpenBase can copy your logins from a browser on\n"+
		"this machine into the agent's own browser. You pick the sites on a page that opens on\n"+
		"your screen; nothing is read before you allow it.\n")
	var opts []string
	for i, b := range found {
		opts = append(opts, fmt.Sprintf("%d) %s", i+1, cookies.Browsers[b]))
	}
	_, _ = fmt.Fprintf(out, "  %s\n", strings.Join(opts, "   "))
	for {
		_, _ = fmt.Fprintf(out, "Copy logins from [1-%d, Enter to skip]: ", len(found))
		line, err := s.in.ReadString('\n')
		a := strings.ToLower(strings.TrimSpace(line))
		if a == "" || a == "n" || a == "no" || a == "s" {
			return "", nil
		}
		if n, cerr := strconv.Atoi(a); cerr == nil && n >= 1 && n <= len(found) {
			return found[n-1], nil
		}
		for _, b := range found {
			if a == b || a == strings.ToLower(cookies.Browsers[b]) {
				return b, nil
			}
		}
		if err != nil {
			return "", nil
		}
	}
}

// prompt asks a question and returns the trimmed answer ("" at the end of
// input).
func (s loginSetup) prompt(out io.Writer, q string) string {
	_, _ = fmt.Fprint(out, q)
	line, _ := s.in.ReadString('\n')
	return strings.TrimSpace(line)
}

// run copies the logins the person allows into the saved login, through
// the consent page, and offers a sign-in window for sites whose cookies
// only the browser itself can read. A step that fails or is declined is
// reported; the entry is written either way, so it never fails connect.
func (s loginSetup) run(ctx context.Context, out io.Writer) {
	name := cookies.Browsers[s.from]
	profile, err := browserProfile(s.from)
	if err != nil {
		_, _ = fmt.Fprintf(out, "Logins: could not find %s's profile: %v\n", name, err)
		return
	}
	var sites []cookies.Site
	for {
		sites, err = censusCookies(ctx, profile, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, cookies.ErrLocked) {
			_, _ = fmt.Fprintf(out, "Logins: could not read %s's cookie list in %s: %v\n", name, profile, err)
			return
		}
		if !s.ask {
			_, _ = fmt.Fprintf(out, "Logins: %s keeps its cookie file locked while it runs. Quit %s and run this again to copy its logins.\n", name, name)
			return
		}
		if a := s.prompt(out, fmt.Sprintf("%s keeps its cookie file locked while it runs. Quit %s (every window), then press Enter (s to skip): ", name, name)); strings.EqualFold(a, "s") {
			return
		}
	}
	readable, locked := 0, 0
	for _, st := range sites {
		readable += st.Cookies - st.Unreadable
		if st.Unreadable > 0 {
			locked++
		}
	}
	browse := func(args ...string) int {
		return connectBrowse(ctx, append([]string{"--session", setupSession, "--profile", s.login}, args...), out, out)
	}
	defer func() { _ = connectBrowse(ctx, []string{"--session", setupSession, "stop"}, io.Discard, io.Discard) }()
	if readable > 0 {
		_, _ = fmt.Fprintf(out, "A page opens on your screen: tick the sites whose logins the agent may use, then click Allow.\n")
		if browse("cookies", "import", "--from", s.from, "--timeout", "10m") != 0 {
			_, _ = fmt.Fprintln(out, "Logins: nothing was copied from "+name+".")
		}
	}
	handoff := "openbase b --profile " + s.login + " handoff <url>"
	if locked > 0 || readable == 0 {
		why := fmt.Sprintf("%d site(s) in %s keep their cookies locked to %s itself (app-bound encryption), so they cannot be copied.", locked, name, name)
		if readable == 0 && locked == 0 {
			why = name + " has no logins to copy."
		}
		if !s.ask {
			_, _ = fmt.Fprintf(out, "Logins: %s Sign in to a site once with %s; the agent keeps the login.\n", why, handoff)
		} else {
			_, _ = fmt.Fprintf(out, "%s\nSign in to sites once instead: a window opens for each, you sign in and click Done, and the agent keeps the login.\n", why)
			for _, site := range strings.Fields(s.prompt(out, "Sites to sign in to (for example linkedin.com github.com; Enter to skip): ")) {
				u := site
				if !strings.Contains(u, "://") {
					if _, err := cookies.Domain(u); err != nil {
						_, _ = fmt.Fprintf(out, "%s: %v\n", site, err)
						continue
					}
					u = "https://" + u
				}
				_, _ = fmt.Fprintf(out, "Opening %s: sign in, then click \"Done, hand back\" at the top right.\n", u)
				browse("handoff", u, "--timeout", "15m")
			}
		}
	}
	_, _ = fmt.Fprintf(out, "Logins: the agent's sessions start with saved login %s. Add a site later with %s.\n", s.login, handoff)
}
