// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package functions builds and runs user functions. A build bundles an
// uploaded archive in a network-less container and records one version per
// defineFn call; an invocation runs a version in another network-less
// container that reaches only its own browser session, through a socket the
// session's agent serves.
package functions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/webhook"
)

// Sessions is the part of the session service functions use.
type Sessions interface {
	Create(ctx context.Context, p store.CreateParams) (store.Session, error)
	Release(ctx context.Context, project, id string) (store.Session, error)
}

// Events receives webhook events.
type Events interface {
	Emit(ctx context.Context, project, eventType string, data any)
}

// SessionParams turns a function's sessionCreateParams into session
// parameters, with the same validation as POST /v1/sessions.
type SessionParams func(ctx context.Context, project store.Project, raw json.RawMessage) (store.CreateParams, error)

// ErrBusy means a project already has as many builds and invocations queued
// as it may.
var ErrBusy = errors.New("too many function runs are queued for this project")

// Manager runs builds and invocations.
type Manager struct {
	cfg     config.Config
	db      *store.Store
	jobs    runtime.Jobs
	blobs   blob.Store
	svc     Sessions
	events  Events
	params  SessionParams
	logger  *slog.Logger
	blobKey []byte
	secrets []byte
	lim     *limiter
	owner   string // this replica, as recorded on the work it leases
	ctx     context.Context
	wg      sync.WaitGroup
}

// Limits on what a build may produce.
const (
	maxManifests     = 50
	maxManifestBytes = 64 << 10
	maxBundleBytes   = 50 << 20
	maxResultBytes   = 4 << 20
	maxLogLines      = 10000
	maxLineBytes     = 8 << 10
)

// New prepares a manager; Start must run before it accepts work.
func New(ctx context.Context, cfg config.Config, db *store.Store, jobs runtime.Jobs, blobs blob.Store, svc Sessions, events Events, params SessionParams, logger *slog.Logger) (*Manager, error) {
	bk, err := blob.DeriveKey(cfg.SecretKey, "functions v1")
	if err != nil {
		return nil, err
	}
	sk, err := blob.DeriveKey(cfg.SecretKey, "secrets v1")
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	return &Manager{cfg: cfg, db: db, jobs: jobs, blobs: blobs, svc: svc, events: events, params: params, logger: logger,
		blobKey: bk, secrets: sk, ctx: ctx, owner: host + "-" + uuid.NewString()[:8],
		lim: newLimiter(cfg.FunctionConcurrency, cfg.FunctionProjectConcurrency, cfg.FunctionQueueMax)}, nil
}

// Owner names this replica on the work it leases.
func (m *Manager) Owner() string { return m.owner }

func (m *Manager) lease() store.Lease {
	return store.Lease{Owner: m.owner, Duration: m.cfg.FunctionLease}
}

// Start fails work whose replica stopped (its lease lapsed), removes job
// containers nobody holds a lease on, and starts renewing this replica's
// leases and reaping, every third of a lease, until the manager's context ends.
func (m *Manager) Start(ctx context.Context) error {
	if err := m.reap(ctx); err != nil {
		return err
	}
	m.wg.Go(m.maintain)
	return nil
}

// reap fails abandoned work, releasing its sessions and archives, and removes
// job containers whose work nobody holds a lease on.
func (m *Manager) reap(ctx context.Context) error {
	builds, invs, err := m.db.FailAbandoned(ctx)
	if err != nil {
		return err
	}
	for _, b := range builds {
		m.dropBlob(ctx, b.ArchiveBlob)
		m.emit(b.ProjectID, webhook.BuildFailed, b)
	}
	for _, inv := range invs {
		// Releasing can wait on the session; never hold up lease renewal.
		m.wg.Go(func() { m.releaseSession(inv.ProjectID, inv.SessionID) })
		m.emit(inv.ProjectID, webhook.InvocationFailed, inv)
	}
	return m.SweepJobs(ctx)
}

// SweepJobs removes the job containers of work nobody holds a lease on now,
// such as the work of a project being deleted, without waiting for the next
// reap.
func (m *Manager) SweepJobs(ctx context.Context) error {
	return m.jobs.SweepJobs(ctx, func(job, owner string) bool {
		live, err := m.db.JobLeased(ctx, job, owner)
		return live || err != nil // when unsure, leave the container for the next sweep
	})
}

