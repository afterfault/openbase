// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/afterfault/openbase/internal/config"
)

// collector is a fake OTLP/HTTP receiver that records each request.
type collector struct {
	mu       sync.Mutex
	requests []recorded
	srv      *httptest.Server
}

type recorded struct {
	path    string
	headers http.Header
}

func newCollector(t *testing.T) *collector {
	c := &collector{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		c.mu.Lock()
		c.requests = append(c.requests, recorded{r.URL.Path, r.Header.Clone()})
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *collector) got() []recorded {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recorded(nil), c.requests...)
}

// exercise drives every helper once, as the control plane would.
func exercise(t *testing.T) {
	t.Helper()
	ctx, op := StartCreate(context.Background())
	op.Admitted("s-1")
	l := TrackSession("s-1", false)
	start := l.StartSandbox(context.Background())
	_, done := StartRuntime(start, "docker")
	done(nil)
	l.SandboxStarted(nil)
	l.Ready()
	op.End(nil, "created")
	RecordEgressBlock(ctx, "private_range")
	RecordError(ctx, "test", "exercise")
	var buf bytes.Buffer
	slog.New(LogHandler(slog.NewJSONHandler(&buf, nil))).InfoContext(ctx, "hello")
	SessionEnded(ctx, "s-1", "COMPLETED", "")
	l.Close()
}

// The SDK's own variables must not redirect or enable export.
func setSDKEnv(t *testing.T, url string) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", url+"/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", url+"/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-from-env=1")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	t.Setenv("OTEL_SERVICE_NAME", "from-env")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "env.attr=1")
}

func TestOffIsNoopWithoutNetwork(t *testing.T) {
	trap := newCollector(t)
	setSDKEnv(t, trap.srv.URL)
	shutdown, err := Setup(context.Background(), config.Telemetry{})
	if err != nil {
		t.Fatal(err)
	}
	if Enabled() {
		t.Fatal("telemetry enabled without an endpoint")
	}
	h := &countingHandler{}
	if got, ok := HTTPHandler("x", h).(*countingHandler); !ok || got != h {
		t.Fatal("HTTPHandler wrapped the handler while telemetry is off")
	}
	_, span := Tracer().Start(context.Background(), "x")
	if span.IsRecording() || span.SpanContext().IsValid() {
		t.Fatal("tracer records while telemetry is off")
	}
	span.End()
	exercise(t)
	w, r, connect := StartConnect(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if connect != nil || r == nil || w == nil {
		t.Fatal("StartConnect traced while telemetry is off")
	}
	connect.Session("s-1")
	connect.Connected()
	connect.End()
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(trap.got()); n != 0 {
		t.Fatalf("telemetry off sent %d requests", n)
	}
	if p, r := sessionCounts(); p != 0 || r != 0 {
		t.Fatalf("session registry leaked: pending %d running %d", p, r)
	}
}

type countingHandler struct{ n int }

func (h *countingHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	h.n++
	w.WriteHeader(http.StatusNoContent)
}

func TestExportUsesOpenBaseSettingsOnly(t *testing.T) {
	want, trap := newCollector(t), newCollector(t)
	setSDKEnv(t, trap.srv.URL)
	cfg := config.Telemetry{Endpoint: want.srv.URL, Headers: map[string]string{"X-Collector-Token": "t0ken"}, ServiceName: "openbase",
		SampleRatio: 1, Traces: true, Metrics: true, Logs: true, MetricInterval: time.Hour}
	shutdown, err := Setup(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !Enabled() {
		t.Fatal("telemetry off with an endpoint")
	}
	exercise(t)
	h := HTTPHandler("test", &countingHandler{})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/sessions", nil))
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if Enabled() {
		t.Fatal("shutdown left telemetry installed")
	}
	paths := map[string]bool{}
	for _, r := range want.got() {
		paths[r.path] = true
		if r.headers.Get("X-Collector-Token") != "t0ken" || r.headers.Get("X-From-Env") != "" {
			t.Fatalf("%s headers: %v", r.path, r.headers)
		}
		if r.headers.Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s is not compressed", r.path)
		}
	}
	for _, p := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if !paths[p] {
			t.Errorf("no export to %s (got %v)", p, paths)
		}
	}
	if n := len(trap.got()); n != 0 {
		t.Fatalf("the SDK's environment redirected %d requests", n)
	}
}

