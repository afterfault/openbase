package session

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// egressLaunch gives every session the egress proxy unless the operator turned
// it off, with the session's own routes when it has any.
func (s *Service) egressLaunch(r store.Session, cfg *contract.SessionConfig) error {
	if s.cfg.EgressDisabled {
		return nil
	}
	e := &contract.Egress{}
	if len(r.Egress) > 0 {
		key, err := blob.DeriveKey(s.cfg.SecretKey, "egress v1")
		if err != nil {
			return err
		}
		plain, err := blob.Open(key, bytes.NewReader(r.Egress))
		if err != nil {
			return err
		}
		b, err := io.ReadAll(plain)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, e); err != nil {
			return err
		}
	}
	e.Allow = s.cfg.EgressAllow
	e.UsageURL = s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/usage"
	cfg.Egress = e
	return nil
}
