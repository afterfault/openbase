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
	// FunctionVolume, when set, is a private tmpfs volume mounted at
	// contract.FunctionMount and shared with the session's function container.
	FunctionVolume string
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

// Job is a one-shot, network-less container: a function build or invocation.
type Job struct {
	ID, Image string
	// Owner is the control-plane replica running the job; it labels the
	// container so a sweep can tell live work from leftovers.
	Owner string
	// Volume, when set, is mounted at contract.FunctionMount: the session's
	// shared function volume.
	Volume                 string
	Memory, NanoCPUs, PIDs int64
	// Stdin is written to the process, then closed.
	Stdin []byte
	Env   []string
}

// JobResult is how a job's process ended.
type JobResult struct {
	ExitCode  int
	OOMKilled bool
}

// Jobs runs function containers. Output lines reach onLine as they arrive;
// stderr is true for the process's standard error. When ctx ends first the
// container is killed and ctx's error returned.
type Jobs interface {
	RunJob(ctx context.Context, j Job, onLine func(line []byte, stderr bool)) (JobResult, error)
	// SweepJobs removes job containers left behind, except those keep
	// reports as live (by their job ID and owner label).
	SweepJobs(ctx context.Context, keep func(job, owner string) bool) error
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
