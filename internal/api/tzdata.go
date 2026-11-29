// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import _ "time/tzdata" // The server image has no system zoneinfo, and validZone checks zones with time.LoadLocation.
