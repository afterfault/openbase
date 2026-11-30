// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Challenge webhook events (docs/stealth.md).
const (
	EventChallengeDetected = "session.challenge.detected"
	EventChallengeResolved = "session.challenge.resolved"
)

// Challenges asks a running session's agent for the CAPTCHAs and bot
// challenges on its pages now; screenshots adds a JPEG of each page.
func (s *Service) Challenges(ctx context.Context, r store.Session, screenshots bool) ([]contract.Challenge, error) {
	if r.Status != store.Running || r.AgentURL == "" {
		return nil, contract.ErrNotRunning
	}
	path := contract.AgentPathChallenges
	if screenshots {
		path += "?screenshots=1"
	}
	resp, err := s.agentRequest(ctx, r, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agent challenges returned HTTP %d", resp.StatusCode)
	}
	var list contract.ChallengeList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&list); err != nil {
		return nil, err
	}
	return list.Challenges, nil
}

// ChallengesReported emits the webhooks for an agent's challenge report.
// The events carry each challenge without its screenshot, which
// GET /v1/x/sessions/{id}/challenges?screenshots=1 returns.
func (s *Service) ChallengesReported(project, sessionID string, v contract.ChallengeReport) {
	for _, list := range []struct {
		event string
		items []contract.Challenge
	}{{EventChallengeDetected, v.Detected}, {EventChallengeResolved, v.Resolved}} {
		for _, c := range list.items {
			c.Screenshot = ""
			s.emit(project, list.event, map[string]any{"sessionId": sessionID, "challenge": c})
		}
	}
}
