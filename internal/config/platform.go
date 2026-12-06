// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Platform holds the phase-4 settings: Functions, Fetch, Search and webhooks.
type Platform struct {
	// FunctionsMode is "auto" (Functions run only under a sandboxing Docker
	// runtime, runsc or kata), "on" or "off": OPENBASE_FUNCTIONS_ENABLED
	// unset, true or false.
	FunctionsMode string
	// FunctionConcurrency caps builds and invocations running at once on this
	// replica; FunctionProjectConcurrency caps one project's share of them.
	// Up to FunctionQueueMax per project wait, each for at most
	// FunctionQueueTimeout.
	FunctionConcurrency, FunctionProjectConcurrency, FunctionQueueMax int
	FunctionQueueTimeout                                              time.Duration
	// FunctionLease is how long a replica's claim on a build or invocation
	// lasts without renewal; other replicas fail the work only after it lapses.
	FunctionLease time.Duration
	// FunctionImage runs function builds and invocations.
	FunctionImage string
	// FunctionMemory and FunctionNanoCPUs bound each function container;
	// FunctionMaxDuration caps one invocation and FunctionBuildTimeout one build.
	FunctionMemory, FunctionNanoCPUs          int64
	FunctionMaxDuration, FunctionBuildTimeout time.Duration
	// FunctionArchiveMaxBytes caps an uploaded build archive.
	FunctionArchiveMaxBytes int64
	// FetchMaxBytes caps a Fetch API response body.
	FetchMaxBytes int64
	// SearchURL is the SearXNG instance behind POST /v1/search.
	SearchURL string
	// SearchProvider is a hosted search API (exa, parallel, brave, tavily,
	// search1api)
	// used with SearchAPIKey; with SearchURL set too, SearXNG answers when
	// the provider fails. Search is off when neither is set.
	SearchProvider, SearchAPIKey string
	// SearchProbeInterval is how often the SearXNG engines are checked.
	SearchProbeInterval time.Duration
	// SearchPlan is when a long multi-part query is split into keyword
	// queries: auto, off or always (internal/search, plan.go).
	SearchPlan string
	// WebhookAllowHTTP lets endpoints use plain http (development only).
	WebhookAllowHTTP bool
	// WebhookRetryBase is the first retry delay; it doubles per attempt up to
	// WebhookMaxAttempts. WebhookDisableAfter consecutive failed deliveries
	// (each one all of an event's attempts) disable an endpoint.
	WebhookRetryBase                        time.Duration
	WebhookMaxAttempts, WebhookDisableAfter int
	// WebhookMaxEndpoints caps endpoints per project; WebhookWorkers caps
	// deliveries in flight on this replica, WebhookEndpointConcurrency those
	// to one endpoint and WebhookProjectConcurrency those of one project.
	WebhookMaxEndpoints, WebhookWorkers                   int
	WebhookEndpointConcurrency, WebhookProjectConcurrency int
	// WebhookLogRetention is how long delivered and failed deliveries stay in
	// the delivery log.
	WebhookLogRetention time.Duration
}

// searchProviderKeys names each search provider's own key variable, read
// when OPENBASE_SEARCH_API_KEY is not set.
var searchProviderKeys = map[string]string{"exa": "EXA_API_KEY", "parallel": "PARALLEL_API_KEY", "brave": "BRAVE_API_KEY", "tavily": "TAVILY_API_KEY", "search1api": "SEARCH1API_KEY"}

func duration(name, fallback string) (time.Duration, error) {
	d, err := time.ParseDuration(setting(name, fallback))
	if err != nil || d <= 0 {
		return 0, errors.New("invalid OPENBASE_" + name)
	}
	return d, nil
}

func count(name, fallback string, low, high int) (int, error) {
	n, err := strconv.Atoi(setting(name, fallback))
	if err != nil || n < low || n > high {
		return 0, errors.New("OPENBASE_" + name + " must be " + strconv.Itoa(low) + " to " + strconv.Itoa(high))
	}
	return n, nil
}

