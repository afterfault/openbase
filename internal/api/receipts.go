// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Receipts (docs/receipts.md): the control plane signs one for each held
// request a person approved, through the API or the live view, once the
// agent reports the site's response. It signs with the project's Web Bot
// Auth key; a project without one gets no receipts and its approvals work
// as before.

var receiptIDPattern = regexp.MustCompile(`^rcp_[0-9a-f]{32}$`)

// receiptDeciders are the approvals a receipt can record: a person through
// the API, the live view or a handoff link. A timeout, an MCP client (often
// the agent itself) or a session end is not a person's confirmation.
func receiptDecider(by string) bool {
	return by == "api" || by == "live-view" || strings.HasPrefix(by, "handoff:")
}

// confirmation is the control plane's own record of an approval, written
// before the decision reaches the agent. The receipt's confirmation and
// action come from it, never from the agent's later reports.
type confirmation struct {
	By             string `json:"by"`
	At             string `json:"at"`
	Summary        string `json:"summary"`
	ShownDigest    string `json:"shownDigest"`
	Before         string `json:"before,omitempty"`
	Method         string `json:"method"`
	Origin         string `json:"origin"`
	RequestDigest  string `json:"requestDigest"`
	HeldAt         string `json:"heldAt"`
	KeyID          string `json:"keyId"`
	SignatureAgent string `json:"signatureAgent"`
}

// shownRecord is the part of a held record the approver is shown; its
// canonical JSON digest is the receipt's confirmation.shown.digest.
type shownRecord struct {
	Method         string                  `json:"method"`
	URL            string                  `json:"url"`
	Host           string                  `json:"host"`
	ResourceType   string                  `json:"resourceType,omitempty"`
	Headers        []contract.ActionHeader `json:"headers,omitempty"`
	HeadersOmitted int                     `json:"headersOmitted,omitempty"`
	Body           *contract.ActionBody    `json:"body,omitempty"`
	FrameURL       string                  `json:"frameUrl,omitempty"`
	PageURL        string                  `json:"pageUrl,omitempty"`
	Element        string                  `json:"element,omitempty"`
	Summary        string                  `json:"summary"`
	Warnings       []string                `json:"warnings,omitempty"`
	RequestDigest  string                  `json:"requestDigest"`
	// Transaction is the payment read from structured data, when there is
	// one: an approver approves its amount too.
	Transaction *contract.ActionTransaction `json:"transaction,omitempty"`
}

// shownDigest is the digest of what an approver is shown of x; "" when
// it cannot be computed.
func shownDigest(x contract.Action) string {
	d, err := receipt.DigestOf(shownOf(x))
	if err != nil {
		return ""
	}
	return d
}

// withShown is x as the API serves it, with its shown digest.
func withShown(x contract.Action) contract.Action {
	x.ShownDigest = shownDigest(x)
	return x
}

// errShownChanged refuses an approval of a record that is not the one the
// approver was shown.
var errShownChanged = problem{http.StatusConflict, "the action is not what was shown: its record changed or differs from the stored one; read it again and decide on what it shows now"}

func shownOf(x contract.Action) shownRecord {
	return shownRecord{Method: x.Method, URL: x.URL, Host: x.Host, ResourceType: x.ResourceType, Headers: x.Headers, HeadersOmitted: x.HeadersOmitted,
		Body: x.Body, FrameURL: x.FrameURL, PageURL: x.PageURL, Element: x.Element, Summary: x.Summary, Warnings: x.Warnings, RequestDigest: x.RequestDigest, Transaction: x.Transaction}
}

func (a *API) receiptRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/sessions/{id}/receipts":                  a.listReceipts,
		"GET /v1/x/sessions/{id}/receipts/{receiptId}":      a.getReceipt,
		"DELETE /v1/x/sessions/{id}/receipts/{receiptId}":   a.deleteReceipt,
		"PUT /v1/x/sessions/{id}/actions/{actionId}/choice": a.putChoice,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

func (a *API) listReceipts(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := a.db.Receipts(r.Context(), record.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"receipts": list})
	return nil
}

func (a *API) getReceipt(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	id := r.PathValue("receiptId")
	if !receiptIDPattern.MatchString(id) {
		return contract.ErrNotFound
	}
	raw, err := a.db.Receipt(r.Context(), record.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, raw)
	return nil
}

