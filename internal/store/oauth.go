// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// How long the built-in sign-in's credentials last.
const (
	OAuthCodeTTL    = time.Minute
	OAuthAccessTTL  = time.Hour
	OAuthRefreshTTL = 30 * 24 * time.Hour
	// OAuthRefreshGrace is how long a used refresh token still answers: a
	// client that lost the response, or refreshed twice at once, retries.
	// Later use is a replay and ends the grant.
	OAuthRefreshGrace = time.Minute
)

// ErrOAuthGrant is a code or refresh token that is unknown, expired, used
// or another client's.
var ErrOAuthGrant = errors.New("the code or refresh token is not valid")

// OAuthGrant is an assistant a person let use a project's MCP endpoint.
type OAuthGrant struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"projectId"`
	KeyID       string    `json:"keyId"`
	Client      string    `json:"client"`
	RedirectURI string    `json:"redirectUri"`
	ConnectedAt time.Time `json:"connectedAt"`
	LastUsedAt  time.Time `json:"lastUsedAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// OAuthMCPKey is the API key id the MCP connections of a grant carry: it
// stays the same when the grant's tokens rotate.
func OAuthMCPKey(grant string) string { return "oauth:" + grant }

// OAuthApproval is what a person approved on the consent page.
type OAuthApproval struct {
	Key          []byte // digest of the project API key they approved with
	Client       string
	ClientDigest []byte
	RedirectURI  string
	Code         []byte // digest
	Challenge    string // PKCE S256
}