// maintain renews leases and reaps until the manager's context ends, and
// sweeps expired records hourly.
func (m *Manager) maintain() {
	tick := time.NewTicker(m.cfg.FunctionLease / 3)
	defer tick.Stop()
	var swept time.Time
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(m.ctx, m.cfg.FunctionLease/3)
		if err := m.db.RenewFunctionLeases(ctx, m.lease()); err != nil && m.ctx.Err() == nil {
			m.logger.Warn("function leases were not renewed", "error", err.Error())
		}
		if err := m.reap(ctx); err != nil && m.ctx.Err() == nil {
			m.logger.Warn("abandoned function work was not reaped", "error", err.Error())
		}
		if time.Since(swept) > time.Hour {
			swept = time.Now()
			if err := m.Expire(ctx); err != nil && m.ctx.Err() == nil {
				m.logger.Warn("expired function records were not removed", "error", err.Error())
			}
		}
		cancel()
	}
}

// Expire deletes builds, invocations and their logs past expiresAt, and
// removes bundles and archives nothing references any more.
func (m *Manager) Expire(ctx context.Context) error {
	if _, err := m.db.ExpireFunctionRecords(ctx); err != nil {
		return err
	}
	return m.db.CollectFunctionBlobs(ctx, m.blobs.Remove)
}

// Wait blocks until running jobs end; their contexts end with the parent.
func (m *Manager) Wait() { m.wg.Wait() }

// emit outlives the manager's context, so work that ends during shutdown is
// still announced.
func (m *Manager) emit(project, eventType string, data any) {
	if m.events != nil {
		m.events.Emit(context.WithoutCancel(m.ctx), project, eventType, data)
	}
}

// releaseSession ends a function's session; one that never started or has
// already ended is fine.
func (m *Manager) releaseSession(project, id string) {
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), 15*time.Second)
	defer cancel()
	if _, err := m.svc.Release(ctx, project, id); err != nil && !errors.Is(err, contract.ErrNotFound) {
		m.logger.Warn("function session was not released", "session_id", id, "error", err.Error())
	}
}

// dropBlob removes an archive that served its build.
func (m *Manager) dropBlob(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)
	if err := m.blobs.Remove(ctx, id); err == nil {
		_ = m.db.ForgetFunctionBlob(ctx, id)
	}
}

// handBack gives up this replica's lease on unfinished work it could not
// record an end for, so the next reap on any replica fails it.
func (m *Manager) handBack(id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), 5*time.Second)
	defer cancel()
	if err := m.db.HandBack(ctx, id, m.owner); err != nil {
		m.logger.Warn("function work was not handed back", "id", id)
	}
}

func (m *Manager) put(ctx context.Context, id string, data []byte) error {
	sealed, err := blob.Seal(m.blobKey, bytes.NewReader(data))
	if err != nil {
		return err
	}
	return m.blobs.Put(ctx, id, sealed)
}

func (m *Manager) read(ctx context.Context, id string, limit int64) ([]byte, error) {
	rc, err := m.blobs.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	plain, err := blob.Open(m.blobKey, rc)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(plain, limit))
}

// SealSecret encrypts a secret value for storage.
func (m *Manager) SealSecret(value []byte) ([]byte, error) { return blob.SealBytes(m.secrets, value) }

// Deploy stores an archive and queues its build.
func (m *Manager) Deploy(ctx context.Context, project, entrypoint string, archive []byte) (store.FunctionBuild, error) {
	if !m.lim.reserve(project) {
		return store.FunctionBuild{}, ErrBusy
	}
	id := uuid.NewString()
	err := m.db.TrackFunctionBlob(ctx, id)
	if err == nil {
		err = m.put(keys.ForProject(ctx, project), id, archive)
	}
	if err != nil {
		m.lim.unreserve(project)
		return store.FunctionBuild{}, err
	}
	b, err := m.db.CreateBuild(ctx, project, entrypoint, id, m.lease())
	if err != nil {
		m.lim.unreserve(project)
		m.dropBlob(ctx, id)
		return b, err
	}
	m.wg.Go(func() { m.build(b) })
	return b, nil
}

func newNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// output collects a job's control messages and log lines. The job's result
// arrives as "<nonce> PART <base64>" lines, each the encoding of a run of the
// result's UTF-8 bytes, then "<nonce> END <KIND>".
type output struct {
	nonce   string
	parts   bytes.Buffer
	kind    string
	value   json.RawMessage
	limit   int
	over    bool
	bad     bool // a chunk was not valid base64
	mu      sync.Mutex
	pending []string
	logged  int
	red     *redactor
	oom     bool
}

func (o *output) line(b []byte, _ bool) {
	s := string(b)
	if rest, ok := strings.CutPrefix(s, o.nonce+" "); ok && o.kind == "" {
		switch {
		case strings.HasPrefix(rest, "PART "):
			chunk, err := base64.StdEncoding.DecodeString(rest[5:])
			switch {
			case err != nil:
				o.bad = true
			case o.parts.Len()+len(chunk) > o.limit:
				o.over = true
			default:
				o.parts.Write(chunk)
			}
		case strings.HasPrefix(rest, "END "):
			o.kind = rest[4:]
			o.value = json.RawMessage(o.parts.Bytes())
		}
		return
	}
	if strings.Contains(s, "JavaScript heap out of memory") {
		o.oom = true
	}
	if o.red == nil {
		o.log(s)
		return
	}
	for _, l := range o.red.line(s) {
		o.log(l)
	}
}

// drain logs the lines the redactor still holds, once the job has ended.
func (o *output) drain() {
	if o.red != nil {
		for _, l := range o.red.flush() {
			o.log(l)
		}
	}
}

func (o *output) log(s string) {
	if s == "" {
		return
	}
	if len(s) > maxLineBytes {
		s = s[:maxLineBytes] + "..."
	}
	o.mu.Lock()
	if o.logged < maxLogLines {
		o.pending = append(o.pending, s)
		o.logged++
	}
	o.mu.Unlock()
}

func (o *output) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := o.pending
	o.pending = nil
	return p
}

// run executes a job, streaming its log lines to the owner's log.
func (m *Manager) run(ctx context.Context, owner string, j runtime.Job, o *output) (runtime.JobResult, error) {
	stop := make(chan struct{})
	flushed := make(chan struct{})
	flush := func() {
		if lines := o.take(); len(lines) > 0 {
			write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := m.db.AppendFunctionLogs(write, owner, lines); err != nil {
				m.logger.Warn("function logs were not saved", "owner_id", owner)
			}
			cancel()
		}
	}
	go func() {
		defer close(flushed)
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				flush()
				return
			case <-t.C:
				flush()
			}
		}
	}()
	j.Owner = m.owner
	res, err := m.jobs.RunJob(ctx, j, o.line)
	o.drain()
	close(stop)
	<-flushed
	return res, err
}

type built struct {
	Manifests []struct {
		Name                string          `json:"name"`
		SessionCreateParams json.RawMessage `json:"sessionCreateParams"`
		UserParamsSchema    json.RawMessage `json:"userParamsSchema"`
	} `json:"manifests"`
	Bundle string `json:"bundle"`
}

