// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/cookies"
)

// fakeSetup points the setup's hooks at a script of answers and records
// the openbase b commands it runs instead of running them.
func fakeSetup(t *testing.T, answers string, interactive bool, installed []string) *[][]string {
	t.Helper()
	t.Setenv("OPENBASE_LOCAL_DIR", t.TempDir())
	var ran [][]string
	in, inter, browse, inst := connectStdin, connectInteractive, connectBrowse, installedBrowsers
	connectStdin = strings.NewReader(answers)
	connectInteractive = func(io.Writer) bool { return interactive }
	connectBrowse = func(_ context.Context, args []string, _, _ io.Writer) int { ran = append(ran, args); return 0 }
	installedBrowsers = func() []string { return installed }
	t.Cleanup(func() { connectStdin, connectInteractive, connectBrowse, installedBrowsers = in, inter, browse, inst })
	return &ran
}

func TestPlanLoginsAsksAndNamesDefault(t *testing.T) {
	fakeSetup(t, "2\n", true, []string{"chrome", "brave"})
	var out bytes.Buffer
	s, err := planLogins("", "", true, &out)
	if err != nil {
		t.Fatal(err)
	}
	if s.from != "brave" || s.login != defaultLogin {
		t.Fatalf("got from %q login %q, want brave and %s", s.from, s.login, defaultLogin)
	}
	if !strings.Contains(out.String(), "1) Chrome   2) Brave") {
		t.Fatalf("the question does not list the installed browsers:\n%s", out.String())
	}
}

func TestPlanLoginsSkipLeavesEntrySignedOut(t *testing.T) {
	fakeSetup(t, "\n", true, []string{"edge"})
	s, err := planLogins("", "", true, io.Discard)
	if err != nil || s.from != "" || s.login != "" {
		t.Fatalf("skipping: from %q login %q err %v, want nothing", s.from, s.login, err)
	}
}

func TestPlanLoginsNoQuestionWithoutAPerson(t *testing.T) {
	fakeSetup(t, "1\n", false, []string{"chrome"})
	var out bytes.Buffer
	s, err := planLogins("", "", false, &out)
	if err != nil || s.from != "" || s.login != "" || out.Len() != 0 {
		t.Fatalf("no terminal: from %q login %q err %v output %q, want no question and nothing set", s.from, s.login, err, out.String())
	}
}

