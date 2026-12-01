// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package compose embeds the single-node compose file and the SearXNG
// settings it mounts, so openbase up can start the same stack the release
// bundle describes.
package compose

import _ "embed"

// File is docker-compose.yml as it is in the repository, build block included.
//
//go:embed docker-compose.yml
var File []byte

// SearXNGSettings is searxng/settings.yml, which the searxng service mounts
// from ./searxng next to the compose file.
//
//go:embed searxng/settings.yml
var SearXNGSettings []byte
