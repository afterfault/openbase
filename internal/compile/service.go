// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Skill is what a compiled function registers in a site's memory: its
// name, a reference to fetch it by (GET /v1/x/compiled/{ref}), its
// version, input names and the manifest's hash.
type Skill struct {
	Name    string
	Ref     string
	Version int
	Params  []string
	Hash    string
}

// Registry is where compiled functions are announced per site; the
// default does nothing.
type Registry interface {
	Register(ctx context.Context, project, origin string, s Skill, session string) error
	Verify(ctx context.Context, project, origin, name string, ok bool) error
}

// NopRegistry registers nothing.
type NopRegistry struct{}

// Register does nothing.
func (NopRegistry) Register(context.Context, string, string, Skill, string) error { return nil }

// Verify does nothing.
func (NopRegistry) Verify(context.Context, string, string, string, bool) error { return nil }

// Service compiles runs and runs compiled functions.
type Service struct {
	DB     *store.Store
	Driver *browser.Driver
	// Create starts a session for a run that names none; hold asks for one
	// that holds state-changing requests. Release ends it.
	Create   func(ctx context.Context, p store.Project, hold bool) (store.Session, error)
	Release  func(ctx context.Context, project, id string)
	Registry Registry
	// Command, when set, repairs steps for runs that ask for it, in the
	// projects CommandProjects lists ("*" for all). What it repairs is kept
	// as a candidate version until promoted, unless the run held
	// state-changing requests for approval.
	Command         *CommandRepairer
	CommandProjects []string
	Log             *slog.Logger

	mu      sync.Mutex
	running map[string]chan struct{} // run id: closed when it ends
}

// Compiled is a compiled function with one of its versions.
type Compiled struct {
	store.CompiledFunction
	Manifest Manifest `json:"manifest"`
	Hash     string   `json:"hash"`
	Warnings []string `json:"warnings,omitempty"`
}

func (s *Service) registry() Registry {
	if s.Registry == nil {
		return NopRegistry{}
	}
	return s.Registry
}

// ErrBad wraps errors in a request.
var ErrBad = errors.New("bad request")

// Compile compiles a run of the project.
func (s *Service) Compile(ctx context.Context, p store.Project, runID, name string) (Compiled, error) {
	run, err := s.DB.Run(ctx, p.ID, runID)
	if err != nil {
		return Compiled{}, err
	}
	var steps []store.Step
	for after := 0; ; {
		page, err := s.DB.Steps(ctx, p.ID, runID, after, 1000)
		if err != nil {
			return Compiled{}, err
		}
		steps = append(steps, page...)
		if len(page) < 1000 || len(steps) >= 5000 {
			break
		}
		after = page[len(page)-1].Seq
	}
	m, warn, err := Compile(run, steps, name)
	if err != nil {
		return Compiled{}, fmt.Errorf("%w: %w", ErrBad, err)
	}
	raw, hash, err := Hash(m)
	if err != nil {
		return Compiled{}, fmt.Errorf("%w: %w", ErrBad, err)
	}
	f, err := s.DB.CreateCompiled(ctx, store.CompiledFunction{ProjectID: p.ID, Name: m.Name, Origin: m.Origin, SourceRun: run.ID}, raw, hash)
	if err != nil {
		return Compiled{}, err
	}
	s.register(ctx, p.ID, f, m, hash, run.SessionID)
	return Compiled{CompiledFunction: f, Manifest: m, Hash: hash, Warnings: warn}, nil
}

func (s *Service) register(ctx context.Context, project string, f store.CompiledFunction, m Manifest, hash, session string) {
	sk := Skill{Name: f.Name, Ref: f.ID, Version: m.Version, Hash: hash}
	for k := range m.Inputs.Properties {
		sk.Params = append(sk.Params, k)
	}
	slices.Sort(sk.Params)
	if err := s.registry().Register(context.WithoutCancel(ctx), project, f.Origin, sk, session); err != nil && s.Log != nil {
		s.Log.Warn("could not register a compiled function in site memory", "function", f.ID, "error", err.Error())
	}
}

