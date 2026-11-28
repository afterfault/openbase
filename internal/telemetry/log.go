// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"errors"
	"log/slog"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/trace"
)

// Log attribute keys added or read by LogHandler.
const (
	LogTraceID = "trace_id"
	LogSpanID  = "span_id"
	// LogSessionID is the attribute the control plane logs session IDs
	// under. A record without a span in its context but with this
	// attribute is correlated with the session's create trace.
	LogSessionID = "session_id"
)

// LogHandler wraps inner so that every record logged with a context that
// carries a span (logger.InfoContext(ctx, ...)) gets trace_id and span_id.
// Records without one that name a live session (session_id) get the IDs of
// that session's session.create span instead.
// With the logs signal on, records the inner handler accepts are also
// exported over OTLP with their trace context. Call it after Setup.
func LogHandler(inner slog.Handler) slog.Handler {
	h := &logHandler{inner: inner}
	if s := get(); s.enabled && s.logs {
		h.export = otelslog.NewHandler(ScopeName, otelslog.WithLoggerProvider(s.loggers))
	}
	return h
}

type logHandler struct {
	inner, export slog.Handler
	session       string // session_id bound with WithAttrs
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() && get().enabled {
		if sc = createSpan(h.sessionOf(r)); sc.IsValid() {
			ctx = trace.ContextWithSpanContext(ctx, sc)
		}
	}
	local := r
	if sc.IsValid() {
		local = r.Clone()
		local.AddAttrs(slog.String(LogTraceID, sc.TraceID().String()), slog.String(LogSpanID, sc.SpanID().String()))
	}
	err := h.inner.Handle(ctx, local)
	if h.export != nil {
		err = errors.Join(err, h.export.Handle(ctx, r))
	}
	return err
}

func (h *logHandler) sessionOf(r slog.Record) string {
	id := h.session
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == LogSessionID && a.Value.Kind() == slog.KindString {
			id = a.Value.String()
			return false
		}
		return true
	})
	return id
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := &logHandler{inner: h.inner.WithAttrs(attrs), session: h.session}
	for _, a := range attrs {
		if a.Key == LogSessionID && a.Value.Kind() == slog.KindString {
			c.session = a.Value.String()
		}
	}
	if h.export != nil {
		c.export = h.export.WithAttrs(attrs)
	}
	return c
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	c := &logHandler{inner: h.inner.WithGroup(name), session: h.session}
	if h.export != nil {
		c.export = h.export.WithGroup(name)
	}
	return c
}
