// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads the control plane's environment.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/secret"
)

// safeActionsMinimum parses OPENBASE_SAFE_ACTIONS_MINIMUM: a JSON minimum
// hold policy ({"mode":"hold"}), or empty for none. Unknown fields are
// refused, so a misspelt setting is not silently left out.
func safeActionsMinimum(raw string) (*contract.SafeActionsMinimum, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var m contract.SafeActionsMinimum
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || dec.More() {
		return nil, errors.New("OPENBASE_SAFE_ACTIONS_MINIMUM must be one JSON object such as {\"mode\":\"hold\"} with mode, rules, allowMcpApprove and allowOnTimeoutApprove")
	}
	n, err := safeaction.NormalizeMinimum(&m)
	if err != nil {
		return nil, fmt.Errorf("OPENBASE_SAFE_ACTIONS_MINIMUM: %w", err)
	}
	return n, nil
}

// Config holds validated settings. Internal addresses can depend on Docker IPAM.
type Config struct {
	ListenAddr, InternalListenAddr, InternalURL, PublicURL, ConnectURL           string
	DatabaseURL, SecretKey, BootstrapKey                                         string
	Region, BrowserImage, SessionNetwork, DockerRuntime, SeccompProfile, BlobDir string
	Memory, NanoCPUs, PIDs, Shm                                                  int64
	StartTimeout, DisconnectGrace                                                time.Duration
	DefaultConcurrency                                                           int
	// MaxSessions caps PENDING and RUNNING sessions across the deployment
	// (OPENBASE_MAX_SESSIONS) and MaxStarting the PENDING ones
	// (OPENBASE_MAX_STARTING); 0 is no cap. A create over either answers
	// 429 at once with Retry-After CapacityRetryAfter instead of waiting for
	// a browser that cannot start. CapacityAuto (unset, or "auto") derives
	// the cap from the session host when the service starts.
	MaxSessions, MaxStarting int
	CapacityRetryAfter       time.Duration
	// SessionWorkingSet is the memory a session is expected to use
	// (OPENBASE_SESSION_WORKING_SET); MaxSessions=auto sizes the host by it
	// rather than by the per-session limit Memory. HostMemoryFloor
	// (OPENBASE_HOST_MEMORY_FLOOR; CapacityAuto: the larger of 10% of the
	// host's memory and 512 MiB) is the session host's available memory
	// under which that sizing refuses new starts and pauses warm-pool
	// refills.
	SessionWorkingSet, HostMemoryFloor                int64
	ContextMaxBytes, UploadMaxBytes, DownloadMaxBytes int64
	// DownloadMaxFiles and DownloadMaxSessionBytes cap one session's stored downloads.
	DownloadMaxFiles        int
	DownloadMaxSessionBytes int64
	// SoftwareWebGL is the default for browserSettings.softwareWebGL.
	SoftwareWebGL bool
	// StealthGeoURL is where a stealth session without a locale or time
	// zone asks which country it leaves from (OPENBASE_STEALTH_GEO_URL;
	// "off" disables the lookup).
	StealthGeoURL string
	// WebMCP runs every non-stealth session's Chromium with its WebMCP
	// feature, so every page can declare tools (docs/webmcp.md).
	WebMCP bool
	// OAuth serves the sign-in hosted assistants connect to /mcp with
	// (docs/guides/assistants.md); OAuthRedirects are the https redirect
	// URIs it accepts besides the built-in ones.
	OAuth          bool
	OAuthRedirects []string
	// SandboxDebug logs the system calls sandboxes are refused, where the
	// runtime can (docs/sandbox-debugging.md).
	SandboxDebug bool
	// SessionLabels are extra Docker labels on every session, warm-pool and
	// function-job container (OPENBASE_SESSION_LABELS).
	SessionLabels map[string]string
	// ProxyPool is the operator's managed proxy pool (proxies: true); EgressAllow
	// lists CIDR ranges sessions may reach despite the private-range deny.
	ProxyPool, EgressAllow []string
	EgressDisabled         bool
	// TrustedProxies are the reverse proxies in front of the control plane
	// whose TrustedProxyHeader names the client's address
	// (OPENBASE_TRUSTED_PROXIES, OPENBASE_TRUSTED_PROXY_HEADER).
	TrustedProxies     []netip.Prefix
	TrustedProxyHeader string
	// SharedSessionNetwork puts every Docker sandbox on SessionNetwork itself
	// (OPENBASE_SESSION_NETWORKS=shared) instead of a bridge of its own, and
	// SessionFirewallOff skips the firewall the Docker runtime sets inside each
	// sandbox (OPENBASE_SESSION_FIREWALL=off). Both weaken session isolation
	// (docs/security-model.md).
	SharedSessionNetwork, SessionFirewallOff bool
	// AdminKey enables the /v1/x/admin API for operators and the dashboard.
	AdminKey string
	// SafeActionsMinimum is the minimum hold policy of every project that
	// has none of its own (OPENBASE_SAFE_ACTIONS_MINIMUM, JSON), normalized;
	// nil leaves sessions to choose (docs/safe-actions.md, "Project minimum").
	SafeActionsMinimum *contract.SafeActionsMinimum
	// BotAuthDirectoryProject is the project whose Web Bot Auth key directory
	// the control plane serves at /.well-known/http-message-signatures-directory.
	BotAuthDirectoryProject string
	// BotAuthInsecureHTTP lets sessions sign plain-http requests to IP-literal
	// hosts, for test sites without TLS. Never on in production: a signature
	// sent in the clear can be replayed over https.
	BotAuthInsecureHTTP bool
	// X402PayerURL is the operator's x402 payer (docs/mandates.md): it
	// signs the payment of an x402 request a mandate has charged. Empty,
	// no x402 payment is ever approved. X402PayerToken, when set, is sent
	// to it as a bearer token.
	X402PayerURL, X402PayerToken string
	// KMSAllow lists CIDR ranges a project's key service (Vault) may resolve
	// to despite the private-range deny; it opens nothing to browsers.
	// KMSAllowHTTP lets a key service address use plain http.
	KMSAllow     []string
	KMSAllowHTTP bool
	// AllowUnsealedBlobs serves stored objects that are not encrypted, kept
	// from before encryption at rest; each one served is logged.
	AllowUnsealedBlobs bool
	// LiveOrigins are the extra web origins (normalized by Origin) whose
	// pages may open the live viewer's WebSocket; the public URL's own
	// origin is always allowed.
	LiveOrigins []string
	// ObserveMaxBytes caps a session's stored recording, console and network
	// data; RetentionDays removes it and downloads after the session ends.
	ObserveMaxBytes int64
	RetentionDays   int
	// EventStreamsPerSession and EventStreamsPerToken cap the activity
	// streams open at once on one replica (0: no cap).
	EventStreamsPerSession, EventStreamsPerToken int
	// ResourceMapMaxBytes caps one resource map's bodies (stored or recorded);
	// CrashReportsKeep is how many crash reports each project keeps.
	ResourceMapMaxBytes int64
	CrashReportsKeep    int
	// ResourceMapProjectMaxCount and ResourceMapProjectMaxBytes are each
	// project's quotas on stored resource maps.
	ResourceMapProjectMaxCount int
	ResourceMapProjectMaxBytes int64
	// FFmpeg renders replays and MP4 downloads of recorded sessions.
	FFmpeg   string
	LogLevel slog.Level
	// InboxSMTPAddr enables the test inbox: an SMTP sink on this address that
	// accepts mail for addresses under InboxDomain. Empty disables it.
	InboxSMTPAddr, InboxDomain string
	// InboxMaxBytes caps one received message.
	InboxMaxBytes int64
	// CompileRepairCommand, when set, is the program that repairs a step of a
	// compiled function for runs that ask for repair "command"
	// (docs/compile.md); CompileRepairArgs are its arguments.
	CompileRepairCommand string
	CompileRepairArgs    []string
	// CompileRepairEnv names server environment variables the repair
	// command also gets (it gets only PATH, HOME and the like otherwise).
	CompileRepairEnv []string
	// CompileRepairProjects lists the projects whose runs may use the
	// repair command ("*" for all; empty for none).
	CompileRepairProjects []string
	// CompileRepairConcurrency is how many repair commands run at once.
	CompileRepairConcurrency int
	// Runtime selects the session driver (docker, kubernetes or modal); Kubernetes
	// holds that driver's settings.
	Runtime    string
	Kubernetes Kubernetes
	// Modal holds the modal driver's settings.
	Modal Modal
	// Firecracker holds the experimental firecracker driver's settings.
	Firecracker Firecracker
	// Replica and Warm configure horizontal scaling and warm sandbox pools.
	Replica Replica
	Warm    Pools
	Starts  Starts
	// Telemetry holds the OpenTelemetry export settings (off by default).
	Telemetry Telemetry
	Platform
}

