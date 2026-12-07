// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

var holdMandates = contract.SafeActions{Mode: "hold", TimeoutMS: 60000, Mandates: []string{"mdt_0123456789abcdef0123456789abcdef"}}

func (r *safeRig) nthAnswer(t *testing.T, session, id string, n int) cdpCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a := r.answers(session, id); len(a) > n {
			return a[n]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no answer %d for %s/%s: %+v", n, session, id, r.answers(session, id))
	return cdpCall{}
}

func (r *safeRig) respond(session, id, url string, status int, headers map[string]string) {
	var h []map[string]string
	for k, v := range headers {
		h = append(h, map[string]string{"name": k, "value": v})
	}
	r.f.send(session, "Fetch.requestPaused", map[string]any{"requestId": id, "frameId": "F1", "resourceType": "Fetch",
		"request": map[string]any{"url": url, "method": "GET", "headers": map[string]string{}}, "responseStatusCode": status, "responseHeaders": h})
}

func headerOf(c cdpCall, name string) (string, bool) {
	list, _ := c.Params["headers"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		if n, _ := m["name"].(string); strings.EqualFold(n, name) {
			v, _ := m["value"].(string)
			return v, true
		}
	}
	return "", false
}

// An x402 payment request (HTTP 402) is held with its requirement; an
// approval with a payment redirects the page to retry, and the retry, once,
// carries the payment; its response is the completion, with the
// settlement. A rejection passes the 402 on.
func TestSafeX402(t *testing.T) {
	r := newSafeRig(t, holdMandates, nil, nil)
	const url = "https://api.example/weather"
	required := base64.StdEncoding.EncodeToString([]byte(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"10000",` +
		`"asset":"0x036CbD53842c5426634e7929541eC2318f3dCF7e","payTo":"0x209693Bc6afc0C5328bA36FaF03C514EF312287C","maxTimeoutSeconds":60}]}`))
	r.pause("S1", "r1", "GET", url, "")
	if c := r.nthAnswer(t, "S1", "r1", 0); describe(c) != "Fetch.continueRequest" || c.Params["interceptResponse"] != true {
		t.Fatalf("allowed request with mandates: %+v", c)
	}
	r.respond("S1", "r1", url, 402, map[string]string{"PAYMENT-REQUIRED": required, "Access-Control-Allow-Origin": "https://app.example"})
	a := r.held(t, 1)[0]
	if a.Transaction == nil || a.Transaction.Kind != "x402" || a.Transaction.Amount != "0.010000" || a.Transaction.Currency != "USDC" ||
		a.Transaction.Origin != "https://api.example" || !strings.Contains(a.Summary, "x402 payment of 0.010000 USDC") {
		t.Fatalf("x402 record %+v %+v", a, a.Transaction)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(r.answers("S1", "r1")); n != 1 {
		t.Fatalf("held 402 answered before a decision: %d", n)
	}
	do := func(id, body string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", contract.AgentPathActions+"/"+id, strings.NewReader(body))
		r.h.serve(w, req, req.URL.EscapedPath())
		return w.Code
	}
	for _, body := range []string{`{"decision":"approve","by":"api"}`, `{"decision":"approve","payment":"a\r\nX-Evil: 1"}`, `{"decision":"approve","payment":"` + strings.Repeat("a", x402MaxPayment+1) + `"}`} {
		if code := do(a.ID, body); code != 400 {
			t.Fatalf("approval %.40s: %d", body, code)
		}
	}
	if code := do(a.ID, `{"decision":"approve","by":"mandate:mdt_0123456789abcdef0123456789abcdef","payment":"cGF5bWVudA=="}`); code != 200 {
		t.Fatalf("paid approval: %d", code)
	}
	if c := r.nthAnswer(t, "S1", "r1", 1); describe(c) != "Fetch.fulfillRequest 307" {
		t.Fatalf("approved 402 answered %+v", c)
	} else {
		raw, _ := json.Marshal(c.Params["responseHeaders"])
		if !strings.Contains(string(raw), `"Location","value":"`+url+`"`) || !strings.Contains(string(raw), "Access-Control-Allow-Origin") {
			t.Fatalf("redirect headers %s", raw)
		}
	}
	// The retry carries the payment, and its response completes the action.
	r.pause("S1", "r2", "GET", url, "")
	c := r.nthAnswer(t, "S1", "r2", 0)
	if v, ok := headerOf(c, safeaction.X402Signature); !ok || v != "cGF5bWVudA==" || c.Params["interceptResponse"] != true {
		t.Fatalf("paid retry %+v", c)
	}
	settled := base64.StdEncoding.EncodeToString([]byte(`{"success":true,"transaction":"0xabc","network":"eip155:84532","payer":"0xpayer"}`))
	r.respond("S1", "r2", url, 200, map[string]string{"PAYMENT-RESPONSE": settled, "Content-Length": "0"})
	deadline := time.Now().Add(5 * time.Second)
	var rec contract.Action
	for time.Now().Before(deadline) {
		if rec = r.h.list("")[0]; rec.Completion != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rec.Status != contract.ActionApproved || rec.Outcome != "sent" || rec.Completion == nil || rec.Completion.Status != 200 ||
		rec.Completion.Settlement == nil || !rec.Completion.Settlement.Success || rec.Completion.Settlement.Transaction != "0xabc" {
		t.Fatalf("completed %+v %+v", rec, rec.Completion)
	}
	// The payment is used once: another request to the URL goes unpaid.
	r.pause("S1", "r3", "GET", url, "")
	if _, ok := headerOf(r.nthAnswer(t, "S1", "r3", 0), safeaction.X402Signature); ok {
		t.Fatal("payment sent twice")
	}
	// Rejected: the page gets the 402 as the site sent it.
	r.respond("S1", "r3", url, 402, map[string]string{"PAYMENT-REQUIRED": required})
	b := r.held(t, 1)[0]
	if code := do(b.ID, `{"decision":"reject"}`); code != 200 {
		t.Fatal(code)
	}
	if c := r.nthAnswer(t, "S1", "r3", 1); describe(c) != "Fetch.continueRequest" || c.Params["interceptResponse"] != nil {
		t.Fatalf("rejected 402 answered %+v", c)
	}
	// The same 402 reaching the browser session's stage goes on to the
	// page rather than being held again; the mark is used once.
	r.respond("", "b3", url, 402, map[string]string{"PAYMENT-REQUIRED": required})
	if c := r.nthAnswer(t, "", "b3", 0); describe(c) != "Fetch.continueRequest" || len(r.h.list(contract.ActionPending)) != 0 {
		t.Fatalf("the rejected 402 at the browser stage %+v, pending %d", c, len(r.h.list(contract.ActionPending)))
	}
	r.respond("", "b4", url, 402, map[string]string{"PAYMENT-REQUIRED": required})
	if held := r.held(t, 1)[0]; do(held.ID, `{"decision":"reject"}`) != 200 {
		t.Fatal("a later 402 was not held")
	}
	// A 402 that asks for no x402 payment is not held.
	r.pause("S1", "r4", "GET", url, "")
	r.respond("S1", "r4", url, 402, map[string]string{"Content-Type": "text/plain"})
	if c := r.nthAnswer(t, "S1", "r4", 1); describe(c) != "Fetch.continueRequest" || len(r.h.list(contract.ActionPending)) != 0 {
		t.Fatalf("plain 402 %+v", c)
	}
}

// With mandates, a held payment carries the transaction read from its
// structured body, or a warning that it has none; a payment is refused on
// an action that is not x402.
func TestSafeMandateTransaction(t *testing.T) {
	r := newSafeRig(t, holdMandates, nil, nil)
	r.f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r1", "frameId": "F1", "resourceType": "Fetch", "request": map[string]any{
		"url": "https://shop.test/api/checkout", "method": "POST", "headers": map[string]string{"Content-Type": "application/json"}, "hasPostData": true,
		"postDataEntries": []map[string]string{{"bytes": base64.StdEncoding.EncodeToString([]byte(`{"cart":"c1","total":{"amount":"42.50","currency":"USD"}}`))}}}})
	a := r.held(t, 1)[0]
	if a.Transaction == nil || a.Transaction.Amount != "42.50" || a.Transaction.Currency != "USD" || a.Transaction.Origin != "https://shop.test" ||
		a.Transaction.Kind != "checkout" || !strings.Contains(a.Summary, "It pays 42.50 USD") {
		t.Fatalf("checkout %+v %+v", a, a.Transaction)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", contract.AgentPathActions+"/"+a.ID, strings.NewReader(`{"decision":"approve","payment":"x"}`))
	r.h.serve(w, req, req.URL.EscapedPath())
	if w.Code != 400 {
		t.Fatalf("payment on a checkout: %d", w.Code)
	}
	// A form's text is never read for an amount: held for a person.
	r.pause("S1", "r2", "POST", "https://shop.test/checkout", "item=kettle&price=$42 total")
	if b := r.held(t, 2)[1]; b.Transaction != nil || len(b.Warnings) != 0 {
		t.Fatalf("form payment %+v", b)
	}
	// Two different totals are ambiguous, and say so.
	r.f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r3", "frameId": "F1", "resourceType": "Fetch", "request": map[string]any{
		"url": "https://shop.test/api/checkout", "method": "POST", "headers": map[string]string{"Content-Type": "application/json"}, "hasPostData": true,
		"postDataEntries": []map[string]string{{"bytes": base64.StdEncoding.EncodeToString([]byte(`{"total":"42.50","amount":"40","currency":"USD"}`))}}}})
	if c := r.held(t, 3)[2]; c.Transaction != nil || strings.Join(c.Warnings, " ") != safeaction.WarnNoAmount {
		t.Fatalf("ambiguous JSON %+v %v", c.Transaction, c.Warnings)
	}
	// Without mandates nothing is read.
	r2 := newSafeRig(t, holdAll, nil, nil)
	r2.pause("S1", "r1", "POST", "https://shop.test/checkout", "a=1")
	if c := r2.answers("S1", "r1"); len(c) != 0 {
		t.Fatal(c)
	}
	if a := r2.held(t, 1)[0]; a.Transaction != nil || len(a.Warnings) != 0 {
		t.Fatalf("mandates off: %+v", a)
	}
}
