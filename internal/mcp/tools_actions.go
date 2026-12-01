// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/session"
)

type actionsIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	All       bool   `json:"all,omitempty" jsonschema:"list decided actions too, not only pending ones"`
}

type decideActionIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	ActionID  string `json:"actionId" jsonschema:"the held action's id (act_...), from list_pending_actions or the action that got it held"`
	Decision  string `json:"decision" jsonschema:"approve or reject"`
	Reason    string `json:"reason,omitempty" jsonschema:"why, kept in the action's record (at most 500 bytes)"`
}

type decideIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	ActionID  string `json:"actionId" jsonschema:"the held action's id (act_...), from list_pending_actions"`
	Reason    string `json:"reason,omitempty" jsonschema:"why, kept in the action's record (at most 500 bytes)"`
}

// actionTools are the safe-action tools (docs/safe-actions.md). Whoever
// holds the project's MCP access can decide, so an MCP client that shows
// tool calls to its user should ask before approve_action.
func (s *Server) actionTools() {
	add(s, &sdk.Tool{Name: "list_pending_actions", Description: "List the state-changing requests (form posts, purchases, sends, deletes) a safe-action session is holding for a decision, with what each would do and a screenshot of the page when it was held.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in actionsIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			status := contract.ActionPending
			if in.All {
				status = ""
			}
			list, err := s.d.Sessions.Actions(ctx, r, status, 0)
			if errors.Is(err, session.ErrSafeActionsOff) {
				return result{}, fmt.Errorf("session %s was not created with safe-action mode (session_create safeActions={\"mode\":\"hold\"})", r.ID)
			}
			if err != nil {
				return result{}, err
			}
			if len(list) == 0 {
				if in.All {
					return textf("no actions held in session %s yet", r.ID), nil
				}
				return textf("nothing is waiting for a decision in session %s", r.ID), nil
			}
			var b strings.Builder
			var out result
			for _, a := range list {
				b.WriteString(actionText(a, time.Now()))
				if a.HasScreenshot && a.Status == contract.ActionPending && len(out.images) < 3 {
					if shot, err := s.d.DB.SafeActionScreenshot(ctx, r.ID, a.ID); err == nil {
						out.images = append(out.images, image{data: shot, mime: "image/jpeg"})
					}
				}
			}
			if r.Observe.SafeActions != nil && r.Observe.SafeActions.MCPApprove {
				b.WriteString("decide with decide_action actionId=... decision=approve or reject")
			} else {
				b.WriteString("refuse with decide_action actionId=... decision=reject; approving is for a person (live view, API or CLI) in this session")
			}
			out.text = b.String()
			return out, nil
		})

	decide := func(decision string) func(context.Context, *call, decideIn) (result, error) {
		return func(ctx context.Context, k *call, in decideIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			if len(in.Reason) > 500 {
				return result{}, errors.New("reason accepts at most 500 bytes")
			}
			if decision == "approve" && r.Observe.SafeActions != nil && !r.Observe.SafeActions.MCPApprove {
				return result{}, errMCPApproveOff
			}
			a, err := s.d.Sessions.DecideAction(ctx, r, in.ActionID, contract.ActionDecision{Decision: decision, Reason: in.Reason, By: "mcp"})
			if err == nil || errors.Is(err, session.ErrActionDecided) {
				k.c.untrack(r.ID, in.ActionID)
			}
			switch {
			case errors.Is(err, session.ErrActionDecided):
				return textf("action %s was already %s by %s; nothing changed", a.ID, a.Status, a.DecidedBy), nil
			case errors.Is(err, contract.ErrNotFound):
				return result{}, fmt.Errorf("no action %q in session %s; list_pending_actions shows the held ones", in.ActionID, r.ID)
			case err != nil:
				return result{}, err
			}
			if _, after, err := s.d.DB.PutSafeAction(ctx, r.ID, a, nil, 1000); err == nil {
				s.d.Sessions.ActionStored(r.ProjectID, contract.ActionPending, after, a)
			}
			if a.Outcome == "gone" {
				return textf("action %s %s, but the page had already closed, so nothing was sent", a.ID, a.Status), nil
			}
			if decision == "approve" {
				return textf("approved %s: the %s to %s was sent unchanged", a.ID, a.Method, a.URL), nil
			}
			if a.ResourceType == "Document" {
				return textf("rejected %s: nothing was sent, and the page shows that the request was blocked", a.ID), nil
			}
			return textf("rejected %s: the page got a blocked-request error and nothing was sent", a.ID), nil
		}
	}
	add(s, &sdk.Tool{Name: "approve_action", Description: "Release one held request exactly as the page made it. Off unless the session was created with safeActions.mcpApprove; ask the user first even then.", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)}}, decide("approve"))
	add(s, &sdk.Tool{Name: "decide_action", Description: "Approve or reject one held request (decision approve or reject). Approving is off unless the session was created with safeActions.mcpApprove; ask the user first even then. Rejecting means it is never sent.", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)}},
		func(ctx context.Context, k *call, in decideActionIn) (result, error) {
			switch in.Decision {
			case "approve", "reject":
			default:
				return result{}, errors.New("decision must be approve or reject")
			}
			return decide(in.Decision)(ctx, k, decideIn{SessionID: in.SessionID, ActionID: in.ActionID, Reason: in.Reason})
		})
	add(s, &sdk.Tool{Name: "reject_action", Description: "Refuse one held request: it is never sent and the page sees a blocked-request error.", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(false)}}, decide("reject"))
}

