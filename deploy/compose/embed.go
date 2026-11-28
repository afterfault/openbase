// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package compose embeds the single-node compose file so openbase up can
// start the same stack the release bundle describes.
package compose

import _ "embed"

// File is docker-compose.yml as it is in the repository, build block included.
//
//go:embed docker-compose.yml
var File []byte
