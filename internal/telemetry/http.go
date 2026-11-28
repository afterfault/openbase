// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// HTTPHandler adds server spans and the OpenTelemetry HTTP server metrics
// (http.server.request.duration and body sizes) to h. Spans are named by
// the matched route pattern, so paths with IDs do not multiply span names
// or metric series. Health probes and WebSocket upgrades are passed through:
// the gateway traces its own upgrades (SpanConnect). Call it after Setup;
// with telemetry off it returns h unchanged.
func HTTPHandler(operation string, h http.Handler) http.Handler {
	s := get()
	if !s.enabled {
		return h
	}
	traced := otelhttp.NewHandler(h, operation,
		otelhttp.WithTracerProvider(s.tracers), otelhttp.WithMeterProvider(s.meters), otelhttp.WithPropagators(s.propagate),
		// A fixed server name: the default, the request's Host header, is
		// chosen by the client and would let it create metric series.
		// The ":0" keeps the Host header's port out of the attributes too.
		otelhttp.WithServerName(operation+":0"),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || isUpgrade(r) {
			h.ServeHTTP(w, r)
			return
		}
		traced.ServeHTTP(w, r)
	})
}

func isUpgrade(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "upgrade") {
				return true
			}
		}
	}
	return false
}

// Connect traces one CDP WebSocket upgrade through the gateway: the
// gateway.connect span covers authentication, the agent dial and the
// handshake, and the connections gauge counts the client until End.
// Methods are safe on a nil receiver.
type Connect struct {
	ctx       context.Context
	span      trace.Span
	w         *statusWriter
	connected bool
}

// StartConnect opens gateway.connect, continuing a traceparent the client
// sent. Use the returned writer and request in place of w and r, and call
// End when the connection is over.
func StartConnect(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request, *Connect) {
	s := get()
	if !s.enabled {
		return w, r, nil
	}
	ctx := s.propagate.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := s.tracer.Start(ctx, SpanConnect, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("http.request.method", r.Method), attribute.String("openbase.cdp.target", cdpTarget(r.URL.Path))))
	sw := &statusWriter{ResponseWriter: w}
	return sw, r.WithContext(ctx), &Connect{ctx: ctx, span: span, w: sw}
}

func cdpTarget(path string) string {
	if strings.HasPrefix(path, "/devtools/page/") {
		return "page"
	}
	return "browser"
}

// Session names the authenticated session and links its create trace.
func (c *Connect) Session(id string) {
	if c == nil {
		return
	}
	c.span.SetAttributes(attribute.String(AttrSessionID, id))
	LinkSession(c.span, id)
}

// Connected ends the handshake span and counts the open connection.
func (c *Connect) Connected() {
	if c == nil || c.connected {
		return
	}
	c.connected = true
	get().metrics.connections.Add(c.ctx, 1)
	c.span.SetAttributes(attribute.Int("http.response.status_code", http.StatusSwitchingProtocols))
	c.span.End()
}

// End closes the connection's telemetry. A handshake that never connected
// ends its span with the HTTP status the gateway answered.
func (c *Connect) End() {
	if c == nil {
		return
	}
	if c.connected {
		get().metrics.connections.Add(c.ctx, -1)
		return
	}
	code := c.w.code
	reason := "aborted"
	if code != 0 {
		reason = "http_" + strconv.Itoa(code)
		c.span.SetAttributes(attribute.Int("http.response.status_code", code))
	}
	c.span.SetStatus(codes.Error, "CDP connect failed: "+reason)
	RecordError(c.ctx, "gateway", reason)
	c.span.End()
}

// statusWriter records the status of a refused upgrade and keeps the
// writer hijackable for the WebSocket handshake.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil && errors.Is(err, http.ErrNotSupported) {
		return nil, nil, errors.New("http.ResponseWriter does not implement http.Hijacker")
	}
	return conn, rw, err
}