// errMCPApproveOff refuses approve_action: the MCP client is usually the
// agent the hold guards against, and a page can write text it reads.
var errMCPApproveOff = errors.New("approve_action is off for this session, so the agent cannot approve its own actions: ask a person to approve it in the live view, the API or the CLI (or create the session with browserSettings.safeActions.mcpApprove)")

// actionText is one action as list_pending_actions shows it: everything the
// approver approves, headers (secrets masked) and body fields included, and
// what happens at the timeout.
func actionText(a contract.Action, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s %s\n  %s\n", a.ID, a.Status, a.Method, a.URL, a.Summary)
	for _, w := range a.Warnings {
		fmt.Fprintf(&b, "  WARNING: it %s\n", w)
	}
	if a.Status == contract.ActionPending {
		for _, h := range a.Headers {
			fmt.Fprintf(&b, "  header %s: %s\n", h.Name, h.Value)
		}
		if a.HeadersOmitted > 0 {
			fmt.Fprintf(&b, "  %d more headers not shown\n", a.HeadersOmitted)
		}
		if x := a.Body; x != nil {
			fmt.Fprintf(&b, "  body: %s, %d bytes\n", x.Kind, x.Bytes)
			for _, f := range x.Fields {
				fmt.Fprintf(&b, "  field %s = %s\n", f.Name, f.Value)
			}
			if x.Text != "" {
				fmt.Fprintf(&b, "  text %q\n", x.Text)
			}
			if x.FieldsOmitted > 0 {
				fmt.Fprintf(&b, "  %d more fields not shown (preview limit)\n", x.FieldsOmitted)
			}
			if x.TrailingData {
				b.WriteString("  WARNING: the body has data the preview did not decode; the site may read more than shown\n")
			}
		}
	}
	if a.ExpiresAt != nil && a.Status == contract.ActionPending {
		what := "rejected"
		if a.OnTimeout == "approve" {
			what = "APPROVED and sent"
		}
		fmt.Fprintf(&b, "  %s automatically in %s unless decided\n", what, a.ExpiresAt.Sub(now).Round(time.Second))
	}
	if a.Status != contract.ActionPending && a.DecidedBy != "" {
		fmt.Fprintf(&b, "  decided by %s%s\n", a.DecidedBy, reasonText(a.Reason))
	}
	return b.String()
}

func reasonText(r string) string {
	if r == "" {
		return ""
	}
	return ": " + r
}
