// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import "github.com/afterfault/openbase/internal/browser"

// The browser package reaches local browsers through the daemon's socket.
func init() {
	browser.RegisterStreamDialer(browser.StreamDialer{Match: IsCDPEndpoint, Dial: DialCDP})
}
