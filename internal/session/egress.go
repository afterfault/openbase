// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// openEgress unseals the session's egress settings; a session without any
// gets an empty value.
func (s *Service) openEgress(r store.Session) (*contract.Egress, error) {
	e := &contract.Egress{}
	if len(r.Egress) == 0 {
		return e, nil
	}
	key, err := blob.DeriveKey(s.cfg.SecretKey, "egress v1")
	if err != nil {
		return nil, err
	}
	plain, err := blob.Open(key, bytes.NewReader(r.Egress))
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(plain)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, err
	}
	return e, nil
}

// egressLaunch gives every session the egress proxy unless the operator turned
// it off, with the session's own routes and navigation policy when it has any.
func (s *Service) egressLaunch(r store.Session, cfg *contract.SessionConfig) error {
	if s.cfg.EgressDisabled {
		if len(r.Egress) > 0 {
			// Created before the operator turned the proxy off: its routes or
			// navigation policy cannot be enforced, so it must not start.
			e, err := s.openEgress(r)
			if err != nil {
				return err
			}
			if e.Navigation != nil || len(e.Routes) > 0 || len(e.AllowedDomains) > 0 || e.Diet != "" {
				return errors.New("session egress settings need the egress proxy, which is disabled")
			}
		}
		return nil
	}
	e, err := s.openEgress(r)
	if err != nil {
		return err
	}
	e.Allow = s.cfg.EgressAllow
	e.UsageURL = s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/usage"
	e.ViolationsURL = s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/navigation-violations"
	cfg.Egress = e
	return nil
}