func TestUnreachableCollectorDoesNotBlock(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close() // nothing listens here now
	shutdown, err := Setup(context.Background(), config.Telemetry{Endpoint: "http://" + addr, ServiceName: "openbase", SampleRatio: 1,
		Traces: true, Metrics: true, Logs: true, MetricInterval: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	SetErrorLogger(slog.New(slog.NewJSONHandler(&syncWriter{w: &logs}, nil)))
	t.Cleanup(func() { SetErrorLogger(nil); lastError.Store(0) })
	lastError.Store(0)
	began := time.Now()
	for range 50 {
		exercise(t)
	}
	if time.Since(began) > time.Second {
		t.Fatalf("recording blocked on an unreachable collector: %v", time.Since(began))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	began = time.Now()
	_ = shutdown(ctx) // an error is expected: the batches could not be delivered
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("shutdown took %v with an unreachable collector", d)
	}
	if !strings.Contains(syncString(&logs), "OpenTelemetry export failed") {
		t.Fatalf("export failure was not reported: %q", syncString(&logs))
	}
}

var logMu sync.Mutex

type syncWriter struct{ w *bytes.Buffer }

func (s *syncWriter) Write(b []byte) (int, error) {
	logMu.Lock()
	defer logMu.Unlock()
	return s.w.Write(b)
}

func syncString(b *bytes.Buffer) string {
	logMu.Lock()
	defer logMu.Unlock()
	return b.String()
}

// installTest installs in-memory providers and returns the span recorder
// and the metric reader.
func installTest(t *testing.T) (*tracetest.SpanRecorder, *sdkmetric.ManualReader) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	s := &state{enabled: true, tracer: tp.Tracer(ScopeName), tracers: tp, meters: mp, loggers: disabled().loggers,
		propagate: propagation.TraceContext{}, metrics: newInstruments(mp.Meter(ScopeName))}
	reg, err := registerGauges(mp.Meter(ScopeName), s.metrics)
	if err != nil {
		t.Fatal(err)
	}
	install(s)
	t.Cleanup(func() {
		_ = reg.Unregister()
		install(disabled())
		_ = tp.Shutdown(context.Background())
		_ = mp.Shutdown(context.Background())
	})
	return rec, reader
}

func spanNamed(t *testing.T, rec *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range rec.Ended() {
		if s.Name() == name {
			return s
		}
	}
	t.Fatalf("no span %q", name)
	return nil
}

func TestSessionChainCrossesTheWorkerGoroutine(t *testing.T) {
	rec, reader := installTest(t)
	request, reqSpan := Tracer().Start(context.Background(), "POST /v1/sessions")
	_, op := StartCreate(request)
	op.Admitted("s-chain")
	// The lifecycle worker runs detached from the request, with its own
	// context, as session.Service.run does.
	ready := make(chan struct{})
	finish := make(chan struct{})
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		l := TrackSession("s-chain", false)
		defer l.Close()
		start := l.StartSandbox(context.Background())
		_, done := StartRuntime(start, "docker")
		done(nil)
		l.SandboxStarted(nil)
		l.Ready()
		close(ready)
		<-finish
		SessionEnded(context.Background(), "s-chain", "COMPLETED", "")
	}()
	<-ready
	op.End(nil, "created")
	reqSpan.End()

	// A CDP client connects while the session runs.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, connect := StartConnect(w, r)
		defer connect.End()
		connect.Session("s-chain")
		connect.Connected()
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/devtools/page/ABC")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	var gauges metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &gauges); err != nil {
		t.Fatal(err)
	}
	if v := gaugeValue(t, gauges, MetricSessionsActive); v != 1 {
		t.Fatalf("active gauge %d while running", v)
	}
	close(finish)
	<-workerDone

	create := spanNamed(t, rec, SpanCreate)
	if create.Parent().SpanID() != reqSpan.SpanContext().SpanID() {
		t.Fatal("session.create is not a child of the request span")
	}
	traceID := create.SpanContext().TraceID()
	start := spanNamed(t, rec, SpanStart)
	runtimeSpan := spanNamed(t, rec, "runtime.docker.start")
	readySpan := spanNamed(t, rec, SpanReady)
	for _, s := range []sdktrace.ReadOnlySpan{start, runtimeSpan, readySpan} {
		if s.SpanContext().TraceID() != traceID {
			t.Fatalf("%s is in another trace", s.Name())
		}
	}
	if start.Parent().SpanID() != create.SpanContext().SpanID() || readySpan.Parent().SpanID() != create.SpanContext().SpanID() {
		t.Fatal("worker spans are not children of session.create")
	}
	if runtimeSpan.Parent().SpanID() != start.SpanContext().SpanID() {
		t.Fatal("the runtime span is not a child of session.start")
	}
	connect := spanNamed(t, rec, SpanConnect)
	if connect.SpanKind() != trace.SpanKindServer {
		t.Fatalf("gateway.connect kind %v", connect.SpanKind())
	}
	linked := false
	for _, l := range connect.Links() {
		linked = linked || l.SpanContext.SpanID() == create.SpanContext().SpanID()
	}
	if !linked {
		t.Fatal("gateway.connect does not link the create span")
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if v := gaugeValue(t, rm, MetricSessionsActive); v != 0 {
		t.Fatalf("active gauge %d after the worker ended", v)
	}
	if v := sumValue(t, rm, MetricSessionsCreated, "outcome", "created"); v != 1 {
		t.Fatalf("created counter %d", v)
	}
	if v := sumValue(t, rm, MetricSessionsEnded, "status", "COMPLETED"); v != 1 {
		t.Fatalf("ended counter %d", v)
	}
	if n := histogramCount(t, rm, MetricCreateDuration, "path", PathCold); n != 1 {
		t.Fatalf("create latency count %d", n)
	}
	if n := histogramCount(t, rm, MetricRuntimeStart, "runtime", "docker"); n != 1 {
		t.Fatalf("runtime start count %d", n)
	}
	assertNoSessionIDs(t, rm)
}

