// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/afterfault/openbase/internal/runtime/modal"
)

// modalCommand builds the Modal browser image and sweeps sandboxes
// (docs/runtimes/modal.md). The Modal token comes from MODAL_TOKEN_ID and
// MODAL_TOKEN_SECRET.
func modalCommand(ctx context.Context, args []string, out io.Writer) error {
	const usage = "usage: openbase modal image --agent PATH [--dockerfile FILE] [--root DIR] [--force] | openbase modal sweep (--run ID | --all)"
	if len(args) == 0 {
		return errors.New(usage)
	}
	env := os.Getenv("OPENBASE_MODAL_ENVIRONMENT")
	app := getenv("OPENBASE_MODAL_APP", "openbase-sessions")
	switch args[0] {
	case "image":
		fs := flag.NewFlagSet("modal image", flag.ContinueOnError)
		agent := fs.String("agent", "", "openbase-agent binary for linux/amd64 (CGO_ENABLED=0 go build ./cmd/openbase-agent)")
		dockerfile := fs.String("dockerfile", "images/browser/Dockerfile", "browser Dockerfile")
		root := fs.String("root", ".", "build context (the repository root)")
		force := fs.Bool("force", false, "rebuild even when an image with the same content hash exists")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *agent == "" {
			return errors.New(usage)
		}
		f, err := os.Open(*dockerfile)
		if err != nil {
			return err
		}
		rec, err := modal.ParseDockerfile(f, *root, "runtime", map[string]string{"/openbase-agent": *agent})
		_ = f.Close()
		if err != nil {
			return err
		}
		api, err := modal.Connect(ctx, env, app, slog.Default())
		if err != nil {
			return err
		}
		defer api.Close()
		ref, id, built, err := modal.BuildImage(ctx, api, rec, *force)
		if err != nil {
			return err
		}
		state := "exists"
		if built {
			state = "built"
		}
		// The image ID pins the exact image: a name can be republished by
		// anyone with access to the workspace.
		_, err = fmt.Fprintf(out, "%s %s (%s)\nOPENBASE_MODAL_IMAGE=%s\n", ref, id, state, id)
		return err
	case "sweep":
		fs := flag.NewFlagSet("modal sweep", flag.ContinueOnError)
		run := fs.String("run", "", "only sandboxes of this run tag")
		all := fs.Bool("all", false, "every sandbox of the installation, live sessions included")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if (*run == "") == !*all {
			return errors.New("modal sweep: pass --run <tag>, or --all to end every sandbox of the installation, live sessions included")
		}
		api, err := modal.Connect(ctx, env, app, slog.Default())
		if err != nil {
			return err
		}
		defer api.Close()
		n, err := modal.Sweep(ctx, api, getenv("OPENBASE_MODAL_INSTALLATION", "openbase"), *run)
		fmt.Fprintf(out, "terminated %d sandboxes\n", n) //nolint:errcheck // best-effort report
		return err
	}
	return errors.New(usage)
}

func getenv(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}
