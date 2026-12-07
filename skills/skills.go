// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Package skills holds the Agent Skills that teach coding agents to use
// OpenBase. openbase connect installs them from this package; skill
// installers that read a repository (npx skills add afterfault/openbase)
// find the same files in this folder.
package skills

import _ "embed"

// OpenBase is the openbase skill's SKILL.md.
//
//go:embed openbase/SKILL.md
var OpenBase []byte
