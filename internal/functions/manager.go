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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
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
type SessionParams func(project store.Project, raw json.RawMessage) (store.CreateParams, error)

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
	slots   chan struct{}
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
	return &Manager{cfg: cfg, db: db, jobs: jobs, blobs: blobs, svc: svc, events: events, params: params, logger: logger,
		blobKey: bk, secrets: sk, slots: make(chan struct{}, 4), ctx: ctx}, nil
}

// Start fails work a previous process left unfinished and removes its
// containers.
func (m *Manager) Start(ctx context.Context) error {
	if err := m.db.FailAbandoned(ctx); err != nil {
		return err
	}
	return m.jobs.SweepJobs(ctx)
}

// Wait blocks until running jobs end; their contexts end with the parent.
func (m *Manager) Wait() { m.wg.Wait() }

func (m *Manager) emit(project, eventType string, data any) {
	if m.events != nil {
		m.events.Emit(m.ctx, project, eventType, data)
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
	id := "fn-archive-" + uuid.NewString()
	if err := m.put(ctx, id, archive); err != nil {
		return store.FunctionBuild{}, err
	}
	b, err := m.db.CreateBuild(ctx, project, entrypoint, id)
	if err != nil {
		_ = m.blobs.Remove(context.WithoutCancel(ctx), id)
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

// output collects a job's control messages and log lines.
type output struct {
	nonce   string
	parts   bytes.Buffer
	kind    string
	value   json.RawMessage
	limit   int
	over    bool
	mu      sync.Mutex
	pending []string
	logged  int
	redact  []string
	oom     bool
}

func (o *output) line(b []byte, _ bool) {
	s := string(b)
	if rest, ok := strings.CutPrefix(s, o.nonce+" "); ok && o.kind == "" {
		switch {
		case strings.HasPrefix(rest, "PART "):
			if o.parts.Len()+len(rest)-5 > o.limit {
				o.over = true
				return
			}
			o.parts.WriteString(rest[5:])
		case strings.HasPrefix(rest, "END "):
			o.kind = rest[4:]
			o.value = json.RawMessage(o.parts.Bytes())
		}
		return
	}
	if strings.Contains(s, "JavaScript heap out of memory") {
		o.oom = true
	}
	if s == "" {
		return
	}
	for _, v := range o.redact {
		s = strings.ReplaceAll(s, v, "[REDACTED]")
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
	res, err := m.jobs.RunJob(ctx, j, o.line)
	close(stop)
	<-flushed
	return res, err
}

func (m *Manager) acquire() bool {
	select {
	case m.slots <- struct{}{}:
		return true
	case <-m.ctx.Done():
		return false
	}
}

func (m *Manager) release() { <-m.slots }

type built struct {
	Manifests []struct {
		Name                string          `json:"name"`
		SessionCreateParams json.RawMessage `json:"sessionCreateParams"`
		UserParamsSchema    json.RawMessage `json:"userParamsSchema"`
	} `json:"manifests"`
	Bundle string `json:"bundle"`
}

func (m *Manager) build(b store.FunctionBuild) {
	if !m.acquire() {
		return
	}
	defer m.release()
	ctx := m.ctx
	defer func() { _ = m.blobs.Remove(context.WithoutCancel(ctx), b.ArchiveBlob) }()
	failed := func(code, message string) {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if fb, err := m.db.FailBuild(end, b.ID, store.Cause{Code: code, Message: message}); err == nil {
			m.emit(b.ProjectID, webhook.BuildFailed, fb)
		}
	}
	started, err := m.db.StartBuild(ctx, b.ID)
	if err != nil {
		return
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
	case errors.Is(err, context.DeadlineExceeded):
		failed("TIMED_OUT", "the build took longer than "+m.cfg.FunctionBuildTimeout.String())
		return
	case err != nil:
		m.logger.Error("function build container failed", "build_id", b.ID, "error", err.Error())
		failed("INTERNAL_ERROR", "the build container could not run")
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
	bundleID := "fn-bundle-" + b.ID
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
		if _, err := m.params(project, mf.SessionCreateParams); err != nil {
			failed("INVALID_SESSION_CREATE_PARAMS", "function "+mf.Name+": "+err.Error())
			return
		}
		schema := mf.UserParamsSchema
		if string(schema) == "null" {
			schema = nil
		}
		manifests = append(manifests, store.Manifest{Name: mf.Name, SessionCreateParams: mf.SessionCreateParams, UserParamsSchema: schema, BundleBlob: bundleID})
	}
	if err := m.put(ctx, bundleID, bundle); err != nil {
		failed("INTERNAL_ERROR", "the bundle could not be stored")
		return
	}
	done, err := m.db.CompleteBuild(ctx, b.ID, manifests)
	if err != nil {
		_ = m.blobs.Remove(context.WithoutCancel(ctx), bundleID)
		failed("INTERNAL_ERROR", "the build could not be recorded")
		return
	}
	m.emit(b.ProjectID, webhook.BuildCompleted, done)
}

// ErrNoVersion means a function has no version to invoke.
var ErrNoVersion = errors.New("function has no version")

// Invoke starts a session for the function's newest version and runs it.
// The returned invocation is PENDING; the result arrives asynchronously.
// A non-nil override replaces the session parameters the function declared.
func (m *Manager) Invoke(ctx context.Context, project store.Project, function string, params, override json.RawMessage) (store.Invocation, error) {
	v, err := m.db.LatestVersion(ctx, project.ID, function)
	if err != nil {
		return store.Invocation{}, err
	}
	sessionParams := v.SessionCreateParams
	if override != nil {
		sessionParams = override
	}
	p, err := m.params(project, sessionParams)
	if err != nil {
		return store.Invocation{}, err
	}
	p.FunctionBridge = true
	p.PublicBase, p.ConnectBase = m.cfg.PublicURL, m.cfg.ConnectURL
	s, err := m.svc.Create(ctx, p)
	if err != nil {
		return store.Invocation{}, err
	}
	inv, err := m.db.CreateInvocation(ctx, v, s.ID, s.Region, params, time.Now().Add(30*24*time.Hour))
	if err != nil {
		_, _ = m.svc.Release(context.WithoutCancel(ctx), project.ID, s.ID)
		return inv, err
	}
	m.emit(project.ID, webhook.InvocationPending, inv)
	m.wg.Go(func() { m.invoke(inv, v, s, params) })
	return inv, nil
}

type jobError struct {
	ErrorMessage string   `json:"errorMessage"`
	ErrorType    string   `json:"errorType"`
	StackTrace   []string `json:"stackTrace"`
}

func (m *Manager) invoke(inv store.Invocation, v store.FunctionVersion, s store.Session, params json.RawMessage) {
	ctx := m.ctx
	finish := func(results json.RawMessage, cause *store.Cause) {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := m.svc.Release(end, inv.ProjectID, s.ID); err != nil {
			m.logger.Warn("function session was not released", "session_id", s.ID)
		}
		done, err := m.db.FinishInvocation(end, inv.ID, results, cause)
		if err != nil {
			return
		}
		if cause == nil {
			m.emit(inv.ProjectID, webhook.InvocationCompleted, done)
		} else {
			m.emit(inv.ProjectID, webhook.InvocationFailed, done)
		}
	}
	if !m.acquire() {
		return
	}
	defer m.release()
	started, err := m.db.StartInvocation(ctx, inv.ID)
	if err != nil {
		return
	}
	m.emit(inv.ProjectID, webhook.InvocationRunning, started)
	bundle, err := m.read(ctx, v.BundleBlob, maxBundleBytes+1)
	if err != nil {
		finish(nil, &store.Cause{Code: "INTERNAL_ERROR", Message: "the function bundle could not be read"})
		return
	}
	secrets := map[string]string{}
	var redact []string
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
		if len(value) >= 4 {
			redact = append(redact, string(value))
		}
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
	o := &output{nonce: nonce, limit: maxResultBytes, redact: redact}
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
		return // shutting down; the next start marks it failed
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
		for _, v := range redact {
			msg = strings.ReplaceAll(msg, v, "[REDACTED]")
		}
		if e.ErrorType != "" {
			msg = e.ErrorType + ": " + msg
		}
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
