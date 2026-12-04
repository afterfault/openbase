// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localcli"
	"github.com/afterfault/openbase/internal/localsafe"
	"github.com/afterfault/openbase/internal/mcp"
)

// browserCommand runs openbase browser install | status | daemon.
func browserCommand(ctx context.Context, args []string, out io.Writer) error {
	const usage = "usage: openbase browser install | status"
	if len(args) != 1 {
		return errors.New(usage)
	}
	switch args[0] {
	case "install":
		_, err := local.Install(ctx, "", out)
		return err
	case "status":
		return browserStatus(ctx, out)
	case "daemon":
		// Started by local clients (openbase mcp); not for people.
		dir, err := local.Dir()
		if err != nil {
			return err
		}
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
		// The daemon also runs openbase b's commands, each caller in a
		// session of its own.
		host := localcli.NewHost(dir, logger)
		defer host.Close()
		// It holds the state-changing requests of every browser context
		// as the person's policy says (docs/local-mode.md); openbase b
		// pending lists them, and a person decides them on the screen.
		holds := localsafe.NewRegistry(dir)
		defer holds.Close()
		host.SetHolds(holds)
		err = local.RunDaemon(ctx, local.DaemonOptions{Dir: dir, Logger: logger, Log: os.Stderr, Run: host.Run, Safe: holds.Serve, Left: holds.Left, Guard: holds.Guard})
		if errors.Is(err, local.ErrDaemonRunning) {
			return nil
		}
		return err
	}
	return errors.New(usage)
}

func browserStatus(ctx context.Context, out io.Writer) error {
	f, err := local.Find()
	if err != nil {
		_, _ = fmt.Fprintf(out, "browser: none: %v\n", err)
	} else {
		_, _ = fmt.Fprintf(out, "browser: %s (%s)\n", f.Path, f.Kind)
	}
	dir, err := local.Dir()
	if err != nil {
		return err
	}
	c, err := local.Dial(ctx, local.ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		_, _ = fmt.Fprintln(out, "daemon: not running")
		return nil
	}
	defer c.Close()
	st, err := c.Status(ctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "daemon: pid %d, %d clients, socket %s\n", st.Pid, st.Clients-1, st.Socket)
	for _, in := range st.Browsers {
		_, _ = fmt.Fprintf(out, "  profile %s: pid %d, %d sessions, %s\n", in.Profile, in.Pid, in.Leases, in.Browser)
	}
	return nil
}

// mcpMode reads OPENBASE_MODE and decides where openbase mcp drives a
// browser (mcp.ChooseMode). remote is the server configuration, nil when
// none is configured.
func mcpMode(remote *config.Client) (mode, why string, err error) {
	setting := os.Getenv("OPENBASE_MODE")
	if setting == "" {
		setting = mcp.ModeAuto
	}
	if !slices.Contains(mcp.Modes, setting) {
		return "", "", fmt.Errorf("OPENBASE_MODE must be auto, local or remote, not %q", setting)
	}
	in := mcp.ModeInput{Setting: setting, GOOS: runtime.GOOS, Desktop: desktop(), Answers: answers}
	if remote != nil {
		in.RemoteURL = remote.URL
	}
	if setting == mcp.ModeAuto {
		_, in.BrowserErr = local.Find()
	}
	mode, why = mcp.ChooseMode(in)
	return mode, why, nil
}

// desktop reports a desktop session: Windows and macOS always, Linux and
// the BSDs with a display.
func desktop() bool {
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// answers reports whether an OpenBase server answers at base within a
// moment; it is only asked about loopback addresses.
func answers(base string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return false
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode < 500
}

// headedSetting reads OPENBASE_LOCAL_HEADED.
func headedSetting() (bool, error) {
	switch v := os.Getenv("OPENBASE_LOCAL_HEADED"); v {
	case "", "0", "false", "no":
		return false, nil
	case "1", "true", "yes":
		return true, nil
	default:
		return false, fmt.Errorf("OPENBASE_LOCAL_HEADED must be true or false, not %q", v)
	}
}
