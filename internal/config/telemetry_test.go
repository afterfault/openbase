// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
	"time"
)

func TestTelemetryDefaultsOff(t *testing.T) {
	got, err := LoadTelemetry()
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled() || got.ServiceName != "openbase" || got.SampleRatio != 1 || !got.Traces || !got.Metrics || got.Logs || got.MetricInterval != 30*time.Second {
		t.Fatalf("defaults: %+v", got)
	}
}

func TestTelemetrySettings(t *testing.T) {
	t.Setenv("OPENBASE_OTEL_ENDPOINT", "https://collector.example.org:4318/otlp/")
	t.Setenv("OPENBASE_OTEL_PROTOCOL", "http/protobuf")
	t.Setenv("OPENBASE_OTEL_HEADERS", "Authorization=Bearer%20abc, x-scope=tenant%3Done")
	t.Setenv("OPENBASE_OTEL_SERVICE_NAME", "openbase-west")
	t.Setenv("OPENBASE_OTEL_SAMPLE_RATIO", "0.25")
	t.Setenv("OPENBASE_OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=prod,service.namespace=browsers")
	t.Setenv("OPENBASE_OTEL_SIGNALS", "traces, logs")
	t.Setenv("OPENBASE_OTEL_METRIC_INTERVAL", "5s")
	got, err := LoadTelemetry()
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled() || got.Endpoint != "https://collector.example.org:4318/otlp" {
		t.Fatalf("endpoint %q", got.Endpoint)
	}
	if got.Headers["Authorization"] != "Bearer abc" || got.Headers["x-scope"] != "tenant=one" || len(got.Headers) != 2 {
		t.Fatalf("headers %v", got.Headers)
	}
	if got.ResourceAttributes["deployment.environment.name"] != "prod" || got.ResourceAttributes["service.namespace"] != "browsers" {
		t.Fatalf("resource %v", got.ResourceAttributes)
	}
	if got.ServiceName != "openbase-west" || got.SampleRatio != 0.25 || !got.Traces || got.Metrics || !got.Logs || got.MetricInterval != 5*time.Second {
		t.Fatalf("settings %+v", got)
	}
}

func TestTelemetryRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"OPENBASE_OTEL_ENDPOINT", "collector:4318", "OPENBASE_OTEL_ENDPOINT"},
		{"OPENBASE_OTEL_ENDPOINT", "http://user:secret@collector:4318", "without credentials"},
		{"OPENBASE_OTEL_ENDPOINT", "grpc://collector:4317", "OPENBASE_OTEL_ENDPOINT"},
		{"OPENBASE_OTEL_PROTOCOL", "grpc", "not supported"},
		{"OPENBASE_OTEL_PROTOCOL", "http/json", "http/protobuf"},
		{"OPENBASE_OTEL_HEADERS", "novalue", "key=value"},
		{"OPENBASE_OTEL_HEADERS", "bad key=x", "key=value"},
		{"OPENBASE_OTEL_HEADERS", "Authorization=%zz-secret", "percent-encoding"},
		{"OPENBASE_OTEL_RESOURCE_ATTRIBUTES", "=x", "key=value"},
		{"OPENBASE_OTEL_SERVICE_NAME", " ", "SERVICE_NAME"},
		{"OPENBASE_OTEL_SAMPLE_RATIO", "1.5", "0 to 1"},
		{"OPENBASE_OTEL_SAMPLE_RATIO", "NaN", "0 to 1"},
		{"OPENBASE_OTEL_SAMPLE_RATIO", "-0.1", "0 to 1"},
		{"OPENBASE_OTEL_SIGNALS", "traces,profiles", "profiles"},
		{"OPENBASE_OTEL_SIGNALS", " , ", "at least one"},
		{"OPENBASE_OTEL_METRIC_INTERVAL", "500ms", "at least 1s"},
		{"OPENBASE_OTEL_METRIC_INTERVAL", "often", "at least 1s"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.name, tc.value)
			_, err := LoadTelemetry()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error echoes a secret value: %v", err)
			}
		})
	}
}

func TestLoadCarriesTelemetry(t *testing.T) {
	t.Setenv("OPENBASE_DATABASE_URL", "postgres://openbase@127.0.0.1/openbase")
	t.Setenv("OPENBASE_SECRET_KEY", strings.Repeat("k", 32))
	t.Setenv("OPENBASE_OTEL_ENDPOINT", "http://127.0.0.1:4318")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Telemetry.Endpoint != "http://127.0.0.1:4318" {
		t.Fatalf("telemetry not loaded: %+v", c.Telemetry)
	}
	t.Setenv("OPENBASE_OTEL_SAMPLE_RATIO", "2")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an invalid telemetry setting")
	}
}
