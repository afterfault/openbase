// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !unix

package agent

import "net"

// idleAlive cannot tell here, so every client gets a connection of its own.
func idleAlive(net.Conn) bool { return false }
