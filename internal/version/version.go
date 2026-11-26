// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package version reports the build version, set at link time by the Makefile.
package version

// Version is overridden with -ldflags "-X .../internal/version.Version=...".
var Version = "dev"
