// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// actionLimit is the most safe-action records stored per session.
const actionLimit = 1000

var actionID = regexp.MustCompile(`^act_[0-9a-f]{12}$`)

// actionRoutes serves safe-action mode (docs/safe-actions.md): the public
// API, the live view's panel and the agent's reports.
func (a *API) actionRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/sessions/{id}/actions":                       a.listActions,
		"GET /v1/x/sessions/{id}/actions/{actionId}":            a.getAction,
		"GET /v1/x/sessions/{id}/actions/{actionId}/screenshot": a.actionScreenshot,
		"POST /v1/x/sessions/{id}/actions/{actionId}/approve":   a.decideAction("approve"),
		"POST /v1/x/sessions/{id}/actions/{actionId}/reject":    a.decideAction("reject"),
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("GET /live/{id}/actions", a.liveActions)
	m.HandleFunc("GET /live/{id}/actions/{actionId}/screenshot", a.liveActionScreenshot)
	m.HandleFunc("POST /live/{id}/actions/{actionId}/approve", a.liveDecide("approve"))
	m.HandleFunc("POST /live/{id}/actions/{actionId}/reject", a.liveDecide("reject"))
}

func actionProblem(err error) error {
	switch {
	case errors.Is(err, session.ErrSafeActionsOff):
		return problem{http.StatusNotFound, err.Error()}
	case errors.Is(err, store.ErrActionLimit):
		return problem{http.StatusRequestEntityTooLarge, err.Error()}
	case errors.Is(err, store.ErrActionChanged):
		return problem{http.StatusConflict, err.Error()}
	case errors.Is(err, session.ErrDecisionRefused):
		return problem{http.StatusBadRequest, err.Error()}
	}
	return err
}

// actions lists a session's records: from its agent while it runs (the
// agent holds them and can long-poll), else from what the agent reported.
func (a *API) actions(r *http.Request, record store.Session) ([]contract.Action, error) {
	if record.Observe.SafeActions == nil {
		return nil, actionProblem(session.ErrSafeActionsOff)
	}
	q := r.URL.Query()
	status := q.Get("status")
	switch status {
	case "", contract.ActionPending, contract.ActionApproved, contract.ActionRejected, contract.ActionBlocked, contract.ActionGone:
	default:
		return nil, bad("status must be pending, approved, rejected, blocked or gone")
	}
	wait := 0
	if q.Has("wait") {
		n, err := strconv.Atoi(q.Get("wait"))
		if err != nil || n < 0 || n > 60 {
			return nil, bad("wait must be between 0 and 60 seconds")
		}
		wait = n
	}
	var list []contract.Action
	var err error
	if record.Status == store.Running {
		list, err = a.service.Actions(r.Context(), record, status, wait)
	}
	if record.Status != store.Running || err != nil {
		if list, err = a.db.SafeActions(r.Context(), record.ID, status); err != nil {
			return nil, err
		}
	}
	for i := range list {
		list[i] = withShown(list[i])
	}
	return list, nil
}

func (a *API) listActions(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := a.actions(r, record)
	if err != nil {
		return err
	}
	write(w, 200, contract.ActionList{Actions: list})
	return nil
}

func (a *API) getAction(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if record.Observe.SafeActions == nil {
		return actionProblem(session.ErrSafeActionsOff)
	}
	id := r.PathValue("actionId")
	if record.Status == store.Running {
		if list, err := a.service.Actions(r.Context(), record, "", 0); err == nil {
			for _, x := range list {
				if x.ID == id {
					write(w, 200, withShown(x))
					return nil
				}
			}
		}
	}
	x, err := a.db.SafeAction(r.Context(), record.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, withShown(x))
	return nil
}

func (a *API) actionScreenshot(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.screenshot(w, r, record)
}

func (a *API) screenshot(w http.ResponseWriter, r *http.Request, record store.Session) error {
	if record.Observe.SafeActions == nil {
		return actionProblem(session.ErrSafeActionsOff)
	}
	b, err := a.db.SafeActionScreenshot(r.Context(), record.ID, r.PathValue("actionId"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
	return nil
}

func (a *API) decideAction(decision string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, p store.Project) error {
		record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return err
		}
		return a.decide(w, r, record, decision, "api")
	}
}

