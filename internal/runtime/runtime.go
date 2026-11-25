// Package runtime defines a single-node session sandbox and its lifecycle.
package runtime

import (
	"context"

	"github.com/afterfault/openbase/internal/contract"
)

// Launch describes the trusted environment of one new browser.
type Launch struct {
	SessionID, Token, ControlURL string
	Config                       contract.SessionConfig
}

// Instance is an observed sandbox. ID is the immutable Docker container ID.
type Instance struct {
	ID, SessionID, AgentURL string
	Running, OOMKilled      bool
	ExitCode                int
	// Lost, when set, says why the sandbox is gone without having exited by
	// itself (evicted, or its node failed); the session ends session_lost
	// with this detail.
	Lost string
}

// Event asks the lifecycle owner to inspect a session. An OOM can kill a
// renderer instead of PID 1, so the OOM event itself must also be observed.
type Event struct {
	SessionID string
	OOM       bool
}

// Maintainer is a Runtime with periodic upkeep, run by the lifecycle's
// maintenance sweep: repairing isolation the runtime owns and reporting
// sessions whose sandbox should be inspected now through notify.
type Maintainer interface {
	Maintain(ctx context.Context, notify func(Event)) error
}

// Runtime manages only session containers on this installation's network.
type Runtime interface {
	Ping(context.Context) error
	Start(context.Context, Launch) (Instance, error)
	Inspect(context.Context, string) (Instance, error)
	List(context.Context) ([]Instance, error)
	Remove(context.Context, string) error
	Watch(context.Context, func(Event)) error
}
