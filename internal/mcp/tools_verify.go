// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/secret"
	"github.com/afterfault/openbase/internal/verify"
)

type verifyRunIn struct {
	Check        string   `json:"check" jsonschema:"the check file, YAML or JSON (steps: goto, click, fill, expect, screenshot, wait; viewports, matrix, context, resourceMap). Script steps, env fills and storageState are not available here"`
	SHA          string   `json:"sha" jsonschema:"the commit the proof is for (git rev-parse HEAD)"`
	URL          string   `json:"url,omitempty" jsonschema:"the URL to check (default the check's url)"`
	AllowOrigins []string `json:"allowOrigins,omitempty" jsonschema:"other origins goto may open"`
	Parallel     int      `json:"parallel,omitempty" jsonschema:"the most sessions to run at once (default 4, at most 8)"`
}

var verifySHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// Limits on a verify_run, which runs inside the server: fewer sessions and
// a smaller proof than the CLI allows, and one run per project at a time.
const (
	verifyRunParallel = 8
	verifyRunCells    = 30
	verifyRunProof    = 256 << 20
)

// verifyRunning holds the projects with a verify_run under way.
var verifyRunning sync.Map

// rawKey is the project API key the call's request presented. It is empty
// for the operator's admin key acting as a project.
func (k *call) rawKey() secret.Secret {
	if k.req == nil || k.req.Extra == nil || k.req.Extra.TokenInfo == nil {
		return secret.Secret{}
	}
	key, _ := k.req.Extra.TokenInfo.Extra["rawKey"].(secret.Secret)
	return key
}

func (s *Server) verifyTools() {
	add(s, &sdk.Tool{Name: "verify_run", Description: "Run a verify check file (docs/verify.md) in fresh sessions and save the proof: screenshots, video.mp4, network.har, trace.json, steps, timings and a manifest holding every file's SHA-256. A check with viewports or a matrix runs each combination in its own session, in parallel. Returns each claim's result and a link to the proof as a .tar.gz. At most 30 sessions per call, 8 at once, one call per project at a time."},
		func(ctx context.Context, k *call, in verifyRunIn) (result, error) {
			key := k.rawKey()
			if key.IsZero() {
				return result{}, errors.New("verify_run needs a project API key; an assistant's sign-in, or the admin key acting as a project, can't run it")
			}
			if len(in.Check) > verify.MaxCheckBytes {
				return result{}, fmt.Errorf("check is over %d bytes", verify.MaxCheckBytes)
			}
			c, err := verify.Parse([]byte(in.Check))
			if err != nil {
				return result{}, err
			}
			if err = serverSafe(c); err != nil {
				return result{}, err
			}
			if n := c.Runs(); n > verifyRunCells {
				return result{}, fmt.Errorf("the check runs %d sessions (viewports x matrix entries); verify_run runs at most %d, so split it or use openbase verify", n, verifyRunCells)
			}
			if in.Parallel < 0 || in.Parallel > verifyRunParallel {
				return result{}, fmt.Errorf("parallel must be between 1 and %d", verifyRunParallel)
			}
			sha := strings.ToLower(in.SHA)
			if !verifySHA.MatchString(sha) {
				return result{}, errors.New("sha must be the commit the proof is for (git rev-parse HEAD)")
			}
			if in.URL == "" && c.URL == "" {
				return result{}, errors.New("give url, or a url in the check")
			}
			// An empty target uses the check's url, with each matrix
			// entry's placeholders filled.
			// Base stays public: the proof shows it and links to it. The
			// calls themselves go to the listen address (selfClient).
			o := verify.Options{Base: s.d.Config.PublicURL, HTTP: selfClient(s.d.Config), Key: key, SHA: sha, Parallel: in.Parallel, MaxProofBytes: verifyRunProof,
				Checks: []verify.CheckInput{{Check: c, Path: "check.yml", Target: in.URL}}}
			if o.Parallel == 0 {
				o.Parallel = 4
			}
			for _, raw := range in.AllowOrigins {
				origin, err := verify.ParseOrigin(raw)
				if err != nil {
					return result{}, err
				}
				o.AllowOrigins = append(o.AllowOrigins, origin)
			}
			dir, err := os.MkdirTemp("", "openbase-verify-")
			if err != nil {
				return result{}, err
			}
			defer func() { _ = os.RemoveAll(dir) }()
			o.Out = filepath.Join(dir, "proof")
			if _, err = verify.Preflight(o); err != nil {
				return result{}, err
			}
			project := k.project.ID
			if _, busy := verifyRunning.LoadOrStore(project, true); busy {
				return result{}, errors.New("a verify_run is already running for this project; wait for it to finish")
			}
			defer verifyRunning.Delete(project)
			res, err := verify.Run(ctx, o)
			if err != nil && !errors.Is(err, verify.ErrFailed) {
				return result{}, err
			}
			pr, pw := io.Pipe()
			go func() { pw.CloseWithError(tarGz(pw, o.Out)) }()
			// Stored as a trace artifact: the bundle is the run's trace,
			// video, HAR and screenshots under one signed link.
			art, err := s.saveArtifact(ctx, project, res.SessionID, "trace", "proof-"+sha[:7]+".tar.gz", "application/gzip", pr)
			_ = pr.Close()
			if err != nil {
				return result{}, err
			}
			verdict := "passed"
			if !res.OK {
				verdict = "failed"
			}
			var b strings.Builder
			fmt.Fprintf(&b, "verify %s: %s (%.1f s, %d console errors, %d failed requests)\n", verdict, c.Name, res.TotalMS/1000, res.ConsoleErrors, res.FailedRequests)
			for _, cl := range res.Claims {
				line := fmt.Sprintf("[%s] %s", strings.ToUpper(cl.Result), cl.Claim)
				if cl.Error != "" {
					line += ": " + cl.Error
				}
				b.WriteString(line + "\n")
			}
			for _, cell := range res.Cells {
				fmt.Fprintf(&b, "run %s (%s): %s, session %s\n", cell.Name, cell.Viewport, cell.Result, cell.SessionID)
			}
			fmt.Fprintf(&b, "proof: %s\n(openbase verify check-proof checks that the unpacked files match its manifest)", s.d.API.ArtifactURL(art.ID))
			return result{text: b.String()}, nil
		})
}

// serverSafe refuses what would run or read something on the OpenBase
// server rather than in a session: scripts, environment values and files.
func serverSafe(c *verify.Check) error {
	if c.StorageState != "" {
		return errors.New("storageState reads a file, which verify_run can't; use a context (context: {id: ...}) for a saved login")
	}
	for i, st := range c.Steps {
		if st.Script != nil {
			return fmt.Errorf("step %d: script steps run programs, which verify_run can't; run openbase verify where the check lives", i+1)
		}
		if st.Fill != nil && st.Fill.Env != "" {
			return fmt.Errorf("step %d: fill.env reads an environment variable, which verify_run can't; give a value", i+1)
		}
	}
	return nil
}

// tarGz writes the folder as a gzipped tar of regular files under proof/.
func tarGz(w io.Writer, dir string) error {
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !d.IsDir() && !info.Mode().IsRegular() {
			return nil
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = "proof/" + p
		if d.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err = tw.WriteHeader(h); err != nil || d.IsDir() {
			return err
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err = tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}
