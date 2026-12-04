// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safeaction"
)

// x402 at the Fetch interceptor (docs/mandates.md). With mandates on, an
// allowed request's response pauses too; a 402 answer that asks for an
// x402 payment in a known asset is held as a pending action of kind x402,
// with the payment requirement as its transaction. Rejected (or timed
// out), the 402 goes on to the page as the site sent it. Approved, the
// decision carries the payment (an x402 payment header value, which the
// control plane gets from its payer within a mandate): the 402 is
// answered with a redirect to the same URL, and the retried request is
// sent with the payment header, once. Its response is the action's
// completion, with the settlement the site reports.

// paidTicket is the payment of one approved x402 action, for its retry.
type paidTicket struct {
	at            time.Time
	action        string
	header, value string
}

// x402MaxPayment bounds a payment header value.
const x402MaxPayment = 12 << 10

// paidKey identifies an x402 retry: the same frame, method and URL. The
// response stage's pause does not always carry the request body, so the
// body is not part of it.
func paidKey(v pausedRequest) string {
	return v.FrameID + "\x00" + strings.ToUpper(v.Request.Method) + "\x00" + v.Request.URL
}

// payRetry sends a retried x402 request with its payment, once, and asks
// for its response. It reports whether v was one.
func (h *safeHold) payRetry(session string, v pausedRequest) bool {
	key := paidKey(v)
	h.mu.Lock()
	p, ok := h.paid[key]
	if ok {
		delete(h.paid, key)
	}
	h.mu.Unlock()
	if !ok || h.now().Sub(p.at) > safeTicketTTL {
		return false
	}
	n := h.nav()
	h.awaitAs(session, v.RequestID, p.action, true)
	ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
	defer cancel()
	_ = n.proceedWith(ctx, session, v, true, p.header, p.value)
	return true
}

