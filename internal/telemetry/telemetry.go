// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package telemetry wires OpenTelemetry traces, metrics and logs into the
// control plane. It is off unless OPENBASE_OTEL_ENDPOINT is set: then every
// helper here is a no-op that builds no exporter and opens no connection.
//
// Every exporter option is set explicitly from internal/config, so the
// SDK's own OTEL_* environment variables do not change where or how
// OpenBase exports (see docs/telemetry.md for the exceptions).
package telemetry

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/exemplar"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/version"
)

// ScopeName is the instrumentation scope of every OpenBase span, metric and log.
const ScopeName = "github.com/afterfault/openbase"

// exportTimeout bounds one export request, so an unreachable collector
// cannot hold a batch or a shutdown for long.
const exportTimeout = 10 * time.Second

type state struct {
	enabled   bool
	tracer    trace.Tracer
	tracers   trace.TracerProvider
	meters    metric.MeterProvider
	loggers   log.LoggerProvider
	logs      bool
	metrics   *instruments
	propagate propagation.TextMapPropagator
}

var current atomic.Pointer[state]

func init() { install(disabled()) }

func disabled() *state {
	tp, mp := tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider()
	return &state{tracer: tp.Tracer(ScopeName), tracers: tp, meters: mp, loggers: lognoop.NewLoggerProvider(),
		metrics: newInstruments(mp.Meter(ScopeName)), propagate: propagation.TraceContext{}}
}

func install(s *state) { current.Store(s) }
func get() *state      { return current.Load() }

// Enabled reports whether Setup installed exporters.
func Enabled() bool { return get().enabled }

// Tracer returns the OpenBase tracer (a no-op while telemetry is off).
func Tracer() trace.Tracer { return get().tracer }

// Meter returns the OpenBase meter, for instruments other packages add
// (for example the warm pool's). It is a no-op while telemetry is off.
// Instruments created before Setup stay no-ops, so create them afterwards.
func Meter() metric.Meter { return get().meters.Meter(ScopeName) }

