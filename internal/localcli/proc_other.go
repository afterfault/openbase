// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !darwin && !windows

package localcli

import "errors"

func newLookup() lookup {
	return func(int) (int, string, error) { return 0, "", errors.New("process lookup is not supported here") }
}

// alive cannot tell here, so sessions end only when idle.
func alive(int) bool { return true }
