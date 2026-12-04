// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Safe-action mode in local mode: session_create safeActions makes the local
// browser daemon hold the session's state-changing requests
// (internal/localsafe), with the same settings, records and decisions as a
// server session. The agent sees and decides them with the same tools; the
// person at the machine with openbase b pending, approve and reject.

// localSafe reads session_create's safeActions in local mode: nil when
// absent or off.
func localSafe(v any) (*contract.SafeActions, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var c contract.SafeActions
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, fmt.Errorf("safeActions: %w", err)
	}
	n, err := safeaction.Normalize(&c)
	if err != nil {
		return nil, errors.New(strings.Replace(err.Error(), "browserSettings.safeActions", "safeActions", 1))
	}
	return n, nil
}

// safeLine says what a local safe-action session holds and who decides.
func safeLine(c *contract.SafeActions) string {
	what := "holds"
	if c.Mode == contract.SafeBlock {
		what = "blocks"
	}
	who := "a person approves with openbase b approve <id> in a shell on this machine (openbase b pending lists them)"
	if c.MCPApprove {
		who = "decide_action approves too (mcpApprove), and so does openbase b approve <id> in a shell on this machine"
	}
	return fmt.Sprintf("safe-action mode %s: this machine's browser daemon %s state-changing requests (form posts, purchases, sends, deletes) for a decision; %s; with no decision in %s they are %s", c.Mode, what, who,
		(time.Duration(c.TimeoutMS) * time.Millisecond).String(), timeoutOutcome(c.OnTimeout))
}

// timeoutOutcome is what happens to a held request no one decides in time.
func timeoutOutcome(onTimeout string) string {
	if onTimeout == "approve" {
		return "APPROVED and sent"
	}
	return "rejected"
}

// errLocalApproveOff refuses approve_action in local mode without mcpApprove.
var errLocalApproveOff = errors.New("approve_action is off for this session, so the agent cannot approve its own actions: ask the person at this machine to run openbase b approve <id> (openbase b pending lists them), or create the session with safeActions.mcpApprove")

// errLocalSafeOff is a safe-action tool in a local session without it.
var errLocalSafeOff = errors.New("the local session was not created with safe-action mode (session_create safeActions={\"mode\":\"hold\"})")

// dropHold ends the daemon's hold of the session's browser context. l.mu is held.
func (l *localSide) dropHold(ctx context.Context) {
	if l.hold == "" {
		return
	}
	if l.client != nil && l.client.Alive() {
		_, _ = l.client.Safe(ctx, &local.SafeRequest{Do: "disable", Hold: l.hold})
	}
	l.hold = ""
}

// safeState is the session's settings, hold and daemon connection.
func (l *localSide) safeState() (*contract.SafeActions, string, *local.Client) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.safe, l.hold, l.client
}

// actions lists the session's held requests, only those with status when
// it is not "". A hold whose interceptor stopped guards nothing, so the
// session ends.
func (l *localSide) actions(ctx context.Context, status string) ([]contract.Action, error) {
	safe, hold, client := l.safeState()
	if safe == nil {
		return nil, errLocalSafeOff
	}
	if hold == "" || client == nil {
		return nil, nil
	}
	rep, err := client.Safe(ctx, &local.SafeRequest{Do: "list", Hold: hold, Status: status})
	if err != nil {
		if strings.Contains(err.Error(), "no longer guarded") {
			l.endLocal(ctx)
			return nil, fmt.Errorf("%w; the local session was ended so nothing runs unguarded: the next page call starts a new one", err)
		}
		return nil, err
	}
	return rep.Actions, nil
}

// decide decides one of the session's held requests. Errors are the
// server's: session.ErrActionDecided (with the record) and
// contract.ErrNotFound.
func (l *localSide) decide(ctx context.Context, id string, d contract.ActionDecision) (contract.Action, error) {
	safe, hold, client := l.safeState()
	if safe == nil {
		return contract.Action{}, errLocalSafeOff
	}
	if hold == "" || client == nil {
		return contract.Action{}, contract.ErrNotFound
	}
	rep, err := client.Safe(ctx, &local.SafeRequest{Do: "decide", Hold: hold, Action: id, Decision: &d})
	switch {
	case err != nil && strings.Contains(err.Error(), safeaction.ErrUnknown.Error()):
		return contract.Action{}, contract.ErrNotFound
	case err != nil:
		return contract.Action{}, err
	case rep.Action == nil:
		return contract.Action{}, errors.New("the local browser daemon sent no record")
	case rep.Decided:
		return *rep.Action, session.ErrActionDecided
	}
	return *rep.Action, nil
}

// localRecord is the store.Session the shared hold code sees for the local
// session.
func (l *localSide) localRecord() store.Session {
	safe, _, _ := l.safeState()
	r := store.Session{ID: localSessionID}
	r.Observe.SafeActions = safe
	return r
}