func TestPlanLoginsKeepsAnEarlierSavedLogin(t *testing.T) {
	fakeSetup(t, "", false, nil)
	p := filepath.Join(os.Getenv("OPENBASE_LOCAL_DIR"), "logins", defaultLogin+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := planLogins("", "", false, io.Discard)
	if err != nil || s.login != defaultLogin {
		t.Fatalf("login %q err %v, want the saved %s kept", s.login, err, defaultLogin)
	}
	if s, _ = planLogins("none", "", false, io.Discard); s.login != "" {
		t.Fatalf("--login none kept %q", s.login)
	}
}

func TestPlanLoginsFlags(t *testing.T) {
	fakeSetup(t, "", true, []string{"chrome"})
	s, err := planLogins("work", "brave", true, io.Discard)
	if err != nil || s.from != "brave" || s.login != "work" {
		t.Fatalf("flags: from %q login %q err %v", s.from, s.login, err)
	}
	for _, c := range [][2]string{{"", "firefox"}, {"Bad Name", ""}, {"none", "brave"}} {
		if _, err := planLogins(c[0], c[1], false, io.Discard); err == nil {
			t.Errorf("--login %q --logins-from %q: no error", c[0], c[1])
		}
	}
	if s, err = planLogins("", "none", true, io.Discard); err != nil || s.from != "" || s.ask {
		t.Fatalf("--logins-from none still asks: %+v %v", s, err)
	}
}

func TestConnectLocalWritesLogin(t *testing.T) {
	ran := fakeSetup(t, "", false, nil)
	home := connectEnv(t)
	if out, err := runConnect("claude-code", "--local", "--login", "work", "--command", "/opt/openbase", "--no-skill", "--no-rule"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\"OPENBASE_LOCAL_LOGIN\": \"work\"") {
		t.Fatalf("entry has no OPENBASE_LOCAL_LOGIN:\n%s", b)
	}
	if len(*ran) != 0 {
		t.Fatalf("no --logins-from, yet the setup ran %v", *ran)
	}
	if _, err := runConnect("claude-code", "--login", "work"); err == nil {
		t.Fatal("--login without --local was accepted")
	}
}

func TestBraveIsAnImportSource(t *testing.T) {
	if cookies.Browsers["brave"] != "Brave" {
		t.Fatal("brave is not an import source")
	}
	p, err := cookies.DefaultProfile("brave")
	if err != nil || !strings.Contains(p, "Brave-Browser") {
		t.Fatalf("brave profile %q err %v", p, err)
	}
	if !slices.Contains([]string{"Default"}, filepath.Base(p)) {
		t.Fatalf("brave profile %q is not a Default profile", p)
	}
}

// fakeCensus makes the browser's cookie list fail with errs in turn, then
// list sites, and counts the reads.
func fakeCensus(t *testing.T, sites []cookies.Site, errs ...error) *int {
	t.Helper()
	calls := 0
	census, profile := censusCookies, browserProfile
	dir := t.TempDir()
	browserProfile = func(string) (string, error) { return dir, nil }
	censusCookies = func(context.Context, string, []string) ([]cookies.Site, error) {
		calls++
		if calls <= len(errs) {
			return nil, errs[calls-1]
		}
		return sites, nil
	}
	t.Cleanup(func() { censusCookies, browserProfile = census, profile })
	return &calls
}

// importRun returns the cookie import the setup ran, or nil.
func importRun(ran [][]string) []string {
	for _, a := range ran {
		if slices.Contains(a, "import") {
			return a
		}
	}
	return nil
}

// A browser that keeps its cookie file locked (Chrome, Edge or Brave
// running, on Windows) stops the setup before anything is read: without a
// person it says to quit the browser and copies nothing; at a terminal
// Enter reads again and s skips. Once the list can be read, the copy still
// goes through the consent page (openbase b cookies import --from), into
// the saved login the entry names.
func TestSetupLoginsLockedCookieFile(t *testing.T) {
	sites := []cookies.Site{{Domain: "example.com", Cookies: 3}}
	setup := func(ask bool) loginSetup {
		return loginSetup{login: defaultLogin, from: "chrome", ask: ask, in: bufio.NewReader(connectStdin)}
	}

	t.Run("no person", func(t *testing.T) {
		ran := fakeSetup(t, "", false, []string{"chrome"})
		calls := fakeCensus(t, sites, cookies.ErrLocked)
		var out bytes.Buffer
		setup(false).run(t.Context(), &out)
		if !strings.Contains(out.String(), "keeps its cookie file locked") || !strings.Contains(out.String(), "Quit Chrome") {
			t.Fatalf("no word about the locked file:\n%s", out.String())
		}
		if *calls != 1 || importRun(*ran) != nil {
			t.Fatalf("read the list %d times and ran %v; want one read and no import", *calls, *ran)
		}
	})

	t.Run("skip", func(t *testing.T) {
		ran := fakeSetup(t, "s\n", true, []string{"chrome"})
		calls := fakeCensus(t, sites, cookies.ErrLocked, cookies.ErrLocked)
		var out bytes.Buffer
		setup(true).run(t.Context(), &out)
		if *calls != 1 || importRun(*ran) != nil {
			t.Fatalf("after s: read the list %d times and ran %v; want one read and no import", *calls, *ran)
		}
	})

	t.Run("quit and retry", func(t *testing.T) {
		ran := fakeSetup(t, "\n\n", true, []string{"chrome"})
		calls := fakeCensus(t, sites, cookies.ErrLocked, cookies.ErrLocked)
		var out bytes.Buffer
		setup(true).run(t.Context(), &out)
		if *calls != 3 {
			t.Fatalf("read the list %d times, want 3 (two locked, then readable)", *calls)
		}
		if n := strings.Count(out.String(), "then press Enter"); n != 2 {
			t.Fatalf("asked to quit the browser %d times, want 2:\n%s", n, out.String())
		}
		want := []string{"--session", setupSession, "--profile", defaultLogin, "cookies", "import", "--from", "chrome", "--timeout", "10m"}
		if got := importRun(*ran); !slices.Equal(got, want) {
			t.Fatalf("import ran as %v, want %v", got, want)
		}
	})

	t.Run("other error", func(t *testing.T) {
		ran := fakeSetup(t, "\n", true, []string{"chrome"})
		calls := fakeCensus(t, sites, errors.New("disk error"))
		var out bytes.Buffer
		setup(true).run(t.Context(), &out)
		if *calls != 1 || importRun(*ran) != nil || !strings.Contains(out.String(), "could not read Chrome's cookie list") {
			t.Fatalf("read %d times, ran %v:\n%s", *calls, *ran, out.String())
		}
	})
}