func (m *Manager) build(b store.FunctionBuild) {
	ctx := m.ctx
	failed := func(code, message string) {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		fb, err := m.db.FailBuild(end, b.ID, store.Cause{Code: code, Message: message})
		switch {
		case err == nil:
			m.emit(b.ProjectID, webhook.BuildFailed, fb)
		case !errors.Is(err, contract.ErrNotFound):
			m.handBack(b.ID)
		}
	}
	defer m.dropBlob(ctx, b.ArchiveBlob)
	if err := m.wait(b.ProjectID); err != nil {
		if ctx.Err() != nil {
			failed("TIMED_OUT", "the server stopped before the build started")
		} else {
			failed("TIMED_OUT", "the build waited longer than "+m.cfg.FunctionQueueTimeout.String()+" for a run slot")
		}
		return
	}
	defer m.lim.release(b.ProjectID)
	started, err := m.db.StartBuild(ctx, b.ID, m.owner)
	if err != nil {
		return // another replica failed it after this one's lease lapsed
	}
	m.emit(b.ProjectID, webhook.BuildRunning, started)
	archive, err := m.read(ctx, b.ArchiveBlob, m.cfg.FunctionArchiveMaxBytes+1)
	if err != nil {
		failed("INTERNAL_ERROR", "the archive could not be read")
		return
	}
	nonce := newNonce()
	stdin, _ := json.Marshal(map[string]string{"mode": "build", "nonce": nonce, "entrypoint": b.Request.Entrypoint, "archive": base64.StdEncoding.EncodeToString(archive)})
	o := &output{nonce: nonce, limit: maxBundleBytes*4/3 + maxManifests*maxManifestBytes}
	jctx, cancel := context.WithTimeout(ctx, m.cfg.FunctionBuildTimeout)
	defer cancel()
	mem := max(m.cfg.FunctionMemory, 1<<30)
	res, err := m.run(jctx, b.ID, runtime.Job{ID: "build-" + b.ID, Image: m.cfg.FunctionImage, Memory: mem, NanoCPUs: m.cfg.FunctionNanoCPUs, PIDs: 256, Stdin: stdin}, o)
	switch {
	case err != nil && ctx.Err() != nil:
		failed("TIMED_OUT", "the server stopped during the build")
		return
	case errors.Is(err, context.DeadlineExceeded):
		failed("TIMED_OUT", "the build took longer than "+m.cfg.FunctionBuildTimeout.String())
		return
	case err != nil:
		m.logger.Error("function build container failed", "build_id", b.ID, "error", err.Error())
		failed("INTERNAL_ERROR", "the build container could not run")
		return
	case o.bad:
		failed("BUILD_FAILED", "the build result is unreadable")
		return
	case o.over:
		failed("MANIFEST_TOO_LARGE", "the bundle exceeds the "+strconv.Itoa(maxBundleBytes>>20)+" MiB limit")
		return
	case res.OOMKilled:
		failed("BUILD_FAILED", "the build ran out of memory")
		return
	}
	switch o.kind {
	case "BUILDERROR":
		var e store.Cause
		_ = json.Unmarshal(o.value, &e)
		failed(e.Code, e.Message)
		return
	case "BUILD":
	default:
		failed("BUILD_FAILED", "the build ended without a result (exit code "+strconv.Itoa(res.ExitCode)+")")
		return
	}
	var out built
	if err := json.Unmarshal(o.value, &out); err != nil {
		failed("BUILD_FAILED", "the build result is unreadable")
		return
	}
	if len(out.Manifests) == 0 {
		failed("NO_MANIFESTS_FOUND", "the entrypoint defines no functions")
		return
	}
	if len(out.Manifests) > maxManifests {
		failed("TOO_MANY_MANIFESTS", "a build may define at most "+strconv.Itoa(maxManifests)+" functions")
		return
	}
	project, err := m.db.ProjectByID(ctx, b.ProjectID)
	if err != nil {
		failed("INTERNAL_ERROR", "the project is unavailable")
		return
	}
	bundle, err := base64.StdEncoding.DecodeString(out.Bundle)
	if err != nil {
		failed("BUILD_FAILED", "the bundle is unreadable")
		return
	}
	bundleID := uuid.NewString()
	manifests := make([]store.Manifest, 0, len(out.Manifests))
	seen := map[string]bool{}
	for _, mf := range out.Manifests {
		if len(mf.SessionCreateParams)+len(mf.UserParamsSchema) > maxManifestBytes {
			failed("MANIFEST_TOO_LARGE", "function "+mf.Name+" has a manifest over 64 KiB")
			return
		}
		if mf.Name == "" || len(mf.Name) > 200 || seen[mf.Name] {
			failed("NO_MANIFESTS_FOUND", "function names must be unique, non-empty and at most 200 characters")
			return
		}
		seen[mf.Name] = true
		if _, err := m.params(ctx, project, mf.SessionCreateParams); err != nil {
			failed("INVALID_SESSION_CREATE_PARAMS", "function "+mf.Name+": "+err.Error())
			return
		}
		schema := mf.UserParamsSchema
		if string(schema) == "null" {
			schema = nil
		}
		manifests = append(manifests, store.Manifest{Name: mf.Name, SessionCreateParams: mf.SessionCreateParams, UserParamsSchema: schema, BundleBlob: bundleID})
	}
	if err := m.db.TrackFunctionBlob(ctx, bundleID); err != nil {
		failed("INTERNAL_ERROR", "the bundle could not be stored")
		return
	}
	if err := m.put(keys.ForProject(ctx, project.ID), bundleID, bundle); err != nil {
		m.dropBlob(ctx, bundleID)
		failed("INTERNAL_ERROR", "the bundle could not be stored")
		return
	}
	done, err := m.db.CompleteBuild(ctx, b.ID, manifests)
	if err != nil {
		m.dropBlob(ctx, bundleID)
		failed("INTERNAL_ERROR", "the build could not be recorded")
		return
	}
	m.emit(b.ProjectID, webhook.BuildCompleted, done)
}

