// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/session"
)

// A create whose browser did not start says why, and, when a busy host
// explains it, that creating again is safe and which settings help.
func TestStartProblemSaysWhatToDo(t *testing.T) {
	detail := "could not start session container: the start timeout (OPENBASE_SESSION_START_TIMEOUT) passed before the container started (after 2 attempts)"
	code, msg := Problem(session.StartError{Reason: "browser_start_failed", Detail: detail, Retryable: true})
	if code != 503 || !strings.HasPrefix(msg, "browser failed to start: "+detail+". ") {
		t.Fatalf("retryable start: %d %q", code, msg)
	}
	for _, want := range []string{"creating the session again is safe", "Idempotency-Key", "OPENBASE_SESSION_START_TIMEOUT", "OPENBASE_WARM_POOL_SIZE"} {
		if !strings.Contains(msg, want) {
			t.Errorf("retryable start message lacks %q: %s", want, msg)
		}
	}
	code, msg = Problem(session.StartError{Reason: "out_of_memory", Detail: "session exceeded its memory limit"})
	if code != 503 || msg != "browser failed to start: session exceeded its memory limit" {
		t.Fatalf("start that a retry would not fix: %d %q", code, msg)
	}
}
