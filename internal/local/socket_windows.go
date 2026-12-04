// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"os"
	"path/filepath"
)

const shortSocketHint = " (or TEMP to a short directory of yours)"

// shortSockets lists the short places for the socket named name:
// %LOCALAPPDATA%\openbase\<name>.sock, then %TEMP%\openbase\<name>.sock.
// Both are under the user's profile, which only the user can open. It
// explains each place it cannot use.
func shortSockets(name string) (paths, problems []string) {
	for _, base := range []string{os.Getenv("LOCALAPPDATA"), os.TempDir()} {
		if base == "" {
			continue
		}
		dir := filepath.Join(base, "openbase")
		if err := ensureDir(dir); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		paths = append(paths, filepath.Join(dir, name+".sock"))
	}
	return paths, problems
}
