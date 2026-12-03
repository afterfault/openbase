// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exit"
)

// noExit is the egress.exit value that asks for no home exit: the session
// browses from the server's address even where a client would add its
// default exit. No home exit can take this name.
const noExit = "none"

// exitParam adds egress.exit to the session's egress settings. An exit
// carries every connection of the session, so it cannot be combined with
// proxies, and it needs the egress proxy.
func exitParam(cfg config.Config, e *contract.Egress, req *struct{ Exit string }) (*contract.Egress, error) {
	if req == nil || req.Exit == "" || req.Exit == noExit {
		return e, nil
	}
	if !exit.ValidName(req.Exit) {
		return nil, bad("egress.exit must name a home exit: lowercase letters, digits and dashes")
	}
	if cfg.EgressDisabled {
		return nil, bad("egress.exit needs the egress proxy, which this server disables")
	}
	if e == nil {
		e = &contract.Egress{}
	}
	if len(e.Routes) > 0 {
		return nil, bad("egress.exit cannot be combined with proxies: the home exit carries all of the session's traffic")
	}
	e.Exit = req.Exit
	return e, nil
}

// checkExit refuses a session naming a home exit its project does not have.
// An exit that exists but is offline is accepted: the session's connections
// fail until it comes online, and never leave from the server's address.
func (a *API) checkExit(ctx context.Context, projectID string, v createRequest) error {
	if v.Egress == nil || v.Egress.Exit == "" || v.Egress.Exit == noExit {
		return nil
	}
	_, err := a.db.ExitByName(ctx, projectID, v.Egress.Exit)
	if errors.Is(err, contract.ErrNotFound) {
		return bad(fmt.Sprintf("egress.exit: this project has no home exit named %q; pair one with openbase exit", v.Egress.Exit))
	}
	return err
}
