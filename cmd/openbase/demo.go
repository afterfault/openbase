// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/demo"
	"github.com/afterfault/openbase/internal/version"
)

const demoUsage = "usage: openbase demo [--json]"

// demoCommand runs openbase demo against the configured server.
func demoCommand(ctx context.Context, args []string, out io.Writer) error {
	f := cliFlags("demo")
	asJSON := f.Bool("json", false, "print the timings as JSON")
	if pos, err := parseArgs(f, args); err != nil || len(pos) != 0 {
		return errors.New(demoUsage)
	}
	c, err := config.LoadClient()
	if err != nil {
		return err
	}
	tty := isTerminal(out)
	r := demo.NewRenderer(out, *asJSON, tty, tty && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb")
	_, err = demo.Run(ctx, demo.Options{Base: c.URL, Key: c.APIKey.Reveal(), Version: version.Version, Out: r})
	if errors.Is(err, demo.ErrFailed) {
		return errReported
	}
	return err
}

// errReported is an error the command has already shown; main exits 1
// without printing it again.
var errReported = errors.New("failed")

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
