// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"encoding/json"
	"time"
)

// Safe-action modes (browserSettings.safeActions.mode).
const (
	SafeOff   = "off"
	SafeHold  = "hold"
	SafeBlock = "block"
)

// Safe-action statuses. pending is the only state that changes; the others
// are final.
const (
	ActionPending  = "pending"
	ActionApproved = "approved"
	ActionRejected = "rejected"
	ActionBlocked  = "blocked"
	ActionGone     = "gone"
)

// AgentPathActions (GET) lists the session's safe actions as ActionList;
// AgentPathActions + "/" + id (POST, ActionDecision JSON) decides one and
// answers the record, or 404 or 409 with it when it was already decided.
const AgentPathActions = "/v1/actions"

// AgentPathSeal (POST, SealRequest JSON) seals or unseals the agent's
// safe-action book. The control plane seals it before a checkpoint, whose
// fork would otherwise copy the held requests and their timers, and before
// it ends the session, so no timer approves a request after the end. 409
// means approved requests are still on their way to the browser.
const AgentPathSeal = "/v1/x/seal"

// SealRequest is the body of POST AgentPathSeal. Sealed rejects every
// pending action, recording By as the decider, and refuses new holds until
// a request with Sealed false, or a fork's rebind. By is checkpoint or
// session_end; a checkpoint seal also waits for approved requests to reach
// the browser, since a fork would inherit their tickets.
//
// IfIdle (with Sealed, AgentCapabilitySealIfIdle) seals only when no action
// is pending: otherwise the agent answers 412 with the pending action IDs in
// the message and changes nothing. A live checkpoint uses it, since its
// source keeps running and must keep what it holds.
type SealRequest struct {
	Sealed bool   `json:"sealed"`
	By     string `json:"by,omitempty"`
	IfIdle bool   `json:"ifIdle,omitempty"`
}

// SafeActions holds state-changing requests until they are approved
// (docs/safe-actions.md). Nil, or mode off, holds nothing.
type SafeActions struct {
	Mode      string     `json:"mode"`
	Rules     []SafeRule `json:"rules,omitempty"`
	TimeoutMS int64      `json:"timeoutMs,omitempty"`
	OnTimeout string     `json:"onTimeout,omitempty"`
	// MCPApprove lets MCP clients approve held actions. Off by default:
	// the MCP client is usually the agent the hold guards against.
	MCPApprove bool `json:"mcpApprove,omitempty"`
	// Screenshots (default true) takes a screenshot of the page with each
	// held request. It shows what is on screen, typed values included.
	Screenshots *bool `json:"screenshots,omitempty"`
	// Mandates names the project's mandates (docs/mandates.md) that may
	// approve this session's held payments within their bounds. Setting it
	// also holds HTTP 402 (x402) payment requests. Empty: no mandate
	// approves anything, and 402 responses pass as they are.
	Mandates []string `json:"mandates,omitempty"`

	// Minimum is the project's minimum hold policy the session was created
	// under, when it holds (mode hold or block). The control plane sets it;
	// a session request that carries it is refused. The agent applies the
	// stricter verdict of the session's own policy and this one, so the
	// session's rules can add holds but never release one the minimum makes.
	Minimum *SafeActionsMinimum `json:"minimum,omitempty"`
}

// SafeActionsMinimum is a project's minimum hold policy: the least every
// session of the project gets, whatever its request says
// (docs/safe-actions.md, "Project minimum"). Only the operator sets it, with
// the admin key or OPENBASE_SAFE_ACTIONS_MINIMUM; a project API key, which
// the agent usually holds, cannot.
type SafeActionsMinimum struct {
	// Mode is off (sessions choose their own holds), hold or block. With
	// hold or block, a session that asks for less, or for nothing, gets the
	// minimum anyway.
	Mode string `json:"mode"`
	// Rules are the minimum's own rules, in the session rules' form: the
	// operator's exemptions (allow) and extra holds or blocks.
	Rules []SafeRule `json:"rules,omitempty"`
	// AllowMCPApprove lets sessions set mcpApprove, and
	// AllowOnTimeoutApprove lets them set onTimeout approve. A session that
	// asks for either when it is false is refused.
	AllowMCPApprove       bool `json:"allowMcpApprove"`
	AllowOnTimeoutApprove bool `json:"allowOnTimeoutApprove"`
}

// SafeRule overrides the built-in classification for matching requests.
// Action is allow, hold or block; empty Methods matches any method and an
// empty URL any URL.
type SafeRule struct {
	Action  string   `json:"action"`
	Methods []string `json:"methods,omitempty"`
	URL     string   `json:"url,omitempty"`
}

