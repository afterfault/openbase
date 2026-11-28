// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/verify"
)

const verifyUsage = `usage: openbase verify CHECK_FILE [--url URL] [--out DIR] [--sha SHA] [--allow-origin ORIGIN]...
         [--env NAME]... [--allow-scripts] [--export-recording] [--confirm-unscanned] [--json]
       openbase verify comment --proof DIR --id ID [--artifact-url URL] [--link NAME=URL]... [--out FILE]
       openbase verify comment --exit-code 2|3|4 --sha SHA --id ID [--out FILE]

Runs a check file (YAML or JSON steps: goto, click, fill, expect, screenshot,
wait, script) in an OpenBase browser session and writes a proof folder:
screenshots, steps.json, timings.json, console-errors.json,
network-failures.json and a pr-proof manifest.json. See docs/verify.md.

Exit status: 0 every claim passed; 1 a claim failed (the proof is written);
2 usage or an invalid check file; 3 the check could not run; 4 the proof was
refused because a file in it looked like it held a secret (nothing written).`

// Exit statuses of openbase verify.
const (
	verifyFailed  = 1
	verifyUsageOK = 2
	verifyNoRun   = 3
	verifyRefused = 4
)

// exitError ends the command with a status other than 1. msg, when set, is
// printed to stderr.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// shaPattern matches what pr-proof accepts as a commit id.
var shaPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func verifyCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "comment" {
		return verifyComment(args[1:], out)
	}
	f := cliFlags("verify")
	var o verify.Options
	var origins, envs stringList
	var asJSON bool
	target := f.String("url", "", "the URL to check (default: the check file's url)")
	f.StringVar(&o.Out, "out", "proof", "proof folder to create")
	f.StringVar(&o.SHA, "sha", "", "commit the proof is for (default: git rev-parse HEAD)")
	f.Var(&origins, "allow-origin", "another origin goto may open")
	f.Var(&envs, "env", "an environment variable fill steps may type")
	f.BoolVar(&o.AllowScripts, "allow-scripts", false, "run the check's script steps")
	f.BoolVar(&o.ExportRecording, "export-recording", false, "save the session's recorded events in the proof")
	f.BoolVar(&o.ConfirmUnscanned, "confirm-unscanned", false, "accept proof files the secret scan can't read")
	f.BoolVar(&asJSON, "json", false, "print the result as JSON")
	pos, err := parseArgs(f, args)
	if err != nil || len(pos) != 1 {
		return &exitError{verifyUsageOK, verifyUsage}
	}
	fail := func(code int, err error) error {
		if asJSON {
			_ = json.NewEncoder(out).Encode(map[string]any{"ok": false, "exitCode": code, "error": err.Error()})
		}
		return &exitError{code, "openbase verify: " + err.Error()}
	}
	o.CheckPath = pos[0]
	data, err := readLimited(o.CheckPath)
	if err != nil {
		return fail(verifyUsageOK, err)
	}
	if o.Check, err = verify.Parse(data); err != nil {
		return fail(verifyUsageOK, err)
	}
	o.Target = *target
	if o.Target == "" {
		o.Target = o.Check.URL
	}
	if o.Target == "" {
		return fail(verifyUsageOK, errors.New("give --url or a url in the check file"))
	}
	for _, s := range origins {
		v, err := verify.ParseOrigin(s)
		if err != nil {
			return fail(verifyUsageOK, err)
		}
		o.AllowOrigins = append(o.AllowOrigins, v)
	}
	o.Env = map[string]secret.Secret{}
	for _, name := range envs {
		v, ok := os.LookupEnv(name)
		if !ok {
			return fail(verifyUsageOK, fmt.Errorf("--env %s: it is not set", name))
		}
		o.Env[name] = secret.New(v)
	}
	if o.SHA == "" {
		git, err := safeexec.Fixed("git")
		if err != nil {
			return fail(verifyUsageOK, errors.New("git is not installed; pass --sha"))
		}
		b, err := git.Command(ctx, "rev-parse", "HEAD").Output()
		if err != nil {
			return fail(verifyUsageOK, errors.New("not in a git checkout; pass --sha"))
		}
		o.SHA = strings.TrimSpace(string(b))
	}
	if o.SHA = strings.ToLower(o.SHA); !shaPattern.MatchString(o.SHA) {
		return fail(verifyUsageOK, errors.New("--sha must be a commit id"))
	}
	if _, err = verify.Preflight(o); err != nil {
		return fail(verifyUsageOK, err)
	}
	c, err := config.LoadClient()
	if err != nil {
		return fail(verifyNoRun, err)
	}
	o.Base, o.Key = c.URL, c.APIKey
	o.Log = os.Stderr
	res, err := verify.Run(ctx, o)
	var refusal *verify.Refusal
	switch {
	case errors.As(err, &refusal):
		return fail(verifyRefused, err)
	case errors.Is(err, verify.ErrFailed):
	case err != nil:
		return fail(verifyNoRun, err)
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if eerr := enc.Encode(res); eerr != nil {
			return eerr
		}
	} else {
		for _, cl := range res.Claims {
			line := fmt.Sprintf("[%s] %s", strings.ToUpper(cl.Result), cl.Claim)
			if cl.Error != "" {
				line += ": " + cl.Error
			}
			_, _ = fmt.Fprintln(out, line)
		}
		_, _ = fmt.Fprintf(out, "Proof written to %s (%d console errors, %d failed requests, %.1f s)\n", res.Proof, res.ConsoleErrors, res.FailedRequests, res.TotalMS/1000)
	}
	if err != nil {
		return &exitError{code: verifyFailed}
	}
	return nil
}