// Get returns a compiled function with a version's manifest (0: latest).
func (s *Service) Get(ctx context.Context, p store.Project, idOrName string, version int) (Compiled, error) {
	f, err := s.DB.CompiledFn(ctx, p.ID, idOrName)
	if err != nil {
		return Compiled{}, err
	}
	v, err := s.DB.CompiledVersion(ctx, p.ID, f.ID, version)
	if err != nil {
		return Compiled{}, err
	}
	var m Manifest
	if err := json.Unmarshal(v.Manifest, &m); err != nil {
		return Compiled{}, err
	}
	return Compiled{CompiledFunction: f, Manifest: m, Hash: v.Hash}, nil
}

// RunOptions are how a compiled function runs.
type RunOptions struct {
	Params  map[string]any `json:"params"`
	Version int            `json:"version,omitempty"`
	// SessionID runs it in an open session of the project; empty starts
	// one and releases it after.
	SessionID string `json:"sessionId,omitempty"`
	// Repair is who repairs a step that stops working: caller (the run
	// pauses until POST .../repair answers), command (the server's repair
	// command) or none.
	Repair string `json:"repair,omitempty"`
	// Hold starts the session in safe-action hold mode, so mutating steps
	// may be repaired. With SessionID, the session must be in that mode.
	Hold bool `json:"hold,omitempty"`
	// WaitMs is how long the call waits for the run to end or pause
	// (default 60000, at most 300000).
	WaitMs int `json:"waitMs,omitempty"`
}

// Run starts a run of a compiled function and waits for it to end or
// pause, or for the wait to pass.
func (s *Service) Run(ctx context.Context, p store.Project, idOrName string, o RunOptions) (store.CompiledRun, error) {
	switch o.Repair {
	case "", "caller", "none":
	case "command":
		if s.Command == nil {
			return store.CompiledRun{}, fmt.Errorf("%w: repair command: this server has no repair command (OPENBASE_COMPILE_REPAIR_COMMAND)", ErrBad)
		}
		if !slices.Contains(s.CommandProjects, "*") && !slices.Contains(s.CommandProjects, p.ID) {
			return store.CompiledRun{}, fmt.Errorf("%w: repair command: this server's repair command is not enabled for this project (OPENBASE_COMPILE_REPAIR_PROJECTS)", ErrBad)
		}
	default:
		return store.CompiledRun{}, fmt.Errorf("%w: repair must be caller, command or none", ErrBad)
	}
	c, err := s.Get(ctx, p, idOrName, o.Version)
	if err != nil {
		return store.CompiledRun{}, err
	}
	vals, err := Inputs(c.Manifest.Inputs, o.Params)
	if err != nil {
		return store.CompiledRun{}, fmt.Errorf("%w: %w", ErrBad, err)
	}
	_ = vals
	var sess store.Session
	created := false
	if o.SessionID != "" {
		if sess, err = s.DB.Get(ctx, p.ID, o.SessionID); err != nil {
			return store.CompiledRun{}, err
		}
		if o.Hold && !holds(sess) {
			return store.CompiledRun{}, fmt.Errorf("%w: hold: session %s does not hold state-changing requests for approval; create it with safeActions mode hold, or leave out sessionId", ErrBad, sess.ID)
		}
		// A run drives the session's active tab, which any client can
		// change: while tabs are owned it could land in another owner's.
		owners, err := s.DB.TabOwners(ctx, sess.ID)
		if err != nil {
			return store.CompiledRun{}, err
		}
		if len(owners) > 0 {
			return store.CompiledRun{}, fmt.Errorf("%w: tab_owned: session %s has owned tabs (see tab ownership), and a compiled run drives whichever tab is active; leave out sessionId to run it in a new session, or release the tabs", ErrBad, sess.ID)
		}
	} else {
		if sess, err = s.Create(ctx, p, o.Hold); err != nil {
			return store.CompiledRun{}, err
		}
		created = true
	}
	release := func() {
		if created {
			s.Release(context.WithoutCancel(ctx), p.ID, sess.ID)
		}
	}
	b, err := s.Driver.Get(ctx, sess.ID)
	if err != nil {
		release()
		return store.CompiledRun{}, err
	}
	run, err := s.DB.StartCompiledRun(ctx, p.ID, c.ID, c.Manifest.Version, sess.ID)
	if err != nil {
		release()
		return store.CompiledRun{}, err
	}
	hold := holds(sess)
	r := &Runner{Page: BrowserPage{B: b}, Hold: hold}
	switch o.Repair {
	case "", "caller":
		r.Repair = CallerRepairer{DB: s.DB, Project: p.ID, Run: run.ID}
	case "command":
		r.Repair = *s.Command
	}
	done := make(chan struct{})
	s.mu.Lock()
	if s.running == nil {
		s.running = map[string]chan struct{}{}
	}
	s.running[run.ID] = done
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.running, run.ID)
			s.mu.Unlock()
			close(done)
		}()
		var once sync.Once
		end := func() { once.Do(release) }
		defer end()
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
		defer cancel()
		go s.heartbeat(rctx, p.ID, run.ID)
		out := r.Run(rctx, c.Manifest, o.Params)
		// The session ends before the outcome is recorded: a caller sees
		// the run end from that record and may start the next run at
		// once, and the project's concurrency limit counts this session
		// until it is released.
		end()
		s.finish(rctx, p, c, run, sess.ID, o.Repair == "command" && !hold, out)
	}()
	wait := time.Duration(o.WaitMs) * time.Millisecond
	if wait <= 0 {
		wait = time.Minute
	}
	return s.Wait(ctx, p, run.ID, min(wait, 5*time.Minute))
}

