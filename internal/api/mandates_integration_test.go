// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

// Attacks on the money paths of mandate approval, against Postgres and a
// fake sandbox agent: parallel approvals at the caps, one decision per
// action, the agent's answers, a control plane that stops between the
// charge and the decision, amounts and mandates that must not approve, and
// x402 payments.
package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
	"github.com/jackc/pgx/v5"
)

// mdAgent is a sandbox agent that holds the records the test gives it and
// answers decisions as mode says: ok (the decision is made), conflict
// (another decision came first), refuse (400), gone (404) or fail (500).
type mdAgent struct {
	mu        sync.Mutex
	mode      string
	recs      map[string]contract.Action
	decisions map[string]int
	payments  map[string]string
}

func (g *mdAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutPrefix(r.URL.Path, contract.AgentPathActions+"/")
	if r.Method != http.MethodPost || !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var d contract.ActionDecision
	_ = json.NewDecoder(r.Body).Decode(&d)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.decisions[id]++
	g.payments[id] = d.Payment
	rec, known := g.recs[id]
	at := time.Now().UTC().Truncate(time.Millisecond)
	switch {
	case !known || g.mode == "gone":
		w.WriteHeader(http.StatusNotFound)
	case g.mode == "refuse":
		w.WriteHeader(http.StatusBadRequest)
	case g.mode == "fail":
		w.WriteHeader(http.StatusInternalServerError)
	case g.mode == "conflict" || rec.Status != contract.ActionPending:
		if rec.Status == contract.ActionPending {
			rec.Status, rec.DecidedBy, rec.DecidedAt, rec.UpdatedAt = contract.ActionRejected, "person", &at, at
			g.recs[id] = rec
		}
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(rec)
	default:
		rec.Status, rec.DecidedBy, rec.DecidedAt, rec.UpdatedAt = contract.ActionApproved, d.By, &at, at
		g.recs[id] = rec
		_ = json.NewEncoder(w).Encode(rec)
	}
}

func (g *mdAgent) count(id string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.decisions[id]
}

func (g *mdAgent) total() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.decisions {
		n += c
	}
	return n
}

type mdFixture struct {
	a     *API
	db    *store.Store
	sql   *pgx.Conn
	p     store.Project
	agent *mdAgent
	url   string
	priv  ed25519.PrivateKey
	held  atomic.Int64
}

func mdSetup(t *testing.T) *mdFixture {
	t.Helper()
	db, dsn := storetest.Postgres(t)
	ctx := t.Context()
	key, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Bootstrap(ctx, auth.Digest(key), 100); err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	a := &API{cfg: config.Config{SecretKey: "0123456789abcdef0123456789abcdef-mandate-test"}, db: db}
	a.signer = auth.NewSigner(a.cfg.SecretKey)
	a.service = session.New(ctx, a.cfg, db, nil, nil, slog.Default())
	if _, err := db.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: botAuthTestAgent, Format: "cloudflare", Hosts: []string{"shop.test"}}); err != nil {
		t.Fatal(err)
	}
	createKey(t, a, p, "{}")
	g := &mdAgent{mode: "ok", recs: map[string]contract.Action{}, decisions: map[string]int{}, payments: map[string]string{}}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &mdFixture{a: a, db: db, sql: conn, p: p, agent: g, url: srv.URL, priv: priv}
	if code, out := f.call(t, f.a.addMandateSigner, p, mdJSON(map[string]any{"publicKey": mdJWK(priv)})); code != 201 {
		t.Fatalf("signer: %d %s", code, out)
	}
	return f
}

func mdJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func mdJWK(priv ed25519.PrivateKey) receipt.JWK {
	return receipt.JWK{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))}
}

// call runs a project handler and returns the status and body.
func (f *mdFixture) call(t *testing.T, h func(http.ResponseWriter, *http.Request, store.Project) error, p store.Project, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	if err := h(w, httptest.NewRequest("POST", "/v1/x/mandates", strings.NewReader(body)), p); err != nil {
		var pr problem
		if errors.As(err, &pr) {
			return pr.code, pr.message
		}
		return 0, err.Error()
	}
	return w.Code, w.Body.String()
}