// ErrNoVersion means a function has no version to invoke.
var ErrNoVersion = errors.New("function has no version")

// Invoke queues a run of the function's newest version. The returned
// invocation is PENDING and names the session it will run in; the session is
// created only once a run slot is free, and the result arrives
// asynchronously. A non-nil override replaces the session parameters the
// function declared.
func (m *Manager) Invoke(ctx context.Context, project store.Project, function string, params, override json.RawMessage) (store.Invocation, error) {
	v, err := m.db.LatestVersion(ctx, project.ID, function)
	if err != nil {
		return store.Invocation{}, err
	}
	sessionParams := v.SessionCreateParams
	if override != nil {
		sessionParams = override
	}
	p, err := m.params(ctx, project, sessionParams)
	if err != nil {
		return store.Invocation{}, err
	}
	p.FunctionBridge = true
	p.PublicBase, p.ConnectBase = m.cfg.PublicURL, m.cfg.ConnectURL
	p.ID = uuid.NewString()
	if !m.lim.reserve(project.ID) {
		return store.Invocation{}, ErrBusy
	}
	inv, err := m.db.CreateInvocation(ctx, v, p.ID, p.Region, params, time.Now().Add(30*24*time.Hour), m.lease())
	if err != nil {
		m.lim.unreserve(project.ID)
		return inv, err
	}
	m.emit(project.ID, webhook.InvocationPending, inv)
	m.wg.Go(func() { m.invoke(inv, v, p, params) })
	return inv, nil
}

// wait takes a run slot for a reserved build or invocation, giving up after
// the queue timeout or when the manager stops.
func (m *Manager) wait(project string) error {
	ctx, cancel := context.WithTimeout(m.ctx, m.cfg.FunctionQueueTimeout)
	defer cancel()
	return m.lim.acquire(ctx, project)
}

type jobError struct {
	ErrorMessage string   `json:"errorMessage"`
	ErrorType    string   `json:"errorType"`
	StackTrace   []string `json:"stackTrace"`
}

