// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/functions"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/search"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/webhook"
)

type platform struct {
	wg        sync.WaitGroup
	functions *functions.Manager
}

// Wait returns once background webhook delivery and function jobs stop.
func (p *platform) Wait() {
	p.wg.Wait()
	if p.functions != nil {
		p.functions.Wait()
	}
}

// startPlatform wires fetch, search, functions and webhooks into the API.
func startPlatform(ctx context.Context, cfg config.Config, db *store.Store, svc *session.Service, rt runtime.Runtime, blobs blob.Store, a *api.API, logger *slog.Logger) (*platform, error) {
	guard, err := netguard.New(cfg.EgressAllow)
	if err != nil {
		return nil, err
	}
	d, err := webhook.New(cfg, db, guard, logger)
	if err != nil {
		return nil, err
	}
	svc.SetEvents(d)
	db.OnRunEnded(func(ctx context.Context, r store.Run) {
		d.Emit(ctx, r.ProjectID, webhook.RunCompleted, map[string]any{"runId": r.ID, "sessionId": r.SessionID, "source": r.Source,
			"status": r.Status, "outcome": r.Outcome, "score": r.Score, "stepCount": r.StepCount, "startedAt": r.StartedAt, "endedAt": r.EndedAt})
	})
	p := &platform{}
	p.wg.Go(func() { d.Run(ctx) })
	// Functions need one-shot job containers sharing a volume with the
	// session; a runtime without them (Kubernetes) leaves Functions off. They
	// run customer code, so on Docker they are opt-in unless the runtime puts
	// each container in its own kernel (docs/functions.md, "Isolation").
	var m *functions.Manager
	jobs, ok := rt.(runtime.Jobs)
	switch {
	case !ok:
		logger.Info("functions are disabled: this runtime cannot run function containers")
	case cfg.FunctionsMode == "off" || (cfg.FunctionsMode == "auto" && !cfg.Sandboxed()):
		logger.Info("functions are disabled: set OPENBASE_FUNCTIONS_ENABLED=true, ideally with a sandboxing runtime (runsc or kata)")
	default:
		if !cfg.Sandboxed() {
			logger.Warn("functions are enabled under the " + cfg.DockerRuntime + " runtime: function code shares the host kernel, so a kernel exploit escapes the container; use runsc or kata for untrusted code")
		}
		if m, err = functions.New(ctx, cfg, db, jobs, blobs, svc, d, a.SessionParams, logger); err != nil {
			return nil, err
		}
		start, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := m.Start(start); err != nil {
			return nil, fmt.Errorf("functions: %w", err)
		}
		p.functions = m
		svc.OnProjectDelete(m.SweepJobs)
	}
	backend, err := searchBackend(ctx, cfg, p, logger)
	if err != nil {
		return nil, err
	}
	a.SetPlatform(api.Platform{Guard: guard, Search: backend, SearchPlan: cfg.SearchPlan, Webhooks: d, Functions: m})
	return p, nil
}

// functionsCommand runs "openbase functions deploy": it packs a directory,
// uploads it as a build and waits for the build to finish.
func functionsCommand(ctx context.Context, args []string, out io.Writer, usage string) error {
	if len(args) == 0 || args[0] != "deploy" {
		return errors.New(usage)
	}
	f := flag.NewFlagSet("functions deploy", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	entry := f.String("entrypoint", "index.ts", "entrypoint")
	dir := f.String("dir", ".", "project directory")
	wait := f.Duration("wait", 5*time.Minute, "how long to wait for the build")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(usage)
	}
	c, err := config.LoadClient()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(*dir, filepath.FromSlash(*entry))); err != nil {
		return fmt.Errorf("entrypoint %s not found in %s", *entry, *dir)
	}
	archive, err := packDir(*dir)
	if err != nil {
		return err
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	meta, _ := json.Marshal(map[string]string{"entrypoint": *entry})
	if err := mw.WriteField("metadata", string(meta)); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("archive", "archive.tar.gz")
	if err != nil {
		return err
	}
	if _, err := part.Write(archive); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	var build struct {
		ID             string `json:"id"`
		Status         string `json:"status"`
		BuiltFunctions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"builtFunctions"`
		Cause *struct{ Code, Message string } `json:"cause"`
	}
	if err := clientCall(ctx, c, http.MethodPost, "/v1/functions/builds", mw.FormDataContentType(), &form, &build); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "build %s queued\n", build.ID)
	deadline := time.Now().Add(*wait)
	for build.Status != "COMPLETED" && build.Status != "FAILED" {
		if time.Now().After(deadline) {
			return fmt.Errorf("build %s still %s after %s", build.ID, build.Status, *wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		if err := clientCall(ctx, c, http.MethodGet, "/v1/functions/builds/"+build.ID, "", nil, &build); err != nil {
			return err
		}
	}
	if build.Status == "FAILED" {
		if build.Cause != nil {
			return fmt.Errorf("build %s failed: %s: %s", build.ID, build.Cause.Code, build.Cause.Message)
		}
		return fmt.Errorf("build %s failed", build.ID)
	}
	for _, fn := range build.BuiltFunctions {
		_, _ = fmt.Fprintf(out, "%s\t%s\n", fn.ID, fn.Name)
	}
	return nil
}

func clientCall(ctx context.Context, c config.Client, method, path, contentType string, body io.Reader, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-BB-API-Key", c.APIKey.Reveal())
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var p struct{ Message string }
		if json.Unmarshal(raw, &p) == nil && p.Message != "" {
			return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, p.Message)
		}
		return fmt.Errorf("%s %s: %d", method, path, res.StatusCode)
	}
	return json.Unmarshal(raw, dst)
}

// skipped names are never uploaded: dependencies come from the function
// image, and VCS data or local env files must not leave the machine.
var skipped = map[string]bool{"node_modules": true, ".git": true, ".env": true, ".browserbase": true}

func packDir(dir string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	root := filepath.Clean(dir)
	scoped, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = scoped.Close() }()
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		if skipped[d.Name()] || strings.HasPrefix(d.Name(), ".env.") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil // symlinks and devices stay behind
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil || d.IsDir() {
			return err
		}
		fh, err := scoped.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = fh.Close() }()
		_, err = io.Copy(tw, fh)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// searchBackend builds the Search API's backend: a hosted provider, the
// SearXNG engines (probed now and every OPENBASE_SEARCH_PROBE_INTERVAL), or
// the provider with SearXNG behind it. Nil leaves search off.
func searchBackend(ctx context.Context, cfg config.Config, p *platform, logger *slog.Logger) (search.Backend, error) {
	var sx *search.SearXNG
	if cfg.SearchURL != "" {
		var err error
		if sx, err = search.NewSearXNG(cfg.SearchURL); err != nil {
			return nil, err
		}
		sx.Logger = logger
		p.wg.Go(func() { sx.Watch(ctx, cfg.SearchProbeInterval) })
	}
	if cfg.SearchProvider == "" {
		if sx == nil {
			return nil, nil
		}
		return sx, nil
	}
	prov, err := search.NewProvider(cfg.SearchProvider, cfg.SearchAPIKey)
	if err != nil {
		return nil, err
	}
	if sx == nil {
		return prov, nil
	}
	return &search.Fallback{Primary: prov, Secondary: sx, Logger: logger}, nil
}