// decide sends one decision and answers with the record: 200 when this
// call made the decision, 409 when it was already made.
func (a *API) decide(w http.ResponseWriter, r *http.Request, record store.Session, decision, by string) error {
	var v struct {
		Reason      string `json:"reason"`
		ShownDigest string `json:"shownDigest"`
	}
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	if len(v.Reason) > 500 {
		return bad("reason accepts at most 500 bytes")
	}
	if len(v.ShownDigest) > 128 {
		return bad("shownDigest accepts at most 128 bytes")
	}
	id := r.PathValue("actionId")
	if decision == "approve" && actionID.MatchString(id) {
		// An x402 payment needs a payment only a mandate's payer makes.
		if x, err := a.heldAction(r.Context(), record, id); err == nil && x.Transaction != nil && x.Transaction.Kind == receipt.KindX402 {
			return problem{http.StatusConflict, "an x402 payment is approved only by a mandate (docs/mandates.md); reject it or let it time out"}
		}
	}
	// A person's approval is recorded for the receipt before it reaches
	// the agent, which may report the response at once.
	confirmed := false
	if decision == "approve" && actionID.MatchString(id) && v.ShownDigest != "" {
		ok, err := a.confirmReceipt(r.Context(), record, id, by, v.ShownDigest)
		if err != nil {
			return err
		}
		confirmed = ok
	}
	rec, err := a.service.DecideAction(r.Context(), record, id, contract.ActionDecision{Decision: decision, Reason: v.Reason, By: by})
	// Only a definite refusal takes the approval back: when the call failed
	// the agent may have sent the request, so the approval stays recorded
	// and no choice can be sealed after it.
	if confirmed && (errors.Is(err, session.ErrActionDecided) || errors.Is(err, contract.ErrNotFound) || (err == nil && rec.DecidedBy != by)) {
		_ = a.db.Unconfirm(r.Context(), record.ID, id)
	}
	if errors.Is(err, session.ErrActionDecided) {
		// The usual error envelope; GET .../actions/{actionId} reads the record.
		return problem{http.StatusConflict, "the action was already " + rec.Status + " by " + rec.DecidedBy}
	}
	if err != nil {
		return actionProblem(err)
	}
	// Stored now so a read right after the decision sees it; the agent's
	// own report of it changes nothing.
	if before, after, err := a.db.PutSafeAction(r.Context(), record.ID, rec, nil, actionLimit); err == nil {
		a.service.ActionStored(record.ProjectID, before, after, rec)
	}
	write(w, 200, rec)
	return nil
}

// liveActions serves the live view's panel: the session's records, or 404
// when safe-action mode is off, so the page shows no panel.
func (a *API) liveActions(w http.ResponseWriter, r *http.Request) {
	record, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	list, err := a.actions(r, record)
	if err != nil {
		fail(w, err)
		return
	}
	needsKey, err := a.approvalNeedsKey(r.Context(), record, access)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, 200, map[string]any{"actions": list, "canDecide": access.input, "canApprove": access.input && !agentApproveOff(record, access), "approveNeedsKey": access.input && needsKey})
}

// approvalNeedsKey reports whether an approval with this credential must
// come with a project API key. The agent has the links its own tools made
// (handoff, account_connect), and the signing key where session_create gives
// it the connect URL (the project's evaluate setting), so in a session whose
// agent may not approve its own held actions neither shows that a person
// decided. Rejecting needs no key.
func (a *API) approvalNeedsKey(ctx context.Context, record store.Session, access liveAccess) (bool, error) {
	if record.Observe.SafeActions == nil || record.Observe.SafeActions.MCPApprove {
		return false, nil
	}
	if access.key {
		return a.db.MCPEvaluate(ctx, record.ProjectID)
	}
	return access.hand != nil && access.hand.ByAgent, nil
}

// checkApprovalKey refuses an approval that needs a project API key and has
// none, or one of another project.
func (a *API) checkApprovalKey(r *http.Request, record store.Session, access liveAccess) error {
	needs, err := a.approvalNeedsKey(r.Context(), record, access)
	if err != nil || !needs {
		return err
	}
	if PresentedKey(r) == "" {
		return problem{http.StatusForbidden, "the agent has this link too and may not approve its own held actions in this session (safeActions.mcpApprove is off): send an API key of the project with the approval, or approve with the API or the CLI"}
	}
	p, err := a.Authenticate(r)
	if errors.Is(err, contract.ErrUnauthorized) || err == nil && p.ID != record.ProjectID {
		return problem{http.StatusForbidden, "that is not an API key of this project"}
	}
	return err
}

