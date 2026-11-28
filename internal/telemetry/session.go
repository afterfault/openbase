// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Span names of the session chain: the API request span (from
// HTTPHandler) is the parent of SpanCreate, whose detached lifecycle worker
// adds SpanStart (with the runtime driver's span inside) and SpanReady. The
// gateway's SpanConnect links to SpanCreate.
const (
	SpanCreate  = "session.create"
	SpanStart   = "session.start"
	SpanReady   = "session.ready"
	SpanConnect = "gateway.connect"
	// AttrSessionID is on spans only, never on metrics.
	AttrSessionID = "openbase.session.id"
)

// Session lifecycle state, kept in memory for the lifetime of the session's
// worker on this control plane. Nothing here is persisted: a session
// reattached after a restart starts a fresh, unlinked trace.
type sessionState struct {
	create  trace.SpanContext
	running bool
	tracked bool
	ready   trace.Span
	ended   string
}

var sessions = struct {
	sync.Mutex
	m map[string]*sessionState
}{m: map[string]*sessionState{}}

func entry(id string) *sessionState {
	e := sessions.m[id]
	if e == nil {
		e = &sessionState{}
		sessions.m[id] = e
	}
	return e
}

func sessionCounts() (pending, running int) {
	sessions.Lock()
	defer sessions.Unlock()
	for _, e := range sessions.m {
		switch {
		case !e.tracked:
		case e.running:
			running++
		default:
			pending++
		}
	}
	return pending, running
}

// RememberSession records the span in ctx as the session's create span.
// Call it before the session's worker starts.
func RememberSession(ctx context.Context, id string) {
	sc := trace.SpanContextFromContext(ctx)
	sessions.Lock()
	defer sessions.Unlock()
	entry(id).create = sc
}

// createSpan returns the session's remembered create span, if any.
func createSpan(id string) trace.SpanContext {
	if id == "" {
		return trace.SpanContext{}
	}
	sessions.Lock()
	defer sessions.Unlock()
	if e := sessions.m[id]; e != nil {
		return e.create
	}
	return trace.SpanContext{}
}

// SessionContext returns ctx with the session's create span as its parent,
// so spans started by a worker detached from the request join its trace.
func SessionContext(ctx context.Context, id string) context.Context {
	sc := createSpan(id)
	if !sc.IsValid() {
		return ctx
	}
	return trace.ContextWithSpanContext(ctx, sc)
}

// LinkSession links span to the session's create trace, when this control
// plane created the session.
func LinkSession(span trace.Span, id string) {
	if sc := createSpan(id); sc.IsValid() {
		span.AddLink(trace.Link{SpanContext: sc, Attributes: []attribute.KeyValue{attribute.String("openbase.link", SpanCreate)}})
	}
}

// Lifecycle traces one session's worker. Methods are safe on a nil receiver.
type Lifecycle struct {
	id    string
	start trace.Span
	began time.Time
}

// TrackSession starts tracking the session's worker for the active and
// pending gauges. Close must be called when the worker ends.
func TrackSession(id string, running bool) *Lifecycle {
	sessions.Lock()
	defer sessions.Unlock()
	e := entry(id)
	e.tracked, e.running = true, running
	return &Lifecycle{id: id}
}

// StartSandbox opens the session.start span (launch spec and runtime
// start) under the create span and returns the context for the runtime.
func (l *Lifecycle) StartSandbox(ctx context.Context) context.Context {
	if l == nil {
		return ctx
	}
	ctx, l.start = Tracer().Start(SessionContext(ctx, l.id), SpanStart, trace.WithAttributes(attribute.String(AttrSessionID, l.id)))
	l.began = time.Now()
	return ctx
}

// SandboxStarted ends session.start and, on success, opens session.ready,
// which ends when the agent is healthy and the session is RUNNING.
func (l *Lifecycle) SandboxStarted(err error) {
	if l == nil || l.start == nil {
		return
	}
	end(l.start, err)
	l.start = nil
	if err != nil {
		return
	}
	_, ready := Tracer().Start(SessionContext(context.Background(), l.id), SpanReady, trace.WithAttributes(attribute.String(AttrSessionID, l.id)))
	sessions.Lock()
	entry(l.id).ready = ready
	sessions.Unlock()
}