// invoke runs a queued invocation. Every way out ends its session (if it was
// created) and records the invocation's end; if that record cannot be
// written, the lease is handed back so a reap fails it and ends the session.
func (m *Manager) invoke(inv store.Invocation, v store.FunctionVersion, p store.CreateParams, params json.RawMessage) {
	ctx := m.ctx
	finish := func(results json.RawMessage, cause *store.Cause) {
		m.releaseSession(inv.ProjectID, inv.SessionID)
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		done, err := m.db.FinishInvocation(end, inv.ID, results, cause)
		if errors.Is(err, contract.ErrNotFound) {
			return // already ended, by a reap after this replica's lease lapsed
		}
		if err != nil {
			m.handBack(inv.ID)
			return
		}
		if cause == nil {
			m.emit(inv.ProjectID, webhook.InvocationCompleted, done)
		} else {
			m.emit(inv.ProjectID, webhook.InvocationFailed, done)
		}
	}
	stopped := func() {
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the server stopped during the invocation"})
	}
	if err := m.wait(inv.ProjectID); err != nil {
		if ctx.Err() != nil {
			stopped()
		} else {
			finish(nil, &store.Cause{Code: "TIMED_OUT", Message: "the invocation waited longer than " + m.cfg.FunctionQueueTimeout.String() + " for a run slot"})
		}
		return
	}
	defer m.lim.release(inv.ProjectID)
	started, err := m.db.StartInvocation(ctx, inv.ID, m.owner)
	if err != nil {
		if ctx.Err() != nil {
			stopped()
		}
		return // otherwise another replica already failed it
	}
	m.emit(inv.ProjectID, webhook.InvocationRunning, started)
	s, err := m.svc.Create(ctx, p)
	if err != nil {
		if ctx.Err() != nil {
			stopped()
			return
		}
		msg := "the session could not start"
		if errors.Is(err, store.ErrCapacity) {
			msg = "the project's session concurrency limit was reached"
		}
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: msg})
		return
	}
	bundle, err := m.read(ctx, v.BundleBlob, maxBundleBytes+1)
	if err != nil {
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function bundle could not be read"})
		return
	}
	secrets := map[string]string{}
	var values []string
	attached, err := m.db.AttachedSecrets(ctx, v.FunctionID)
	if err != nil {
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function's secrets could not be read"})
		return
	}
	for _, sec := range attached {
		value, err := blob.OpenBytes(m.secrets, sec.SealedValue)
		if err != nil {
			finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "secret " + sec.SecretKey + " could not be decrypted"})
			return
		}
		secrets[sec.SecretKey] = string(value)
		values = append(values, string(value))
	}
	var name string
	if f, err := m.db.GetFunction(ctx, inv.ProjectID, v.FunctionID); err == nil {
		name = f.Name
	} else {
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function is unavailable"})
		return
	}
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	nonce := newNonce()
	stdin, _ := json.Marshal(map[string]any{"mode": "invoke", "nonce": nonce, "bundle": base64.StdEncoding.EncodeToString(bundle),
		"functionName": name, "params": params, "sessionId": s.ID, "secrets": secrets})
	limit := m.cfg.FunctionMaxDuration
	if left := time.Until(s.ExpiresAt); left > 0 && left < limit {
		limit = left
	}
	red := newRedactor(values)
	o := &output{nonce: nonce, limit: maxResultBytes, red: red}
	jctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	heap := m.cfg.FunctionMemory * 3 / 4 >> 20
	res, err := m.run(jctx, inv.ID, runtime.Job{ID: "invoke-" + inv.ID, Image: m.cfg.FunctionImage, Volume: "openbase-fn-" + s.ID,
		Memory: m.cfg.FunctionMemory, NanoCPUs: m.cfg.FunctionNanoCPUs, PIDs: 128, Stdin: stdin,
		Env: []string{"NODE_OPTIONS=--max-old-space-size=" + strconv.FormatInt(max(heap, 32), 10)}}, o)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		finish(nil, &store.Cause{Code: "TIMED_OUT", Message: "the invocation ran longer than " + limit.Round(time.Second).String()})
		return
	case err != nil && ctx.Err() != nil:
		stopped()
		return
	case err != nil:
		m.logger.Error("function container failed", "invocation_id", inv.ID, "error", err.Error())
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function container could not run"})
		return
	case res.OOMKilled || o.oom:
		finish(nil, &store.Cause{Code: "WORKLOAD_ERROR", Message: "the function exceeded its memory limit"})
		return
	case o.over:
		finish(nil, &store.Cause{Code: "WORKLOAD_ERROR", Message: "the function's result exceeds 4 MiB"})
		return
	case o.bad:
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function's result is unreadable"})
		return
	}
	switch o.kind {
	case "RESULT":
		results := o.value
		if !json.Valid(results) {
			finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function's result is unreadable"})
			return
		}
		finish(results, nil)
	case "ERROR":
		var e jobError
		_ = json.Unmarshal(o.value, &e)
		msg := e.ErrorMessage
		if e.ErrorType != "" {
			msg = e.ErrorType + ": " + msg
		}
		msg = red.text(msg)
		finish(nil, &store.Cause{Code: "WORKLOAD_ERROR", Message: truncate(msg, 2000)})
	default:
		finish(nil, &store.Cause{Code: "WORKLOAD_ERROR", Message: "the function exited without a result (exit code " + strconv.Itoa(res.ExitCode) + ")"})
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