func TestReadySpanEndsWithTheFailure(t *testing.T) {
	rec, reader := installTest(t)
	_, op := StartCreate(context.Background())
	op.Admitted("s-fail")
	l := TrackSession("s-fail", false)
	l.StartSandbox(context.Background())
	l.SandboxStarted(nil)
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if v := gaugeValue(t, rm, MetricSessionsPending); v != 1 {
		t.Fatalf("pending gauge %d", v)
	}
	SessionEnded(context.Background(), "s-fail", "ERROR", "browser_start_failed")
	l.Close()
	op.End(errString("browser did not start"), "start_failed")
	ready := spanNamed(t, rec, SpanReady)
	if ready.Status().Code.String() != "Error" || !strings.Contains(ready.Status().Description, "browser_start_failed") {
		t.Fatalf("ready status %+v", ready.Status())
	}
	if create := spanNamed(t, rec, SpanCreate); create.Status().Code.String() != "Error" {
		t.Fatalf("create status %+v", create.Status())
	}
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if v := sumValue(t, rm, MetricErrors, "reason", "browser_start_failed"); v != 1 {
		t.Fatalf("errors counter %d", v)
	}
	if v := sumValue(t, rm, MetricSessionsCreated, "outcome", "start_failed"); v != 1 {
		t.Fatalf("created{start_failed} %d", v)
	}
	if n := histogramCount(t, rm, MetricCreateDuration, "path", PathCold); n != 0 {
		t.Fatalf("a failed create recorded latency (%d)", n)
	}
	if p, r := sessionCounts(); p != 0 || r != 0 {
		t.Fatalf("registry leaked: pending %d running %d", p, r)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestRefusedConnectRecordsStatus(t *testing.T) {
	rec, reader := installTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w, _, connect := StartConnect(w, r)
		defer connect.End()
		http.Error(w, "Invalid connection credentials", http.StatusUnauthorized)
	}))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/", nil)
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
	propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(context.Background(), parent), propagation.HeaderCarrier(req.Header))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	span := spanNamed(t, rec, SpanConnect)
	if span.Status().Code.String() != "Error" || span.Parent().TraceID() != parent.TraceID() {
		t.Fatalf("status %+v parent %v", span.Status(), span.Parent())
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if v := sumValue(t, rm, MetricErrors, "reason", "http_401"); v != 1 {
		t.Fatalf("gateway error counter %d", v)
	}
}

