// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package agent

import "errors"

// unread is known only on Linux, where sessions run; elsewhere the feed
// paces on the clock.
func (p *micPlayer) unread() (int, error) {
	return 0, errors.New("unread bytes are not known on this system")
}
