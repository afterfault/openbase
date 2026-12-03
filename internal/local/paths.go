// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package local runs OpenBase's browser on the machine it is on: it finds an
// installed Chrome, Edge or Chromium (or a Chrome for Testing that openbase
// browser install downloaded), and runs one per user and profile from a small
// daemon that every local client (openbase mcp, the CLI) shares. Each client
// works in a browser context of its own, so clients never see or close each
// other's tabs, cookies or storage.
package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// DefaultProfile is the profile clients use unless they name one.
const DefaultProfile = "default"

// Dir is where local mode keeps its state: $OPENBASE_LOCAL_DIR, else
// ~/.openbase/local. It holds the daemon's socket and log and one browser
// profile directory per profile; never the person's own browser profile.
func Dir() (string, error) {
	if d := os.Getenv("OPENBASE_LOCAL_DIR"); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return filepath.Join(home, ".openbase", "local"), nil
}

// BrowsersDir is where openbase browser install puts Chrome for Testing:
// ~/.openbase/browsers.
func BrowsersDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return filepath.Join(home, ".openbase", "browsers"), nil
}

// SocketPath is the daemon's socket in dir. Windows 10 and later have Unix
// domain sockets too, so every platform uses one; the directory is the
// user's own.
func SocketPath(dir string) string { return filepath.Join(dir, "openbase.sock") }

var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// ValidProfile checks a profile name: 1-40 lowercase letters, digits, - and
// _, starting with a letter or digit.
func ValidProfile(name string) error {
	if !profileName.MatchString(name) {
		return fmt.Errorf("profile %q: use 1-40 lowercase letters, digits, - and _", name)
	}
	return nil
}

// ProfileDir is a profile's browser user data directory.
func ProfileDir(dir, profile string) string { return filepath.Join(dir, profile) }

// ensureDir creates dir readable only by its owner.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New(dir + " is not a directory")
	}
	// MkdirAll leaves a directory that already exists as it was.
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700) //nolint:gosec // a directory: its owner needs x to enter it
	}
	return nil
}
