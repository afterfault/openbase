// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/afterfault/openbase/internal/store"
)

func TestCreateOutcome(t *testing.T) {
	for err, want := range map[error]string{
		nil: "created",
		fmt.Errorf("admit: %w", store.ErrCapacity):    "capacity",
		&store.Busy{Err: store.ErrDeploymentCapacity}: "deployment_capacity",
		ErrStart:                       "start_failed",
		context.Canceled:               "canceled",
		context.DeadlineExceeded:       "canceled",
		errors.New("postgres is down"): "error",
	} {
		if got := createOutcome(err); got != want {
			t.Errorf("createOutcome(%v) = %q, want %q", err, got, want)
		}
	}
}