// mandate is a mandate of the project for shop.test checkouts: 100.00 in
// all, 30.00 a payment, 4 payments, valid from a minute ago for an hour.
func (f *mdFixture) mandate(edit func(*receipt.Mandate)) receipt.Mandate {
	at := time.Now().UTC()
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	m := receipt.Mandate{ID: "mdt_" + hex.EncodeToString(id), Project: f.p.ID, IssuedAt: receipt.FormatTime(at.Add(-time.Minute)),
		NotBefore: receipt.FormatTime(at.Add(-time.Minute)), NotAfter: receipt.FormatTime(at.Add(time.Hour)),
		Scope: receipt.MandateScope{Origins: []string{"https://shop.test"}, Actions: []string{receipt.KindCheckout}, Currency: "USD",
			MaxAmount: "100.00", PerTransaction: "30.00", MaxCount: 4}}
	if edit != nil {
		edit(&m)
	}
	return m
}

func (f *mdFixture) sign(t *testing.T, priv ed25519.PrivateKey, m receipt.Mandate) []byte {
	t.Helper()
	e, err := receipt.SignMandate(priv, m)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// register signs and registers a mandate through the API.
func (f *mdFixture) register(t *testing.T, edit func(*receipt.Mandate)) string {
	t.Helper()
	m := f.mandate(edit)
	if code, out := f.call(t, f.a.addMandate, f.p, string(f.sign(t, f.priv, m))); code != 201 {
		t.Fatalf("register: %d %s", code, out)
	}
	return m.ID
}

// session starts a hold session of project p that names the mandates.
func (f *mdFixture) session(t *testing.T, p store.Project, agentURL string, mandates ...string) store.Session {
	t.Helper()
	ctx := t.Context()
	s, _, err := f.db.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2",
		Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: "hold", Mandates: mandates}}})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = f.db.Ready(ctx, s.ID, agentURL); err != nil {
		t.Fatal(err)
	}
	return s
}

// hold stores a held payment the agent reported, and gives the agent its
// record. url is the request's; txn the transaction read from it.
func (f *mdFixture) hold(t *testing.T, s store.Session, url string, txn contract.ActionTransaction) string {
	t.Helper()
	id := fmt.Sprintf("act_%012x", f.held.Add(1))
	now := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	body := "amount=" + txn.Amount + "&currency=" + txn.Currency
	salt := make([]byte, receipt.SaltBytes)
	x := contract.Action{ID: id, SessionID: s.ID, Status: contract.ActionPending, Method: "POST", URL: url, Host: strings.TrimPrefix(receipt.OriginOf(url), "https://"),
		Body:    &contract.ActionBody{Kind: "form", Bytes: len(body), Fields: []contract.ActionField{{Name: "amount", Value: txn.Amount}, {Name: "currency", Value: txn.Currency}}},
		Summary: "Sends a POST request to " + url, CreatedAt: now, UpdatedAt: now, RequestDigest: receipt.RequestDigest(salt, "POST", url, []byte(body)), Transaction: &txn}
	if _, _, err := f.db.PutSafeAction(t.Context(), s.ID, x, nil, actionLimit); err != nil {
		t.Fatal(err)
	}
	f.agent.mu.Lock()
	f.agent.recs[id] = x
	f.agent.mu.Unlock()
	return id
}

func checkout(amount, currency string) contract.ActionTransaction {
	return contract.ActionTransaction{Kind: receipt.KindCheckout, Source: "schema.org", Origin: "https://shop.test", Amount: amount, Currency: currency}
}

