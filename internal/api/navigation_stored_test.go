// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// A project policy saved before allow lists refused public suffixes must
// stop a session with an error that names the entry and the fix, not reach
// the agent and fail as "browser failed to start".
func TestStoredNavigationPolicyThatNoLongerValidates(t *testing.T) {
	for _, entry := range []string{"*.co.uk", "*.localhost", "com"} {
		project := &contract.NavigationRules{AllowedDomains: []string{"example.com", entry}}
		_, err := navigationParams(project, nil)
		var p problem
		if !errors.As(err, &p) || p.code != http.StatusConflict {
			t.Fatalf("%s: want a 409 problem, got %v", entry, err)
		}
		for _, want := range []string{entry, "allowedDomains", "PUT /v1/x/navigation-policy"} {
			if !strings.Contains(p.message, want) {
				t.Errorf("%s: message %q does not mention %q", entry, p.message, want)
			}
		}
	}
	ok := &contract.NavigationRules{AllowedDomains: []string{"example.com", "*.example.org"}}
	if _, err := navigationParams(ok, nil); err != nil {
		t.Fatalf("a valid stored policy: %v", err)
	}
}