// deleteReceipt removes one receipt, for a project whose retention rules
// say a receipt goes before the project does. It answers 204.
func (a *API) deleteReceipt(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	id := r.PathValue("receiptId")
	if !receiptIDPattern.MatchString(id) {
		return contract.ErrNotFound
	}
	if err := a.db.DeleteReceipt(r.Context(), record.ID, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// receiptSigner is the key a session's receipts are signed with and the
// Signature-Agent whose directory publishes it.
type receiptSigner struct {
	priv  ed25519.PrivateKey
	keyID string
	agent string
}

// errNoReceiptKey: the project has no Web Bot Auth settings or no usable
// key, so it issues no receipts.
var errNoReceiptKey = errors.New("receipts need Web Bot Auth settings and an active key (docs/web-bot-auth.md)")

// receiptKey picks the signer: a signing session's own key and
// Signature-Agent, else the project's settings and current key. keyID
// pins a key ("" picks the current one).
func (a *API) receiptKey(ctx context.Context, record store.Session, keyID, agent string) (receiptSigner, error) {
	if agent == "" {
		if record.BotAuth != nil {
			agent, keyID = record.BotAuth.SignatureAgent, record.BotAuth.KeyID
		} else {
			settings, err := a.db.BotAuthSettings(ctx, record.ProjectID)
			if err != nil {
				return receiptSigner{}, err
			}
			if settings == nil {
				return receiptSigner{}, errNoReceiptKey
			}
			agent = settings.SignatureAgent
		}
	}
	dir, err := receipt.DirectoryURL(agent)
	if err != nil {
		return receiptSigner{}, errNoReceiptKey
	}
	keys, err := a.db.BotAuthKeys(ctx, record.ProjectID)
	if err != nil {
		return receiptSigner{}, err
	}
	k, ok := store.SigningKey(keys, keyID, time.Now())
	if !ok {
		return receiptSigner{}, errNoReceiptKey
	}
	priv, err := a.openSeed(k)
	if err != nil {
		return receiptSigner{}, err
	}
	return receiptSigner{priv: priv, keyID: k.ID, agent: dir}, nil
}

// heldAction is the record of one action as it stands: from the agent
// while the session runs, else as stored.
func (a *API) heldAction(ctx context.Context, record store.Session, id string) (contract.Action, error) {
	if record.Status == store.Running {
		if list, err := a.service.Actions(ctx, record, "", 0); err == nil {
			for _, x := range list {
				if x.ID == id {
					return x, nil
				}
			}
		}
	}
	return a.db.SafeAction(ctx, record.ID, id)
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// putChoice seals the agent's choice record for a pending action: the
// product and store it picked, signed now, before the request is released.
func (a *API) putChoice(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if record.Observe.SafeActions == nil {
		return actionProblem(session.ErrSafeActionsOff)
	}
	var v struct {
		Product string `json:"product"`
		Store   string `json:"store"`
		URL     string `json:"url"`
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Store == "" || len(v.Store) > 512 || len(v.Product) > 512 || len(v.URL) > 2048 ||
		receipt.Text(v.Store, 512) != v.Store || receipt.Text(v.Product, 512) != v.Product || receipt.Text(v.URL, 2048) != v.URL {
		return bad("store is required; product and store accept at most 512 bytes and url 2048, without control characters")
	}
	if v.URL != "" {
		if u, err := url.Parse(v.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return bad("url must be an http(s) URL")
		}
	}
	id := r.PathValue("actionId")
	x, err := a.heldAction(r.Context(), record, id)
	if err != nil {
		return err
	}
	if x.Status != contract.ActionPending {
		return problem{http.StatusConflict, "a choice is sealed only while the action is pending; it is " + x.Status}
	}
	signer, err := a.receiptKey(r.Context(), record, "", "")
	if errors.Is(err, errNoReceiptKey) {
		return problem{http.StatusConflict, err.Error()}
	}
	if err != nil {
		return err
	}
	sealed, err := receipt.SealChoice(signer.priv, receipt.ChoiceRecord{Session: record.ID, ActionID: id, SealedAt: receipt.FormatTime(now()),
		Source: receipt.SourceAgent, Product: v.Product, Store: v.Store, URL: v.URL, Agent: receipt.Agent{SignatureAgent: signer.agent}})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	if err := a.db.SealChoice(r.Context(), record.ID, id, raw); errors.Is(err, store.ErrChoiceSealed) {
		return problem{http.StatusConflict, err.Error()}
	} else if err != nil {
		return err
	}
	write(w, 201, sealed)
	return nil
}

// originOf is scheme://host[:port] of a URL, lower-cased; "" when it has
// none.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

// pageProduct is the product a held request names in its body, for a
// choice taken from the page: a field named product, item or sku. Fields
// such as name or title often hold the buyer's details, so they never
// count, and a value that looks personal is left out: a receipt is kept
// until its project is deleted.
func pageProduct(b *contract.ActionBody) string {
	if b == nil {
		return ""
	}
	for _, want := range []string{"product", "product_id", "productid", "item", "item_id", "sku"} {
		for _, f := range b.Fields {
			if !f.Masked && strings.EqualFold(f.Name, want) {
				v := receipt.Text(f.Value, 512)
				if personal(v) {
					return ""
				}
				return v
			}
		}
	}
	return ""
}

var (
	emailLike   = regexp.MustCompile(`[^\s@]+@[^\s@]+\.[^\s@]+`)
	phoneLike   = regexp.MustCompile(`^\+?[\d\s().-]{7,}$`)
	addressLike = regexp.MustCompile(`(?i)\b\d+[a-z]?\s+(?:[a-z0-9.'-]+\s+){0,4}(?:st|street|rd|road|ave|avenue|blvd|boulevard|ln|lane|dr|drive|ct|court|way|pl|place|sq|square|hwy|highway|terrace|close|crescent)\b`)
)

// personal reports whether v looks like personal data: an email address,
// a phone or card number (seven or more digits with only separators), or
// a street address.
func personal(v string) bool {
	if emailLike.MatchString(v) || addressLike.MatchString(v) {
		return true
	}
	digits := 0
	for _, c := range v {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	return digits >= 7 && phoneLike.MatchString(v)
}

// pageURL is the page a choice was taken from, as origin and path only:
// its query and fragment often carry personal or session data. "" when
// it is not an http(s) URL.
func pageURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return receipt.Text(u.Scheme+"://"+strings.ToLower(u.Host)+u.EscapedPath(), 2048)
}

// confirmReceipt checks an approval against the record the approver was
// shown (its shown digest) and records it for the receipt before the
// decision reaches the agent, sealing a choice taken from the page when
// the agent sealed none. The record is the stored one: the agent's live
// record is stored first, and the stored request never changes after
// (store.ErrActionChanged), so the receipt describes what was shown. It
// returns errShownChanged when the live or stored record is not what was
// shown; otherwise it reports whether it recorded an approval and never
// stops one.
func (a *API) confirmReceipt(ctx context.Context, record store.Session, id, by, shown string) (bool, error) {
	live, err := a.heldAction(ctx, record, id)
	if err != nil || live.Status != contract.ActionPending {
		return false, nil // the decision call reports it
	}
	if shownDigest(live) != shown {
		return false, errShownChanged
	}
	live.SessionID = record.ID
	before, after, err := a.db.PutSafeAction(ctx, record.ID, live, nil, actionLimit)
	if errors.Is(err, store.ErrActionChanged) {
		return false, errShownChanged
	}
	if err != nil {
		return false, nil
	}
	a.service.ActionStored(record.ProjectID, before, after, live)
	x, err := a.db.SafeAction(ctx, record.ID, id)
	if err != nil || x.Status != contract.ActionPending {
		return false, nil
	}
	if shownDigest(x) != shown {
		return false, errShownChanged
	}
	if !receiptDecider(by) || x.RequestDigest == "" {
		return false, nil
	}
	signer, err := a.receiptKey(ctx, record, "", "")
	if err != nil {
		if !errors.Is(err, errNoReceiptKey) {
			slog.Warn("receipt key unavailable", "session", record.ID, "error", err)
		}
		return false, nil
	}
	at := now()
	c := confirmation{By: by, At: receipt.FormatTime(at), Summary: receipt.Text(x.Summary, 512), ShownDigest: shown, Method: x.Method,
		Origin: originOf(x.URL), RequestDigest: x.RequestDigest, HeldAt: receipt.FormatTime(x.CreatedAt.Truncate(time.Millisecond)),
		KeyID: signer.keyID, SignatureAgent: signer.agent}
	if shot, err := a.db.SafeActionScreenshot(ctx, record.ID, id); err == nil && len(shot) > 0 {
		c.Before = receipt.Digest(shot)
	}
	if c.Origin == "" {
		return false, nil
	}
	shop := originOf(x.PageURL)
	if shop == "" {
		shop = c.Origin
	}
	page := receipt.ChoiceRecord{Session: record.ID, ActionID: id, SealedAt: c.At, Source: receipt.SourcePage,
		Product: pageProduct(x.Body), Store: shop, Agent: receipt.Agent{SignatureAgent: signer.agent}}
	page.URL = pageURL(x.PageURL)
	sealed, err := receipt.SealChoice(signer.priv, page)
	if err != nil {
		return false, nil
	}
	choice, err := json.Marshal(sealed)
	if err != nil {
		return false, nil
	}
	conf, err := json.Marshal(c)
	if err != nil {
		return false, nil
	}
	if _, err := a.db.Confirm(ctx, record.ID, id, choice, conf); err != nil {
		if !errors.Is(err, store.ErrConfirmed) {
			slog.Warn("receipt confirmation not stored", "session", record.ID, "action", id, "error", err)
		}
		return false, nil
	}
	return true, nil
}

// issueReceipt signs and stores the receipt of an approved action once its
// agent reports the response. Only an approval this control plane
// recorded counts, by the same decider and for the same request digest; a
// report alone can never make a receipt.
func (a *API) issueReceipt(ctx context.Context, record store.Session, v contract.ActionReport) {
	x := v.Action
	if x.Status != contract.ActionApproved || x.Completion == nil {
		return
	}
	d, err := a.db.ReceiptDraft(ctx, record.ID, x.ID)
	if err != nil || d.Issued || d.Confirmation == nil || d.Choice == nil {
		return
	}
	var c confirmation
	var choice receipt.SealedChoice
	if json.Unmarshal(d.Confirmation, &c) != nil || json.Unmarshal(d.Choice, &choice) != nil {
		return
	}
	if x.DecidedBy != c.By || x.RequestDigest != c.RequestDigest || len(v.RequestSalt) != receipt.SaltBytes {
		slog.Warn("receipt not issued: the agent's report does not match the recorded approval", "session", record.ID, "action", x.ID)
		return
	}
	signer, err := a.receiptKey(ctx, record, c.KeyID, c.SignatureAgent)
	if err != nil {
		slog.Warn("receipt not issued: its key is no longer usable", "session", record.ID, "action", x.ID, "error", err)
		return
	}
	confirmed, _ := receipt.ParseTime(c.At)
	held, _ := receipt.ParseTime(c.HeldAt)
	sealed, _ := receipt.ParseTime(choice.Record.SealedAt)
	// The hold and the response are timed by the agent's clock, the rest by
	// this one's: issuedAt is always this clock's, and the agent's times
	// are clamped into the order a verifier checks, so a skewed sandbox
	// clock can neither post-date a receipt nor break its order.
	issued := now()
	held = minTime(held, sealed)
	completed := minTime(maxTime(x.Completion.At.UTC().Truncate(time.Millisecond), confirmed), issued)
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	body := receipt.Receipt{
		ID: "rcp_" + hex.EncodeToString(b), IssuedAt: receipt.FormatTime(issued),
		Agent: receipt.Agent{SignatureAgent: c.SignatureAgent}, Session: record.ID, ActionID: x.ID,
		Confirmation: receipt.Confirmation{By: c.By, At: c.At, Shown: receipt.Shown{Summary: c.Summary, Digest: c.ShownDigest}},
		Action:       receipt.Action{Method: c.Method, Origin: c.Origin, RequestDigest: c.RequestDigest, HeldAt: receipt.FormatTime(held)},
		Result: receipt.Result{Status: x.Completion.Status, CompletedAt: receipt.FormatTime(completed),
			OrderID: x.Completion.OrderID, OrderIDSource: x.Completion.OrderIDSource},
		Choice: choice,
		Proof:  receipt.Proof{Before: c.Before, After: x.Completion.ResponseDigest},
	}
	if strings.HasPrefix(c.By, "mandate:") {
		// A mandate's approval: its receipt shows the mandate, the charge
		// and the transaction, or there is none.
		if err := a.mandateParts(ctx, record, x, c, &body); err != nil {
			slog.Warn("receipt not issued: the mandate's charge is not readable", "session", record.ID, "action", x.ID, "error", err)
			return
		}
	}
	e, err := receipt.Sign(signer.priv, body)
	if err != nil {
		slog.Warn("receipt not issued", "session", record.ID, "action", x.ID, "error", err)
		return
	}
	raw, err := json.Marshal(e)
	if err == nil {
		_, err = a.db.IssueReceipt(ctx, record.ID, x.ID, e.Receipt.ID, v.RequestSalt, raw, issued)
	}
	if err != nil {
		slog.Warn("receipt not stored", "session", record.ID, "action", x.ID, "error", err)
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
