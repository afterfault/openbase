// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/safeaction"
)

// ErrGone means a hold's interceptor stopped: it guards nothing more.
var ErrGone = errors.New("the safe-action interceptor stopped, so held requests are no longer guarded")

// Registry keeps the daemon's holds: the MCP tools reach them over the
// daemon's socket (op safe), openbase b directly.
type Registry struct {
	mu    sync.Mutex
	holds map[string]*held
}

type held struct {
	*Hold
	conn int // the daemon connection that asked for it
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{holds: map[string]*held{}} }

// start is Start; tests replace it.
var start = Start

// Serve answers op safe (local.DaemonOptions.Safe) for daemon connection
// conn. endpoint reaches the browser of the request's profile.
func (r *Registry) Serve(ctx context.Context, conn int, endpoint string, req *local.SafeRequest) (*local.SafeReply, error) {
	switch req.Do {
	case "enable":
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		h, err := start(ctx, endpoint, req.Context, req.Session, req.Settings)
		if err != nil {
			return nil, err
		}
		h.ID, h.Owner = "hold_"+hex.EncodeToString(b), req.Owner
		r.mu.Lock()
		r.holds[h.ID] = &held{Hold: h, conn: conn}
		r.mu.Unlock()
		return &local.SafeReply{Hold: h.ID}, nil
	case "disable":
		r.mu.Lock()
		h := r.holds[req.Hold]
		if h != nil && h.conn == conn {
			delete(r.holds, req.Hold)
		}
		r.mu.Unlock()
		if h != nil && h.conn == conn {
			h.Close()
		}
		return &local.SafeReply{}, nil
	}
	h, err := r.own(conn, req.Hold)
	if err != nil {
		return nil, err
	}
	switch req.Do {
	case "list":
		return &local.SafeReply{Actions: h.List(req.Status)}, nil
	case "decide":
		if req.Decision == nil {
			return nil, errors.New("decide needs a decision")
		}
		a, err := h.Decide(req.Action, *req.Decision)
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

// own is a live hold conn asked for.
func (r *Registry) own(conn int, id string) (*held, error) {
	r.mu.Lock()
	h := r.holds[id]
	r.mu.Unlock()
	if h == nil || h.conn != conn {
		return nil, fmt.Errorf("no safe-action hold %q on this connection", id)
	}
	if !h.Alive() {
		return nil, ErrGone
	}
	return h, nil
}

// Left ends the holds of a daemon connection that closed
// (local.DaemonOptions.Left).
func (r *Registry) Left(conn int) {
	r.mu.Lock()
	var gone []*held
	for id, h := range r.holds {
		if h.conn == conn {
			gone = append(gone, h)
			delete(r.holds, id)
		}
	}
	r.mu.Unlock()
	for _, h := range gone {
		h.Close()
	}
}

// Close ends every hold.
func (r *Registry) Close() {
	r.mu.Lock()
	all := r.holds
	r.holds = map[string]*held{}
	r.mu.Unlock()
	for _, h := range all {
		h.Close()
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
	r.mu.Lock()
	all := make([]*held, 0, len(r.holds))
	for _, h := range r.holds {
		all = append(all, h)
	}
	r.mu.Unlock()
	var out []Listed
	for _, h := range all {
		for _, a := range h.List(status) {
			out = append(out, Listed{Action: a, Owner: h.Owner})
		}
	}
	slices.SortStableFunc(out, func(a, b Listed) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// Decide decides a held request of any hold, for the person at this
// machine (openbase b approve and reject). It returns the record and
// safeaction.ErrUnknown or safeaction.ErrDecided as Book.Decide does.
func (r *Registry) Decide(id string, d contract.ActionDecision) (Listed, error) {
	r.mu.Lock()
	all := make([]*held, 0, len(r.holds))
	for _, h := range r.holds {
		all = append(all, h)
	}
	r.mu.Unlock()
	for _, h := range all {
		a, err := h.Decide(id, d)
		if errors.Is(err, safeaction.ErrUnknown) {
			continue
		}
		return Listed{Action: a, Owner: h.Owner}, err
	}
	return Listed{}, safeaction.ErrUnknown
}