func TestHTTPHandlerNamesSpansByRoute(t *testing.T) {
	rec, reader := installTest(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := HTTPHandler("openbase.public", mux)
	for i, path := range []string{"/v1/sessions/one", "/v1/sessions/two", "/healthz"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = fmt.Sprintf("attacker-%d.example:%d", i, 40000+i)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	upgrade := httptest.NewRequest("GET", "/v1/sessions/three", nil)
	upgrade.Header.Set("Upgrade", "websocket")
	upgrade.Header.Set("Connection", "keep-alive, Upgrade")
	h.ServeHTTP(httptest.NewRecorder(), upgrade)
	ended := rec.Ended()
	if len(ended) != 2 {
		t.Fatalf("%d spans, want 2 (health probes and upgrades are not traced)", len(ended))
	}
	for _, s := range ended {
		if s.Name() != "GET /v1/sessions/{id}" {
			t.Fatalf("span name %q", s.Name())
		}
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	if histogramCount(t, rm, "http.server.request.duration", "http.route", "/v1/sessions/{id}") != 2 {
		t.Fatal("HTTP server duration not recorded per route")
	}
	assertNoSessionIDs(t, rm)
}

func TestLogHandlerAddsTraceIDs(t *testing.T) {
	rec0, _ := installTest(t)
	recorder := func(*testing.T) *tracetest.SpanRecorder { return rec0 }
	var buf bytes.Buffer
	logger := slog.New(LogHandler(slog.NewJSONHandler(&buf, nil))).With("component", "test")
	ctx, span := Tracer().Start(context.Background(), "op")
	logger.InfoContext(ctx, "with span")
	span.End()
	logger.Info("without span")
	logger.InfoContext(context.Background(), "background")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines %q", lines)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec[LogTraceID] != span.SpanContext().TraceID().String() || rec[LogSpanID] != span.SpanContext().SpanID().String() || rec["component"] != "test" {
		t.Fatalf("record %v", rec)
	}
	for _, line := range lines[1:] {
		if strings.Contains(line, LogTraceID) {
			t.Fatalf("record without a span carries a trace ID: %s", line)
		}
	}
	// A record without a span that names a live session joins its trace.
	_, op := StartCreate(context.Background())
	op.Admitted("s-log")
	l := TrackSession("s-log", false)
	buf.Reset()
	logger.Warn("sandbox cleanup will retry", LogSessionID, "s-log")
	logger.With(LogSessionID, "s-log").Info("bound")
	logger.Warn("unknown", LogSessionID, "s-other")
	op.End(nil, "created")
	l.Close()
	createSC := spanNamed(t, recorder(t), SpanCreate).SpanContext()
	lines = strings.Split(strings.TrimSpace(buf.String()), "\n")
	for i, line := range lines[:2] {
		rec = map[string]any{}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec[LogTraceID] != createSC.TraceID().String() || rec[LogSpanID] != createSC.SpanID().String() {
			t.Fatalf("session record %d not correlated: %v", i, rec)
		}
	}
	if strings.Contains(lines[2], LogTraceID) {
		t.Fatalf("record for an unknown session carries a trace ID: %s", lines[2])
	}
	// Levels follow the wrapped handler.
	quiet := slog.New(LogHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if quiet.Enabled(ctx, slog.LevelInfo) {
		t.Fatal("LogHandler enabled a level the inner handler drops")
	}
}

func TestStatusWriterKeepsHijack(t *testing.T) {
	installTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w, _, connect := StartConnect(w, r)
		defer connect.End()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		connect.Connected()
		_, _ = rw.WriteString("HTTP/1.1 204 No Content\r\n\r\n")
		_ = rw.Flush()
		_ = conn.Close()
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func gaugeValue(t *testing.T, rm metricdata.ResourceMetrics, name string) int64 {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				g := m.Data.(metricdata.Gauge[int64])
				if len(g.DataPoints) == 0 {
					return 0
				}
				return g.DataPoints[0].Value
			}
		}
	}
	return 0
}

func sumValue(t *testing.T, rm metricdata.ResourceMetrics, name, key, value string) int64 {
	t.Helper()
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if s, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == name {
				for _, dp := range s.DataPoints {
					if v, ok := dp.Attributes.Value(attributeKey(key)); ok && v.AsString() == value {
						n += dp.Value
					}
				}
			}
		}
	}
	return n
}

func histogramCount(t *testing.T, rm metricdata.ResourceMetrics, name, key, value string) uint64 {
	t.Helper()
	var n uint64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == name {
				for _, dp := range h.DataPoints {
					if v, ok := dp.Attributes.Value(attributeKey(key)); ok && v.AsString() == value {
						n += dp.Count
					}
				}
			}
		}
	}
	return n
}

// assertNoSessionIDs enforces the low-cardinality rule on every metric: no
// attribute names a session, a raw path, the request's host or its port
// (40000 and up in these tests). It checks attributes only, since values and
// timestamps can contain any digits.
func assertNoSessionIDs(t *testing.T, rm metricdata.ResourceMetrics) {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			for _, set := range metricAttributeSets(m.Data) {
				for _, kv := range set.ToSlice() {
					k, v := string(kv.Key), kv.Value.String()
					if k == AttrSessionID || strings.Contains(v, "attacker-") || strings.Contains(v, "s-chain") || strings.Contains(v, "/v1/sessions/one") || strings.HasPrefix(v, "4000") {
						t.Fatalf("metric %s carries %s=%q, a session ID, raw path, host or port", m.Name, k, v)
					}
				}
			}
		}
	}
}

// metricAttributeSets returns the attribute set of every data point.
func metricAttributeSets(data metricdata.Aggregation) []attribute.Set {
	var sets []attribute.Set
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Sum[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Gauge[int64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Gauge[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Histogram[int64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.Histogram[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.ExponentialHistogram[int64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	case metricdata.ExponentialHistogram[float64]:
		for _, dp := range d.DataPoints {
			sets = append(sets, dp.Attributes)
		}
	}
	return sets
}
