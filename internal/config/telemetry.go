// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Telemetry holds the OpenTelemetry settings (OPENBASE_OTEL_*). Telemetry is
// off unless Endpoint is set; nothing is exported and no exporter is built.
type Telemetry struct {
	// Endpoint is the collector's OTLP/HTTP base URL, e.g. http://otel-collector:4318.
	// Signals are sent to Endpoint + /v1/traces, /v1/metrics and /v1/logs.
	Endpoint string
	// Headers are sent with every export request (collector credentials).
	Headers map[string]string
	// ServiceName is the service.name resource attribute.
	ServiceName string
	// SampleRatio is the share of new traces recorded (0 to 1); a sampled
	// parent from the caller's traceparent header is always followed.
	SampleRatio float64
	// ResourceAttributes are added to every exported span, metric and log.
	ResourceAttributes map[string]string
	// Traces, Metrics and Logs select the exported signals.
	Traces, Metrics, Logs bool
	// MetricInterval is how often metrics are exported.
	MetricInterval time.Duration
}

// Enabled reports whether an OTLP endpoint is configured.
func (t Telemetry) Enabled() bool { return t.Endpoint != "" }

// TelemetryProtocol is the only supported OTLP transport.
const TelemetryProtocol = "http/protobuf"

var otelKey = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~\x60-]+$`)

// LoadTelemetry reads the OPENBASE_OTEL_* settings. Errors never echo header
// or attribute values, which can carry collector credentials.
func LoadTelemetry() (Telemetry, error) {
	t := Telemetry{ServiceName: setting("OTEL_SERVICE_NAME", "openbase")}
	if s := setting("OTEL_ENDPOINT", ""); s != "" {
		var err error
		if t.Endpoint, err = baseURL("OTEL_ENDPOINT", s, "http", "https"); err != nil {
			return t, err
		}
	}
	switch p := setting("OTEL_PROTOCOL", TelemetryProtocol); p {
	case TelemetryProtocol:
	case "grpc":
		return t, errors.New("OPENBASE_OTEL_PROTOCOL grpc is not supported; use http/protobuf (the collector's port 4318)")
	default:
		return t, errors.New("OPENBASE_OTEL_PROTOCOL must be http/protobuf")
	}
	var err error
	if t.Headers, err = otelPairs("OTEL_HEADERS"); err != nil {
		return t, err
	}
	if t.ResourceAttributes, err = otelPairs("OTEL_RESOURCE_ATTRIBUTES"); err != nil {
		return t, err
	}
	if strings.TrimSpace(t.ServiceName) == "" || len(t.ServiceName) > 255 {
		return t, errors.New("OPENBASE_OTEL_SERVICE_NAME must be 1 to 255 characters")
	}
	t.SampleRatio, err = strconv.ParseFloat(setting("OTEL_SAMPLE_RATIO", "1"), 64)
	if err != nil || math.IsNaN(t.SampleRatio) || t.SampleRatio < 0 || t.SampleRatio > 1 {
		return t, errors.New("OPENBASE_OTEL_SAMPLE_RATIO must be a number from 0 to 1")
	}
	signals := list("OTEL_SIGNALS")
	if setting("OTEL_SIGNALS", "") == "" {
		signals = []string{"traces", "metrics"}
	}
	for _, s := range signals {
		switch s {
		case "traces":
			t.Traces = true
		case "metrics":
			t.Metrics = true
		case "logs":
			t.Logs = true
		default:
			return t, fmt.Errorf("OPENBASE_OTEL_SIGNALS: %q is not traces, metrics or logs", s)
		}
	}
	if !t.Traces && !t.Metrics && !t.Logs {
		return t, errors.New("OPENBASE_OTEL_SIGNALS must name at least one of traces, metrics or logs")
	}
	if t.MetricInterval, err = time.ParseDuration(setting("OTEL_METRIC_INTERVAL", "30s")); err != nil || t.MetricInterval < time.Second {
		return t, errors.New("OPENBASE_OTEL_METRIC_INTERVAL must be a duration of at least 1s")
	}
	return t, nil
}

// otelPairs parses the OpenTelemetry list format: key=value pairs separated
// by commas, values percent-encoded where they contain a comma or equals sign.
func otelPairs(name string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range list(name) {
		k, v, ok := strings.Cut(item, "=")
		k = strings.TrimSpace(k)
		if !ok || !otelKey.MatchString(k) {
			return nil, fmt.Errorf("OPENBASE_%s must be comma-separated key=value pairs", name)
		}
		value, err := url.PathUnescape(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("OPENBASE_%s: the value of %q is not valid percent-encoding", name, k)
		}
		out[k] = value
	}
	return out, nil
}
