// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package runtime defines a single-node session sandbox and its lifecycle.
package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/seccomplog"
)

// Launch describes the trusted environment of one new browser.
type Launch struct {
	SessionID, Token, ControlURL string
	Config                       contract.SessionConfig
	// RuntimeClass overrides the installation's Kubernetes runtime class for
	// this sandbox (a warm pool's class, so a cold fallback keeps the same
	// isolation). Other runtimes ignore it.
	RuntimeClass string
	// FunctionVolume, when set, is a private tmpfs volume mounted at
	// contract.FunctionMount and shared with the session's function container.
	FunctionVolume string
	// KeepAlive is the session's keepAlive setting: it may sit with no
	// client, and so no traffic, until its timeout. Runtimes that end idle
	// sandboxes (Modal) must not end this one for being idle.
	KeepAlive bool
}

// WarmLaunch describes one pooled sandbox started before any session.
type WarmLaunch struct {
	ID, Pool, Token, ControlURL string
	Config                      contract.SessionConfig
	RuntimeClass                string
}

// WarmIdentity is the placeholder session identity of a pooled agent until
// a session claims it.
func WarmIdentity(id string) string { return "warm-" + id }

// Pooler is a Runtime that can pre-start sandboxes and hand one to a session.
type Pooler interface {
	StartWarm(context.Context, WarmLaunch) (Instance, error)
	// Claim relabels a ready pooled sandbox as the session's; afterwards List
	// and Inspect report it with SessionID set and Pool empty.
	Claim(ctx context.Context, id, sessionID string) (Instance, error)
}

// Pauser is a Runtime that can freeze a running sandbox and thaw it again,
// for idleTimeoutSec. A frozen sandbox keeps its memory and its network
// address but runs no process; Resume continues it where it stopped. Both
// succeed when the sandbox is already in the wanted state.
type Pauser interface {
	Pause(ctx context.Context, id string) error
	Resume(ctx context.Context, id string) error
}

// Instance is an observed sandbox. ID is the immutable Docker container ID.
type Instance struct {
	ID, SessionID, AgentURL string
	// Pool and WarmID are set for an unclaimed pooled sandbox, which has no
	// SessionID.
	Pool, WarmID       string
	Running, OOMKilled bool
	// Paused: Running, but frozen by Pauser.Pause.
	Paused   bool
	ExitCode int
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

// Host is a session host's CPUs and memory in bytes.
type Host struct {
	CPUs   int
	Memory int64
	// Daemon is the address the runtime reaches the host's daemon at, such
	// as unix:///var/run/docker.sock; "" when it does not say.
	Daemon string
}

// HostReporter is a Runtime that runs its sessions on one host it can
// describe; admission derives its default caps from that host.
type HostReporter interface {
	Host(context.Context) (Host, error)
}

// Networks is how many sandboxes can each get a network of their own.
type Networks struct {
	// Free is how many more networks the host can create for sandboxes,
	// counting the ones this installation's sandboxes hold now; negative
	// when sandboxes do not get a network each.
	Free int
	// Assumed: the host did not report its address pools, so Free is
	// worked out from the runtime's documented defaults.
	Assumed bool
}

// NetworkReporter is a Runtime whose sandboxes each take a network from a
// limited supply; admission bounds its default caps by it.
type NetworkReporter interface {
	SessionNetworks(context.Context) (Networks, error)
}

// ErrUnsupported marks a session setting the runtime cannot enforce or
// provide. Such a session is refused instead of started with less isolation
// than it asked for.
var ErrUnsupported = errors.New("unsupported by the session runtime")

// Denial is a system call a session's sandbox refused (OPENBASE_SANDBOX_DEBUG).
type Denial struct {
	SessionID string
	At        time.Time
	seccomplog.Denial
}

// DenialLogger is a Runtime that can report what its sandboxes' seccomp
// filters refuse. Denials runs until ctx ends; it returns an error wrapping
// ErrUnsupported when the runtime's isolation keeps the denials out of reach.
type DenialLogger interface {
	Denials(ctx context.Context, notify func(Denial)) error
}

// Checkpointer is a Runtime that can snapshot a running sandbox's memory and
// start copies of it (the experimental checkpoint and fork API).
type Checkpointer interface {
	// Checkpoint snapshots the sandbox's memory and returns the snapshot ID.
	// The sandbox ends as part of it, unless the runtime is a
	// LiveCheckpointer whose LiveCheckpoints is true.
	Checkpoint(ctx context.Context, id string) (string, error)
	// Restore starts a sandbox from a memory snapshot, labelled as session's.
	Restore(ctx context.Context, snapshot, session string) (Instance, error)
	// Policy digests the settings a restored sandbox keeps from its snapshot
	// (image, network allowlists, lifetimes); a fork is refused once it
	// differs from the checkpoint's.
	Policy() string
}

// LiveCheckpointer is a Checkpointer that keeps its snapshots itself and
// whose Checkpoint leaves the sandbox running: it is paused only while its
// snapshot is written, then resumed with its session and clients.
type LiveCheckpointer interface {
	Checkpointer
	// LiveCheckpoints reports whether Checkpoint keeps the sandbox running
	// and checkpoints are offered.
	LiveCheckpoints() bool
	// SnapshotTTL is how long a snapshot can be restored.
	SnapshotTTL() time.Duration
	// DeleteSnapshot frees a snapshot; sandboxes already restored from it
	// keep running. An unknown snapshot is already gone.
	DeleteSnapshot(ctx context.Context, snapshot string) error
}
