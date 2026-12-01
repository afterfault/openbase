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
	"github.com/afterfault/openbase/internal/seccomplog"
)

func main() { os.Exit(run()) }

// seccompLog is the sandbox debug reader the Docker runtime starts
// (OPENBASE_SANDBOX_DEBUG): it streams the host's seccomp denials as JSON.
func seccompLog() int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if err := seccomplog.Follow(ctx, "/dev/kmsg", "/proc", os.Stdout); err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error("seccomp log reader failed", "error", err.Error())
		return 1
	}
	return 0
}

func run() int {
	if len(os.Args) == 2 && os.Args[1] == "licenses" {
		fmt.Print(agent.Licenses())
		return 0
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if len(os.Args) == 2 && os.Args[1] == "seccomp-log" {
		return seccompLog()
	}
	if len(os.Args) == 2 && os.Args[1] == "firewall" {
		return agent.Firewall(os.Stderr)
	}
	if len(os.Args) == 2 && os.Args[1] == "host-addresses" {
		return agent.HostAddresses(os.Stdout, os.Stderr)
	}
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
