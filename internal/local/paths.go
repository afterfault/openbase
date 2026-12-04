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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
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

// maxSocketPath is the longest path a Unix domain socket may have: its
// address holds 108 bytes on Linux and Windows and 104 on macOS and the
// BSDs, ending in a NUL.
var maxSocketPath = map[bool]int{true: 107, false: 103}[runtime.GOOS == "linux" || runtime.GOOS == "windows"]

// SocketPath is where the daemon for dir listens: dir/openbase.sock. Windows
// 10 and later have Unix domain sockets too, so every platform uses one; the
// directory is the user's own. When that path is longer than a socket path
// may be (a long home directory in CI, a container or a sandbox), the
// socket goes to a short place of the user's own instead, named by a hash
// of dir, so the daemon and its clients find the same one and two
// directories never share one.
func SocketPath(dir string) (string, error) {
	paths, err := socketPaths(dir)
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

// socketPaths lists where the daemon for dir may listen, the one it listens
// on first. A daemon started from another environment (XDG_RUNTIME_DIR set
// or not) may have taken a later one, so clients try each.
func socketPaths(dir string) ([]string, error) {
	dir = filepath.Clean(dir)
	long := filepath.Join(dir, "openbase.sock")
	if len(long) <= maxSocketPath {
		return []string{long}, nil
	}
	sum := sha256.Sum256([]byte(dir))
	candidates, problems := shortSockets(hex.EncodeToString(sum[:16]))
	var paths []string
	for _, p := range candidates {
		if len(p) <= maxSocketPath {
			paths = append(paths, p)
		} else {
			problems = append(problems, fmt.Sprintf("%s is too long as well", p))
		}
	}
	if len(paths) > 0 {
		return paths, nil
	}
	return nil, fmt.Errorf("the local browser daemon's socket path %s is %d bytes, longer than the %d this system allows, and no shorter place could be used (%s): set OPENBASE_LOCAL_DIR to a shorter directory%s",
		long, len(long), maxSocketPath, strings.Join(problems, "; "), shortSocketHint)
}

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