// Client holds the settings of CLI commands that talk to a running control
// plane (openbase mcp, openbase tunnel).
type Client struct {
	URL string
	// APIKey prints as [redacted]; Reveal it only for a request header or a
	// child's environment.
	APIKey secret.Secret
}

// LoadClient reads OPENBASE_URL (default http://127.0.0.1:8080) and
// OPENBASE_API_KEY. Without a key it uses the credentials openbase up saved,
// when OPENBASE_URL is unset or names the same server.
func LoadClient() (Client, error) {
	var c Client
	var err error
	if key := setting("API_KEY", ""); key != "" {
		c.APIKey = secret.New(key)
	} else {
		env := ""
		if os.Getenv("OPENBASE_URL") != "" {
			if env, err = baseURL("URL", os.Getenv("OPENBASE_URL"), "http", "https"); err != nil {
				return c, err
			}
		}
		s, ok, err := saved(env)
		if err != nil {
			return c, err
		}
		if !ok {
			return c, errors.New("OPENBASE_API_KEY is not set here, and openbase up has saved no key on this machine. MCP clients pass the key in the MCP server's settings (env), which a shell does not have: to run openbase by hand, set OPENBASE_URL and OPENBASE_API_KEY, or run openbase up")
		}
		return Client{URL: s.URL, APIKey: secret.New(s.APIKey)}, nil
	}
	if c.URL, err = baseURL("URL", setting("URL", "http://127.0.0.1:8080"), "http", "https"); err != nil {
		return c, err
	}
	return c, nil
}

