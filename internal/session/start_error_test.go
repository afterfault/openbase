// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A create that failed to start says why, from the session row, instead of
// only "browser did not start".
func TestStartFailureCarriesItsReason(t *testing.T) {
	s := &Service{}
	r := store.Session{ID: "s1", Status: store.Failed, FailureReason: contract.FailureBrowserStart, FailureDetail: "Chromium failed to start"}
	_, err := s.createResult(context.Background(), r)
	if !errors.Is(err, ErrStart) || !strings.Contains(err.Error(), "Chromium failed to start") {
		t.Fatalf("start failure: %v", err)
	}
	if got := startDetail(fmt.Errorf("create: %w", errors.New("No such image: openbase/browser:gone"))); !strings.Contains(got, "No such image") {
		t.Fatalf("sandbox start detail drops the cause: %q", got)
	}
	if got := startDetail(fmt.Errorf("wait: %w", context.DeadlineExceeded)); !strings.Contains(got, "OPENBASE_SESSION_START_TIMEOUT") {
		t.Fatalf("timeout detail: %q", got)
	}
}
