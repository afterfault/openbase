// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Mandates (docs/mandates.md): a person signs a bounded permission to pay
// with their own Ed25519 key, which never reaches the server; a project
// registers that key's public half as a mandate signer, then the signed
// mandate file. A session that names mandates has each held payment read
// from structured data approved when a mandate covers it: the charge is
// made first, atomically, and the receipt records the mandate, the charge
// and the transaction.

func (a *API) mandateRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"POST /v1/x/mandates/signers":                a.addMandateSigner,
		"GET /v1/x/mandates/signers":                 a.listMandateSigners,
		"POST /v1/x/mandates/signers/{keyId}/revoke": a.revokeMandateSigner,
		"POST /v1/x/mandates":                        a.addMandate,
		"GET /v1/x/mandates":                         a.listMandates,
		"GET /v1/x/mandates/{id}":                    a.getMandate,
		"POST /v1/x/mandates/{id}/revoke":            a.revokeMandate,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

type signerView struct {
	KeyID     string      `json:"keyId"`
	PublicKey receipt.JWK `json:"publicKey"`
	Label     string      `json:"label,omitempty"`
	// ByOperator: registered with the admin key; under a minimum hold
	// policy only these signers' mandates approve payments.
	ByOperator bool       `json:"byOperator,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

func viewSigner(k store.MandateSigner) signerView {
	return signerView{KeyID: k.KeyID, PublicKey: receipt.JWK{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(k.PublicKey)},
		Label: k.Label, ByOperator: k.ByOperator, CreatedAt: k.CreatedAt, RevokedAt: k.RevokedAt}
}

// addMandateSigner registers the public half of a person's mandate key:
// {"publicKey": {"kty":"OKP","crv":"Ed25519","x":...}, "label": ...}.
// Anyone with the project API key can, an agent included; in a project
// with a minimum hold policy, only signers the operator registered
// (adminAddMandateSigner) approve payments.
func (a *API) addMandateSigner(w http.ResponseWriter, r *http.Request, p store.Project) error {
	return a.registerSigner(w, r, p.ID, false)
}

// adminAddMandateSigner registers a mandate signer of project {id} with
// the admin key: the only signers whose mandates approve payments in a
// project with a minimum hold policy.
func (a *API) adminAddMandateSigner(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := a.db.ProjectByID(r.Context(), id); err != nil {
		return err
	}
	return a.registerSigner(w, r, id, true)
}

func (a *API) registerSigner(w http.ResponseWriter, r *http.Request, project string, byOperator bool) error {
	var v struct {
		PublicKey receipt.JWK `json:"publicKey"`
		Label     string      `json:"label"`
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	raw, err := base64.RawURLEncoding.DecodeString(v.PublicKey.X)
	if v.PublicKey.Kty != "OKP" || v.PublicKey.Crv != "Ed25519" || err != nil || len(raw) != ed25519.PublicKeySize {
		return bad("publicKey must be an Ed25519 JWK: kty OKP, crv Ed25519 and x, the 32-byte key in base64url")
	}
	if len(v.Label) > 200 || receipt.Text(v.Label, 200) != v.Label {
		return bad("label accepts at most 200 bytes, without control characters")
	}
	k, err := a.db.AddMandateSigner(r.Context(), store.MandateSigner{ProjectID: project, KeyID: receipt.Thumbprint(raw), PublicKey: raw, Label: v.Label, ByOperator: byOperator})
	if errors.Is(err, store.ErrSignerExists) {
		return problem{http.StatusConflict, err.Error()}
	}
	if err != nil {
		return err
	}
	write(w, 201, viewSigner(k))
	return nil
}

func (a *API) listMandateSigners(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.MandateSigners(r.Context(), p.ID)
	if err != nil {
		return err
	}
	out := make([]signerView, 0, len(list))
	for _, k := range list {
		out = append(out, viewSigner(k))
	}
	write(w, 200, map[string]any{"signers": out})
	return nil
}

func (a *API) revokeMandateSigner(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.RevokeMandateSigner(r.Context(), p.ID, r.PathValue("keyId")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type mandateView struct {
	ID             string                  `json:"id"`
	Signer         string                  `json:"signer"`
	Currency       string                  `json:"currency"`
	MaxAmount      string                  `json:"maxAmount"`
	PerTransaction string                  `json:"perTransaction"`
	MaxCount       int                     `json:"maxCount"`
	NotBefore      time.Time               `json:"notBefore"`
	NotAfter       time.Time               `json:"notAfter"`
	Spent          string                  `json:"spent"`
	Remaining      string                  `json:"remaining"`
	Uses           int                     `json:"uses"`
	Status         string                  `json:"status"`
	CreatedAt      time.Time               `json:"createdAt"`
	RevokedAt      *time.Time              `json:"revokedAt,omitempty"`
	Mandate        receipt.MandateEnvelope `json:"mandate"`
}

func viewMandate(m store.Mandate, at time.Time) mandateView {
	v := mandateView{ID: m.ID, Signer: m.Signer, Currency: m.Currency, MaxAmount: receipt.FormatAmount(m.MaxMinor, m.Currency),
		PerTransaction: receipt.FormatAmount(m.PerMinor, m.Currency), MaxCount: m.MaxCount, NotBefore: m.NotBefore, NotAfter: m.NotAfter,
		Spent: receipt.FormatAmount(m.SpentMinor, m.Currency), Remaining: receipt.FormatAmount(m.MaxMinor-m.SpentMinor, m.Currency), Uses: m.Uses,
		CreatedAt: m.CreatedAt, RevokedAt: m.RevokedAt}
	_ = json.Unmarshal(m.Envelope, &v.Mandate)
	switch {
	case m.RevokedAt != nil:
		v.Status = "revoked"
	case at.Before(m.NotBefore):
		v.Status = "pending"
	case !at.Before(m.NotAfter):
		v.Status = "expired"
	case m.SpentMinor >= m.MaxMinor || m.Uses >= m.MaxCount:
		v.Status = "spent"
	default:
		v.Status = "active"
	}
	return v
}

// addMandate registers a signed mandate file (the envelope the CLI
// writes). It must verify, name this project, be signed by one of its
// active signers, not have ended, and scope no wildcard over a public
// suffix. A mandate is registered once.
func (a *API) addMandate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return bad("a mandate file is at most 64 KiB")
	}
	e, err := receipt.DecodeMandate(raw)
	if err != nil {
		return bad(err.Error())
	}
	m := e.Mandate
	if m.Project != p.ID {
		return bad("the mandate names project " + m.Project + ", not this one")
	}
	for _, o := range m.Scope.Origins {
		_, host, _ := strings.Cut(o, "://")
		if h, ok := strings.CutPrefix(host, "*."); ok {
			if i := strings.LastIndexByte(h, ':'); i > 0 && !strings.Contains(h, "]") {
				h = h[:i]
			}
			if _, err := hostmatch.ParseRule("*."+h, hostmatch.Options{}); err != nil {
				return bad("mandate scope origin " + o + ": " + err.Error())
			}
		}
	}
	from, _ := receipt.ParseTime(m.NotBefore)
	until, _ := receipt.ParseTime(m.NotAfter)
	if !time.Now().Before(until) {
		return bad("the mandate has expired")
	}
	limit, _ := receipt.ParseAmount(m.Scope.MaxAmount, m.Scope.Currency)
	per, _ := receipt.ParseAmount(m.Scope.PerTransaction, m.Scope.Currency)
	stored, err := a.db.AddMandate(r.Context(), store.Mandate{ID: m.ID, ProjectID: p.ID, Signer: e.Signature.KeyID, Envelope: raw, Currency: m.Scope.Currency,
		MaxMinor: limit, PerMinor: per, MaxCount: m.Scope.MaxCount, NotBefore: from, NotAfter: until})
	switch {
	case errors.Is(err, store.ErrMandateExists):
		return problem{http.StatusConflict, err.Error()}
	case errors.Is(err, store.ErrUnknownSigner):
		return bad(err.Error() + "; register its public key first (POST /v1/x/mandates/signers)")
	case err != nil:
		return err
	}
	write(w, 201, viewMandate(stored, time.Now()))
	return nil
}

func (a *API) listMandates(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.Mandates(r.Context(), p.ID)
	if err != nil {
		return err
	}
	at := time.Now()
	out := make([]mandateView, 0, len(list))
	for _, m := range list {
		out = append(out, viewMandate(m, at))
	}
	write(w, 200, map[string]any{"mandates": out})
	return nil
}

func (a *API) getMandate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	m, err := a.db.Mandate(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, viewMandate(m, time.Now()))
	return nil
}

func (a *API) revokeMandate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	m, err := a.db.RevokeMandate(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, viewMandate(m, time.Now()))
	return nil
}

// checkSessionMandates refuses a session that names a mandate the project
// does not have, or one revoked or ended.
func (a *API) checkSessionMandates(ctx context.Context, project string, ids []string) error {
	at := time.Now()
	for _, id := range ids {
		m, err := a.db.Mandate(ctx, project, id)
		if errors.Is(err, contract.ErrNotFound) {
			return bad("browserSettings.safeActions.mandates: " + id + " is not a mandate of this project")
		}
		if err != nil {
			return err
		}
		if m.RevokedAt != nil || !at.Before(m.NotAfter) {
			return bad("browserSettings.safeActions.mandates: " + id + " is revoked or has expired")
		}
	}
	return nil
}

// mandateBy is the decider of an approval a mandate made.
func mandateBy(id string) string { return "mandate:" + id }

// mandateApprove approves a newly held payment when one of the session's
// mandates covers it, in the order the session names them: the charge is
// made first (atomic, once per action), the approval recorded for the
// receipt, then the decision sent. Anything it cannot do leaves the hold
// to a person (or, for x402, to its timeout). It runs on its own, after
// the agent's report is stored.
func (a *API) mandateApprove(ctx context.Context, record store.Session, id string) {
	sa := record.Observe.SafeActions
	if sa == nil || len(sa.Mandates) == 0 {
		return
	}
	x, err := a.db.SafeAction(ctx, record.ID, id)
	if err != nil || x.Status != contract.ActionPending || x.Transaction == nil || x.RequestDigest == "" {
		return
	}
	t := x.Transaction
	origin := receipt.OriginOf(x.URL)
	amount, err := receipt.ParseAmount(t.Amount, t.Currency)
	if err != nil || amount <= 0 || origin == "" || t.Origin != origin {
		return
	}
	if t.Kind == receipt.KindX402 && (t.X402 == nil || a.cfg.X402PayerURL == "") {
		return
	}
	signer, err := a.receiptKey(ctx, record, "", "")
	if err != nil {
		// A payment no receipt can record is never approved by a mandate.
		slog.Warn("mandate approval skipped: receipts need a Web Bot Auth key", "session", record.ID, "action", id)
		return
	}
	// Under a minimum hold policy the operator set, a mandate approves only
	// when the operator registered its signer: whoever holds the project
	// API key (the agent, often) can register a key of their own.
	floor, err := a.holdMinimum(ctx, record.ProjectID)
	if err != nil {
		slog.Warn("mandate approval skipped: the project's minimum hold policy could not be read", "session", record.ID, "action", id, "error", err)
		return
	}
	at := now()
	for _, mid := range sa.Mandates {
		m, err := a.db.Mandate(ctx, record.ProjectID, mid)
		if err != nil || m.RevokedAt != nil {
			continue
		}
		var e receipt.MandateEnvelope
		if json.Unmarshal(m.Envelope, &e) != nil || receipt.VerifyMandate(e) != nil || e.Mandate.Project != record.ProjectID || e.Signature.KeyID != m.Signer {
			continue
		}
		if floor != nil {
			if k, err := a.db.MandateSigner(ctx, record.ProjectID, m.Signer); err != nil || !k.ByOperator {
				continue
			}
		}
		if why := e.Mandate.Allows(receipt.Bounds{At: at, Kind: t.Kind, Origin: origin, Currency: t.Currency, Amount: amount}); why != "" {
			continue
		}
		if issued, _ := receipt.ParseTime(e.Mandate.IssuedAt); at.Before(issued) {
			continue // issued in this clock's future: a receipt could not show it
		}
		c, charged, err := a.db.ChargeMandate(ctx, record.ProjectID, mid, record.ID, id, amount, t.Currency, x.RequestDigest, at)
		if errors.Is(err, store.ErrMandateRefused) {
			continue
		}
		if err != nil {
			slog.Warn("mandate charge failed", "session", record.ID, "action", id, "error", err)
			return
		}
		if !charged {
			// Charged already: another approval of this action is under way.
			return
		}
		a.settleMandate(ctx, record, x, c, signer, at)
		return
	}
}

// settleMandate records and sends a mandate's approval of a charged
// action. A definite refusal (another decision came first, the action is
// gone, the agent refused it) refunds the charge; an approval whose fate
// is unknown keeps it, since the payment may have been made.
func (a *API) settleMandate(ctx context.Context, record store.Session, x contract.Action, c store.MandateCharge, signer receiptSigner, at time.Time) {
	by := mandateBy(c.MandateID)
	takeBack := func(why string, err error) {
		_, _ = a.db.RefundMandate(ctx, record.ID, x.ID)
		_ = a.db.Unconfirm(ctx, record.ID, x.ID)
		slog.Info("mandate approval taken back", "session", record.ID, "action", x.ID, "mandate", c.MandateID, "why", why, "error", err)
	}
	if err := a.confirmMandate(ctx, record, x, by, at, signer); err != nil {
		takeBack("approval not recorded", err)
		return
	}
	payment := ""
	if x.Transaction.Kind == receipt.KindX402 {
		var err error
		if payment, err = a.x402Payment(ctx, c.MandateID, x); err != nil {
			takeBack("no x402 payment", err)
			return
		}
	}
	rec, err := a.service.DecideAction(ctx, record, x.ID, contract.ActionDecision{Decision: "approve", By: by, Reason: "within mandate " + c.MandateID, Payment: payment})
	if errors.Is(err, session.ErrActionDecided) || errors.Is(err, contract.ErrNotFound) || errors.Is(err, session.ErrDecisionRefused) || (err == nil && rec.DecidedBy != by) {
		takeBack("the agent did not take it", err)
		if err == nil || errors.Is(err, session.ErrActionDecided) {
			a.storeDecided(ctx, record, rec)
		}
		return
	}
	if err != nil {
		slog.Warn("mandate approval: the decision's fate is unknown; the charge stays", "session", record.ID, "action", x.ID, "error", err)
		return
	}
	a.storeDecided(ctx, record, rec)
}

func (a *API) storeDecided(ctx context.Context, record store.Session, rec contract.Action) {
	if rec.ID == "" {
		return
	}
	if before, after, err := a.db.PutSafeAction(ctx, record.ID, rec, nil, actionLimit); err == nil {
		a.service.ActionStored(record.ProjectID, before, after, rec)
	}
}

// confirmMandate records a mandate's approval for the receipt, as
// confirmReceipt records a person's: the stored record, a choice taken
// from the page, and the key that will sign.
func (a *API) confirmMandate(ctx context.Context, record store.Session, x contract.Action, by string, at time.Time, signer receiptSigner) error {
	c := confirmation{By: by, At: receipt.FormatTime(at), Summary: receipt.Text(x.Summary, 512), ShownDigest: shownDigest(x), Method: x.Method,
		Origin: receipt.OriginOf(x.URL), RequestDigest: x.RequestDigest, HeldAt: receipt.FormatTime(x.CreatedAt.Truncate(time.Millisecond)),
		KeyID: signer.keyID, SignatureAgent: signer.agent}
	if c.ShownDigest == "" {
		return errors.New("the record has no shown digest")
	}
	if shot, err := a.db.SafeActionScreenshot(ctx, record.ID, x.ID); err == nil && len(shot) > 0 {
		c.Before = receipt.Digest(shot)
	}
	shop := originOf(x.PageURL)
	if shop == "" {
		shop = c.Origin
	}
	sealed, err := receipt.SealChoice(signer.priv, receipt.ChoiceRecord{Session: record.ID, ActionID: x.ID, SealedAt: c.At, Source: receipt.SourcePage,
		Product: pageProduct(x.Body), Store: shop, URL: pageURL(x.PageURL), Agent: receipt.Agent{SignatureAgent: signer.agent}})
	if err != nil {
		return err
	}
	choice, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	conf, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = a.db.Confirm(ctx, record.ID, x.ID, choice, conf)
	return err
}

// x402Payment asks the operator's payer (OPENBASE_X402_PAYER_URL) for the
// payment header value of a held x402 action, which a mandate has charged:
// POST {"mandateId", "x402Version", "resource", "requirement"}, answered
// {"payment": "..."}.
func (a *API) x402Payment(ctx context.Context, mandate string, x contract.Action) (string, error) {
	p := x.Transaction.X402
	req, err := json.Marshal(map[string]any{"mandateId": mandate, "x402Version": p.Version, "resource": x.URL, "requirement": p.Requirement})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.X402PayerURL, bytes.NewReader(req))
	if err != nil {
		return "", err
	}
	r.Header.Set("Content-Type", "application/json")
	if a.cfg.X402PayerToken != "" {
		r.Header.Set("Authorization", "Bearer "+a.cfg.X402PayerToken)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(r)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("the x402 payer answered HTTP " + resp.Status)
	}
	var v struct {
		Payment string `json:"payment"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&v); err != nil {
		return "", err
	}
	if v.Payment == "" || len(v.Payment) > 12<<10 || strings.ContainsAny(v.Payment, "\r\n\x00") {
		return "", errors.New("the x402 payer's payment is empty, too long or not a header value")
	}
	return v.Payment, nil
}