// IsRegion recognizes the closed Browserbase region enum.
func IsRegion(s string) bool {
	switch s {
	case "us-west-2", "us-east-1", "eu-central-1", "ap-southeast-1":
		return true
	}
	return false
}

// CapacityAuto is an admission cap derived from the session host.
const CapacityAuto = -1

func capacity(name string) (int, error) {
	v := setting(name, "auto")
	if v == "auto" {
		return CapacityAuto, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > math.MaxInt32 {
		return 0, fmt.Errorf("OPENBASE_%s must be auto, 0 (no cap) or a positive 32-bit integer", name)
	}
	return n, nil
}

func setting(name, fallback string) string {
	if s := os.Getenv("OPENBASE_" + name); s != "" {
		return s
	}
	return fallback
}

// DefaultStealthGeoURL is Cloudflare's trace page, which names the
// country a request comes from ("loc=DE").
const DefaultStealthGeoURL = "https://www.cloudflare.com/cdn-cgi/trace"

// stealthGeoURL validates OPENBASE_STEALTH_GEO_URL: an http or https URL,
// or "off" for no lookup (returned as "").
func stealthGeoURL(s string) (string, error) {
	if s == "off" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return "", errors.New(`OPENBASE_STEALTH_GEO_URL must be an http or https URL without credentials, or "off"`)
	}
	return u.String(), nil
}

// Database reads the sole setting needed for migrations and administrative commands.
func Database() (string, error) {
	s := setting("DATABASE_URL", "")
	if s == "" {
		return "", errors.New("OPENBASE_DATABASE_URL is required")
	}
	return s, nil
}

// MigrateDatabase is the optional DSN of the role that owns the schema
// (OPENBASE_DATABASE_MIGRATE_URL). When set, migrations run as it and the
// role of OPENBASE_DATABASE_URL gets only the privileges it needs, which
// makes the usage ledger append-only for the control plane by privilege
// rather than only by trigger.
func MigrateDatabase() string { return setting("DATABASE_MIGRATE_URL", "") }

// Concurrency returns the limit used when creating a project.
func Concurrency() (int, error) {
	n, err := strconv.Atoi(setting("DEFAULT_CONCURRENCY", "25"))
	if err != nil || n < 1 || n > math.MaxInt32 {
		return 0, errors.New("OPENBASE_DEFAULT_CONCURRENCY must be a positive 32-bit integer")
	}
	return n, nil
}

// IntegrationImage selects the image built by the integration runner.
func IntegrationImage() string {
	return setting("TEST_BROWSER_IMAGE", setting("BROWSER_IMAGE", "openbase/browser:dev"))
}