// payRequired holds a 402 response that asks for an x402 payment. It
// reports whether it held it.
func (h *safeHold) payRequired(session string, v pausedRequest) bool {
	if !h.policy.Mandates || v.ResponseStatusCode != 402 || v.ResponseErrorReason != "" || h.passedOn(v) {
		return false
	}
	var required, encoding string
	size := -1
	for _, x := range v.ResponseHeaders {
		switch strings.ToLower(x.Name) {
		case "payment-required":
			required = x.Value
		case "content-encoding":
			encoding = strings.ToLower(strings.TrimSpace(x.Value))
		case "content-length":
			if n, err := strconv.Atoi(strings.TrimSpace(x.Value)); err == nil {
				size = n
			}
		}
	}
	var body []byte
	if required == "" && readable(size, encoding) {
		// Version 1 sends the requirements as the JSON body.
		n := h.nav()
		ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
		var out struct {
			Body          string
			Base64Encoded bool
		}
		if n.mux.call(ctx, session, "Fetch.getResponseBody", map[string]any{"requestId": v.RequestID}, &out) == nil && len(out.Body) <= safeResponseMax*2 {
			body = []byte(out.Body)
			if out.Base64Encoded {
				body, _ = base64.StdEncoding.DecodeString(out.Body)
			}
		}
		cancel()
	}
	txn, err := safeaction.X402(v.Request.URL, required, body)
	if err != nil {
		return false
	}
	headers, omitted := safeaction.Headers(v.Request.Headers)
	salt := make([]byte, receipt.SaltBytes)
	_, _ = rand.Read(salt)
	method, raw := strings.ToUpper(v.Request.Method), requestBody(v)
	rec := h.book.Hold(contract.Action{SessionID: h.st.who().ID, Method: method,
		URL: safeaction.URL(v.Request.URL), Host: safeaction.Host(v.Request.URL), ResourceType: v.ResourceType,
		Headers: headers, HeadersOmitted: omitted, Body: safeaction.Body(v.Request.Headers, v.Request.HasPostData, raw),
		RequestDigest: receipt.RequestDigest(salt, method, v.Request.URL, raw), RequestSalt: salt, Transaction: txn},
		safeaction.Hold, session, &x402Release{h: h, session: session, v: v})
	if rec.Status == contract.ActionPending {
		go h.details(rec.ID, session, v.FrameID)
		return true
	}
	// Refused at once (too many pending, a sealed book): the page gets
	// the 402.
	h.passOn(v)
	n := h.nav()
	_ = n.mux.call(n.ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
	return true
}

// x402Release ends a held x402 payment request, paused at its response.
type x402Release struct {
	h       *safeHold
	session string
	v       pausedRequest
	id      string
}

func (r *x402Release) Bind(id string) { r.id = id }

// Continue answers the 402 with a redirect to the same URL (307 keeps the
// method and body), which the browser follows with the payment.
func (r *x402Release) Continue() error {
	r.h.mu.Lock()
	payment := r.h.payments[r.id]
	delete(r.h.payments, r.id)
	r.h.mu.Unlock()
	if payment == "" {
		_ = r.Fail()
		return errors.New("an x402 approval needs its payment")
	}
	name := safeaction.X402Signature
	if v := r.version(); v == 1 {
		name = safeaction.X402SignatureV1
	}
	r.h.mu.Lock()
	if len(r.h.paid) > safeaction.RecordLimit {
		now := r.h.now()
		for k, p := range r.h.paid {
			if now.Sub(p.at) > safeTicketTTL {
				delete(r.h.paid, k)
			}
		}
	}
	r.h.paid[paidKey(r.v)] = paidTicket{at: r.h.now(), action: r.id, header: name, value: payment}
	r.h.mu.Unlock()
	headers := []map[string]string{{"name": "Location", "value": r.v.Request.URL}, {"name": "Cache-Control", "value": "no-store"}}
	for _, x := range r.v.ResponseHeaders {
		// A cross-origin fetch follows the redirect only with the CORS
		// answer the site gave.
		if strings.HasPrefix(strings.ToLower(x.Name), "access-control-") {
			headers = append(headers, map[string]string{"name": x.Name, "value": x.Value})
		}
	}
	n := r.h.nav()
	ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
	defer cancel()
	return n.mux.call(ctx, r.session, "Fetch.fulfillRequest", map[string]any{"requestId": r.v.RequestID, "responseCode": 307,
		"responsePhrase": "Temporary Redirect", "responseHeaders": headers, "body": ""}, nil)
}

// Fail sends the 402 on to the page as the site sent it.
func (r *x402Release) Fail() error {
	r.h.passOn(r.v)
	n := r.h.nav()
	ctx, cancel := context.WithTimeout(n.ctx, safeReleaseWait)
	defer cancel()
	return n.mux.call(ctx, r.session, "Fetch.continueRequest", map[string]any{"requestId": r.v.RequestID}, nil)
}

func (r *x402Release) version() int {
	for _, a := range r.h.book.List("") {
		if a.ID == r.id && a.Transaction != nil && a.Transaction.X402 != nil {
			return a.Transaction.X402.Version
		}
	}
	return 2
}

// passOn marks a 402 as let through. A response can pause at both the
// target's own interception and the browser session's: the stage that
// sees it second would otherwise hold the same 402 again, a second action
// for one request, and the page would wait for it. A mark is used once and
// lasts safeTicketTTL; one left unused only lets a later 402 for the same
// frame and URL through unheld, so the page gets it as the site sent it
// and nothing is paid.
func (h *safeHold) passOn(v pausedRequest) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if len(h.passed) > safeaction.RecordLimit {
		for k, at := range h.passed {
			if now.Sub(at) > safeTicketTTL {
				delete(h.passed, k)
			}
		}
	}
	h.passed[paidKey(v)] = now
}

// passedOn consumes the mark passOn left for v's 402, if any.
func (h *safeHold) passedOn(v pausedRequest) bool {
	key := paidKey(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	at, ok := h.passed[key]
	delete(h.passed, key)
	return ok && h.now().Sub(at) <= safeTicketTTL
}

// stashPayment checks a decision's payment and keeps it for the release:
// an x402 action is approved only with one, and no other action takes
// one. It returns why the decision is refused, "" when it is not.
func (h *safeHold) stashPayment(id string, d contract.ActionDecision) string {
	x402 := false
	for _, a := range h.book.List("") {
		if a.ID == id {
			x402 = a.Transaction != nil && a.Transaction.Kind == receipt.KindX402
			break
		}
	}
	switch {
	case !x402 && d.Payment != "":
		return "only an x402 action takes a payment"
	case !x402 || d.Decision != "approve":
		return ""
	case d.Payment == "" || len(d.Payment) > x402MaxPayment || strings.ContainsAny(d.Payment, "\r\n\x00"):
		return "an x402 approval needs its payment: the payment header value, from a mandate's payer"
	}
	h.mu.Lock()
	h.payments[id] = d.Payment
	h.mu.Unlock()
	return ""
}

func (h *safeHold) dropPayment(id string) {
	h.mu.Lock()
	delete(h.payments, id)
	h.mu.Unlock()
}