func verifyComment(args []string, out io.Writer) error {
	f := cliFlags("verify comment")
	var o verify.CommentOptions
	var links stringList
	var file, sha string
	var code int
	f.StringVar(&o.Dir, "proof", "", "proof folder")
	f.IntVar(&code, "exit-code", 0, "the exit status of a run that wrote no proof (2, 3 or 4)")
	f.StringVar(&sha, "sha", "", "with --exit-code: the commit the run was for")
	f.StringVar(&o.ID, "id", "", "identifies this check's comment")
	f.StringVar(&o.ArtifactURL, "artifact-url", "", "where the proof folder can be downloaded")
	f.Var(&links, "link", "NAME=URL: where one proof file can be opened")
	f.StringVar(&file, "out", "", "write the comment to this regular file (replaced atomically) instead of stdout")
	pos, err := parseArgs(f, args)
	if err != nil || len(pos) != 0 || o.ID == "" || (o.Dir == "") == (code == 0) {
		return &exitError{verifyUsageOK, verifyUsage}
	}
	var md string
	if code != 0 {
		md, err = verify.NoProofComment(o.ID, strings.ToLower(sha), code)
	} else {
		if o.Links, err = verify.ParseLinks(links); err != nil {
			return &exitError{verifyUsageOK, err.Error()}
		}
		md, err = verify.Comment(o)
	}
	if err != nil {
		return &exitError{verifyUsageOK, "openbase verify comment: " + err.Error()}
	}
	if file != "" {
		// The file is replaced through a rename, so a device, a FIFO or a
		// symlink there would be replaced rather than written to: refuse it.
		if st, err := os.Lstat(file); err == nil && !st.Mode().IsRegular() {
			return &exitError{verifyUsageOK, "openbase verify comment: --out " + file + " is not a regular file; leave out --out to write to stdout"}
		}
		return safefile.WriteAtomic(file, []byte(md), 0o644) // a PR comment, published
	}
	_, err = io.WriteString(out, md)
	return err
}

func readLimited(p string) ([]byte, error) {
	f, err := os.Open(p) // #nosec G304 G703 -- the check file the user names
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, verify.MaxCheckBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > verify.MaxCheckBytes {
		return nil, fmt.Errorf("%s is over %d bytes", p, verify.MaxCheckBytes)
	}
	return b, nil
}
