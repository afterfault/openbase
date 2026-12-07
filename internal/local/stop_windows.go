// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import "errors"

// canSignalStop: Windows has no signal that asks a detached process to
// exit cleanly, and killing the daemon could leave its browser running on
// the profile, so a daemon from before the hello exchange is not stopped.
const canSignalStop = false

func signalStop(int) error {
	return errors.New("a daemon from before the hello exchange cannot be stopped on Windows")
}