func byteSize(name, fallback string) (int64, error) {
	s := strings.ToLower(setting(name, fallback))
	s = strings.TrimSuffix(s, "b")
	var mult int64 = 1
	for i, suffix := range []string{"k", "m", "g", "t"} {
		if strings.HasSuffix(s, suffix) {
			mult = 1 << (10 * (i + 1))
			s = strings.TrimSuffix(s, suffix)
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/mult {
		return 0, fmt.Errorf("OPENBASE_%s must be a positive byte size", name)
	}
	return n * mult, nil
}

func baseURL(name, s string, schemes ...string) (string, error) {
	u, err := url.Parse(s)
	if err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" {
		for _, scheme := range schemes {
			if u.Scheme == scheme {
				return strings.TrimRight(s, "/"), nil
			}
		}
	}
	return "", fmt.Errorf("OPENBASE_%s requires an absolute %s URL without credentials, query or fragment", name, strings.Join(schemes, "/"))
}

// Load reads and validates the settings needed by serve.
func Load() (Config, error) {
	c := Config{
		ListenAddr: setting("LISTEN_ADDR", "127.0.0.1:8080"), InternalListenAddr: setting("INTERNAL_LISTEN_ADDR", ""),
		Region: setting("REGION", "us-west-2"), BrowserImage: setting("BROWSER_IMAGE", "openbase/browser:dev"),
		SessionNetwork: setting("SESSION_NETWORK", "openbase-sessions"), DockerRuntime: setting("DOCKER_RUNTIME", "runc"),
		SeccompProfile: setting("SECCOMP_PROFILE", "images/browser/seccomp-chromium.json"), BlobDir: setting("BLOB_DIR", "./data/blobs"),
		SecretKey: setting("SECRET_KEY", ""), BootstrapKey: setting("BOOTSTRAP_API_KEY", ""),
	}
	var err error
	if c.DatabaseURL, err = Database(); err != nil {
		return c, err
	}
	if len(c.SecretKey) < 32 {
		return c, errors.New("OPENBASE_SECRET_KEY requires at least 32 bytes")
	}
	if !IsRegion(c.Region) {
		return c, errors.New("invalid OPENBASE_REGION")
	}
	if c.PublicURL, err = baseURL("PUBLIC_URL", setting("PUBLIC_URL", "http://127.0.0.1:8080"), "http", "https"); err != nil {
		return c, err
	}
	if c.ConnectURL, err = baseURL("CONNECT_URL", setting("CONNECT_URL", "ws"+strings.TrimPrefix(c.PublicURL, "http")), "ws", "wss"); err != nil {
		return c, err
	}
	if s := setting("INTERNAL_URL", ""); s != "" {
		if c.InternalURL, err = baseURL("INTERNAL_URL", s, "http", "https"); err != nil {
			return c, err
		}
	}
	if err = runtimeSettings(&c); err != nil {
		return c, err
	}
	if c.SessionLabels, err = ParseLabels(setting("SESSION_LABELS", "")); err != nil {
		return c, fmt.Errorf("OPENBASE_SESSION_LABELS: %w", err)
	}
	if c.DefaultConcurrency, err = Concurrency(); err != nil {
		return c, err
	}
	if c.MaxSessions, err = capacity("MAX_SESSIONS"); err != nil {
		return c, err
	}
	if c.MaxStarting, err = capacity("MAX_STARTING"); err != nil {
		return c, err
	}
	if c.CapacityRetryAfter, err = time.ParseDuration(setting("CAPACITY_RETRY_AFTER", "5s")); err != nil || c.CapacityRetryAfter < time.Second || c.CapacityRetryAfter > 10*time.Minute {
		return c, errors.New("OPENBASE_CAPACITY_RETRY_AFTER must be a duration from 1s to 10m")
	}
	if c.Memory, err = byteSize("SESSION_MEMORY", "2g"); err != nil {
		return c, err
	}
	if c.SessionWorkingSet, err = byteSize("SESSION_WORKING_SET", "768m"); err != nil {
		return c, err
	}
	c.HostMemoryFloor = CapacityAuto
	if setting("HOST_MEMORY_FLOOR", "auto") != "auto" {
		if c.HostMemoryFloor, err = byteSize("HOST_MEMORY_FLOOR", ""); err != nil {
			return c, errors.New("OPENBASE_HOST_MEMORY_FLOOR must be auto or a positive byte size")
		}
	}
	if c.Shm, err = byteSize("SESSION_SHM", "1g"); err != nil {
		return c, err
	}
	if c.ContextMaxBytes, err = byteSize("CONTEXT_MAX_BYTES", "512m"); err != nil {
		return c, err
	}
	if c.UploadMaxBytes, err = byteSize("UPLOAD_MAX_BYTES", "100m"); err != nil {
		return c, err
	}
	if c.DownloadMaxBytes, err = byteSize("DOWNLOAD_MAX_BYTES", "500m"); err != nil {
		return c, err
	}
	if c.DownloadMaxSessionBytes, err = byteSize("DOWNLOAD_MAX_SESSION_BYTES", "2g"); err != nil {
		return c, err
	}
	if c.DownloadMaxFiles, err = strconv.Atoi(setting("DOWNLOAD_MAX_FILES", "200")); err != nil || c.DownloadMaxFiles < 1 || c.DownloadMaxFiles > 100000 {
		return c, errors.New("OPENBASE_DOWNLOAD_MAX_FILES must be 1 to 100000")
	}
	if c.EventStreamsPerSession, err = strconv.Atoi(setting("EVENT_STREAMS_PER_SESSION", "50")); err != nil || c.EventStreamsPerSession < 0 || c.EventStreamsPerSession > 100000 {
		return c, errors.New("OPENBASE_EVENT_STREAMS_PER_SESSION must be 0 to 100000")
	}
	if c.EventStreamsPerToken, err = strconv.Atoi(setting("EVENT_STREAMS_PER_TOKEN", "10")); err != nil || c.EventStreamsPerToken < 0 || c.EventStreamsPerToken > 100000 {
		return c, errors.New("OPENBASE_EVENT_STREAMS_PER_TOKEN must be 0 to 100000")
	}
	if c.SoftwareWebGL, err = strconv.ParseBool(setting("BROWSER_SOFTWARE_WEBGL", "true")); err != nil {
		return c, errors.New("OPENBASE_BROWSER_SOFTWARE_WEBGL must be true or false")
	}
	if c.StealthGeoURL, err = stealthGeoURL(setting("STEALTH_GEO_URL", DefaultStealthGeoURL)); err != nil {
		return c, err
	}
	if c.WebMCP, err = strconv.ParseBool(setting("BROWSER_WEBMCP", "false")); err != nil {
		return c, errors.New("OPENBASE_BROWSER_WEBMCP must be true or false")
	}
	if err = oauthSettings(&c); err != nil {
		return c, err
	}
	if c.SandboxDebug, err = strconv.ParseBool(setting("SANDBOX_DEBUG", "false")); err != nil {
		return c, errors.New("OPENBASE_SANDBOX_DEBUG must be true or false")
	}
	if err = egressSettings(&c); err != nil {
		return c, err
	}
	for _, s := range list("LIVE_ALLOWED_ORIGINS") {
		o, err := Origin(s)
		if err != nil {
			return c, fmt.Errorf("OPENBASE_LIVE_ALLOWED_ORIGINS: %w", err)
		}
		c.LiveOrigins = append(c.LiveOrigins, o)
	}
	if err = platformSettings(&c); err != nil {
		return c, err
	}
	if c.ObserveMaxBytes, err = byteSize("OBSERVE_MAX_BYTES", "256m"); err != nil {
		return c, err
	}
	if c.RetentionDays, err = strconv.Atoi(setting("RETENTION_DAYS", "30")); err != nil || c.RetentionDays < 0 || c.RetentionDays > 36500 {
		return c, errors.New("OPENBASE_RETENTION_DAYS must be 0 (keep forever) to 36500")
	}
	if c.ResourceMapMaxBytes, err = byteSize("RESOURCE_MAP_MAX_BYTES", "64m"); err != nil {
		return c, err
	}
	if c.ResourceMapMaxBytes < 1<<20 || c.ResourceMapMaxBytes > 1<<30 {
		return c, errors.New("OPENBASE_RESOURCE_MAP_MAX_BYTES must be 1m to 1g")
	}
	// A record-mode session's captured bodies (base64, 4/3 their size) count
	// against the session's observe cap with its recording and network data.
	if c.ObserveMaxBytes < c.ResourceMapMaxBytes/3*4+(16<<20) {
		return c, errors.New("OPENBASE_OBSERVE_MAX_BYTES must be at least 4/3 of OPENBASE_RESOURCE_MAP_MAX_BYTES plus 16m, or record mode stops at the observe cap first")
	}
	if c.ResourceMapProjectMaxCount, err = strconv.Atoi(setting("RESOURCE_MAP_PROJECT_MAX_COUNT", "100")); err != nil || c.ResourceMapProjectMaxCount < 1 || c.ResourceMapProjectMaxCount > 100000 {
		return c, errors.New("OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT must be 1 to 100000")
	}
	if c.ResourceMapProjectMaxBytes, err = byteSize("RESOURCE_MAP_PROJECT_MAX_BYTES", "2g"); err != nil {
		return c, err
	}
	if c.ResourceMapProjectMaxBytes < c.ResourceMapMaxBytes {
		return c, errors.New("OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES must be at least OPENBASE_RESOURCE_MAP_MAX_BYTES")
	}
	if c.CrashReportsKeep, err = strconv.Atoi(setting("CRASH_REPORTS_KEEP", "100")); err != nil || c.CrashReportsKeep < 1 || c.CrashReportsKeep > 100000 {
		return c, errors.New("OPENBASE_CRASH_REPORTS_KEEP must be 1 to 100000")
	}
	c.FFmpeg = setting("FFMPEG", "ffmpeg")
	c.BotAuthDirectoryProject = setting("BOTAUTH_DIRECTORY_PROJECT", "")
	if c.BotAuthInsecureHTTP, err = strconv.ParseBool(setting("BOTAUTH_INSECURE_HTTP", "false")); err != nil {
		return c, errors.New("OPENBASE_BOTAUTH_INSECURE_HTTP must be true or false")
	}
	c.X402PayerURL, c.X402PayerToken = setting("X402_PAYER_URL", ""), setting("X402_PAYER_TOKEN", "")
	if c.X402PayerURL != "" {
		if u, err := url.Parse(c.X402PayerURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return c, errors.New("OPENBASE_X402_PAYER_URL must be an http(s) URL")
		}
	}
	if c.KMSAllowHTTP, err = strconv.ParseBool(setting("KMS_ALLOW_HTTP", "false")); err != nil {
		return c, errors.New("OPENBASE_KMS_ALLOW_HTTP must be true or false")
	}
	if c.AllowUnsealedBlobs, err = strconv.ParseBool(setting("ALLOW_UNSEALED_BLOBS", "false")); err != nil {
		return c, errors.New("OPENBASE_ALLOW_UNSEALED_BLOBS must be true or false")
	}
	for _, s := range list("KMS_ALLOW") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return c, fmt.Errorf("OPENBASE_KMS_ALLOW: %q is not a CIDR range", s)
		}
		c.KMSAllow = append(c.KMSAllow, p.Masked().String())
	}
	if c.AdminKey = setting("ADMIN_KEY", ""); c.AdminKey != "" && len(c.AdminKey) < 32 {
		return c, errors.New("OPENBASE_ADMIN_KEY requires at least 32 bytes")
	}
	if c.SafeActionsMinimum, err = safeActionsMinimum(setting("SAFE_ACTIONS_MINIMUM", "")); err != nil {
		return c, err
	}
	cpus, err := strconv.ParseFloat(setting("SESSION_CPUS", "2"), 64)
	if err != nil || math.IsNaN(cpus) || cpus < 0.001 || cpus >= float64(math.MaxInt64)/1e9 {
		return c, errors.New("invalid OPENBASE_SESSION_CPUS")
	}
	c.NanoCPUs = int64(cpus * 1e9)
	if c.PIDs, err = strconv.ParseInt(setting("SESSION_PIDS", "1024"), 10, 64); err != nil || c.PIDs < 1 {
		return c, errors.New("invalid OPENBASE_SESSION_PIDS")
	}
	startTimeout := "30s"
	if c.Runtime == RuntimeModal {
		// A Modal sandbox's tunnel takes seconds to answer after create.
		startTimeout = "120s"
	}
	if c.StartTimeout, err = time.ParseDuration(setting("SESSION_START_TIMEOUT", startTimeout)); err != nil || c.StartTimeout <= 0 {
		return c, errors.New("invalid OPENBASE_SESSION_START_TIMEOUT")
	}
	if c.DisconnectGrace, err = time.ParseDuration(setting("DISCONNECT_GRACE", "5s")); err != nil || c.DisconnectGrace < 0 {
		return c, errors.New("invalid OPENBASE_DISCONNECT_GRACE")
	}
	if err = c.LogLevel.UnmarshalText([]byte(setting("LOG_LEVEL", "info"))); err != nil {
		return c, errors.New("invalid OPENBASE_LOG_LEVEL")
	}
	c.CompileRepairCommand = setting("COMPILE_REPAIR_COMMAND", "")
	c.CompileRepairArgs = strings.Fields(setting("COMPILE_REPAIR_ARGS", ""))
	c.CompileRepairEnv = strings.FieldsFunc(setting("COMPILE_REPAIR_ENV", ""), func(r rune) bool { return r == ',' || r == ' ' })
	c.CompileRepairProjects = strings.FieldsFunc(setting("COMPILE_REPAIR_PROJECTS", ""), func(r rune) bool { return r == ',' || r == ' ' })
	if c.CompileRepairConcurrency, err = strconv.Atoi(setting("COMPILE_REPAIR_CONCURRENCY", "2")); err != nil || c.CompileRepairConcurrency < 1 || c.CompileRepairConcurrency > 64 {
		return c, errors.New("invalid OPENBASE_COMPILE_REPAIR_CONCURRENCY: use 1 to 64")
	}
	if err = inboxSettings(&c); err != nil {
		return c, err
	}
	if err = scaleSettings(&c); err != nil {
		return c, err
	}
	if c.Runtime == RuntimeModal && len(c.Warm.Pools) > 0 {
		return c, errors.New("OPENBASE_WARM_POOLS is not supported with the modal runtime")
	}
	if c.Runtime == RuntimeFirecracker && len(c.Warm.Pools) > 0 {
		// Every start restores a snapshot of a ready browser: there is no
		// pool to keep warm.
		return c, errors.New("OPENBASE_WARM_POOLS is not supported with the firecracker runtime")
	}
	if c.Runtime == RuntimeFirecracker && len(c.EgressAllow) > 0 {
		// The microVMs' taps have no firewall yet, so a narrower egress
		// policy could not be enforced.
		return c, errors.New("OPENBASE_EGRESS_ALLOW is not supported with the firecracker runtime: its microVMs' network has no egress filtering yet")
	}
	if c.Telemetry, err = LoadTelemetry(); err != nil {
		return c, err
	}
	return c, nil
}

