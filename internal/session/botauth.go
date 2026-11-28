// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// botAuthLaunch tells the agent to sign the session's requests and where to
// fetch its key.
func (s *Service) botAuthLaunch(r store.Session, cfg *contract.SessionConfig) {
	b := r.BotAuth
	if b == nil {
		return
	}
	cfg.BotAuth = &contract.BotAuth{KeyURL: s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/botauth-key",
		SignatureAgent: b.SignatureAgent, Format: b.Format, All: b.All, Hosts: b.Hosts, InsecureHTTP: s.cfg.BotAuthInsecureHTTP}
}
