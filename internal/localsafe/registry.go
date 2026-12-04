// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/onscreen"
	"github.com/afterfault/openbase/internal/safeaction"
)

// ErrGone means a hold's interceptor stopped: its browser was closed, so
// nothing it held was sent, and it guards nothing more.
var ErrGone = errors.New("the safe-action interceptor stopped, so held requests are no longer guarded")

// ErrNoAnswer means the confirmation page ended without the person's
// answer: nothing was decided, and the request stays held until its
// timeout.
var ErrNoAnswer = errors.New("no answer on the confirmation page: nothing was decided")

// DecidedByPerson names the person who decided on the confirmation page in
// a record.
const DecidedByPerson = "person (on-screen confirmation)"

// decidedByAgent names an MCP client's reject in a record.
const decidedByAgent = "mcp"

// Registry keeps the daemon's guards, one per running browser, and with
// them every hold: the MCP tools reach them over the daemon's socket (op
// safe), openbase b directly.
type Registry struct {
	dir string
	// Confirm shows the person a held request on the screen of profile and
	// returns their answer; tests replace it.
	Confirm func(ctx context.Context, profile string, req onscreen.ConfirmRequest) (onscreen.ConfirmAnswer, error)

	mu     sync.Mutex
	guards map[string]*Guard // by profile
}

// NewRegistry returns the registry of the daemon whose directory is dir:
// the person's policy is read from there (LoadPolicy).
func NewRegistry(dir string) *Registry {
	r := &Registry{dir: dir, guards: map[string]*Guard{}}
	r.Confirm = r.confirmOnScreen
	return r
}

// Guard starts the interceptor of a browser the daemon started
// (local.DaemonOptions.Guard). The browser does not run without it: a
// policy file that does not read is an error.
func (r *Registry) Guard(ctx context.Context, profile string, conn net.Conn, kill func()) (func(), error) {
	floor, err := LoadPolicy(r.dir)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	g, err := startGuard(ctx, profile, conn, floor, kill)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	old := r.guards[profile]
	r.guards[profile] = g
	r.mu.Unlock()
	if old != nil {
		old.stop("the browser closed")
	}
	return func() { g.stop("the browser closed") }, nil
}

// Serve answers op safe (local.DaemonOptions.Safe) for daemon connection
// conn about profile's browser.
func (r *Registry) Serve(ctx context.Context, conn int, profile string, req *local.SafeRequest) (*local.SafeReply, error) {
	switch req.Do {
	case "enable":
		if req.Context == "" {
			return nil, errors.New("safe-action mode needs the session's browser context")
		}
		r.mu.Lock()
		g := r.guards[profile]
		r.mu.Unlock()
		if g == nil || !g.Alive() {
			return nil, fmt.Errorf("profile %s's browser is not running with its safe-action interceptor: start the session again", profile)
		}
		// The person's latest policy, for every context of the browser.
		floor, err := LoadPolicy(r.dir)
		if err != nil {
			return nil, err
		}
		if err := g.setFloor(floor); err != nil {
			return nil, err
		}
		s, notes, err := g.claim(ctx, conn, req.Context, req.Session, req.Owner, req.Settings)
		if err != nil {
			return nil, err
		}
		return &local.SafeReply{Hold: s.ID, Settings: s.settings(), Notes: notes}, nil
	case "disable":
		if s := r.scope(req.Hold); s != nil && s.claimedBy(conn) {
			s.g.unclaim(ctx, s)
		}
		return &local.SafeReply{}, nil
	}
	s, err := r.own(conn, req.Hold)
	if err != nil {
		return nil, err
	}
	switch req.Do {
	case "list":
		return &local.SafeReply{Actions: s.book.List(req.Status)}, nil
	case "decide":
		if req.Decision == nil {
			return nil, errors.New("decide needs a decision")
		}
		var a contract.Action
		switch req.Decision.Decision {
		case "reject":
			// Refusing only tightens: the agent may.
			a, err = s.book.Decide(req.Action, contract.ActionDecision{Decision: "reject", By: decidedByAgent, Reason: req.Decision.Reason})
		case "approve":
			if set := s.settings(); set == nil || !set.MCPApprove {
				return nil, errors.New("approve_action is off: the person's safe-action policy (" + PolicyFile + ") does not let an MCP client ask")
			}
			a, err = r.confirm(ctx, s, req.Action, "The agent (approve_action)", req.TestClick, req.Decision.Reason)
		default:
			return nil, errors.New("decision must be approve or reject")
		}
		switch {
		case errors.Is(err, safeaction.ErrDecided):
			return &local.SafeReply{Action: &a, Decided: true}, nil
		case err != nil:
			return nil, err
		}
		return &local.SafeReply{Action: &a}, nil
	}
	return nil, fmt.Errorf("unknown safe request %q", req.Do)
}

// claimedBy reports whether daemon connection conn claimed s.
func (s *Scope) claimedBy(conn int) bool {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	return s.conn == conn
}

// scopes lists every scope of every guard.
func (r *Registry) scopes() []*Scope {
	r.mu.Lock()
	guards := make([]*Guard, 0, len(r.guards))
	for _, g := range r.guards {
		guards = append(guards, g)
	}
	r.mu.Unlock()
	var out []*Scope
	for _, g := range guards {
		g.mu.Lock()
		for _, s := range g.scopes {
			out = append(out, s)
		}
		g.mu.Unlock()
	}
	return out
}

