// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestOAuthGrants(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	project, err := s.CreateProject(ctx, "assistants", 1)
	if err != nil {
		t.Fatal(err)
	}
	key, err := s.CreateKey(ctx, project, "consent", auth.Digest("key"))
	if err != nil {
		t.Fatal(err)
	}
	d := auth.Digest
	approve := func(code string) {
		t.Helper()
		if err := s.ApproveOAuth(ctx, store.OAuthApproval{Key: d("key"), Client: "Claude", ClientDigest: d("client"), RedirectURI: "https://a.example/cb", Code: d(code), Challenge: "ch"}); err != nil {
			t.Fatal(err)
		}
	}
	x := func(token, client, n string) store.OAuthExchange {
		return store.OAuthExchange{Token: d(token), ClientDigest: d(client), RedirectURI: "https://a.example/cb", Challenge: "ch", Access: d("a" + n), Refresh: d("r" + n)}
	}
	// refused checks an exchange was refused and which MCP connections it ended.
	refused := func(what string, conns ...string) func([]store.MCPSession, error) {
		return func(ended []store.MCPSession, err error) {
			t.Helper()
			var got []string
			for _, m := range ended {
				got = append(got, m.ID)
			}
			if !errors.Is(err, store.ErrOAuthGrant) || !slices.Equal(got, conns) {
				t.Fatalf("%s: %v, ended %v", what, err, got)
			}
		}
	}
	// connected opens an MCP connection for the only grant.
	connected := func(id string) {
		t.Helper()
		list, err := s.OAuthGrants(ctx, project)
		if err != nil || len(list) != 1 {
			t.Fatalf("grants: %+v %v", list, err)
		}
		if _, err = s.CreateMCPSession(ctx, store.MCPSession{ID: id, ProjectID: project, Key: store.OAuthMCPKey(list[0].ID)}); err != nil {
			t.Fatal(err)
		}
	}
	works := func(token string, want bool) {
		t.Helper()
		p, _, err := s.AuthenticateOAuth(ctx, d(token))
		if want && (err != nil || p.ID != project) || !want && !errors.Is(err, contract.ErrUnauthorized) {
			t.Fatalf("access token %s: project %q, %v", token, p.ID, err)
		}
	}
	if err := s.ApproveOAuth(ctx, store.OAuthApproval{Key: d("other"), ClientDigest: d("client"), Code: d("c")}); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("unknown key: %v", err)
	}

	approve("c1")
	if list, err := s.OAuthGrants(ctx, project); err != nil || len(list) != 0 {
		t.Fatalf("a pending approval is listed: %v %v", list, err)
	}
	refused("another client's code")(s.ExchangeOAuthCode(ctx, x("c1", "other", "0")))
	wrong := x("c1", "client", "0")
	wrong.Challenge = "no"
	refused("wrong verifier")(s.ExchangeOAuthCode(ctx, wrong))
	wrong = x("c1", "client", "0")
	wrong.RedirectURI = "https://b.example/cb"
	refused("wrong redirect")(s.ExchangeOAuthCode(ctx, wrong))
	refused("code as refresh token")(s.RefreshOAuth(ctx, x("c1", "client", "0")))
	if _, err := s.ExchangeOAuthCode(ctx, x("c1", "client", "1")); err != nil {
		t.Fatal(err)
	}
	works("a1", true)
	works("r1", false)
	if _, err := s.Authenticate(ctx, d("a1")); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("an access token works as an API key: %v", err)
	}

	// Rotation: a retry within the grace works, a later replay ends the grant.
	if _, err := s.RefreshOAuth(ctx, x("r1", "client", "2")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshOAuth(ctx, x("r1", "client", "3")); err != nil {
		t.Fatalf("retried refresh: %v", err)
	}
	works("a2", true)
	works("a3", true)
	if _, err := conn.Exec(ctx, "UPDATE oauth_tokens SET used_at=used_at-interval '2 minutes' WHERE digest=$1", d("r1")); err != nil {
		t.Fatal(err)
	}
	connected("replayed")
	refused("replayed refresh token", "replayed")(s.RefreshOAuth(ctx, x("r1", "client", "4")))
	works("a3", false)

	approve("c2")
	if _, err := s.ExchangeOAuthCode(ctx, x("c2", "client", "5")); err != nil {
		t.Fatal(err)
	}
	connected("reused")
	refused("reused code", "reused")(s.ExchangeOAuthCode(ctx, x("c2", "client", "6")))
	works("a5", false)

	// Expiry.
	approve("c3")
	if _, err := s.ExchangeOAuthCode(ctx, x("c3", "client", "7")); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE oauth_tokens SET expires_at=now()-interval '1 second' WHERE digest=$1", d("a7")); err != nil {
		t.Fatal(err)
	}
	works("a7", false)
	if _, err := s.RefreshOAuth(ctx, x("r7", "client", "8")); err != nil {
		t.Fatal(err)
	}

	// Revoking ends the grant and its MCP connections, for its project only.
	list, err := s.OAuthGrants(ctx, project)
	if err != nil || len(list) != 1 || list[0].Client != "Claude" || list[0].KeyID != key.ID || time.Until(list[0].ExpiresAt) < 29*24*time.Hour {
		t.Fatalf("grants: %+v %v", list, err)
	}
	if _, err = s.CreateMCPSession(ctx, store.MCPSession{ID: "conn", ProjectID: project, Key: store.OAuthMCPKey(list[0].ID)}); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "other", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RevokeOAuthGrant(ctx, other, list[0].ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("another project revoked the grant: %v", err)
	}
	ended, err := s.RevokeOAuthGrant(ctx, project, list[0].ID)
	if err != nil || len(ended) != 1 || ended[0].ID != "conn" {
		t.Fatalf("revoke: %+v %v", ended, err)
	}
	works("a8", false)

	// Deleting the approving key ends what it approved.
	approve("c4")
	if _, err := s.ExchangeOAuthCode(ctx, x("c4", "client", "9")); err != nil {
		t.Fatal(err)
	}
	works("a9", true)
	if err := s.RevokeKey(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	works("a9", false)
}