// Setup installs exporters for the configured signals and returns the
// function that flushes and stops them. With telemetry off it installs
// nothing and returns a no-op shutdown.
func Setup(ctx context.Context, cfg config.Telemetry) (func(context.Context) error, error) {
	if !cfg.Enabled() {
		install(disabled())
		return func(context.Context) error { return nil }, nil
	}
	res := newResource(cfg)
	client := &http.Client{Timeout: exportTimeout, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns: 4, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true,
	}}
	s := &state{enabled: true, propagate: propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})}
	var stops []func(context.Context) error
	fail := func(err error) (func(context.Context) error, error) {
		for _, stop := range stops {
			_ = stop(ctx)
		}
		return nil, err
	}
	headers := map[string]string{}
	for k, v := range cfg.Headers {
		headers[k] = v
	}
	tp := trace.TracerProvider(tracenoop.NewTracerProvider())
	if cfg.Traces {
		exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(cfg.Endpoint+"/v1/traces"), otlptracehttp.WithHeaders(headers),
			otlptracehttp.WithHTTPClient(client), otlptracehttp.WithTimeout(exportTimeout), otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
		if err != nil {
			return fail(errors.New("OpenTelemetry trace exporter: " + err.Error()))
		}
		sdk := sdktrace.NewTracerProvider(sdktrace.WithResource(res),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
			sdktrace.WithRawSpanLimits(spanLimits()),
			sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(5*time.Second), sdktrace.WithMaxQueueSize(sdktrace.DefaultMaxQueueSize),
				sdktrace.WithMaxExportBatchSize(sdktrace.DefaultMaxExportBatchSize), sdktrace.WithExportTimeout(exportTimeout)))
		stops = append(stops, sdk.Shutdown)
		tp = sdk
	}
	mp := metric.MeterProvider(metricnoop.NewMeterProvider())
	if cfg.Metrics {
		exp, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(cfg.Endpoint+"/v1/metrics"), otlpmetrichttp.WithHeaders(headers),
			otlpmetrichttp.WithHTTPClient(client), otlpmetrichttp.WithTimeout(exportTimeout), otlpmetrichttp.WithCompression(otlpmetrichttp.GzipCompression),
			otlpmetrichttp.WithTemporalitySelector(sdkmetric.DefaultTemporalitySelector), otlpmetrichttp.WithAggregationSelector(sdkmetric.DefaultAggregationSelector))
		if err != nil {
			return fail(errors.New("OpenTelemetry metric exporter: " + err.Error()))
		}
		sdk := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithExemplarFilter(exemplar.TraceBasedFilter),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(cfg.MetricInterval), sdkmetric.WithTimeout(exportTimeout))))
		stops = append(stops, sdk.Shutdown)
		mp = sdk
	}
	lp := log.LoggerProvider(lognoop.NewLoggerProvider())
	if cfg.Logs {
		exp, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(cfg.Endpoint+"/v1/logs"), otlploghttp.WithHeaders(headers),
			otlploghttp.WithHTTPClient(client), otlploghttp.WithTimeout(exportTimeout), otlploghttp.WithCompression(otlploghttp.GzipCompression))
		if err != nil {
			return fail(errors.New("OpenTelemetry log exporter: " + err.Error()))
		}
		sdk := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithAttributeCountLimit(128), sdklog.WithAttributeValueLengthLimit(-1),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(exp, sdklog.WithExportInterval(time.Second), sdklog.WithMaxQueueSize(2048),
				sdklog.WithExportMaxBatchSize(512), sdklog.WithExportTimeout(exportTimeout))))
		stops = append(stops, sdk.Shutdown)
		lp, s.logs = sdk, true
	}
	s.tracers, s.meters, s.loggers = tp, mp, lp
	s.tracer = tp.Tracer(ScopeName, trace.WithInstrumentationVersion(version.Version))
	meter := mp.Meter(ScopeName, metric.WithInstrumentationVersion(version.Version))
	s.metrics = newInstruments(meter)
	reg, err := registerGauges(meter, s.metrics)
	if err != nil {
		return fail(errors.New("OpenTelemetry gauges: " + err.Error()))
	}
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(s.propagate)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(reportError))
	install(s)
	var once sync.Once
	return func(ctx context.Context) error {
		var err error
		once.Do(func() {
			install(disabled())
			err = reg.Unregister()
			for _, stop := range stops {
				err = errors.Join(err, stop(ctx))
			}
		})
		return err
	}, nil
}

func newResource(cfg config.Telemetry) *resource.Resource {
	attrs := make([]attribute.KeyValue, 0, len(cfg.ResourceAttributes)+2)
	for k, v := range cfg.ResourceAttributes {
		attrs = append(attrs, attribute.String(k, v))
	}
	// The dedicated settings win over the same keys in the attribute list.
	attrs = append(attrs, semconv.ServiceName(cfg.ServiceName), semconv.ServiceVersion(version.Version))
	return resource.NewWithAttributes(semconv.SchemaURL, attrs...)
}

// spanLimits are the SDK defaults, set literally because NewSpanLimits reads
// the OTEL_SPAN_* environment variables.
func spanLimits() sdktrace.SpanLimits {
	return sdktrace.SpanLimits{
		AttributeValueLengthLimit: -1, AttributeCountLimit: sdktrace.DefaultAttributeCountLimit,
		EventCountLimit: sdktrace.DefaultEventCountLimit, LinkCountLimit: sdktrace.DefaultLinkCountLimit,
		AttributePerEventCountLimit: sdktrace.DefaultAttributePerEventCountLimit, AttributePerLinkCountLimit: sdktrace.DefaultAttributePerLinkCountLimit,
	}
}

var (
	errorLogger atomic.Pointer[slog.Logger]
	lastError   atomic.Int64
)

// SetErrorLogger sends export failures (an unreachable collector, a
// rejected batch) to logger, at most once a minute.
func SetErrorLogger(l *slog.Logger) { errorLogger.Store(l) }

func reportError(err error) {
	l := errorLogger.Load()
	if l == nil || err == nil {
		return
	}
	now := time.Now().UnixNano()
	last := lastError.Load()
	if now-last < int64(time.Minute) || !lastError.CompareAndSwap(last, now) {
		return
	}
	l.Warn("OpenTelemetry export failed; telemetry is being dropped", "error", err.Error())
}
