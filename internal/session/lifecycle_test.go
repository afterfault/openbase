// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

func TestDockerExitClassification(t *testing.T) {
	for _, tc := range []struct {
		code   int
		oom    bool
		reason contract.FailureReason
	}{
		{69, false, contract.FailureBrowserStart}, {70, false, contract.FailureBrowserCrashed},
		{137, true, contract.FailureOOM}, {137, false, contract.FailureRuntime}, {0, false, contract.FailureRuntime},
	} {
		if got := exit(runtime.Instance{ExitCode: tc.code, OOMKilled: tc.oom}); got.reason != tc.reason {
			t.Errorf("exit %d with OOM %v: %s", tc.code, tc.oom, got.reason)
		}
	}
}
func TestLostSandboxEndsSessionLost(t *testing.T) {
	got := exit(runtime.Instance{ExitCode: 137, OOMKilled: true, Lost: "evicted: The node was low on resource: memory."})
	if got.reason != contract.FailureLost || got.detail != "evicted: The node was low on resource: memory." {
		t.Fatalf("got %+v", got)
	}
}
