// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command openbase-agent runs one Chromium session inside its container.
// "openbase-agent licenses" prints its license and third-party notices.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/afterfault/openbase/internal/agent"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) == 2 && os.Args[1] == "licenses" {
		fmt.Print(agent.Licenses())
		return 0
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	var tokenPipe io.Reader
	if len(os.Args) == 2 && os.Args[1] == "--token-stdin" {
		tokenPipe = os.Stdin
	}
	cfg, err := config.ReadAgent(tokenPipe)
	if err != nil {
		logger.Error("invalid session configuration", "reason", err.Error())
		return contract.AgentExitConfigInvalid
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	return agent.Run(ctx, cfg, logger)
}
