// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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

const verifyUsage = `usage: openbase verify CHECK_FILE... [--url URL] [--out DIR] [--sha SHA] [--allow-origin ORIGIN]...
         [--env NAME]... [--allow-scripts] [--parallel N] [--fork-from SESSION_ID]
         [--export-recording] [--confirm-unscanned] [--json]
       openbase verify check-proof DIR [--public-key FILE] [--json]
       openbase verify comment --proof DIR --id ID [--artifact-url URL] [--link NAME=URL]... [--out FILE]
       openbase verify comment --exit-code 2|3|4 --sha SHA --id ID [--out FILE]

Runs check files (YAML or JSON steps: goto, click, fill, expect, screenshot,
wait, script) in OpenBase browser sessions and writes a proof folder:
screenshots, video.mp4, network.har, trace.json, steps.json, timings.json,
console-errors.json, network-failures.json and a pr-proof manifest.json
holding every file's SHA-256. A check over several viewports or matrix
entries runs each in its own session, in parallel. check-proof checks a
proof folder against its manifest and, with --public-key, the manifest's
signature. See docs/verify.md.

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
	if len(args) > 0 && args[0] == "check-proof" {
		return verifyCheckProof(args[1:], out)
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
	f.IntVar(&o.Parallel, "parallel", 4, "the most sessions to run at once")
	f.StringVar(&o.ForkFrom, "fork-from", "", "start each run as a fork of this running session (its login and tabs)")
	f.BoolVar(&asJSON, "json", false, "print the result as JSON")
	pos, err := parseArgs(f, args)
	if err != nil || len(pos) == 0 || len(pos) > 20 {
		return &exitError{verifyUsageOK, verifyUsage}
	}
	fail := func(code int, err error) error {
		if asJSON {
			_ = json.NewEncoder(out).Encode(map[string]any{"ok": false, "exitCode": code, "error": err.Error()})
		}
		return &exitError{code, "openbase verify: " + err.Error()}
	}
	for _, p := range pos {
		data, err := readLimited(p)
		if err != nil {
			return fail(verifyUsageOK, err)
		}
		c, err := verify.Parse(data)
		if err != nil {
			if len(pos) > 1 {
				err = fmt.Errorf("%s: %w", p, err)
			}
			return fail(verifyUsageOK, err)
		}
		if *target == "" && c.URL == "" {
			return fail(verifyUsageOK, errors.New("give --url or a url in the check file"))
		}
		o.Checks = append(o.Checks, verify.CheckInput{Check: c, Path: p, Target: *target})
	}
	if o.Parallel < 1 || o.Parallel > verify.MaxParallel {
		return fail(verifyUsageOK, fmt.Errorf("--parallel must be between 1 and %d", verify.MaxParallel))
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

// verifyCheckProof checks a proof folder against its manifest's digests.
func verifyCheckProof(args []string, out io.Writer) error {
	f := cliFlags("verify check-proof")
	var asJSON bool
	var keyFile string
	f.BoolVar(&asJSON, "json", false, "print the result as JSON")
	f.StringVar(&keyFile, "public-key", "", "an Ed25519 public key (PEM, or base64): the manifest must be signed with its private key")
	pos, err := parseArgs(f, args)
	if err != nil || len(pos) != 1 {
		return &exitError{verifyUsageOK, verifyUsage}
	}
	var v verify.Verifier
	if keyFile != "" {
		pub, err := readPublicKey(keyFile)
		if err != nil {
			return &exitError{verifyUsageOK, "openbase verify check-proof: --public-key: " + err.Error()}
		}
		v = verify.Ed25519Verifier{Key: pub}
	}
	res, err := verify.CheckProof(pos[0], v)
	if asJSON {
		v := map[string]any{"ok": err == nil}
		if res != nil {
			v["files"], v["signed"], v["signatureChecked"] = res.Files, res.Signed, res.SignatureChecked
		}
		if err != nil {
			v["error"] = err.Error()
		}
		_ = json.NewEncoder(out).Encode(v)
	}
	switch {
	case errors.Is(err, verify.ErrTampered):
		return &exitError{verifyFailed, "openbase verify check-proof: " + err.Error()}
	case err != nil:
		return &exitError{verifyNoRun, "openbase verify check-proof: " + err.Error()}
	}
	if !asJSON {
		switch {
		case res.SignatureChecked:
			_, _ = fmt.Fprintf(out, "%s matches its manifest (%d files), and the manifest's signature matches the key\n", pos[0], res.Files)
		case res.Signed:
			_, _ = fmt.Fprintf(out, "%s matches its manifest (%d files); the signature was not checked (give --public-key)\n", pos[0], res.Files)
		default:
			_, _ = fmt.Fprintf(out, "%s matches its manifest (%d files); the manifest is not signed\n", pos[0], res.Files)
		}
	}
	return nil
}

// readPublicKey reads an Ed25519 public key: a PEM "PUBLIC KEY" block (as
// openssl pkey -pubout writes) or the 32-byte key in base64.
func readPublicKey(path string) (ed25519.PublicKey, error) {
	fh, err := os.Open(path) // #nosec G304 -- the key file the user names
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	b, err := io.ReadAll(io.LimitReader(fh, 16<<10))
	if err != nil {
		return nil, err
	}
	if blk, _ := pem.Decode(b); blk != nil {
		if blk.Type != "PUBLIC KEY" {
			return nil, fmt.Errorf("%s holds a %s, not a PUBLIC KEY", path, blk.Type)
		}
		k, err := x509.ParsePKIXPublicKey(blk.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		pub, ok := k.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%s is not an Ed25519 key", path)
		}
		return pub, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%s is neither a PEM public key nor a base64 Ed25519 key", path)
	}
	return ed25519.PublicKey(raw), nil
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