// SetNetworkDefaults fills the addresses after the session network exists.
func (c *Config) SetNetworkDefaults(gateway string) error {
	if c.InternalListenAddr == "" {
		c.InternalListenAddr = net.JoinHostPort(gateway, "8081")
	}
	host, port, err := net.SplitHostPort(c.InternalListenAddr)
	if err != nil {
		return fmt.Errorf("OPENBASE_INTERNAL_LISTEN_ADDR: %w", err)
	}
	if c.InternalURL == "" {
		if host == "" || net.ParseIP(host).IsUnspecified() {
			host = gateway
		}
		c.InternalURL = "http://" + net.JoinHostPort(host, port)
	}
	return nil
}

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

func inboxSettings(c *Config) error {
	c.InboxSMTPAddr = setting("INBOX_SMTP_ADDR", "")
	if c.InboxSMTPAddr != "" {
		if _, _, err := net.SplitHostPort(c.InboxSMTPAddr); err != nil {
			return errors.New("OPENBASE_INBOX_SMTP_ADDR must be host:port")
		}
	}
	c.InboxDomain = strings.ToLower(setting("INBOX_DOMAIN", "inbox.openbase.test"))
	if len(c.InboxDomain) > 200 || !domainPattern.MatchString(c.InboxDomain) {
		return errors.New("OPENBASE_INBOX_DOMAIN must be a DNS domain name")
	}
	var err error
	c.InboxMaxBytes, err = byteSize("INBOX_MAX_BYTES", "2m")
	return err
}

