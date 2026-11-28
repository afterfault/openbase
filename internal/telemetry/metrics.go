// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metric names. Attributes are low-cardinality by rule: never a session,
// project or key ID.
const (
	MetricSessionsCreated   = "openbase.sessions.created"
	MetricSessionsEnded     = "openbase.sessions.ended"
	MetricSessionsActive    = "openbase.sessions.active"
	MetricSessionsPending   = "openbase.sessions.pending"
	MetricCreateDuration    = "openbase.session.create.duration"
	MetricRuntimeStart      = "openbase.runtime.start.duration"
	MetricGatewayConnection = "openbase.gateway.connections"
	MetricErrors            = "openbase.errors"
	MetricEgressBlocked     = "openbase.egress.blocked"
)

// Create paths for RecordCreateLatency.
const (
	PathCold   = "cold"
	PathWarm   = "warm"
	PathBypass = "bypass"
)

// latencyBuckets (seconds) cover a warm claim (tens of milliseconds) to a
// gVisor cold start near the start timeout.
var latencyBuckets = []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 7.5, 10, 15, 20, 30, 45, 60}

type instruments struct {
	created, ended, errors, egress metric.Int64Counter
	createLatency, runtimeStart    metric.Float64Histogram
	connections                    metric.Int64UpDownCounter
	active, pending                metric.Int64ObservableGauge
}

// newInstruments never fails: an instrument the SDK rejects is replaced by
// the no-op the SDK returns alongside the error.
func newInstruments(m metric.Meter) *instruments {
	i := &instruments{}
	i.created, _ = m.Int64Counter(MetricSessionsCreated, metric.WithUnit("{session}"), metric.WithDescription("Session create requests by outcome"))
	i.ended, _ = m.Int64Counter(MetricSessionsEnded, metric.WithUnit("{session}"), metric.WithDescription("Sessions that reached a final status, by status and failure reason"))
	i.errors, _ = m.Int64Counter(MetricErrors, metric.WithUnit("{error}"), metric.WithDescription("Failures by component and reason"))
	i.egress, _ = m.Int64Counter(MetricEgressBlocked, metric.WithUnit("{request}"), metric.WithDescription("Browser requests the egress policy refused, by reason"))
	i.createLatency, _ = m.Float64Histogram(MetricCreateDuration, metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(latencyBuckets...),
		metric.WithDescription("Time from the create request to RUNNING, by path (cold, warm, bypass)"))
	i.runtimeStart, _ = m.Float64Histogram(MetricRuntimeStart, metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(latencyBuckets...),
		metric.WithDescription("Time the runtime driver took to start a sandbox, by runtime and outcome"))
	i.connections, _ = m.Int64UpDownCounter(MetricGatewayConnection, metric.WithUnit("{connection}"), metric.WithDescription("Open CDP client connections through the gateway"))
	return i
}

// registerGauges reports the sessions this control plane is running.
func registerGauges(m metric.Meter, i *instruments) (metric.Registration, error) {
	var err error
	if i.active, err = m.Int64ObservableGauge(MetricSessionsActive, metric.WithUnit("{session}"), metric.WithDescription("RUNNING sessions owned by this control plane")); err != nil {
		return nil, err
	}
	if i.pending, err = m.Int64ObservableGauge(MetricSessionsPending, metric.WithUnit("{session}"), metric.WithDescription("PENDING sessions owned by this control plane")); err != nil {
		return nil, err
	}
	return m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		pending, running := sessionCounts()
		o.ObserveInt64(i.active, int64(running))
		o.ObserveInt64(i.pending, int64(pending))
		return nil
	}, i.active, i.pending)
}

// RecordCreateLatency records the time from a create request to RUNNING.
// path is PathCold, PathWarm or PathBypass.
func RecordCreateLatency(ctx context.Context, d time.Duration, path string) {
	get().metrics.createLatency.Record(ctx, d.Seconds(), metric.WithAttributes(attribute.String("path", path)))
}

// RecordEgressBlock counts a browser request the egress policy refused.
// reason is a fixed category such as "private_range" or "not_allowed_domain".
func RecordEgressBlock(ctx context.Context, reason string) {
	get().metrics.egress.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}

// RecordError counts a failure. component and reason must be fixed
// categories, never IDs or messages.
func RecordError(ctx context.Context, component, reason string) {
	get().metrics.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("component", component), attribute.String("reason", reason)))
}
