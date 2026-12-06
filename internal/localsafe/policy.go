// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

// The person's policy is the least every browser context of the local
// browser is held with: openbase b's sessions, an MCP client's, and any
// other CDP client's. It lives in the daemon's own directory, which the
// person edits; a session can only make it stricter (Tighten).

// PolicyFile is the person's policy, in the daemon's directory
// (~/.openbase/local). Its format is session_create's safeActions; mode is
// required, and off holds nothing.
const PolicyFile = "safe-actions.json"

// HoldPolicy is what {"mode": "hold"} holds: what a server session in
// safe-action mode holds (every method but GET, HEAD and OPTIONS), for two
// minutes, then reject; approve_action cannot ask.
func HoldPolicy() *contract.SafeActions {
	n, _ := safeaction.Normalize(&contract.SafeActions{Mode: contract.SafeHold})
	return n
}

// LoadPolicy reads the person's policy in dir: nil, which holds nothing,
// without a file or when it is off. Holds are the person's to turn on, as
// a server's safe-action mode is the project's: a session can still ask
// for its own, which only tighten.
func LoadPolicy(dir string) (*contract.SafeActions, error) {
	p := filepath.Join(dir, PolicyFile)
	b, err := os.ReadFile(p) //nolint:gosec // the daemon's own directory, which the person owns
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the safe-action policy %s: %w", p, err)
	}
	var c contract.SafeActions
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, fmt.Errorf("the safe-action policy %s: %w", p, err)
	}
	if strings.TrimSpace(c.Mode) == "" {
		return nil, fmt.Errorf("the safe-action policy %s: mode must be hold, block or off", p)
	}
	n, err := safeaction.Normalize(&c)
	if err != nil {
		return nil, fmt.Errorf("the safe-action policy %s: %s", p, strings.TrimPrefix(err.Error(), "browserSettings.safeActions."))
	}
	return n, nil
}

// Tighten returns the settings a browser context is held with: floor, the
// person's policy (normalized; nil holds nothing), made stricter by req, a
// session's settings (nil: none). A request holds what either holds, and
// is blocked when either blocks: req's allow rules and mode off release
// nothing floor holds. mcpApprove and onTimeout approve stay only when
// floor has them and req, when given, asks for them too. eff carries no
// rules (the two policies classify apart); session is req normalized, nil
// when it holds nothing of its own. notes say what of req was not applied.
func Tighten(floor, req *contract.SafeActions) (eff, session *contract.SafeActions, notes []string, err error) {
	session, err = safeaction.Normalize(req)
	if err != nil {
		return nil, nil, nil, err
	}
	if req != nil && session == nil && floor != nil {
		notes = append(notes, "safeActions mode off does not turn off the person's safe-action policy ("+PolicyFile+")")
	}
	if session != nil {
		for _, r := range session.Rules {
			if r.Action == "allow" {
				notes = append(notes, "safeActions allow rules release nothing the person's safe-action policy ("+PolicyFile+") holds")
				break
			}
		}
	}
	switch {
	case floor == nil && session == nil:
		return nil, nil, notes, nil
	case session == nil:
		out := *floor
		out.Rules = nil
		return &out, nil, notes, nil
	}
	out := contract.SafeActions{Mode: contract.SafeHold, OnTimeout: "reject"}
	if session.Mode == contract.SafeBlock || floor != nil && floor.Mode == contract.SafeBlock {
		out.Mode = contract.SafeBlock
	}
	allowApprove := floor != nil && floor.OnTimeout == "approve"
	if session.OnTimeout == "approve" {
		if allowApprove {
			out.OnTimeout = "approve"
		} else {
			notes = append(notes, "safeActions onTimeout approve was not applied: the person's safe-action policy ("+PolicyFile+") does not allow it, so a request no one decides is rejected")
		}
	}
	if session.MCPApprove {
		if floor != nil && floor.MCPApprove {
			out.MCPApprove = true
		} else {
			notes = append(notes, "safeActions mcpApprove was not applied: the person's safe-action policy ("+PolicyFile+") does not allow it")
		}
	}
	out.TimeoutMS = session.TimeoutMS
	switch {
	case floor == nil:
	case req.TimeoutMS == 0:
		out.TimeoutMS = floor.TimeoutMS
	case out.OnTimeout == "approve" && floor.TimeoutMS > out.TimeoutMS:
		// A shorter wait before an automatic approve is looser.
		out.TimeoutMS = floor.TimeoutMS
	}
	return &out, session, notes, nil
}