// maxOutput bounds a run's stored output.
const maxOutput = 1 << 20

func holds(sess store.Session) bool {
	return sess.Observe.SafeActions != nil && sess.Observe.SafeActions.Mode == contract.SafeHold
}

// A run's server touches it every heartbeat while it runs or waits for a
// repair; one left untouched for staleAfter lost its server and is failed.
const (
	heartbeat  = 30 * time.Second
	staleAfter = 2 * time.Minute
)

func (s *Service) heartbeat(ctx context.Context, project, id string) {
	t := time.NewTicker(heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.DB.TouchCompiledRun(ctx, project, id); err != nil && ctx.Err() == nil && s.Log != nil {
				s.Log.Warn("could not record that a compiled function run is alive", "run", id, "error", err.Error())
			}
		}
	}
}

// Sweep fails runs whose server stopped (a restart, a crash), at start and
// then every heartbeat, until ctx ends. Runs other servers still run are
// left alone: they keep touching theirs.
func (s *Service) Sweep(ctx context.Context) {
	t := time.NewTicker(heartbeat)
	defer t.Stop()
	for {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.DB.FailStaleCompiledRuns(sctx, staleAfter)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil && s.Log != nil:
			s.Log.Warn("could not sweep compiled function runs; will retry", "error", err.Error())
		case n > 0 && s.Log != nil:
			s.Log.Info("failed compiled function runs whose server stopped", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Promote makes a candidate version (a repair kept for review) the latest.
func (s *Service) Promote(ctx context.Context, p store.Project, idOrName string, version int) (Compiled, error) {
	f, err := s.DB.CompiledFn(ctx, p.ID, idOrName)
	if err != nil {
		return Compiled{}, err
	}
	if err := s.DB.PromoteCompiledCandidate(ctx, p.ID, f.ID, version); err != nil {
		return Compiled{}, err
	}
	c, err := s.Get(ctx, p, f.ID, version)
	if err != nil {
		return Compiled{}, err
	}
	s.register(ctx, p.ID, c.CompiledFunction, c.Manifest, c.Hash, "")
	return c, nil
}

// finish records how a run ended. A repair is promoted, or kept as a
// candidate version when review is true (the server's repair command made
// it, outside a session that holds state-changing requests).
func (s *Service) finish(ctx context.Context, p store.Project, c Compiled, run store.CompiledRun, session string, review bool, out Outcome) {
	steps, _ := json.Marshal(out.Steps)
	status, errText, promoted, candidate := store.CompiledSucceeded, "", 0, 0
	var output json.RawMessage
	if out.Err != nil {
		status, errText = store.CompiledFailed, out.Err.Error()
	} else {
		output, _ = json.Marshal(out.Output)
		if len(output) > maxOutput {
			output, _ = json.Marshal(map[string]any{"truncated": true, "bytes": len(output)})
		}
		if out.Repaired != nil {
			var hash string
			build := func(v int) (json.RawMessage, string, error) {
				out.Repaired.Version = v
				raw, h, err := Hash(*out.Repaired)
				hash = h
				return raw, h, err
			}
			reason := clipReason(strings.Join(out.Repairs, "; "))
			var v int
			var err error
			if review {
				v, err = s.DB.AddCompiledCandidate(ctx, p.ID, c.ID, c.Manifest.Version, build, reason)
			} else {
				v, err = s.DB.PromoteCompiled(ctx, p.ID, c.ID, c.Manifest.Version, build, reason)
			}
			switch {
			case err == nil && review:
				candidate = v
			case err == nil:
				promoted = v
				s.register(ctx, p.ID, c.CompiledFunction, *out.Repaired, hash, session)
			case errors.Is(err, store.ErrCompiledMoved):
				errText = "repaired, but not promoted: the function has a newer version"
			default:
				errText = "repaired, but not promoted: " + err.Error()
			}
		}
	}
	if err := s.DB.FinishCompiledRun(ctx, p.ID, run.ID, status, output, errText, promoted, candidate, steps); err != nil && s.Log != nil {
		s.Log.Warn("could not record a compiled function run", "run", run.ID, "error", err.Error())
	}
	if err := s.registry().Verify(ctx, p.ID, c.Origin, c.Name, out.Err == nil); err != nil && s.Log != nil {
		s.Log.Warn("could not record a compiled function run in site memory", "function", c.ID, "error", err.Error())
	}
}

func clipReason(s string) string {
	if len(s) > 2000 {
		return s[:2000]
	}
	return s
}

// Wait waits up to d for a run to end or pause and returns it. A run this
// server runs is returned as ended only once its goroutine is done, which
// has released its session: Run releases it before recording the outcome,
// but a status made final from outside the run (the sweep of runs whose
// server looked stopped) must not answer while the session is still held.
func (s *Service) Wait(ctx context.Context, p store.Project, id string, d time.Duration) (store.CompiledRun, error) {
	deadline := time.Now().Add(d)
	s.mu.Lock()
	done := s.running[id]
	s.mu.Unlock()
	for {
		r, err := s.DB.CompiledRun(ctx, p.ID, id)
		if err != nil || r.Status == store.CompiledPaused || time.Now().After(deadline) {
			return r, err
		}
		if r.Status != store.CompiledRunning && done == nil {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return r, nil
		case <-done:
			done = nil
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Answer sends a repair for the step a paused run waits on and waits up
// to d for the run to end or pause again.
func (s *Service) Answer(ctx context.Context, p store.Project, id string, f Fix, d time.Duration) (store.CompiledRun, error) {
	if f.Selector == "" && len(f.Map) == 0 && !f.Abort {
		return store.CompiledRun{}, fmt.Errorf("%w: send selector, map or abort", ErrBad)
	}
	if f.Selector != "" {
		if err := ValidSelector(f.Selector); err != nil {
			return store.CompiledRun{}, fmt.Errorf("%w: selector: %w", ErrBad, err)
		}
	}
	r, err := s.DB.CompiledRun(ctx, p.ID, id)
	if err != nil {
		return r, err
	}
	raw, _ := json.Marshal(f)
	if err := s.DB.AnswerCompiledRun(ctx, p.ID, id, r.Step, raw); err != nil {
		return r, err
	}
	// The run takes the answer within a poll; then wait for what it does.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if r, err = s.DB.CompiledRun(ctx, p.ID, id); err != nil {
			return r, err
		}
		if r.Status != store.CompiledPaused || r.Answer == nil {
			break
		}
		select {
		case <-ctx.Done():
			return r, nil
		case <-time.After(100 * time.Millisecond):
		}
	}
	return s.Wait(ctx, p, id, d)
}