// ApproveOAuth records an approval and its one-time code. A key of no
// project is contract.ErrUnauthorized.
func (s *Store) ApproveOAuth(ctx context.Context, a OAuthApproval) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM oauth_grants WHERE expires_at<now()"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM oauth_tokens WHERE expires_at<now()"); err != nil {
			return err
		}
		expires := time.Now().Add(OAuthCodeTTL)
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO oauth_grants(project_id,key_id,client,client_digest,redirect_uri,expires_at)
			SELECT k.project_id,k.id,$2,$3,$4,$5 FROM api_keys k JOIN projects p ON p.id=k.project_id WHERE k.digest=$1 AND `+notDeleting+" RETURNING id",
			a.Key, a.Client, a.ClientDigest, a.RedirectURI, expires).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return contract.ErrUnauthorized
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO oauth_tokens(digest,grant_id,kind,challenge,expires_at) VALUES($1,$2,'code',$3,$4)", a.Code, id, a.Challenge, expires)
		return err
	})
}

// OAuthExchange trades a code or refresh token for new tokens. All fields
// but the plain ones are digests.
type OAuthExchange struct {
	Token, ClientDigest []byte
	// RedirectURI and Challenge must match the approval's (codes only).
	RedirectURI, Challenge string
	Access, Refresh        []byte // the new tokens
}

// ExchangeOAuthCode uses a one-time code. A second use ends the grant and
// returns its MCP connections with ErrOAuthGrant, as RevokeOAuthGrant does.
func (s *Store) ExchangeOAuthCode(ctx context.Context, x OAuthExchange) ([]MCPSession, error) {
	return s.exchangeOAuth(ctx, "code", x, 0)
}

// RefreshOAuth uses a refresh token. Use after OAuthRefreshGrace of the
// first ends the grant, as a second use of a code does.
func (s *Store) RefreshOAuth(ctx context.Context, x OAuthExchange) ([]MCPSession, error) {
	return s.exchangeOAuth(ctx, "refresh", x, OAuthRefreshGrace)
}

func (s *Store) exchangeOAuth(ctx context.Context, kind string, x OAuthExchange, grace time.Duration) ([]MCPSession, error) {
	var ended []MCPSession
	refused := false // the transaction still commits: a replay deletes the grant
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var grant, project, redirect, challenge string
		var replay bool
		// The grant's lock serialises exchanges of its tokens.
		err := tx.QueryRow(ctx, `SELECT g.id,g.project_id,g.redirect_uri FROM oauth_grants g WHERE g.client_digest=$3
			AND g.id=(SELECT grant_id FROM oauth_tokens WHERE digest=$1 AND kind=$2) FOR UPDATE`,
			x.Token, kind, x.ClientDigest).Scan(&grant, &project, &redirect)
		if err == nil {
			err = tx.QueryRow(ctx, `SELECT challenge,coalesce(used_at < clock_timestamp()-make_interval(secs=>$3),false)
				FROM oauth_tokens WHERE digest=$1 AND kind=$2 AND expires_at>now()`, x.Token, kind, grace.Seconds()).Scan(&challenge, &replay)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		if replay {
			refused = true
			ended, err = endOAuthGrant(ctx, tx, project, grant)
			return err
		}
		if kind == "code" && (redirect != x.RedirectURI || challenge != x.Challenge) {
			refused = true
			return nil
		}
		if _, err = tx.Exec(ctx, "UPDATE oauth_tokens SET used_at=coalesce(used_at,clock_timestamp()) WHERE digest=$1", x.Token); err != nil {
			return err
		}
		now := time.Now()
		if _, err = tx.Exec(ctx, "INSERT INTO oauth_tokens(digest,grant_id,kind,expires_at) VALUES($1,$2,'access',$3),($4,$2,'refresh',$5)",
			x.Access, grant, now.Add(OAuthAccessTTL), x.Refresh, now.Add(OAuthRefreshTTL)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE oauth_grants SET connected_at=coalesce(connected_at,now()),last_used_at=now(),expires_at=$2 WHERE id=$1", grant, now.Add(OAuthRefreshTTL))
		return err
	})
	if err == nil && refused {
		err = ErrOAuthGrant
	}
	return ended, err
}

// AuthenticateOAuth returns the project and grant of an access token's
// digest.
func (s *Store) AuthenticateOAuth(ctx context.Context, digest []byte) (Project, string, error) {
	var grant, project string
	var stale bool
	err := s.db.QueryRow(ctx, `SELECT g.id,g.project_id,g.last_used_at<now()-interval '1 minute' FROM oauth_tokens t JOIN oauth_grants g ON g.id=t.grant_id
		WHERE t.digest=$1 AND t.kind='access' AND t.expires_at>now()`, digest).Scan(&grant, &project, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, "", contract.ErrUnauthorized
	}
	if err != nil {
		return Project{}, "", err
	}
	p, err := s.ProjectByID(ctx, project)
	if errors.Is(err, contract.ErrNotFound) {
		return Project{}, "", contract.ErrUnauthorized
	}
	if err == nil && stale {
		_, err = s.db.Exec(ctx, "UPDATE oauth_grants SET last_used_at=now() WHERE id=$1", grant)
	}
	return p, grant, err
}

// OAuthGrants lists the assistants connected to a project, oldest first.
func (s *Store) OAuthGrants(ctx context.Context, project string) ([]OAuthGrant, error) {
	rows, err := s.db.Query(ctx, `SELECT id,project_id,key_id,client,redirect_uri,connected_at,last_used_at,expires_at FROM oauth_grants
		WHERE project_id=$1 AND connected_at IS NOT NULL AND expires_at>now() ORDER BY connected_at,id`, project)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OAuthGrant])
	if list == nil {
		list = []OAuthGrant{}
	}
	return list, err
}

// RevokeOAuthGrant ends a project's grant and its MCP connections, which it
// returns so the caller ends their runs and browsers.
func (s *Store) RevokeOAuthGrant(ctx context.Context, project, id string) ([]MCPSession, error) {
	var ended []MCPSession
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		ended, err = endOAuthGrant(ctx, tx, project, id)
		return err
	})
	return ended, err
}

func endOAuthGrant(ctx context.Context, tx pgx.Tx, project, id string) ([]MCPSession, error) {
	tag, err := tx.Exec(ctx, "DELETE FROM oauth_grants WHERE id=$1 AND project_id=$2", id, project)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, contract.ErrNotFound
	}
	rows, err := tx.Query(ctx, "DELETE FROM mcp_sessions WHERE project_id=$1 AND key_id=$2 RETURNING "+mcpSessionCols, project, OAuthMCPKey(id))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MCPSession, error) { return scanMCPSession(r) })
}
