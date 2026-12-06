// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"net/http"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// needsSafeMinimum reports whether a session's safe-action policy carries
// its project's minimum hold policy. An agent without
// AgentCapabilitySafeMinimum drops the minimum and lets the session's own
// rules decide alone, so such a session must not start on it.
func needsSafeMinimum(r store.Session) bool {
	sa := r.Observe.SafeActions
	return sa != nil && sa.Minimum != nil
}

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
	case contract.AgentCapabilitySafeMinimum:
		return "this server's session image does not enforce the project's minimum hold policy (safe actions), so sessions of this project cannot start on it; update the session image to the control plane's version"
	}
	return "this server's session image does not support a setting this session uses (" + c + "); update the session image to the control plane's version"
}
