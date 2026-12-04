// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package doccheck holds the tests that keep README.md and docs/ true to the
// code: links and anchors resolve, every openbase flag the docs show is in
// the real --help, make targets, scripts and test names exist, and shell
// blocks marked <!-- doccheck: run --> run as written in a sandbox
// (OPENBASE_DOCCHECK_RUN=1 with OPENBASE_TEST_CHROME; see run_test.go).
package doccheck
