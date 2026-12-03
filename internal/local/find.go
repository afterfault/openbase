// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Found is a browser Find found.
type Found struct {
	Path string
	// Kind is chrome, chromium, edge, chrome-for-testing or custom
	// (OPENBASE_CHROME).
	Kind string
}

// NotFoundError says where Find looked and how to get a browser.
type NotFoundError struct {
	Tried []string
	// Custom is OPENBASE_CHROME when it names no file.
	Custom string
}

func (e *NotFoundError) Error() string {
	if e.Custom != "" {
		return "OPENBASE_CHROME is " + e.Custom + ", which is not a file: point it at a Chrome, Edge or Chromium executable, or unset it to use an installed browser"
	}
	return "no Chrome, Edge or Chromium found on this machine (looked for: " + strings.Join(e.Tried, ", ") + "). Fix: run openbase browser install (downloads Chrome for Testing into ~/.openbase/browsers), install Google Chrome, or set OPENBASE_CHROME to a browser's executable"
}

// sys is what Find reads from the machine; tests replace it.
type sys struct {
	goos     string
	home     string
	getenv   func(string) string
	isFile   func(string) bool
	lookPath func(string) (string, error)
	glob     func(string) ([]string, error)
}

func hostSys() sys {
	home, _ := os.UserHomeDir()
	return sys{
		goos:   runtime.GOOS,
		home:   home,
		getenv: os.Getenv,
		isFile: func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && !fi.IsDir()
		},
		lookPath: exec.LookPath,
		glob:     filepath.Glob,
	}
}

// Find picks the browser local mode runs: OPENBASE_CHROME when set, else an
// installed Google Chrome, then Chromium, then Microsoft Edge, then the
// newest Chrome for Testing in ~/.openbase/browsers.
func Find() (Found, error) { return find(hostSys()) }

type candidate struct {
	kind string
	path string // a path, or a command name looked up in PATH (look)
	look bool
	glob bool // path is a glob: the last match (newest version) wins
}

func find(s sys) (Found, error) {
	if p := s.getenv("OPENBASE_CHROME"); p != "" {
		if s.isFile(p) {
			return Found{Path: p, Kind: "custom"}, nil
		}
		return Found{}, &NotFoundError{Custom: p}
	}
	var tried []string
	for _, c := range candidates(s) {
		tried = append(tried, c.path)
		switch {
		case c.look:
			if p, err := s.lookPath(c.path); err == nil && !snapped(p) {
				return Found{Path: p, Kind: c.kind}, nil
			}
		case c.glob:
			m, _ := s.glob(c.path)
			slices.Sort(m)
			for i := len(m) - 1; i >= 0; i-- {
				if s.isFile(m[i]) {
					return Found{Path: m[i], Kind: c.kind}, nil
				}
			}
		default:
			if s.isFile(c.path) {
				return Found{Path: c.path, Kind: c.kind}, nil
			}
		}
	}
	return Found{}, &NotFoundError{Tried: tried}
}

// snapped reports a snap build: its confinement hides dot directories in
// home, where the profile lives.
func snapped(p string) bool {
	if strings.HasPrefix(p, "/snap/") {
		return true
	}
	r, err := filepath.EvalSymlinks(p)
	return err == nil && (strings.HasPrefix(r, "/snap/") || r == "/usr/bin/snap")
}

func candidates(s sys) []candidate {
	cft := filepath.Join(s.home, ".openbase", "browsers", "*")
	switch s.goos {
	case "windows":
		var list []candidate
		for _, root := range []string{s.getenv("ProgramFiles"), s.getenv("ProgramFiles(x86)"), s.getenv("LocalAppData")} {
			if root != "" {
				list = append(list, candidate{kind: "chrome", path: winJoin(root, "Google", "Chrome", "Application", "chrome.exe")})
			}
		}
		for _, root := range []string{s.getenv("ProgramFiles(x86)"), s.getenv("ProgramFiles"), s.getenv("LocalAppData")} {
			if root != "" {
				list = append(list, candidate{kind: "edge", path: winJoin(root, "Microsoft", "Edge", "Application", "msedge.exe")})
			}
		}
		return append(list, candidate{kind: "chrome-for-testing", path: winJoin(cft, "chrome-win*", "chrome.exe"), glob: true})
	case "darwin":
		var list []candidate
		for _, root := range []string{"/Applications", filepath.Join(s.home, "Applications")} {
			list = append(list, candidate{kind: "chrome", path: filepath.Join(root, "Google Chrome.app", "Contents", "MacOS", "Google Chrome")})
		}
		list = append(list,
			candidate{kind: "chromium", path: "/Applications/Chromium.app/Contents/MacOS/Chromium"},
			candidate{kind: "edge", path: "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"},
		)
		return append(list, candidate{kind: "chrome-for-testing", path: filepath.Join(cft, "chrome-mac*", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"), glob: true})
	default:
		return []candidate{
			{kind: "chrome", path: "google-chrome", look: true},
			{kind: "chrome", path: "google-chrome-stable", look: true},
			{kind: "chrome", path: "/opt/google/chrome/chrome"},
			{kind: "chromium", path: "chromium", look: true},
			{kind: "chromium", path: "chromium-browser", look: true},
			{kind: "edge", path: "microsoft-edge", look: true},
			{kind: "edge", path: "microsoft-edge-stable", look: true},
			{kind: "chrome-for-testing", path: filepath.Join(cft, "chrome-linux*", "chrome"), glob: true},
		}
	}
}

// winJoin joins with backslashes whatever the host, so the Windows paths
// are right when tests run elsewhere.
func winJoin(parts ...string) string {
	for i, p := range parts {
		parts[i] = strings.TrimRight(strings.ReplaceAll(p, "/", "\\"), "\\")
	}
	return strings.Join(parts, "\\")
}
