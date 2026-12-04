// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localsafe"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Safe-action mode in local mode: the local browser daemon holds the
// state-changing requests of every browser context as the person's policy
// file says (internal/localsafe, docs/local-mode.md); session_create
// safeActions can only make it stricter. The records and tools are a
// server session's. The agent can list and refuse; approving opens a
// confirmation page on the machine's screen, and the person decides there.

// localSafe reads session_create's safeActions in local mode, as given
// (the daemon tightens the person's policy with it): nil when absent.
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
	if _, err := safeaction.Normalize(&c); err != nil {
		return nil, errors.New(strings.Replace(err.Error(), "browserSettings.safeActions", "safeActions", 1))
	}
	return &c, nil
}

// safeLine says what a local session holds and who decides.
func safeLine(c *contract.SafeActions) string {
	what := "holds"
	if c.Mode == contract.SafeBlock {
		what = "blocks"
	}
	who := "only a person approves, on a confirmation page on this machine's screen that openbase b approve <id> opens (openbase b pending lists them); reject_action refuses"
	if c.MCPApprove {
		who = "approve_action and openbase b approve <id> open a confirmation page on this machine's screen, where a person decides (the person's policy allows mcpApprove); reject_action refuses"
	}
	return fmt.Sprintf("safe-action mode %s (the person's policy, %s, made stricter by this session's safeActions): this machine's browser daemon %s state-changing requests (form posts, purchases, sends, deletes); %s; with no decision in %s they are %s", c.Mode, localsafe.PolicyFile, what, who,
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
var errLocalApproveOff = errors.New("approve_action is off for this session, so the agent cannot ask to approve its own actions: the person at this machine approves on the confirmation page openbase b approve <id> opens (openbase b pending lists them). Only the person's safe-action policy (~/.openbase/local/" + localsafe.PolicyFile + ") can allow mcpApprove")

// errLocalSafeOff is a safe-action tool while nothing is held.
var errLocalSafeOff = errors.New("nothing is held in this local session: the person's safe-action policy (~/.openbase/local/" + localsafe.PolicyFile + ") is off and the session was not created with safeActions={\"mode\":\"hold\"}")

// dropHold ends the daemon's hold of the session's browser context. l.mu is held.
func (l *localSide) dropHold(ctx context.Context) {
	if l.hold == "" {
		return
	}
	if l.client != nil && l.client.Alive() {
		_, _ = l.client.Safe(ctx, &local.SafeRequest{Do: "disable", Hold: l.hold})
	}
	l.hold, l.eff = "", nil
}

// safeState is the session's settings in force, hold and daemon
// connection. Before the browser starts there is no hold yet, and nothing
// is held: the settings are the session's own, or hold.
func (l *localSide) safeState() (*contract.SafeActions, string, *local.Client) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hold == "" {
		if l.safe != nil {
			return l.safe, "", l.client
		}
		return &contract.SafeActions{Mode: contract.SafeHold}, "", l.client
	}
	return l.eff, l.hold, l.client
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
	rep, err := client.Safe(ctx, &local.SafeRequest{Do: "decide", Hold: hold, Action: id, Decision: &d, TestClick: os.Getenv("OPENBASE_TEST_CLICK")})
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
