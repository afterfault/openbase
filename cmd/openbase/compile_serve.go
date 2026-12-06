// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/afterfault/openbase/internal/api"
	obcdp "github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/compile"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// compileService builds the service that compiles runs and runs compiled
// functions in sessions of this server.
// It also returns the browser driver it shares with the MCP server.
func compileService(cfg config.Config, db *store.Store, a *api.API, svc *session.Service, logger *slog.Logger) (*compile.Service, *obcdp.Driver, error) {
	driver := obcdp.NewDriver(svc.BrowserEndpoint, logger)
	s := &compile.Service{
		DB:     db,
		Driver: driver,
		Create: func(ctx context.Context, p store.Project, hold bool) (store.Session, error) {
			raw := json.RawMessage(`{}`)
			if hold {
				raw = json.RawMessage(`{"browserSettings":{"safeActions":{"mode":"hold"}}}`)
			}
			return a.CreateSession(ctx, p, raw, "", "compiled")
		},
		Release: func(ctx context.Context, project, id string) {
			_, _ = svc.Release(ctx, project, id)
		},
		Log: logger,
	}
	if cfg.CompileRepairCommand != "" {
		prog, err := safeexec.OptIn(cfg.CompileRepairCommand, "OPENBASE_COMPILE_REPAIR_COMMAND repairs compiled-function steps")
		if err != nil {
			return nil, nil, err
		}
		s.Command = &compile.CommandRepairer{Program: prog, Args: cfg.CompileRepairArgs, Env: cfg.CompileRepairEnv,
			Slots: make(chan struct{}, cfg.CompileRepairConcurrency)}
		s.CommandProjects = cfg.CompileRepairProjects
	}
	return s, driver, nil
}
