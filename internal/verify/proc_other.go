// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !unix

package verify

import "os/exec"

// ownGroup leaves cmd as it is: there are no process groups to use here.
// The proof is still read once, after the program exits, so a process it
// leaves behind can't change it.
func ownGroup(*exec.Cmd) {}

func killGroup(*exec.Cmd) {}
