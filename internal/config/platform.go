package config

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// Platform holds the phase-4 settings: Functions, Fetch, Search and webhooks.
type Platform struct {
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
	// SearchURL is the SearXNG instance behind POST /v1/search; empty disables search.
	SearchURL string
	// WebhookAllowHTTP lets endpoints use plain http (development only).
	WebhookAllowHTTP bool
	// WebhookRetryBase is the first retry delay; it doubles per attempt up to
	// WebhookMaxAttempts. WebhookDisableAfter consecutive failed attempts
	// disable an endpoint.
	WebhookRetryBase                        time.Duration
	WebhookMaxAttempts, WebhookDisableAfter int
}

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
	p.WebhookDisableAfter, err = count("WEBHOOK_DISABLE_AFTER", "20", 1, 1000)
	return err
}

// IntegrationFunctionImage is the function image the integration tests use.
func IntegrationFunctionImage() string {
	return setting("TEST_FUNCTION_IMAGE", strings.Replace(IntegrationImage(), "/browser:", "/functions:", 1))
}