// mandateParts adds what a mandate's approval puts in a receipt: the
// mandate, the charge and the transaction. The transaction's order ID is
// the result's, only from the response's JSON or Location, so an order ID
// read from page text is left out of both.
func (a *API) mandateParts(ctx context.Context, record store.Session, x contract.Action, c confirmation, r *receipt.Receipt) error {
	stored, err := a.db.SafeAction(ctx, record.ID, x.ID)
	if err != nil {
		return err
	}
	ch, err := a.db.MandateCharge(ctx, record.ID, x.ID)
	if err != nil {
		return err
	}
	if mandateBy(ch.MandateID) != c.By || stored.Transaction == nil || ch.RequestDigest != c.RequestDigest {
		return errors.New("the charge does not match the approval")
	}
	m, err := a.db.Mandate(ctx, record.ProjectID, ch.MandateID)
	if err != nil {
		return err
	}
	var e receipt.MandateEnvelope
	if err := json.Unmarshal(m.Envelope, &e); err != nil {
		return err
	}
	t := stored.Transaction
	if r.Result.OrderIDSource == receipt.OrderFromText {
		r.Result.OrderID, r.Result.OrderIDSource = "", ""
	}
	r.Mandate = &e
	r.Charge = &receipt.Charge{SpentBefore: receipt.FormatAmount(ch.SpentBefore, m.Currency), SpentAfter: receipt.FormatAmount(ch.SpentBefore+ch.AmountMinor, m.Currency), Use: ch.Use}
	r.Transaction = &receipt.Transaction{Kind: t.Kind, Source: t.Source, MerchantOrigin: t.Origin, Amount: t.Amount, Currency: t.Currency,
		OrderID: r.Result.OrderID, RequestDigest: c.RequestDigest}
	if s := x.Completion.Settlement; t.Kind == receipt.KindX402 && s != nil && s.Success && s.Network != "" && s.Transaction != "" {
		r.Transaction.Settlement = &receipt.Settlement{Network: s.Network, Transaction: s.Transaction, Payer: s.Payer}
	}
	return nil
}