// Action is one held (or blocked) request as people and clients see it.
// Secrets in the URL, headers and body are masked before it is built.
type Action struct {
	ID           string         `json:"id"`
	SessionID    string         `json:"sessionId,omitempty"`
	Status       string         `json:"status"`
	Method       string         `json:"method"`
	URL          string         `json:"url"`
	Host         string         `json:"host"`
	ResourceType string         `json:"resourceType,omitempty"`
	Headers      []ActionHeader `json:"headers,omitempty"`
	// HeadersOmitted counts the headers past the record's limit (40).
	HeadersOmitted int         `json:"headersOmitted,omitempty"`
	Body           *ActionBody `json:"body,omitempty"`
	FrameURL       string      `json:"frameUrl,omitempty"`
	PageURL        string      `json:"pageUrl,omitempty"`
	Element        string      `json:"element,omitempty"`
	Summary        string      `json:"summary"`
	Rule           string      `json:"rule,omitempty"`
	HasScreenshot  bool        `json:"hasScreenshot"`
	// Describing says the page's part of the record (its URLs, the element,
	// the screenshot) is still being read. The record changes once more when
	// it is in, so a client waits for it before it offers an approval.
	Describing bool       `json:"describing,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	// OnTimeout is what happens to a pending action at ExpiresAt: approve
	// (the request is sent) or reject.
	OnTimeout string `json:"onTimeout,omitempty"`
	// Warnings are what the request asks of the site beyond its method and
	// URL, for the approver: a method override, say.
	Warnings  []string   `json:"warnings,omitempty"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	DecidedBy string     `json:"decidedBy,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	// Outcome says what happened to the request after the decision: sent,
	// failed (the page saw an error), or gone (the page closed first).
	Outcome string `json:"outcome,omitempty"`
	// RequestDigest commits to the exact request held: method, URL and
	// body, salted (receipt.RequestDigest). The salt is RequestSalt, which
	// only the agent's reports carry.
	RequestDigest string `json:"requestDigest,omitempty"`
	// ShownDigest is the control plane's digest of the record as it is
	// shown to an approver (docs/receipts.md). A client that shows a record
	// passes it back with its approval, and an approval of a record that
	// changed since is refused. Never stored, never set by the agent.
	ShownDigest string `json:"shownDigest,omitempty"`
	RequestSalt []byte `json:"-"`
	// Completion is what the site answered an approved request, once the
	// response arrived (docs/receipts.md).
	Completion *ActionCompletion `json:"completion,omitempty"`
	// Transaction is the payment the request makes, when its amount and
	// currency could be read from structured data (docs/mandates.md).
	Transaction *ActionTransaction `json:"transaction,omitempty"`
}

// ActionTransaction is a held request's payment, read only from
// structured data: Source says which (schema.org, payment-request,
// checkout-json, stripe, paypal or x402). Amount is a decimal string in
// Currency, written canonically (receipt.FormatAmount); Origin is the
// merchant's, the request's own origin.
type ActionTransaction struct {
	Kind     string       `json:"kind"`
	Source   string       `json:"source"`
	Origin   string       `json:"origin"`
	Amount   string       `json:"amount"`
	Currency string       `json:"currency"`
	X402     *X402Payment `json:"x402,omitempty"`
}

// X402Payment is the payment requirement of an HTTP 402 response
// (x402.org) a held x402 action would pay: the one chosen of the
// server's, as it sent it (Requirement), for the payer to sign.
type X402Payment struct {
	Version     int             `json:"version"`
	Scheme      string          `json:"scheme"`
	Network     string          `json:"network"`
	Asset       string          `json:"asset"`
	PayTo       string          `json:"payTo"`
	Atomic      string          `json:"atomicAmount"`
	Requirement json.RawMessage `json:"requirement"`
}

// ActionSettlement is an x402 payment's settlement, from the resource
// server's PAYMENT-RESPONSE (X-PAYMENT-RESPONSE in x402 version 1) header.
type ActionSettlement struct {
	Success     bool   `json:"success"`
	Network     string `json:"network,omitempty"`
	Transaction string `json:"transaction,omitempty"`
	Payer       string `json:"payer,omitempty"`
}

// ActionCompletion is the response to an approved request: its status, the
// order or confirmation ID found in it, and the digest of the response
// (receipt.ResponseDigest).
type ActionCompletion struct {
	At             time.Time `json:"at"`
	Status         int       `json:"status"`
	OrderID        string    `json:"orderId,omitempty"`
	OrderIDSource  string    `json:"orderIdSource,omitempty"`
	ResponseDigest string    `json:"responseDigest"`
	// BodyRead is false when the body was too large or unavailable; the
	// digest then covers an empty body.
	BodyRead bool `json:"bodyRead"`
	// Settlement is an x402 payment's settlement, when the response
	// carried one.
	Settlement *ActionSettlement `json:"settlement,omitempty"`
}

// ActionHeader is one request header; secret values are masked.
type ActionHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ActionBody previews a request body. Kind is form, multipart, json, text,
// binary or unavailable (Chromium did not hand the body over).
type ActionBody struct {
	Kind        string        `json:"kind"`
	ContentType string        `json:"contentType,omitempty"`
	Bytes       int           `json:"bytes"`
	Fields      []ActionField `json:"fields,omitempty"`
	Text        string        `json:"text,omitempty"`
	Truncated   bool          `json:"truncated,omitempty"`
	// FieldsOmitted counts the fields past the preview's limits.
	FieldsOmitted int `json:"fieldsOmitted,omitempty"`
	// TrailingData says the body goes on past what the preview decoded
	// (a second JSON value), which a server may read differently.
	TrailingData bool `json:"trailingData,omitempty"`
}

// ActionField is one decoded form or JSON field.
type ActionField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Masked bool   `json:"masked,omitempty"`
}

// ActionReport is what the agent posts to the control plane's internal
// actions endpoint for its session: the record
// and, once, its screenshot (JPEG).
type ActionReport struct {
	Action     Action `json:"action"`
	Screenshot []byte `json:"screenshot,omitempty"`
	// RequestSalt is the salt of Action.RequestDigest. The control plane
	// keeps it with the receipt and never shows it.
	RequestSalt []byte `json:"requestSalt,omitempty"`
}

// ActionList is the agent's answer to GET AgentPathActions.
type ActionList struct {
	Actions []Action `json:"actions"`
}

// ActionDecision is the body of POST AgentPathActions/{id}. Decision is
// approve or reject; By names who decided (api, live, mcp, cli).
type ActionDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	By       string `json:"by,omitempty"`
	// Payment is the x402 payment header value an approval of an x402
	// action sends with the retried request. Only the control plane sets
	// it, for a mandate's approval (docs/mandates.md); an x402 action is
	// never approved without one.
	Payment string `json:"payment,omitempty"`
}