// agentApproveOff reports whether access is a link the agent minted
// (live_view) in a session whose agent may not approve its own held
// actions (safeActions.mcpApprove off): the same rule decide_action keeps,
// so the agent's link approves nothing its tools could not. It may still
// reject.
func agentApproveOff(record store.Session, access liveAccess) bool {
	return access.agentLink() && record.Observe.SafeActions != nil && !record.Observe.SafeActions.MCPApprove
}

func (a *API) liveActionScreenshot(w http.ResponseWriter, r *http.Request) {
	record, _, err := a.live(r)
	if err == nil {
		err = a.screenshot(w, r, record)
	}
	if err != nil {
		fail(w, err)
	}
}

// liveDecide lets a person in the live view decide: with the session's
// signing key, a control link or a handoff link that allows input. A
// watch-only link cannot, a link the agent minted (live_view) approves
// only where the agent's own decide_action could, and a credential the agent
// also has approves only with an API key (approvalNeedsKey).
func (a *API) liveDecide(decision string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		record, access, err := a.live(r)
		if err == nil && !access.input {
			err = problem{http.StatusForbidden, "this link is watch-only"}
		}
		if err == nil && decision == "approve" && agentApproveOff(record, access) {
			err = problem{http.StatusForbidden, "this link was made for the agent (live_view), which may not approve its own held actions in this session (safeActions.mcpApprove is off): a person approves from an embed control link, a handoff link, the API or the CLI"}
		}
		if err == nil && decision == "approve" {
			err = a.checkApprovalKey(r, record, access)
		}
		if err == nil {
			by := "live-view"
			if access.hand != nil {
				by = "handoff:" + access.hand.ID
			}
			err = a.decide(w, r, record, decision, by)
		}
		if err != nil {
			fail(w, err)
		}
	}
}

// receiveAction stores one safe-action record an agent reports.
func (a *API) receiveAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if record.Observe.SafeActions == nil {
		fail(w, actionProblem(session.ErrSafeActionsOff))
		return
	}
	if !record.Live() && (record.EndedAt == nil || time.Since(*record.EndedAt) > downloadWindow) {
		fail(w, contract.ErrNotFound)
		return
	}
	var v contract.ActionReport
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&v); err != nil {
		fail(w, bad("invalid safe-action report"))
		return
	}
	if err := checkAction(v); err != nil {
		fail(w, err)
		return
	}
	v.Action.SessionID = id
	before, after, err := a.db.PutSafeAction(r.Context(), id, v.Action, v.Screenshot, actionLimit)
	if err != nil {
		fail(w, actionProblem(err))
		return
	}
	a.service.ActionStored(record.ProjectID, before, after, v.Action)
	if after == contract.ActionApproved {
		a.issueReceipt(r.Context(), record, v)
	}
	if (v.Action.Status == contract.ActionRejected || v.Action.Status == contract.ActionGone) && after == v.Action.Status {
		// The agent ended the action without sending it (rejected, timed
		// out, its page gone). A mandate charged for it by an approval that
		// never reached the agent (the control plane stopped between the
		// charge and the decision, say) gets the charge back. Only the
		// agent's own report counts: the sweep that closes the actions of
		// an ended session cannot know whether a payment was sent.
		if ok, err := a.db.RefundMandate(r.Context(), id, v.Action.ID); err != nil {
			slog.Warn("mandate refund failed", "session", id, "action", v.Action.ID, "error", err)
		} else if ok {
			slog.Info("mandate charge refunded: the agent did not send the payment", "session", id, "action", v.Action.ID)
		}
	}
	if before == "" && after == contract.ActionPending && v.Action.Transaction != nil {
		// A new held payment: a mandate of the session may approve it.
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
			defer cancel()
			a.mandateApprove(ctx, record, v.Action.ID)
		}()
	}
	w.WriteHeader(http.StatusNoContent)
}