func (f *mdFixture) charged(t *testing.T, s store.Session, id string) bool {
	t.Helper()
	_, err := f.db.MandateCharge(t.Context(), s.ID, id)
	if err != nil && !errors.Is(err, contract.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (f *mdFixture) spent(t *testing.T, id string) store.Mandate {
	t.Helper()
	m, err := f.db.Mandate(t.Context(), f.p.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *mdFixture) status(t *testing.T, s store.Session, id string) string {
	t.Helper()
	x, err := f.db.SafeAction(t.Context(), s.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return x.Status
}

func TestMandateApprovalAttacks(t *testing.T) {
	f := mdSetup(t)
	ctx := t.Context()

	t.Run("parallel approvals stop at the count and at the total", func(t *testing.T) {
		for _, c := range []struct {
			name, amount string
			count        int
			want         int
		}{
			{"count", "20.00", 4, 4},  // 4 of 20.00: the count stops it
			{"total", "30.00", 10, 3}, // 3 of 30.00: 100.00 stops the 4th
			{"per", "30.01", 10, 0},   // above the per-payment cap
		} {
			mid := f.register(t, func(m *receipt.Mandate) { m.Scope.MaxCount = c.count })
			s := f.session(t, f.p, f.url, mid)
			before := f.agent.total()
			ids := make([]string, 40)
			for i := range ids {
				ids[i] = f.hold(t, s, "https://shop.test/pay", checkout(c.amount, "USD"))
			}
			var wg sync.WaitGroup
			for _, id := range ids {
				wg.Go(func() { f.a.mandateApprove(ctx, s, id) })
			}
			wg.Wait()
			approved := 0
			for _, id := range ids {
				if n := f.agent.count(id); n > 1 {
					t.Fatalf("%s: %s decided %d times", c.name, id, n)
				}
				st, ch := f.status(t, s, id), f.charged(t, s, id)
				if (st == contract.ActionApproved) != ch {
					t.Fatalf("%s: %s is %s, charged %v", c.name, id, st, ch)
				}
				if ch {
					approved++
				}
			}
			m := f.spent(t, mid)
			amount, _ := receipt.ParseAmount(c.amount, "USD")
			if approved != c.want || f.agent.total()-before != c.want || m.Uses != c.want || m.SpentMinor != int64(c.want)*amount {
				t.Fatalf("%s: %d approved, %d decisions, mandate %d uses %d spent", c.name, approved, f.agent.total()-before, m.Uses, m.SpentMinor)
			}
		}
	})

	t.Run("one action approved 20 times at once is decided and charged once", func(t *testing.T) {
		mid := f.register(t, nil)
		s := f.session(t, f.p, f.url, mid, f.register(t, nil))
		id := f.hold(t, s, "https://shop.test/pay", checkout("10.00", "USD"))
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { f.a.mandateApprove(ctx, s, id) })
		}
		wg.Wait()
		if n := f.agent.count(id); n != 1 {
			t.Fatalf("decided %d times", n)
		}
		if m := f.spent(t, mid); m.Uses != 1 || m.SpentMinor != 1000 {
			t.Fatalf("mandate after one payment: %d uses, %d spent", m.Uses, m.SpentMinor)
		}
		// A late retry of the decided action does nothing.
		f.a.mandateApprove(ctx, s, id)
		if n := f.agent.count(id); n != 1 || f.status(t, s, id) != contract.ActionApproved {
			t.Fatalf("a retry decided again: %d", n)
		}
	})

	t.Run("the agent's answer settles the charge", func(t *testing.T) {
		dead := httptest.NewServer(http.NotFoundHandler())
		dead.Close()
		for _, c := range []struct {
			mode, url string
			kept      bool
		}{
			{"conflict", f.url, false}, // a person decided first
			{"refuse", f.url, false},   // the agent refused the decision
			{"gone", f.url, false},     // the agent no longer has it
			{"fail", f.url, true},      // unknown: the payment may have gone
			{"ok", dead.URL, true},     // unreachable: unknown too
		} {
			f.agent.mu.Lock()
			f.agent.mode = c.mode
			f.agent.mu.Unlock()
			mid := f.register(t, nil)
			s := f.session(t, f.p, c.url, mid)
			id := f.hold(t, s, "https://shop.test/pay", checkout("10.00", "USD"))
			f.a.mandateApprove(ctx, s, id)
			m := f.spent(t, mid)
			if f.charged(t, s, id) != c.kept || (m.Uses == 1) != c.kept {
				t.Fatalf("agent %s at %s: charge kept %v, want %v (uses %d)", c.mode, c.url, f.charged(t, s, id), c.kept, m.Uses)
			}
			var confirmed int
			if err := f.sql.QueryRow(ctx, "SELECT count(*) FROM receipts WHERE session_id=$1 AND action_id=$2 AND confirmation IS NOT NULL", s.ID, id).Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if (confirmed == 1) != c.kept {
				t.Fatalf("agent %s: approval recorded for the receipt %d, want %v", c.mode, confirmed, c.kept)
			}
		}
		f.agent.mu.Lock()
		f.agent.mode = "ok"
		f.agent.mu.Unlock()
	})

	t.Run("a charge whose decision never reached the agent is refunded by its end", func(t *testing.T) {
		mid := f.register(t, func(m *receipt.Mandate) { m.Scope.MaxCount = 1 })
		s := f.session(t, f.p, f.url, mid)
		id := f.hold(t, s, "https://shop.test/pay", checkout("10.00", "USD"))
		// The control plane charged, then stopped before the decision.
		x, err := f.db.SafeAction(ctx, s.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := f.db.ChargeMandate(ctx, f.p.ID, mid, s.ID, id, 1000, "USD", x.RequestDigest, now()); err != nil || !ok {
			t.Fatalf("charge: %v %v", ok, err)
		}
		// The hold times out on the agent, which reports it rejected.
		at := time.Now().UTC().Truncate(time.Millisecond)
		x.Status, x.DecidedBy, x.DecidedAt, x.UpdatedAt = contract.ActionRejected, "timeout", &at, at
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/internal/sessions/s/actions", strings.NewReader(mdJSON(contract.ActionReport{Action: x})))
		r.SetPathValue("sessionId", s.ID)
		r.Header.Set("Authorization", "Bearer "+f.a.signer.AgentToken(s.ID))
		f.a.receiveAction(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("report: %d %s", w.Code, w.Body)
		}
		if f.charged(t, s, id) {
			t.Fatal("the charge of a payment never sent stays")
		}
		if m := f.spent(t, mid); m.Uses != 0 || m.SpentMinor != 0 {
			t.Fatalf("mandate keeps %d uses, %d spent", m.Uses, m.SpentMinor)
		}
		// The use is back: the next payment is approved.
		next := f.hold(t, s, "https://shop.test/pay", checkout("10.00", "USD"))
		f.a.mandateApprove(ctx, s, next)
		if f.status(t, s, next) != contract.ActionApproved {
			t.Fatal("the refunded use was not given back")
		}
		// The same report again, or one for an approved action, refunds nothing.
		f.a.receiveAction(httptest.NewRecorder(), r.Clone(ctx))
		if m := f.spent(t, mid); m.Uses != 1 {
			t.Fatalf("after a repeated report the mandate has %d uses", m.Uses)
		}
	})

	t.Run("payments a mandate does not cover stay held", func(t *testing.T) {
		mid := f.register(t, nil)
		s := f.session(t, f.p, f.url, mid)
		other := func(amount string) contract.ActionTransaction {
			x := checkout(amount, "USD")
			x.Origin = "https://other.test"
			return x
		}
		x402 := checkout("0.010000", "USDC")
		x402.Kind, x402.Source = receipt.KindX402, "x402"
		x402.X402 = &contract.X402Payment{Version: 2, Scheme: "exact", Network: "base", Asset: "0xa", PayTo: "0xb", Atomic: "10000", Requirement: json.RawMessage("{}")}
		for _, c := range []struct {
			name, url string
			txn       contract.ActionTransaction
		}{
			{"another currency", "https://shop.test/pay", checkout("10.00", "EUR")},
			{"above the per-payment cap", "https://shop.test/pay", checkout("30.01", "USD")},
			{"zero", "https://shop.test/pay", checkout("0.00", "USD")},
			{"negative", "https://shop.test/pay", checkout("-5.00", "USD")},
			{"past int64", "https://shop.test/pay", checkout("99999999999999999999.00", "USD")},
			{"more decimals than the currency", "https://shop.test/pay", checkout("10.001", "USD")},
			{"not a number", "https://shop.test/pay", checkout("1e3", "USD")},
			{"origin other than the request's", "https://shop.test/pay", other("10.00")},
			{"another origin", "https://other.test/pay", other("10.00")},
			{"a subdomain the mandate does not name", "https://pay.shop.test/pay", checkout("10.00", "USD")},
			{"an action kind the mandate does not name", "https://shop.test/pay", x402},
		} {
			if c.name == "a subdomain the mandate does not name" {
				c.txn.Origin = "https://pay.shop.test"
			}
			id := f.hold(t, s, c.url, c.txn)
			f.a.mandateApprove(ctx, s, id)
			if f.status(t, s, id) != contract.ActionPending || f.charged(t, s, id) || f.agent.count(id) != 0 {
				t.Fatalf("%s: %s, charged %v", c.name, f.status(t, s, id), f.charged(t, s, id))
			}
		}
		if m := f.spent(t, mid); m.Uses != 0 {
			t.Fatalf("mandate spent %d", m.SpentMinor)
		}
	})

	t.Run("mandates that must not approve", func(t *testing.T) {
		at := time.Now().UTC()
		later := f.register(t, func(m *receipt.Mandate) {
			m.NotBefore, m.NotAfter = receipt.FormatTime(at.Add(time.Hour)), receipt.FormatTime(at.Add(2*time.Hour))
		})
		revoked := f.register(t, nil)
		if code, out := f.call(t, func(w http.ResponseWriter, r *http.Request, p store.Project) error {
			r.SetPathValue("id", revoked)
			return f.a.revokeMandate(w, r, p)
		}, f.p, ""); code != 200 {
			t.Fatalf("revoke: %d %s", code, out)
		}
		// An expired mandate cannot be registered; store one as if it had
		// been registered while valid.
		old := f.mandate(func(m *receipt.Mandate) {
			m.IssuedAt, m.NotBefore, m.NotAfter = receipt.FormatTime(at.Add(-2*time.Hour)), receipt.FormatTime(at.Add(-2*time.Hour)), receipt.FormatTime(at.Add(-time.Minute))
		})
		if code, _ := f.call(t, f.a.addMandate, f.p, string(f.sign(t, f.priv, old))); code != 400 {
			t.Fatalf("an expired mandate registered: %d", code)
		}
		if _, err := f.db.AddMandate(ctx, store.Mandate{ID: old.ID, ProjectID: f.p.ID, Signer: receipt.Thumbprint(f.priv.Public().(ed25519.PublicKey)), Envelope: f.sign(t, f.priv, old),
			Currency: "USD", MaxMinor: 10000, PerMinor: 3000, MaxCount: 4, NotBefore: at.Add(-2 * time.Hour), NotAfter: at.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		// A stored envelope changed after registration (its scope raised)
		// no longer verifies.
		tampered := f.register(t, func(m *receipt.Mandate) { m.Scope.PerTransaction = "5.00" })
		if _, err := f.sql.Exec(ctx, "UPDATE mandates SET envelope = replace(envelope::text, '\"5.00\"', '\"30.00\"')::jsonb, per_minor=3000 WHERE id=$1", tampered); err != nil {
			t.Fatal(err)
		}
		// A mandate signed by a key the project does not trust, under the
		// trusted key's ID.
		_, stranger, _ := ed25519.GenerateKey(rand.Reader)
		var forged receipt.MandateEnvelope
		_ = json.Unmarshal(f.sign(t, stranger, f.mandate(nil)), &forged)
		forged.Signature.KeyID = receipt.Thumbprint(f.priv.Public().(ed25519.PublicKey))
		if code, _ := f.call(t, f.a.addMandate, f.p, mdJSON(forged)); code < 400 {
			t.Fatalf("a mandate signed by another key registered: %d", code)
		}
		if code, _ := f.call(t, f.a.addMandate, f.p, string(f.sign(t, stranger, f.mandate(nil)))); code != 400 {
			t.Fatalf("a mandate of an unknown signer registered: %d", code)
		}
		for name, mid := range map[string]string{"not yet valid": later, "revoked": revoked, "expired": old.ID, "tampered": tampered} {
			s := f.session(t, f.p, f.url, mid)
			id := f.hold(t, s, "https://shop.test/pay", checkout("1.00", "USD"))
			f.a.mandateApprove(ctx, s, id)
			if f.status(t, s, id) != contract.ActionPending || f.charged(t, s, id) {
				t.Fatalf("a %s mandate approved", name)
			}
		}
		// Revoking the signer revokes its mandates.
		signed := f.register(t, nil)
		if err := f.db.RevokeMandateSigner(ctx, f.p.ID, receipt.Thumbprint(f.priv.Public().(ed25519.PublicKey))); err != nil {
			t.Fatal(err)
		}
		s := f.session(t, f.p, f.url, signed)
		id := f.hold(t, s, "https://shop.test/pay", checkout("1.00", "USD"))
		f.a.mandateApprove(ctx, s, id)
		if f.status(t, s, id) != contract.ActionPending {
			t.Fatal("a mandate of a revoked signer approved")
		}
		// Re-trust the key (a new one) for the tests after this one.
		f.priv = stranger
		if code, out := f.call(t, f.a.addMandateSigner, f.p, mdJSON(map[string]any{"publicKey": mdJWK(stranger)})); code != 201 {
			t.Fatalf("signer: %d %s", code, out)
		}
	})

	t.Run("a mandate works only in its own project", func(t *testing.T) {
		mid := f.register(t, nil)
		qid, err := f.db.CreateProject(ctx, "other", 4)
		if err != nil {
			t.Fatal(err)
		}
		q := store.Project{ID: qid}
		if code, out := f.call(t, f.a.addMandateSigner, q, mdJSON(map[string]any{"publicKey": mdJWK(f.priv)})); code != 201 {
			t.Fatalf("signer in the other project: %d %s", code, out)
		}
		// The same signed file, replayed in the other project.
		m, err := f.db.Mandate(ctx, f.p.ID, mid)
		if err != nil {
			t.Fatal(err)
		}
		if code, _ := f.call(t, f.a.addMandate, q, string(m.Envelope)); code != 400 {
			t.Fatalf("a mandate of another project registered: %d", code)
		}
		if err := f.a.checkSessionMandates(ctx, q.ID, []string{mid}); err == nil {
			t.Fatal("a session of another project may name the mandate")
		}
		s := f.session(t, q, f.url, mid)
		id := f.hold(t, s, "https://shop.test/pay", checkout("1.00", "USD"))
		f.a.mandateApprove(ctx, s, id)
		if f.status(t, s, id) != contract.ActionPending || f.charged(t, s, id) {
			t.Fatal("a mandate approved a payment of another project's session")
		}
	})

	t.Run("x402 payments are paid only through the operator's payer", func(t *testing.T) {
		var calls atomic.Int64
		fail := atomic.Bool{}
		payer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			if fail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"payment":"signed-payment"}`))
		}))
		defer payer.Close()
		mid := f.register(t, func(m *receipt.Mandate) {
			m.Scope.Actions, m.Scope.Currency, m.Scope.MaxAmount, m.Scope.PerTransaction = []string{receipt.KindX402}, "USDC", "1.000000", "0.100000"
		})
		s := f.session(t, f.p, f.url, mid)
		x402 := contract.ActionTransaction{Kind: receipt.KindX402, Source: "x402", Origin: "https://shop.test", Amount: "0.010000", Currency: "USDC",
			X402: &contract.X402Payment{Version: 2, Scheme: "exact", Network: "base", Asset: "0xa", PayTo: "0xb", Atomic: "10000", Requirement: json.RawMessage(`{"scheme":"exact"}`)}}

		// No payer configured: no approval.
		id := f.hold(t, s, "https://shop.test/data", x402)
		f.a.mandateApprove(ctx, s, id)
		if f.status(t, s, id) != contract.ActionPending || f.charged(t, s, id) {
			t.Fatal("an x402 payment was approved without a payer")
		}
		// A person cannot approve it.
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/x/sessions/s/actions/a/approve", strings.NewReader("{}"))
		r.SetPathValue("id", s.ID)
		r.SetPathValue("actionId", id)
		err := f.a.decideAction("approve")(w, r, f.p)
		var pr problem
		if !errors.As(err, &pr) || pr.code != http.StatusConflict || f.agent.count(id) != 0 {
			t.Fatalf("a person approved an x402 payment: %v", err)
		}

		f.a.cfg.X402PayerURL = payer.URL
		defer func() { f.a.cfg.X402PayerURL = "" }()
		id = f.hold(t, s, "https://shop.test/data", x402)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { f.a.mandateApprove(ctx, s, id) })
		}
		wg.Wait()
		f.agent.mu.Lock()
		pay := f.agent.payments[id]
		f.agent.mu.Unlock()
		if calls.Load() != 1 || f.agent.count(id) != 1 || pay != "signed-payment" || f.status(t, s, id) != contract.ActionApproved {
			t.Fatalf("x402: %d payer calls, %d decisions, payment %q", calls.Load(), f.agent.count(id), pay)
		}
		// A payer that fails: no decision, the charge given back.
		fail.Store(true)
		id = f.hold(t, s, "https://shop.test/data", x402)
		f.a.mandateApprove(ctx, s, id)
		if f.agent.count(id) != 0 || f.charged(t, s, id) || f.status(t, s, id) != contract.ActionPending {
			t.Fatal("a failed payer's payment was approved or kept its charge")
		}
		if m := f.spent(t, mid); m.Uses != 1 || m.SpentMinor != 10000 {
			t.Fatalf("x402 mandate: %d uses, %d spent", m.Uses, m.SpentMinor)
		}
	})
}

// TestMandateUnderMinimumNeedsOperatorSigner: whoever holds the project API
// key (the agent, often) can register a signer of their own and sign
// mandates with it. Under a minimum hold policy the operator set, only a
// signer the operator registered with the admin key approves payments.
func TestMandateUnderMinimumNeedsOperatorSigner(t *testing.T) {
	f := mdSetup(t) // its signer is registered with the project API key
	ctx := t.Context()
	own := f.register(t, nil)
	pay := func(mandate string) (store.Session, string) {
		s := f.session(t, f.p, f.url, mandate)
		id := f.hold(t, s, "https://shop.test/pay", checkout("10.00", "USD"))
		f.a.mandateApprove(ctx, s, id)
		return s, id
	}
	if s, id := pay(own); f.status(t, s, id) != contract.ActionApproved || !f.charged(t, s, id) {
		t.Fatalf("without a minimum, the project's own signer approves: %s", f.status(t, s, id))
	}

	if err := f.db.SetSafeActionsMinimum(ctx, f.p.ID, &contract.SafeActionsMinimum{Mode: contract.SafeHold}); err != nil {
		t.Fatal(err)
	}
	if s, id := pay(own); f.status(t, s, id) != contract.ActionPending || f.charged(t, s, id) {
		t.Fatalf("under a minimum, a signer the project API key registered approved a payment: %s", f.status(t, s, id))
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	add := func(project string) (int, error) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/x/admin/projects/"+project+"/mandates/signers", strings.NewReader(mdJSON(map[string]any{"publicKey": mdJWK(priv), "label": "operator"})))
		r.SetPathValue("id", project)
		err := f.a.adminAddMandateSigner(w, r)
		return w.Code, err
	}
	if _, err := add("prj_missing"); err == nil {
		t.Fatal("a signer was registered for a project that does not exist")
	}
	if code, err := add(f.p.ID); err != nil || code != 201 {
		t.Fatalf("operator signer: %d %v", code, err)
	}
	m := f.mandate(nil)
	if code, out := f.call(t, f.a.addMandate, f.p, string(f.sign(t, priv, m))); code != 201 {
		t.Fatalf("register: %d %s", code, out)
	}
	if s, id := pay(m.ID); f.status(t, s, id) != contract.ActionApproved || !f.charged(t, s, id) {
		t.Fatalf("under a minimum, the operator's signer did not approve: %s", f.status(t, s, id))
	}
	list, err := f.db.MandateSigners(ctx, f.p.ID)
	if err != nil || len(list) != 2 || list[0].ByOperator || !list[1].ByOperator {
		t.Fatalf("signers: %+v %v", list, err)
	}
}
