// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"net/http"

	"github.com/afterfault/openbase/internal/contract"
)

// missingCapability returns the first of needs an agent's response does not
// list, "" when it lists them all.
func missingCapability(h http.Header, needs []string) string {
	for _, c := range needs {
		if !contract.HasCapability(h, c) {
			return c
		}
	}
	return ""
}

// capabilityRefusal is the create's refusal when the session image cannot
// carry a setting the session asked for.
func capabilityRefusal(c string) string {
	switch c {
	case contract.AgentCapabilityExit:
		return "this server's session image does not support home exits; update the session image to the control plane's version"
	}
	return "this server's session image does not support a setting this session uses (" + c + "); update the session image to the control plane's version"
}
