// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func (s *Service) target(r store.Session, err error) (contract.SessionTarget, error) {
	if err != nil {
		return contract.SessionTarget{}, err
	}
	if r.Status != store.Running {
		return contract.SessionTarget{}, contract.ErrNotRunning
	}
	t := contract.SessionTarget{SessionID: r.ID, ProjectID: r.ProjectID, KeepAlive: r.KeepAlive, AgentURL: r.AgentURL, AgentToken: s.signer.AgentToken(r.ID), Paused: r.PausedAt != nil}
	// The gateway filters CDP commands that would bypass the policy, so a
	// policy it cannot read keeps the client out.
	e, err := s.openEgress(r)
	if err != nil {
		return contract.SessionTarget{}, errors.New("session egress settings unreadable")
	}
	t.Navigation = e.Navigation
	return t, nil
}

// ResolveSigningKey authenticates the gateway form of a running session.
func (s *Service) ResolveSigningKey(ctx context.Context, key string) (contract.SessionTarget, error) {
	id, err := s.signer.VerifySigningKey(key)
	if err != nil {
		return contract.SessionTarget{}, err
	}
	return s.target(s.db.Lookup(ctx, id))
}

// ResolveAPIKey authenticates the legacy connect form and enforces project ownership.
func (s *Service) ResolveAPIKey(ctx context.Context, key, id string) (contract.SessionTarget, error) {
	p, err := s.db.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		return contract.SessionTarget{}, err
	}
	return s.target(s.db.Get(ctx, p.ID, id))
}
func (s *Service) agent(ctx context.Context, id, base, path string, dst any) error {
	_, err := s.agentGet(ctx, id, base, path, dst)
	return err
}

// agentGet is agent that also returns the response's headers.
func (s *Service) agentGet(ctx context.Context, id, base, path string, dst any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.signer.AgentToken(id))
	resp, err := s.http.Do(req) // #nosec G704 -- address comes from trusted Docker IPAM, redirects disabled.
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("agent is unavailable")
	}
	if dst != nil {
		return resp.Header, json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(dst)
	}
	return resp.Header, nil
}

// Info gets current page targets from a running session's own agent.
func (s *Service) Info(ctx context.Context, r store.Session) (contract.AgentInfo, error) {
	var info contract.AgentInfo
	if r.Status != store.Running {
		return info, contract.ErrNotRunning
	}
	err := s.agent(ctx, r.ID, r.AgentURL, contract.AgentPathInfo, &info)
	return info, err
}