// Ready marks the session RUNNING.
func (l *Lifecycle) Ready() {
	if l == nil {
		return
	}
	sessions.Lock()
	e := entry(l.id)
	e.running = true
	ready := e.ready
	e.ready = nil
	sessions.Unlock()
	if ready != nil {
		ready.End()
	}
}

// Close ends the worker's tracking. A session.ready span still open ends
// with an error carrying the final status.
func (l *Lifecycle) Close() {
	if l == nil {
		return
	}
	if l.start != nil {
		end(l.start, errors.New("worker stopped while starting the sandbox"))
		l.start = nil
	}
	sessions.Lock()
	e := sessions.m[l.id]
	delete(sessions.m, l.id)
	sessions.Unlock()
	if e != nil && e.ready != nil {
		reason := e.ended
		if reason == "" {
			reason = "worker stopped"
		}
		e.ready.SetStatus(codes.Error, "session ended before it was ready: "+reason)
		e.ready.End()
	}
}

// SessionEnded counts a final status. reason is the contract failure reason,
// empty unless status is ERROR.
func SessionEnded(ctx context.Context, id, status, reason string) {
	m := get().metrics
	label := reason
	if label == "" {
		label = "none"
	}
	m.ended.Add(ctx, 1, metric.WithAttributes(attribute.String("status", status), attribute.String("reason", label)))
	if reason != "" {
		RecordError(ctx, "session", reason)
	}
	sessions.Lock()
	if e := sessions.m[id]; e != nil {
		e.ended = status
		if reason != "" {
			e.ended += " (" + reason + ")"
		}
	}
	sessions.Unlock()
}

// Create traces one create request.
type Create struct {
	ctx      context.Context
	span     trace.Span
	began    time.Time
	path     string
	admitted bool
}

// StartCreate opens the session.create span under the request's span.
func StartCreate(ctx context.Context) (context.Context, *Create) {
	ctx, span := Tracer().Start(ctx, SpanCreate)
	return ctx, &Create{ctx: ctx, span: span, began: time.Now(), path: PathCold}
}

// Admitted records a newly admitted session; call before its worker starts.
func (c *Create) Admitted(id string) {
	c.admitted = true
	c.span.SetAttributes(attribute.String(AttrSessionID, id))
	RememberSession(c.ctx, id)
}

// SetPath selects the create latency path (PathCold by default).
func (c *Create) SetPath(path string) { c.path = path }

// End closes the create span and counts the request by outcome, a fixed
// category such as "created", "capacity" or "start_failed". The create
// latency is recorded only for newly admitted sessions that reached RUNNING.
func (c *Create) End(err error, outcome string) {
	if err == nil && !c.admitted {
		outcome = "replayed"
	}
	get().metrics.created.Add(c.ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
	if err == nil && c.admitted {
		RecordCreateLatency(c.ctx, time.Since(c.began), c.path)
	}
	c.span.SetAttributes(attribute.String("openbase.create.outcome", outcome))
	end(c.span, err)
}

// StartRuntime opens a runtime driver's start span; call the returned
// function with Start's error. It also records the start latency.
func StartRuntime(ctx context.Context, runtime string) (context.Context, func(error)) {
	ctx, span := Tracer().Start(ctx, "runtime."+runtime+".start", trace.WithAttributes(attribute.String("openbase.runtime", runtime)))
	began := time.Now()
	return ctx, func(err error) {
		outcome := "ok"
		if err != nil {
			outcome = "error"
			RecordError(ctx, "runtime", "start_failed")
		}
		get().metrics.runtimeStart.Record(ctx, time.Since(began).Seconds(),
			metric.WithAttributes(attribute.String("runtime", runtime), attribute.String("outcome", outcome)))
		end(span, err)
	}
}

func end(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}
