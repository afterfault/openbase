// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package exit

import "testing"

func checkOwnerOnlyACL(t *testing.T, _ string) { t.Helper() }