// Origin normalizes a web origin or base URL to scheme://host[:port], in
// lower case and without the scheme's default port, the form browsers send
// in the Origin header. It rejects anything but http and https, credentials,
// and a path, query or fragment beyond a bare "/".
func Origin(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("%q is not an http(s) origin such as https://app.example.com", s)
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host, nil
}

func list(name string) []string {
	var out []string
	for _, s := range strings.Split(setting(name, ""), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func validHeader(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !ok {
			return false
		}
	}
	return true
}

func egressSettings(c *Config) error {
	switch setting("EGRESS_PROXY", "on") {
	case "on":
	case "off":
		c.EgressDisabled = true
	default:
		return errors.New("OPENBASE_EGRESS_PROXY must be on or off")
	}
	for _, s := range list("EGRESS_ALLOW") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("OPENBASE_EGRESS_ALLOW: %q is not a CIDR range", s)
		}
		c.EgressAllow = append(c.EgressAllow, p.Masked().String())
	}
	for _, s := range list("TRUSTED_PROXIES") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return fmt.Errorf("OPENBASE_TRUSTED_PROXIES: %q is not an address or CIDR range", s)
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		c.TrustedProxies = append(c.TrustedProxies, p.Masked())
	}
	c.TrustedProxyHeader = setting("TRUSTED_PROXY_HEADER", "X-Forwarded-For")
	if !validHeader(c.TrustedProxyHeader) {
		return errors.New("OPENBASE_TRUSTED_PROXY_HEADER must be a header name, such as X-Forwarded-For or X-Real-IP")
	}
	for _, s := range list("PROXY_POOL") {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return errors.New("OPENBASE_PROXY_POOL entries must be http, https or socks5 proxy URLs")
		}
		c.ProxyPool = append(c.ProxyPool, s)
	}
	switch setting("SESSION_NETWORKS", "per-session") {
	case "per-session":
	case "shared":
		c.SharedSessionNetwork = true
	default:
		return errors.New("OPENBASE_SESSION_NETWORKS must be per-session or shared")
	}
	switch setting("SESSION_FIREWALL", "on") {
	case "on":
	case "off":
		c.SessionFirewallOff = true
	default:
		return errors.New("OPENBASE_SESSION_FIREWALL must be on or off")
	}
	return nil
}

