// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Safe-action errors.
var (
	// ErrSafeActionsOff means the session was not created with safe-action mode.
	ErrSafeActionsOff = errors.New("safe-action mode is off for this session")
	// ErrActionDecided means the action already has its one decision.
	ErrActionDecided = errors.New("the action is already decided")
	// ErrDecisionRefused means the agent refused the decision itself (an
	// x402 approval without its payment, say); the action is unchanged.
	ErrDecisionRefused = errors.New("the agent refused the decision")
)

// Safe-action webhook events.
const (
	EventActionHeld    = "session.action.held"
	EventActionDecided = "session.action.decided"
)

// Actions returns a running session's safe-action records from its agent,
// which holds them: oldest first, only status when it is not "". wait > 0
// long-polls up to wait seconds (at most 60) for a change.
func (s *Service) Actions(ctx context.Context, r store.Session, status string, wait int) ([]contract.Action, error) {
	if r.Observe.SafeActions == nil {
		return nil, ErrSafeActionsOff
	}
	if r.Status != store.Running || r.AgentURL == "" {
		return nil, contract.ErrNotRunning
	}
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if wait > 0 {
		q.Set("wait", strconv.Itoa(min(wait, 60)))
	}
	resp, err := s.agentRequest(ctx, r, http.MethodGet, contract.AgentPathActions+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agent actions returned HTTP %d", resp.StatusCode)
	}
	var list contract.ActionList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list); err != nil {
		return nil, err
	}
	return list.Actions, nil
}

// DecideAction sends a decision to the agent holding the action. The agent
// makes exactly one decision per action; a later one gets ErrActionDecided
// with the record as decided.
func (s *Service) DecideAction(ctx context.Context, r store.Session, id string, d contract.ActionDecision) (contract.Action, error) {
	var rec contract.Action
	if r.Observe.SafeActions == nil {
		return rec, ErrSafeActionsOff
	}
	if r.Status != store.Running || r.AgentURL == "" {
		return rec, contract.ErrNotRunning
	}
	body, err := json.Marshal(d)
	if err != nil {
		return rec, err
	}
	resp, err := s.agentRequest(ctx, r, http.MethodPost, contract.AgentPathActions+"/"+url.PathEscape(id), bytes.NewReader(body))
	if err != nil {
		return rec, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusConflict:
	case http.StatusNotFound:
		return rec, contract.ErrNotFound
	case http.StatusBadRequest:
		return rec, ErrDecisionRefused
	default:
		return rec, fmt.Errorf("agent decision returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rec); err != nil {
		return rec, err
	}
	if resp.StatusCode == http.StatusConflict {
		return rec, ErrActionDecided
	}
	return rec, nil
}

// sealHolds seals (or, sealed false, unseals) the agent's safe-action book:
// every pending action is rejected with by as the decider and new holds
// are refused, so no copy of the agent can release a request later.
func (s *Service) sealHolds(ctx context.Context, r store.Session, sealed bool, by string) error {
	body, err := json.Marshal(contract.SealRequest{Sealed: sealed, By: by})
	if err != nil {
		return err
	}
	resp, err := s.agentRequest(ctx, r, http.MethodPost, contract.AgentPathSeal, bytes.NewReader(body))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent seal returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ErrHoldsPending refuses a live checkpoint (and so a live fork) while the
// source holds safe-action requests awaiting a decision: its seal would
// reject them, and the source keeps running. It is ErrCheckpointBusy.
var ErrHoldsPending = errors.New("the session holds safe-action requests awaiting a decision; decide them, then checkpoint or fork")

// sealIfIdle seals the agent's book for a live checkpoint, only when no
// action is pending (contract.SealRequest.IfIdle): the agent checks and
// seals in one step, so a hold that arrives first refuses the seal and one
// that arrives later is refused by it. An agent without the capability
// would reject what is pending, so it is not asked.
func (s *Service) sealIfIdle(ctx context.Context, r store.Session) error {
	probe, err := s.agentRequest(ctx, r, http.MethodGet, contract.AgentPathActions+"?status=pending", nil)
	if err != nil {
		return err
	}
	_ = probe.Body.Close()
	if !contract.HasCapability(probe.Header, contract.AgentCapabilitySealIfIdle) {
		return fmt.Errorf("%w: this server's session image cannot keep held requests through a live checkpoint; update the session image to the control plane's version", runtime.ErrUnsupported)
	}
	body, err := json.Marshal(contract.SealRequest{Sealed: true, By: "checkpoint", IfIdle: true})
	if err != nil {
		return err
	}
	resp, err := s.agentRequest(ctx, r, http.MethodPost, contract.AgentPathSeal, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusPreconditionFailed:
		var v struct{ Message string }
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		_ = json.Unmarshal(raw, &v)
		return fmt.Errorf("%w: %w (%s)", ErrCheckpointBusy, ErrHoldsPending, v.Message)
	}
	return fmt.Errorf("agent seal returned HTTP %d", resp.StatusCode)
}

// sealOnEnd seals a safe-action session's agent before the session is
// recorded as ended, so no timer or late decision releases a request after
// the end. An agent it cannot reach is gone or ending; the control plane
// closes what that agent left pending.
func (s *Service) sealOnEnd(ctx context.Context, id string) {
	r, err := s.db.Lookup(ctx, id)
	if err != nil || r.Observe.SafeActions == nil || r.AgentURL == "" {
		return
	}
	if err := s.sealHolds(ctx, r, true, store.SessionEndDecider); err != nil {
		s.logger.Warn("safe-action holds were not sealed before the session ended", "session_id", id, "error", err)
	}
}

// ActionStored emits the webhooks for one stored safe-action record: held
// when it first appears pending, decided when it first leaves pending.
func (s *Service) ActionStored(project, before, after string, a contract.Action) {
	data := map[string]any{"sessionId": a.SessionID, "action": a}
	hold := map[string]any{"actionId": a.ID, "status": a.Status, "method": a.Method, "host": a.Host, "summary": a.Summary, "rule": a.Rule}
	switch {
	case before == "" && after == contract.ActionPending:
		s.emit(project, EventActionHeld, data)
		if a.ExpiresAt != nil {
			hold["expiresAt"] = *a.ExpiresAt
		}
		s.publish(a.SessionID, "hold.pending", hold)
	case after != contract.ActionPending && after != before && (before == "" || before == contract.ActionPending):
		s.emit(project, EventActionDecided, data)
		if a.DecidedBy != "" {
			hold["decidedBy"] = a.DecidedBy
		}
		s.publish(a.SessionID, "hold.resolved", hold)
	}
}

// SetActivity sets where the service adds sessions' activity events.
func (s *Service) SetActivity(fn func(session, typ string, data any)) { s.activity = fn }

func (s *Service) publish(session, typ string, data any) {
	if s.activity != nil {
		s.activity(session, typ, data)
	}
}

// holdCloseGrace is how long after a session ends its agent's last
// safe-action reports may still land before the control plane closes what
// is left pending.
const holdCloseGrace = 30 * time.Second

// closeEndedHolds closes the holds sessions left pending when they ended,
// however they ended (released, failed, lost with their replica), and sends
// each one's decided webhook. The agent cannot be relied on for this: it
// may be gone with its reports still queued.
func (s *Service) closeEndedHolds(ctx context.Context) {
	closed, err := s.db.CloseEndedSafeActions(ctx, holdCloseGrace, 200)
	for _, c := range closed {
		s.ActionStored(c.Project, contract.ActionPending, c.Action.Status, c.Action)
	}
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("closing ended sessions' safe actions will retry")
	}
}