// scope finds a scope by id.
func (r *Registry) scope(id string) *Scope {
	for _, s := range r.scopes() {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// own is a live hold conn claimed.
func (r *Registry) own(conn int, id string) (*Scope, error) {
	s := r.scope(id)
	if s == nil || !s.claimedBy(conn) {
		return nil, fmt.Errorf("no safe-action hold %q on this connection", id)
	}
	if !s.g.Alive() {
		return nil, ErrGone
	}
	return s, nil
}

// Left gives back the holds a daemon connection that closed claimed
// (local.DaemonOptions.Left).
func (r *Registry) Left(conn int) {
	for _, s := range r.scopes() {
		if s.claimedBy(conn) {
			s.g.unclaim(context.Background(), s)
		}
	}
}

// Close stops every guard.
func (r *Registry) Close() {
	r.mu.Lock()
	all := r.guards
	r.guards = map[string]*Guard{}
	r.mu.Unlock()
	for _, g := range all {
		g.stop("the local browser daemon stopped")
	}
}

// Listed is one record with the hold it is in.
type Listed struct {
	contract.Action
	Owner string `json:"owner"`
}

// List returns the records of every hold, oldest first; only those with
// status when it is not "".
func (r *Registry) List(status string) []Listed {
	var out []Listed
	for _, s := range r.scopes() {
		s.g.mu.Lock()
		owner := s.owner
		s.g.mu.Unlock()
		for _, a := range s.book.List(status) {
			out = append(out, Listed{Action: a, Owner: owner})
		}
	}
	slices.SortStableFunc(out, func(a, b Listed) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// Decide asks the person on the screen to decide a held request of any
// hold (openbase b approve and reject: whoever runs them, the person
// decides). asked names the command; testClick is OPENBASE_TEST_CLICK. It
// returns the record and safeaction.ErrUnknown, safeaction.ErrDecided or
// ErrNoAnswer.
func (r *Registry) Decide(ctx context.Context, id, asked, testClick, reason string) (Listed, error) {
	for _, s := range r.scopes() {
		if _, ok := s.book.Get(id); !ok {
			continue
		}
		s.g.mu.Lock()
		owner := s.owner
		s.g.mu.Unlock()
		a, err := r.confirm(ctx, s, id, asked, testClick, reason)
		return Listed{Action: a, Owner: owner}, err
	}
	return Listed{}, safeaction.ErrUnknown
}

// confirm shows the person held request id of s on the screen and makes
// the decision they click. Closing the page, its timeout (the request's)
// and a decision made meanwhile decide nothing more.
func (r *Registry) confirm(ctx context.Context, s *Scope, id, asked, testClick, reason string) (contract.Action, error) {
	a, ok := s.book.Get(id)
	if !ok {
		return contract.Action{}, safeaction.ErrUnknown
	}
	if a.Status != contract.ActionPending {
		return a, safeaction.ErrDecided
	}
	if !s.g.Alive() {
		return a, ErrGone
	}
	timeout := safeaction.DefaultTimeout
	if a.ExpiresAt != nil {
		timeout = time.Until(*a.ExpiresAt)
	}
	done, quit := make(chan struct{}), make(chan struct{})
	defer close(quit)
	go func() {
		for {
			changed := s.book.Changed()
			if x, ok := s.book.Get(id); !ok || x.Status != contract.ActionPending {
				close(done)
				return
			}
			select {
			case <-changed:
			case <-quit:
				return
			}
		}
	}()
	ans, err := r.Confirm(ctx, s.g.Profile, onscreen.ConfirmRequest{Action: a, Asked: asked, Timeout: timeout, Done: done, TestClick: testClick})
	if err != nil {
		return a, fmt.Errorf("the confirmation page: %w; nothing was decided", err)
	}
	if ans.Decision == "approve" || ans.Decision == "reject" {
		return s.book.Decide(id, contract.ActionDecision{Decision: ans.Decision, By: DecidedByPerson, Reason: reason})
	}
	x, _ := s.book.Get(id)
	if ans.How == "decided" || x.Status != contract.ActionPending {
		return x, safeaction.ErrDecided
	}
	what := "no one answered it in time"
	if ans.How == "closed" {
		what = "it was closed without an answer"
	}
	return x, fmt.Errorf("%w (%s); the request stays held until it times out", ErrNoAnswer, what)
}

// confirmOnScreen opens the confirmation page in the on-screen browser of
// profile, through the daemon's own socket, as cookie import's consent
// page does: alone on the screen, and out of reach of every other client.
func (r *Registry) confirmOnScreen(ctx context.Context, profile string, req onscreen.ConfirmRequest) (onscreen.ConfirmAnswer, error) {
	found, err := local.Find()
	if err != nil {
		return onscreen.ConfirmAnswer{}, fmt.Errorf("no browser to show it in: %w", err)
	}
	c, err := local.Dial(ctx, local.ClientOptions{Dir: r.dir, NoSpawn: true})
	if err != nil {
		return onscreen.ConfirmAnswer{}, err
	}
	defer c.Close()
	w, err := onscreen.OpenConsent(ctx, c, profile, found.Path, nil)
	if err != nil {
		return onscreen.ConfirmAnswer{}, err
	}
	defer w.Close(ctx)
	return w.Confirm(ctx, req)
}