// oauthSettings reads the assistant sign-in's settings. Codes and tokens
// travel over the public URL, so it has to be https unless it is loopback,
// and at the root of its host, where clients look for /.well-known.
func oauthSettings(c *Config) error {
	switch setting("OAUTH", "off") {
	case "on":
		c.OAuth = true
	case "off":
		return nil
	default:
		return errors.New("OPENBASE_OAUTH must be on or off")
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil {
		return err
	}
	if u.Scheme != "https" && !loopbackHost(u.Hostname()) {
		return errors.New("OPENBASE_OAUTH=on needs an https OPENBASE_PUBLIC_URL: tokens would cross the network in the clear")
	}
	if u.Path != "" {
		return errors.New("OPENBASE_OAUTH=on needs an OPENBASE_PUBLIC_URL without a path")
	}
	for raw := range strings.SplitSeq(setting("OAUTH_REDIRECTS", ""), ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		r, err := url.Parse(raw)
		if err != nil || r.Scheme != "https" || r.Hostname() == "" || r.User != nil || r.Fragment != "" || strings.ContainsAny(raw, "*; '\"") {
			return fmt.Errorf("OPENBASE_OAUTH_REDIRECTS: %q is not an exact https URL", raw)
		}
		c.OAuthRedirects = append(c.OAuthRedirects, raw)
	}
	return nil
}

// PlainTextWarnings name the public addresses that clients reach without
// TLS from another machine: an http PUBLIC_URL or a ws CONNECT_URL whose
// host is not a loopback address. API keys, signing keys and live-view
// tokens cross those in the clear. A loopback address (openbase up's
// default) never leaves the machine and gets no warning.
func (c Config) PlainTextWarnings() []string {
	var out []string
	for _, v := range []struct{ name, raw, plain, tls string }{
		{"OPENBASE_PUBLIC_URL", c.PublicURL, "http", "https"},
		{"OPENBASE_CONNECT_URL", c.ConnectURL, "ws", "wss"},
	} {
		u, err := url.Parse(v.raw)
		if err != nil || u.Scheme != v.plain || loopbackHost(u.Hostname()) {
			continue
		}
		out = append(out, fmt.Sprintf("%s is %s, and clients on other machines reach it without TLS: API keys and session signing keys cross the network in the clear. Put the server behind TLS and set %s://", v.name, v.raw, v.tls))
	}
	return out
}

func loopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
