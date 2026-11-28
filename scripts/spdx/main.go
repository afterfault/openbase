// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command spdx enforces the repository's license layout (LICENSE and
// docs/licensing.md): every source file carries the SPDX identifier of the
// part of the tree it lives in, Apache-2.0 code never imports AGPL-3.0 code,
// and package manifests declare the same license as their directory.
//
//	go run ./scripts/spdx         # check; exit status 1 on any problem
//	go run ./scripts/spdx -fix    # also add missing headers
//
// -fix only adds headers that are missing. A header that names the wrong
// license is reported, never rewritten: moving code between licenses is a
// decision for a person, not a script.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

func main() {
	fix := flag.Bool("fix", false, "add missing SPDX headers")
	flag.Parse()
	if err := run(context.Background(), *fix, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "spdx:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, fix bool, out io.Writer) error {
	git, err := safeexec.Fixed("git")
	if err != nil {
		return err
	}
	top, err := git.Command(ctx, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("find the repository root: %w", err)
	}
	root := strings.TrimSpace(string(top))
	files, err := listFiles(ctx, root)
	if err != nil {
		return err
	}
	res, err := Check(root, files, Options{Fix: fix, Year: time.Now().Year()})
	if err != nil {
		return err
	}
	for _, f := range res.Fixed {
		_, _ = fmt.Fprintf(out, "added header: %s\n", f)
	}
	for _, p := range res.Problems {
		_, _ = fmt.Fprintln(out, p)
	}
	_, _ = fmt.Fprintf(out, "spdx: %d source files checked, %d manifests checked, %d problems\n", res.Sources, res.Manifests, len(res.Problems))
	if len(res.Problems) > 0 {
		return errors.New("license layout check failed; see docs/licensing.md (run make license-fix to add missing headers)")
	}
	return nil
}

// listFiles returns tracked files plus untracked ones that are not ignored,
// so a new file is checked before it is committed. Paths use forward slashes.
func listFiles(ctx context.Context, root string) ([]string, error) {
	git, err := safeexec.Fixed("git")
	if err != nil {
		return nil, err
	}
	cmd := git.Command(ctx, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	seen := map[string]bool{}
	for _, f := range bytes.Split(b, []byte{0}) {
		if s := string(f); s != "" && !seen[s] {
			seen[s] = true
			files = append(files, s)
		}
	}
	return files, nil
}