func checkAction(v contract.ActionReport) error {
	x := v.Action
	switch x.Status {
	case contract.ActionPending, contract.ActionApproved, contract.ActionRejected, contract.ActionBlocked, contract.ActionGone:
	default:
		return bad("invalid safe-action report: unknown status")
	}
	switch {
	case !actionID.MatchString(x.ID):
		return bad("invalid safe-action report: id")
	case x.CreatedAt.IsZero() || x.UpdatedAt.IsZero():
		return bad("invalid safe-action report: times")
	case len(x.Method) == 0 || len(x.Method) > 32 || len(x.URL) > 8192 || len(x.Summary) > 4096 || len(x.Element) > 512 || len(x.Reason) > 1024:
		return bad("invalid safe-action report: field too long")
	case len(x.Warnings) > 8 || x.HeadersOmitted < 0 || x.Body != nil && x.Body.FieldsOmitted < 0:
		return bad("invalid safe-action report: too many warnings")
	case tooLong(x.Warnings, 512):
		return bad("invalid safe-action report: warning too long")
	case len(v.Screenshot) > 1<<20:
		return bad("invalid safe-action report: screenshot larger than 1 MiB")
	case len(v.Screenshot) > 0 && (len(v.Screenshot) < 3 || v.Screenshot[0] != 0xFF || v.Screenshot[1] != 0xD8 || v.Screenshot[2] != 0xFF):
		return bad("invalid safe-action report: screenshot is not a JPEG")
	case x.RequestDigest != "" && !digestForm.MatchString(x.RequestDigest), len(v.RequestSalt) != 0 && len(v.RequestSalt) != 32:
		return bad("invalid safe-action report: request digest")
	}
	if c := x.Completion; c != nil {
		switch {
		case x.Status != contract.ActionApproved || c.At.IsZero():
			return bad("invalid safe-action report: completion of an action not approved")
		case c.Status < 100 || c.Status > 599 || !digestForm.MatchString(c.ResponseDigest):
			return bad("invalid safe-action report: completion")
		case c.OrderID != "" && !receipt.ValidOrderID(c.OrderID) || (c.OrderID == "") != (c.OrderIDSource == ""):
			return bad("invalid safe-action report: order ID")
		}
		switch c.OrderIDSource {
		case "", receipt.OrderFromJSON, receipt.OrderFromLocation, receipt.OrderFromText:
		default:
			return bad("invalid safe-action report: order ID source")
		}
		if s := c.Settlement; s != nil && (x.Transaction == nil || x.Transaction.Kind != receipt.KindX402 ||
			receipt.Text(s.Network, 128) != s.Network || receipt.Text(s.Transaction, 128) != s.Transaction || receipt.Text(s.Payer, 128) != s.Payer) {
			return bad("invalid safe-action report: settlement")
		}
	}
	return checkTransaction(x)
}

// checkTransaction checks a record's payment: a known kind and source,
// the request's own origin, a canonical amount in a known currency, and
// an x402 requirement only on an x402 payment.
func checkTransaction(x contract.Action) error {
	t := x.Transaction
	if t == nil {
		return nil
	}
	fail := bad("invalid safe-action report: transaction")
	switch t.Kind {
	case receipt.KindCheckout, receipt.KindPaymentAPI, receipt.KindX402:
	default:
		return fail
	}
	switch t.Source {
	case safeaction.SourceSchemaOrg, safeaction.SourcePaymentRequest, safeaction.SourceCheckoutJSON, safeaction.SourceStripe, safeaction.SourcePayPal, safeaction.SourceX402:
	default:
		return fail
	}
	minor, err := receipt.ParseAmount(t.Amount, t.Currency)
	if err != nil || minor <= 0 || receipt.FormatAmount(minor, t.Currency) != t.Amount || t.Origin == "" || t.Origin != receipt.OriginOf(x.URL) {
		return fail
	}
	if (t.Kind == receipt.KindX402) != (t.X402 != nil) || (t.Kind == receipt.KindX402) != (t.Source == safeaction.SourceX402) {
		return fail
	}
	if p := t.X402; p != nil {
		if p.Version < 1 || p.Version > 2 || len(p.Requirement) == 0 || len(p.Requirement) > 8<<10 || !json.Valid(p.Requirement) ||
			tooLong([]string{p.Scheme, p.Network, p.Asset, p.PayTo, p.Atomic}, 128) {
			return fail
		}
	}
	return nil
}

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func tooLong(list []string, n int) bool {
	for _, s := range list {
		if len(s) > n {
			return true
		}
	}
	return false
}
