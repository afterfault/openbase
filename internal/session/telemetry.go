// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"

	"github.com/afterfault/openbase/internal/store"
)

// createOutcome classifies a create result for the openbase.sessions.created
// metric: a fixed category, never an error message.
func createOutcome(err error) string {
	switch {
	case err == nil:
		return "created"
	case errors.Is(err, store.ErrCapacity):
		return "capacity"
	case errors.Is(err, store.ErrDeploymentCapacity):
		return "deployment_capacity"
	case errors.Is(err, ErrStart):
		return "start_failed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	default:
		return "error"
	}
}
