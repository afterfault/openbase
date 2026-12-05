// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"errors"
	"path"
	"strings"
	"testing"
)

func fakeSys(goos string, files ...string) sys {
	have := map[string]bool{}
	for _, f := range files {
		have[f] = true
	}
	env := map[string]string{"ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)`, "LocalAppData": `C:\Users\me\AppData\Local`}
	return sys{
		goos:   goos,
		home:   "/home/me",
		getenv: func(k string) string { return env[k] },
		isFile: func(p string) bool { return have[p] },
		lookPath: func(name string) (string, error) {
			if p := "/usr/bin/" + name; have[p] {
				return p, nil
			}
			return "", errors.New("not found")
		},
		glob: func(pattern string) ([]string, error) {
			var out []string
			for f := range have {
				// path.Match on slash forms: filepath.ToSlash leaves backslashes
				// alone off Windows, where filepath.Match reads them as escapes.
				if ok, _ := path.Match(slash(pattern), slash(f)); ok {
					out = append(out, f)
				}
			}
			return out, nil
		},
	}
}

func TestFind(t *testing.T) {
	chromeWin := `C:\Program Files\Google\Chrome\Application\chrome.exe`
	chromeUser := `C:\Users\me\AppData\Local\Google\Chrome\Application\chrome.exe`
	edgeWin := `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`
	cftLinux := "/home/me/.openbase/browsers/131.0.1/chrome-linux64/chrome"
	cftLinuxNew := "/home/me/.openbase/browsers/132.0.1/chrome-linux64/chrome"
	macChrome := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	macEdge := "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"
	braveWin := `C:\Program Files\BraveSoftware\Brave-Browser\Application\brave.exe`
	pwWin := `C:\Users\me\AppData\Local\ms-playwright\chromium-1169\chrome-win\chrome.exe`
	macBrave := "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"
	macPW := "/home/me/Library/Caches/ms-playwright/chromium-1169/chrome-mac/Chromium.app/Contents/MacOS/Chromium"
	linuxPW := "/home/me/.cache/ms-playwright/chromium-1169/chrome-linux/chrome"
	cases := []struct {
		name string
		s    sys
		path string
		kind string
	}{
		{"windows chrome before edge", fakeSys("windows", edgeWin, chromeWin), chromeWin, "chrome"},
		{"windows per-user chrome", fakeSys("windows", chromeUser, edgeWin), chromeUser, "chrome"},
		{"windows edge", fakeSys("windows", edgeWin), edgeWin, "edge"},
		{"windows brave fallback", fakeSys("windows", braveWin, pwWin), braveWin, "brave"},
		{"windows playwright fallback", fakeSys("windows", pwWin), pwWin, "chromium"},
		{"windows edge before brave", fakeSys("windows", edgeWin, braveWin), edgeWin, "edge"},
		{"mac chrome", fakeSys("darwin", macEdge, macChrome), macChrome, "chrome"},
		{"mac edge", fakeSys("darwin", macEdge), macEdge, "edge"},
		{"mac brave fallback", fakeSys("darwin", macBrave, macPW), macBrave, "brave"},
		{"mac playwright fallback", fakeSys("darwin", macPW), macPW, "chromium"},
		{"linux chrome on PATH", fakeSys("linux", "/usr/bin/chromium", "/usr/bin/google-chrome"), "/usr/bin/google-chrome", "chrome"},
		{"linux chromium", fakeSys("linux", "/usr/bin/chromium", cftLinux), "/usr/bin/chromium", "chromium"},
		{"linux newest chrome for testing", fakeSys("linux", cftLinux, cftLinuxNew), cftLinuxNew, "chrome-for-testing"},
		{"linux brave fallback", fakeSys("linux", "/usr/bin/brave-browser", linuxPW), "/usr/bin/brave-browser", "brave"},
		{"linux playwright fallback", fakeSys("linux", linuxPW), linuxPW, "chromium"},
		{"linux cft before brave", fakeSys("linux", cftLinux, "/usr/bin/brave-browser"), cftLinux, "chrome-for-testing"},
	}
	for _, c := range cases {
		f, err := find(c.s)
		if err != nil || f.Path != c.path || f.Kind != c.kind {
			t.Errorf("%s: %+v %v, want %s (%s)", c.name, f, err, c.path, c.kind)
		}
	}
	// Custom PLAYWRIGHT_BROWSERS_PATH is respected; "0" falls back to default cache.
	customPW := "/opt/pw/chromium-1200/chrome-linux/chrome"
	s := fakeSys("linux", customPW)
	s.getenv = func(k string) string {
		if k == "PLAYWRIGHT_BROWSERS_PATH" {
			return "/opt/pw"
		}
		return ""
	}
	if f, err := find(s); err != nil || f.Path != customPW || f.Kind != "chromium" {
		t.Errorf("PLAYWRIGHT_BROWSERS_PATH: %+v %v", f, err)
	}
	sZero := fakeSys("linux", linuxPW)
	sZero.getenv = func(k string) string {
		if k == "PLAYWRIGHT_BROWSERS_PATH" {
			return "0"
		}
		return ""
	}
	if f, err := find(sZero); err != nil || f.Path != linuxPW || f.Kind != "chromium" {
		t.Errorf("PLAYWRIGHT_BROWSERS_PATH=0: %+v %v", f, err)
	}
}

func TestFindCustomAndMissing(t *testing.T) {
	s := fakeSys("linux", "/opt/cft/chrome", "/usr/bin/google-chrome")
	s.getenv = func(k string) string {
		if k == "OPENBASE_CHROME" {
			return "/opt/cft/chrome"
		}
		return ""
	}
	if f, err := find(s); err != nil || f.Path != "/opt/cft/chrome" || f.Kind != "custom" {
		t.Fatalf("OPENBASE_CHROME: %+v %v", f, err)
	}
	s.getenv = func(k string) string {
		if k == "OPENBASE_CHROME" {
			return "/nope/chrome"
		}
		return ""
	}
	if _, err := find(s); err == nil || !strings.Contains(err.Error(), "/nope/chrome") {
		t.Fatalf("OPENBASE_CHROME to a missing file: %v", err)
	}
	for _, goos := range []string{"windows", "darwin", "linux"} {
		_, err := find(fakeSys(goos))
		var nf *NotFoundError
		if !errors.As(err, &nf) || len(nf.Tried) < 3 || !strings.Contains(err.Error(), "openbase browser install") {
			t.Errorf("%s with no browser: %v", goos, err)
		}
	}
}

func TestValidProfile(t *testing.T) {
	for _, ok := range []string{"default", "work-2", "a_b"} {
		if ValidProfile(ok) != nil {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "..", "a/b", "Work", "openbase.sock", strings.Repeat("a", 41)} {
		if ValidProfile(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func slash(p string) string { return strings.ReplaceAll(p, `\`, "/") }