func platformSettings(c *Config) error {
	p := &c.Platform
	var err error
	switch strings.ToLower(setting("FUNCTIONS_ENABLED", "")) {
	case "":
		p.FunctionsMode = "auto"
	case "true", "1":
		p.FunctionsMode = "on"
	case "false", "0":
		p.FunctionsMode = "off"
	default:
		return errors.New("OPENBASE_FUNCTIONS_ENABLED must be true or false")
	}
	if p.FunctionConcurrency, err = count("FUNCTION_CONCURRENCY", "4", 1, 256); err != nil {
		return err
	}
	if p.FunctionProjectConcurrency, err = count("FUNCTION_PROJECT_CONCURRENCY", "2", 1, 256); err != nil {
		return err
	}
	if p.FunctionQueueMax, err = count("FUNCTION_QUEUE_MAX", "50", 1, 10000); err != nil {
		return err
	}
	if p.FunctionQueueTimeout, err = duration("FUNCTION_QUEUE_TIMEOUT", "5m"); err != nil {
		return err
	}
	if p.FunctionLease, err = duration("FUNCTION_LEASE", "60s"); err != nil {
		return err
	}
	if p.FunctionLease < 3*time.Second {
		return errors.New("OPENBASE_FUNCTION_LEASE must be at least 3s")
	}
	p.FunctionImage = setting("FUNCTION_IMAGE", "openbase/functions:dev")
	if p.FunctionMemory, err = byteSize("FUNCTION_MEMORY", "512m"); err != nil {
		return err
	}
	cpus, err := strconv.ParseFloat(setting("FUNCTION_CPUS", "1"), 64)
	if err != nil || math.IsNaN(cpus) || cpus < 0.01 || cpus > 64 {
		return errors.New("invalid OPENBASE_FUNCTION_CPUS")
	}
	p.FunctionNanoCPUs = int64(cpus * 1e9)
	if p.FunctionMaxDuration, err = duration("FUNCTION_MAX_DURATION", "15m"); err != nil {
		return err
	}
	if p.FunctionBuildTimeout, err = duration("FUNCTION_BUILD_TIMEOUT", "3m"); err != nil {
		return err
	}
	if p.FunctionArchiveMaxBytes, err = byteSize("FUNCTION_ARCHIVE_MAX_BYTES", "50m"); err != nil {
		return err
	}
	if p.FetchMaxBytes, err = byteSize("FETCH_MAX_BYTES", "5m"); err != nil {
		return err
	}
	if s := setting("SEARCH_URL", ""); s != "" {
		if p.SearchURL, err = baseURL("SEARCH_URL", s, "http", "https"); err != nil {
			return err
		}
	}
	if p.SearchProvider = strings.ToLower(setting("SEARCH_PROVIDER", "")); p.SearchProvider != "" {
		keyVar, ok := searchProviderKeys[p.SearchProvider]
		if !ok {
			return errors.New("OPENBASE_SEARCH_PROVIDER must be exa, parallel, brave, tavily or search1api")
		}
		if p.SearchAPIKey = setting("SEARCH_API_KEY", os.Getenv(keyVar)); p.SearchAPIKey == "" {
			return fmt.Errorf("OPENBASE_SEARCH_PROVIDER=%s needs a key: set OPENBASE_SEARCH_API_KEY or %s", p.SearchProvider, keyVar)
		}
	}
	if p.SearchProbeInterval, err = duration("SEARCH_PROBE_INTERVAL", "30m"); err != nil {
		return err
	}
	switch p.SearchPlan = strings.ToLower(setting("SEARCH_PLAN", "auto")); p.SearchPlan {
	case "auto", "off", "always":
	default:
		return errors.New("OPENBASE_SEARCH_PLAN must be auto, off or always")
	}
	switch strings.ToLower(setting("WEBHOOK_ALLOW_HTTP", "false")) {
	case "true", "1":
		p.WebhookAllowHTTP = true
	case "false", "0":
	default:
		return errors.New("OPENBASE_WEBHOOK_ALLOW_HTTP must be true or false")
	}
	if p.WebhookRetryBase, err = duration("WEBHOOK_RETRY_BASE", "30s"); err != nil {
		return err
	}
	if p.WebhookMaxAttempts, err = count("WEBHOOK_MAX_ATTEMPTS", "8", 1, 20); err != nil {
		return err
	}
	if p.WebhookDisableAfter, err = count("WEBHOOK_DISABLE_AFTER", "20", 1, 1000); err != nil {
		return err
	}
	if p.WebhookMaxEndpoints, err = count("WEBHOOK_MAX_ENDPOINTS", "20", 1, 1000); err != nil {
		return err
	}
	if p.WebhookWorkers, err = count("WEBHOOK_WORKERS", "16", 1, 256); err != nil {
		return err
	}
	if p.WebhookEndpointConcurrency, err = count("WEBHOOK_ENDPOINT_CONCURRENCY", "2", 1, 64); err != nil {
		return err
	}
	if p.WebhookProjectConcurrency, err = count("WEBHOOK_PROJECT_CONCURRENCY", "8", 1, 256); err != nil {
		return err
	}
	p.WebhookLogRetention, err = duration("WEBHOOK_LOG_RETENTION", "720h")
	return err
}

// Sandboxed reports whether the Docker runtime isolates containers in their
// own kernel (gVisor's runsc or Kata Containers).
func (c Config) Sandboxed() bool {
	r := strings.ToLower(c.DockerRuntime)
	return r == "runsc" || strings.HasPrefix(r, "runsc-") || strings.HasPrefix(r, "kata")
}

// IntegrationFunctionImage is the function image the integration tests use.
func IntegrationFunctionImage() string {
	return setting("TEST_FUNCTION_IMAGE", strings.Replace(IntegrationImage(), "/browser:", "/functions:", 1))
}
