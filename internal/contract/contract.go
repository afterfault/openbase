// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package contract holds the types and interfaces shared by the control plane,
// the CDP gateway and the session agent. It is the seam that lets those parts be
// built, tested and replaced independently, so it changes only by deliberate,
// reviewed edits (see docs/ARCHITECTURE.md).
package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Errors returned across the seam. Callers compare with errors.Is.
var (
	ErrNotFound     = errors.New("not found")
	ErrUnauthorized = errors.New("unauthorized")
	ErrNotRunning   = errors.New("session is not running")
)

// SessionTarget is everything the gateway needs to proxy one client to the
// browser of a running session.
type SessionTarget struct {
	SessionID string
	ProjectID string
	// AgentURL is the base URL of the session agent on the private session
	// network, for example "http://172.30.0.12:9223".
	AgentURL string
	// AgentToken is the per-session bearer token the agent requires on every
	// request. It never leaves the control plane and is never shown to clients.
	AgentToken string
	KeepAlive  bool
	// Navigation is the session's effective navigation policy, which the
	// gateway uses to neutralize CDP commands that would bypass it.
	Navigation *NavigationPolicy
	// Paused: idle sleep froze the sandbox; the gateway wakes it before
	// dialing the agent.
	Paused bool
}

// SessionDirectory resolves connect credentials to a running session. The
// control plane implements it; the gateway calls it on every WebSocket upgrade.
type SessionDirectory interface {
	// ResolveSigningKey validates the signingKey carried in a connectUrl.
	ResolveSigningKey(ctx context.Context, signingKey string) (SessionTarget, error)
	// ResolveAPIKey validates the legacy apiKey + sessionId connect form.
	ResolveAPIKey(ctx context.Context, apiKey, sessionID string) (SessionTarget, error)
}

// DisconnectReason says why a client connection ended.
type DisconnectReason string

// Disconnect reasons reported by the gateway.
const (
	DisconnectClientClosed  DisconnectReason = "client_closed"
	DisconnectIdleTimeout   DisconnectReason = "idle_timeout"
	DisconnectSessionEnded  DisconnectReason = "session_ended"
	DisconnectUpstreamError DisconnectReason = "upstream_error"
)

// ConnectionObserver receives connection lifecycle events from the gateway.
// The control plane uses them to end sessions without keepAlive when their
// last client leaves, and to record activity. Implementations must not block.
type ConnectionObserver interface {
	ClientConnected(sessionID, connID string)
	ClientDisconnected(sessionID, connID string, reason DisconnectReason)
}

// SessionWaker is a ConnectionObserver that resumes sessions idle sleep
// paused. The gateway calls WakeSession on a new connection to a paused
// session and on any client message while it is paused. It must not block.
type SessionWaker interface {
	WakeSession(sessionID string)
}

// PauseAware is a Gateway that is told when idle sleep pauses and resumes a
// session, so it does not count an unanswered ping to a frozen agent as a
// failed connection, and wakes the session on client traffic. since is when
// the owner decided to pause (zero for a resume): a gateway that relayed a
// client message after it wakes the session, since that message may not
// have reached the agent before the sandbox froze.
type PauseAware interface {
	SetPaused(sessionID string, paused bool, since time.Time)
}

// CDPLogEntry is one CDP command and its response, the unit behind
// GET /v1/sessions/{id}/logs.
type CDPLogEntry struct {
	SessionID string
	Method    string
	PageID    int
	FrameID   string
	LoaderID  string
	// RequestAt and ResponseAt are zero when that half was not observed.
	RequestAt      time.Time
	RequestParams  []byte // raw JSON
	RequestRaw     []byte
	ResponseAt     time.Time
	ResponseResult []byte // raw JSON
	ResponseRaw    []byte
}

// LogSink stores CDP log entries. Implementations must not block the proxy
// path: buffer and drop with a counter rather than apply backpressure.
type LogSink interface {
	AppendCDP(entry CDPLogEntry)
}

// Gateway is the CDP WebSocket gateway, mounted by the control plane on the
// public listener.
type Gateway interface {
	http.Handler
	// CloseSession ends every client connection to a session, used when the
	// session is released, times out or its browser dies.
	CloseSession(sessionID string, reason DisconnectReason)
	// ActiveConnections reports the number of open client connections.
	ActiveConnections(sessionID string) int
}

// Session agent HTTP surface. The agent listens on AgentPort inside the
// session container and requires "Authorization: Bearer <AgentToken>".
const (
	AgentPort = 9223

	// AgentPathHealth returns 200 once Chromium answers CDP, 503 before.
	AgentPathHealth = "/healthz"
	// AgentPathInfo returns AgentInfo as JSON.
	AgentPathInfo = "/v1/info"
	// AgentPathActivity returns AgentActivity as JSON.
	AgentPathActivity = "/v1/activity"
	// AgentPathBrowserCDP upgrades to the browser-level CDP WebSocket.
	AgentPathBrowserCDP = "/cdp"
	// AgentPathPageCDP + targetID upgrades to a page-level CDP WebSocket.
	AgentPathPageCDP = "/cdp/page/"
	// AgentPathProfile (GET) closes Chromium and streams its profile as a tar.
	AgentPathProfile = "/v1/profile"
	// AgentPathUploads + file name (PUT) stores a file in /tmp/.uploads.
	AgentPathUploads = "/v1/uploads/"
	// AgentPathFlushDownloads (POST) pushes finished downloads to the control
	// plane before it returns.
	AgentPathFlushDownloads = "/v1/downloads/flush"
	// AgentPathTunnels + port (PUT, TunnelTarget JSON) makes the agent listen on
	// that port on loopback inside the session and carry each connection to the
	// developer tunnel through the control plane's internal listener; a PUT for a
	// port already served retargets it. DELETE (optional ?tunnelId=, then only
	// while it still serves that tunnel) stops it. Ports below 1024, 9222, 9223
	// and ports in use inside the session answer 409.
	AgentPathTunnels = "/v1/tunnels/"
	// AgentPathClaim (POST, ClaimRequest JSON, pool token) hands a pooled
	// agent to a session once. 409 means the session needs a cold start.
	AgentPathClaim = "/v1/claim"
	// AgentPathRebind (POST, RebindRequest JSON, current token) gives a
	// restored copy of a session's agent the identity of a new session: the
	// experimental fork of a checkpoint.
	AgentPathRebind = "/v1/x/rebind"
	// AgentPathSnapshot (GET) returns the browser's Seed for a live fork.
	AgentPathSnapshot = "/v1/x/snapshot"
	// AgentPathSeed (POST, Seed JSON, current token) writes a fork's state
	// into the browser once; it waits for Chromium to be ready.
	AgentPathSeed = "/v1/x/seed"
)

// TunnelTarget is the body of PUT AgentPathTunnels + port.
type TunnelTarget struct {
	TunnelID string `json:"tunnelId"`
}

// AgentInfo is the agent's self-description.
type AgentInfo struct {
	SessionID      string       `json:"sessionId"`
	AgentVersion   string       `json:"agentVersion"`
	BrowserVersion string       `json:"browserVersion"`
	UserAgent      string       `json:"userAgent"`
	Pages          []PageTarget `json:"pages"`
	// Capabilities are the agent's AgentCapabilities.
	Capabilities []string `json:"capabilities,omitempty"`
}

// AgentCapabilitiesHeader is set by the agent on every authenticated
// response, health checks and claims included: the comma-separated session
// settings it enforces beyond those every agent version does. A control
// plane refuses to start a session that needs one its agent does not list,
// rather than let an older session image silently ignore the setting.
const AgentCapabilitiesHeader = "OpenBase-Agent-Capabilities"

// AgentCapabilityExit is the capability of carrying egress.exit (a home exit).
const AgentCapabilityExit = "exit"

// AgentCapabilitySafeMinimum is the capability of enforcing
// SafeActions.Minimum (a project's minimum hold policy), at the start and
// in a fork's RebindRequest. An older agent drops the field and would let
// the session's own rules decide alone.
const AgentCapabilitySafeMinimum = "safe-minimum"

// AgentCapabilitySealIfIdle is the capability of SealRequest.IfIdle. An
// older agent ignores the field and rejects every pending action.
const AgentCapabilitySealIfIdle = "seal-if-idle"

// AgentCapabilities is what this version of the agent supports.
var AgentCapabilities = []string{AgentCapabilityExit, AgentCapabilityAudio, AgentCapabilityCamera, AgentCapabilitySafeMinimum, AgentCapabilityPasskeys, AgentCapabilitySealIfIdle}

// AgentCapabilityPasskeys is the capability of running SessionConfig.Passkeys.
const AgentCapabilityPasskeys = "passkeys"

// HasCapability reports whether an agent response lists capability c.
func HasCapability(h http.Header, c string) bool {
	for _, v := range h.Values(AgentCapabilitiesHeader) {
		for _, s := range strings.Split(v, ",") {
			if strings.TrimSpace(s) == c {
				return true
			}
		}
	}
	return false
}

// AgentActivity is how long no client has connected or sent a CDP message,
// on any connection. Chromium's replies and events, and pings, do not count.
type AgentActivity struct {
	IdleMS int64 `json:"idleMs"`
}

// PageTarget is one open page, as reported by Chromium's /json/list.
type PageTarget struct {
	ID         string `json:"id"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	FaviconURL string `json:"faviconUrl"`
}

// Environment variables the runtime sets on every session container.
const (
	EnvSessionID     = "OPENBASE_SESSION_ID"
	EnvAgentToken    = "OPENBASE_AGENT_TOKEN" //nolint:gosec // variable name, not a credential
	EnvControlURL    = "OPENBASE_CONTROL_URL"
	EnvSessionConfig = "OPENBASE_SESSION_CONFIG"
)

// The Docker runtime loads a firewall into each sandbox's network namespace
// with "openbase-agent firewall", run as root through docker exec: the
// iptables-restore and ip6tables-restore input in EnvFirewallV4 and
// EnvFirewallV6, or, when the IPv4 input does not load (a kernel without the
// iptables owner match), the same policy as one nftables ruleset in
// EnvFirewallNft. Once it is loaded it writes FirewallMarker, and an agent
// whose SessionConfig.Firewall is set starts nothing until that file exists.
const (
	EnvFirewallV4  = "OPENBASE_FIREWALL_V4"
	EnvFirewallV6  = "OPENBASE_FIREWALL_V6"
	EnvFirewallNft = "OPENBASE_FIREWALL_NFT"
	FirewallMarker = "/tmp/.openbase-firewall"
)

// EnvBrowserFlavor is set by the browser image, not the runtime. The value
// BrowserFlavorHeadlessShell marks the experimental chrome-headless-shell
// image, which has no display server and runs every session headless.
const (
	EnvBrowserFlavor           = "OPENBASE_BROWSER_FLAVOR"
	BrowserFlavorHeadlessShell = "headless-shell"
)

// SessionConfig is the JSON in OPENBASE_SESSION_CONFIG: how the agent must
// launch the browser. New fields are optional with safe defaults so old agents
// keep working against a newer control plane.
type SessionConfig struct {
	Viewport   Viewport       `json:"viewport"`
	Extensions []ExtensionRef `json:"extensions,omitempty"`
	UserAgent  string         `json:"userAgent,omitempty"`
	Locale     string         `json:"locale,omitempty"`
	Timezone   string         `json:"timezone,omitempty"`
	// Headless selects Chromium's new headless mode instead of a headful
	// browser on a virtual display.
	Headless bool `json:"headless,omitempty"`
	// DisableSoftwareWebGL drops Chromium's SwiftShader WebGL fallback
	// (browserSettings.softwareWebGL false), so pages get no WebGL context.
	DisableSoftwareWebGL bool `json:"disableSoftwareWebGL,omitempty"`
	// WebMCP runs Chromium with its WebMCP feature (OPENBASE_BROWSER_WEBMCP),
	// so pages can declare tools through document.modelContext. A stealth
	// session leaves it off: Chrome exposes the API only to origins in its
	// origin trial.
	WebMCP bool `json:"webmcp,omitempty"`
	// BlockResources lists resource types (image, font, media, stylesheet)
	// Chromium must not load (browserSettings.blockResources). Empty blocks nothing.
	BlockResources []string `json:"blockResources,omitempty"`
	// SelfConnect lets software inside the browser, such as Stagehand 4's
	// extension, reach the session's own connectUrl (stagehand-gate track).
	SelfConnect *SelfConnect `json:"selfConnect,omitempty"`
	// State track: a saved profile to restore before launch, and PEM CA
	// certificates to trust (proxySettings.caCertificates).
	Context *ContextRef `json:"context,omitempty"`
	// Checkpoint uploads the cookie jar while a persisting session runs.
	Checkpoint     *Checkpoint `json:"checkpoint,omitempty"`
	CACertificates []string    `json:"caCertificates,omitempty"`
	// Egress sends all browser traffic through the agent's proxy (platform
	// track). Nil leaves Chromium on direct connections.
	Egress *Egress `json:"egress,omitempty"`
	// Observe runs the agent's recorder (observe track). Nil records nothing.
	Observe *Observe `json:"observe,omitempty"`
	// BotAuth signs outgoing requests with Web Bot Auth. Nil signs nothing.
	BotAuth *BotAuth `json:"botAuth,omitempty"`
	// SafeActions holds state-changing requests for a decision
	// (docs/safe-actions.md). Nil holds nothing.
	SafeActions *SafeActions `json:"safeActions,omitempty"`
	// Stealth presents the session as the person's own Chrome
	// (docs/stealth.md). Nil runs an automation browser.
	Stealth *Stealth `json:"stealth,omitempty"`
	// Privacy is the session's privacy setting, standard or strict. Strict
	// stores no screenshots; standard masks form fields in the ones it
	// stores.
	Privacy string `json:"privacy,omitempty"`
	// StartTimeoutMS bounds how long the agent waits for Chromium to become
	// ready: the control plane's OPENBASE_SESSION_START_TIMEOUT, so slow
	// runtimes such as gVisor get the time the control plane allows. Zero
	// keeps the agent's 20 second default.
	StartTimeoutMS int64 `json:"startTimeoutMs,omitempty"`
	// FunctionSocket makes the agent serve a function container on this unix
	// socket in the volume both containers share (FunctionMount): CDP on
	// AgentPathBrowserCDP and the egress proxy for absolute-URI and CONNECT
	// requests. No credential is needed; only that container can reach it.
	FunctionSocket string `json:"functionSocket,omitempty"`
	// Warm starts a pooled agent that waits for POST AgentPathClaim.
	Warm bool `json:"warm,omitempty"`
	// Firewall makes the agent wait for the runtime's in-sandbox firewall
	// (FirewallMarker) before it starts anything that opens a connection.
	Firewall bool `json:"firewall,omitempty"`
	// Audio runs an audio server with a virtual speaker and microphone
	// (browserSettings.audio, docs/audio.md). Off, Chromium has no audio
	// device and no audio process runs.
	Audio bool `json:"audio,omitempty"`
	// Camera gives Chromium a camera the agent feeds (browserSettings.camera,
	// docs/camera.md). Off, Chromium has no camera.
	Camera bool `json:"camera,omitempty"`
	// Passkeys loads the passkey relay extension (browserSettings.passkeys,
	// docs/passkeys.md), which holds the browser's WebAuthn requests for
	// the person in control to answer. Off, no extension proxies them.
	Passkeys bool `json:"passkeys,omitempty"`
}

// ClaimRequest hands a pooled agent to a session: its identity, the agent
// token the control plane will use from now on, and the session settings.
type ClaimRequest struct {
	SessionID string        `json:"sessionId"`
	Token     string        `json:"token"`
	Config    SessionConfig `json:"config"`
}

// RebindRequest is the identity a forked agent takes over from the session
// it was checkpointed from.
type RebindRequest struct {
	SessionID     string `json:"sessionId"`
	Token         string `json:"token"`
	UsageURL      string `json:"usageUrl,omitempty"`
	ViolationsURL string `json:"violationsUrl,omitempty"`
	// SelfConnectSHA256 is the new session's self-connect key digest.
	SelfConnectSHA256 string `json:"selfConnectSha256,omitempty"`
	// SafeActions is the new session's safe-action policy: the source's
	// own with the project's current minimum. The restored agent enforces
	// it from the rebind on, or refuses the rebind (409) when its browser
	// cannot: one checkpointed without holds, or whose interceptor does not
	// pause the GET requests the policy holds. Nil keeps the source's.
	SafeActions *SafeActions `json:"safeActions,omitempty"`
}

// FunctionMount is where a function session's shared volume is mounted.
const FunctionMount = "/run/openbase-fn"

// FunctionSocketPath is the agent's socket for the session's function container.
const FunctionSocketPath = FunctionMount + "/agent.sock"

// Observe selects what the session agent records and uploads.
type Observe struct {
	// Recording injects rrweb into every page; console and network capture
	// always run when Observe is set.
	Recording bool `json:"recording,omitempty"`
	// WireTiming adds the per-phase timing of every request (queue, DNS,
	// connect, TLS, send, wait, receive and the longest stall) to the network
	// stream, samples the main thread's task time, and times each client CDP
	// command inside the sandbox (browserSettings.wireTiming).
	WireTiming bool `json:"wireTiming,omitempty"`
	// Stats samples browser memory, CPU, JS heap and open targets once a
	// second into the stats stream (browserSettings.statsTimeline).
	Stats bool `json:"stats,omitempty"`
	// ResourceMap answers requests from stored responses or records them
	// (browserSettings.resourceMap). Nil uses the network as usual.
	ResourceMap *ResourceMap `json:"resourceMap,omitempty"`
}

// ResourceMap is a session's resource map setting.
type ResourceMap struct {
	// Mode is record, strict or passthrough (see package resmap).
	Mode string `json:"mode"`
	// ArchiveURL is where the agent downloads the map (serving modes).
	ArchiveURL string `json:"archiveUrl,omitempty"`
	// MaxBytes caps the map's bodies: what the agent loads, or records.
	MaxBytes int64 `json:"maxBytes,omitempty"`
	// BodyKey (hex) keys request body digests (resmap.BodyDigest): record
	// mode stores them, serving modes match them. It is the project's key,
	// derived from the control plane's secret.
	BodyKey string `json:"bodyKey,omitempty"`
	// KeepCredentials keeps Set-Cookie, Authorization, Cookie and the other
	// credential headers in recorded responses, which are dropped otherwise.
	KeepCredentials bool `json:"keepCredentials,omitempty"`
}

// CDPMethodName matches a CDP method name ("Domain.method"). Crash reports
// keep only names that match, never other text.
var CDPMethodName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}\.[A-Za-z][A-Za-z0-9_]{0,63}$`)

// CrashContext is what the agent knows when its browser or one of its
// renderers dies. It carries no page content: no URLs, titles, cookies or
// CDP parameters, only method names.
type CrashContext struct {
	// Kind is renderer (one target crashed) or browser (Chromium exited).
	Kind string `json:"kind"`
	// TargetType is the crashed target's type (page, iframe, worker).
	TargetType string `json:"targetType,omitempty"`
	// Status is Chromium's termination status (crashed, killed, oom) for a
	// renderer, or exited/signaled for the browser.
	Status   string `json:"status,omitempty"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
	// OOM is true when the kernel's OOM killer acted in the sandbox's cgroup
	// or Chromium reported an out-of-memory termination.
	OOM bool `json:"oom"`
	// MemoryBytes and MemoryPeakBytes are the sandbox cgroup's usage at the
	// time and its high-water mark; MemoryLimitBytes is its limit.
	MemoryBytes      int64 `json:"memoryBytes,omitempty"`
	MemoryPeakBytes  int64 `json:"memoryPeakBytes,omitempty"`
	MemoryLimitBytes int64 `json:"memoryLimitBytes,omitempty"`
	// LastMethods are the names of the last (up to 50) CDP methods clients sent.
	LastMethods    []string  `json:"lastMethods"`
	UptimeMS       int64     `json:"uptimeMs"`
	BrowserVersion string    `json:"browserVersion,omitempty"`
	At             time.Time `json:"at"`
}

// Egress configures the session's forward proxy.
type Egress struct {
	// Allow lists CIDR ranges exempt from the private-range deny.
	Allow []string `json:"allow,omitempty"`
	// AllowedDomains, when set, is the only set of hosts (and subdomains) pages may reach.
	AllowedDomains          []string     `json:"allowedDomains,omitempty"`
	Routes                  []ProxyRoute `json:"routes,omitempty"`
	IgnoreCertificateErrors bool         `json:"ignoreCertificateErrors,omitempty"`
	// UsageURL receives the cumulative bytes sent through upstream proxies.
	UsageURL string `json:"usageUrl,omitempty"`
	// Navigation is the session's effective navigation policy, if any.
	Navigation *NavigationPolicy `json:"navigation,omitempty"`
	// ViolationsURL receives the destinations the session was refused.
	ViolationsURL string `json:"violationsUrl,omitempty"`
	// Diet is the session's bandwidth diet (browserSettings.diet): "" for
	// off, "agent" or "strict". A diet makes the proxy terminate TLS.
	Diet string `json:"diet,omitempty"`
	// Exit names the project's home exit (openbase exit) that carries every
	// connection of the session; the server's own address is never used, so
	// when the exit cannot carry a connection it fails. Empty: no exit.
	Exit string `json:"exit,omitempty"`
	// Stealth keeps the proxy from changing how the session's traffic looks:
	// a diet never terminates TLS or rewrites plain-http requests, it only
	// refuses ad and tracker hosts at CONNECT.
	Stealth bool `json:"stealth,omitempty"`
}

// UnmarshalJSON decodes egress settings. For a home exit session it refuses
// fields it does not know: a setting this agent would silently drop could
// send traffic somewhere the session did not choose.
func (e *Egress) UnmarshalJSON(b []byte) error {
	type plain Egress
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	if p.Exit != "" {
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		var strict plain
		if err := d.Decode(&strict); err != nil {
			return fmt.Errorf("home exit session egress settings: %w", err)
		}
	}
	*e = Egress(p)
	return nil
}

// ProxyRoute sends hosts matching DomainPattern (a regular expression matched
// against the whole host name; empty matches all) through Server, an http,
// https or socks5 proxy URL. An empty Server connects directly.
type ProxyRoute struct {
	Server        string `json:"server,omitempty"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	DomainPattern string `json:"domainPattern,omitempty"`
	// Trusted marks the operator's own pool, which may sit on a private address.
	Trusted bool `json:"trusted,omitempty"`
}

// ContextRef points the agent at a saved browser profile, a tar stream served by
// the control plane's internal listener to this session's agent token.
type ContextRef struct {
	// ArchiveURL serves the saved profile tar; empty when only a cookie
	// checkpoint was ever saved.
	ArchiveURL string `json:"archiveUrl,omitempty"`
	// CookiesURL serves the context's cookie checkpoint, newer than the
	// profile: the agent replaces the profile's cookies with it after launch.
	CookiesURL string `json:"cookiesUrl,omitempty"`
}

// Checkpoint makes a persisting session's agent upload its cookie jar (PUT,
// JSON, agent token) to CookiesURL whenever it changes.
type Checkpoint struct {
	CookiesURL string `json:"cookiesUrl"`
}

// MaxSeedTabs bounds the tabs a fork copies.
const MaxSeedTabs = 32

// Page state a live fork's seed can carry on top of cookies, tabs and DOM
// storage (the request's "carry" list).
const (
	CarryIndexedDB = "indexeddb"
	CarryForms     = "forms"
	CarryScroll    = "scroll"
)

// CarryItems is every carry item.
var CarryItems = []string{CarryIndexedDB, CarryForms, CarryScroll}

// DefaultCarry is what a fork carries when the request does not say: form
// fields are opt-in, because restoring them runs the page's input handlers.
var DefaultCarry = []string{CarryIndexedDB, CarryScroll}

// CarryReasons are the reasons a CarrySkip may give.
var CarryReasons = []string{"limit", "too_large", "unsupported", "origin_changed", "page_changed", "missing", "exists", "timeout", "failed", "sensitive"}

// MaxCarryWhat bounds CarrySkip.What, in bytes.
const MaxCarryWhat = 200

// Limits on the page state a seed carries. What does not fit is left out and
// reported in Carried.Skipped.
const (
	// MaxCarryRecords bounds the records of one IndexedDB object store.
	MaxCarryRecords = 5000
	// MaxCarryValueBytes bounds one record (key and value, encoded).
	MaxCarryValueBytes = 1 << 20
	// MaxCarryIndexedDBBytes bounds the encoded IndexedDB of all tabs.
	MaxCarryIndexedDBBytes = 8 << 20
	// MaxCarryDatabases bounds the databases of one tab's origin.
	MaxCarryDatabases = 50
	// MaxCarryFields bounds the form fields of one tab.
	MaxCarryFields = 500
	// MaxCarryFieldBytes bounds one form field's value.
	MaxCarryFieldBytes = 64 << 10
	// MaxCarryFormBytes bounds the encoded form fields of all tabs.
	MaxCarryFormBytes = 1 << 20
	// MaxCarrySkips bounds the entries of Carried.Skipped.
	MaxCarrySkips = 64
)

// Seed is a running session's login state as a live fork copies it: the
// cookie jar (Storage.getCookies' list) and each open tab. Carry is the page
// state the fork asked for (CarryItems); Skipped is what the source's agent
// left out of it.
type Seed struct {
	Cookies json.RawMessage `json:"cookies,omitempty"`
	Tabs    []SeedTab       `json:"tabs"`
	Carry   []string        `json:"carry,omitempty"`
	Skipped []CarrySkip     `json:"skipped,omitempty"`
}

// SeedTab is one tab: its URL, its origin's localStorage and the tab's
// sessionStorage, as key/value pairs, and its top frame's page state.
// IndexedDB and Forms are JSON the source agent's capture script wrote and
// only the fork agent's restore script reads, as data.
type SeedTab struct {
	URL       string          `json:"url"`
	Local     [][2]string     `json:"local,omitempty"`
	Session   [][2]string     `json:"session,omitempty"`
	IndexedDB json.RawMessage `json:"indexedDB,omitempty"`
	Forms     json.RawMessage `json:"forms,omitempty"`
	Scroll    *[2]float64     `json:"scroll,omitempty"`
}

// CarrySkip is page state a fork left out: Item is a carry item, Tab the
// tab's index, What the database, object store or field (from the page,
// shortened), Reason one of limit, too_large, unsupported, origin_changed,
// page_changed, missing, exists, timeout, failed or sensitive (CarryReasons),
// Count how many.
type CarrySkip struct {
	Item   string `json:"item"`
	Tab    int    `json:"tab"`
	What   string `json:"what,omitempty"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Carried is what a live fork's seed brought into its browser. IndexedDB,
// Forms and Scroll are set when the fork asked for them.
type Carried struct {
	Cookies        int            `json:"cookies"`
	Tabs           int            `json:"tabs"`
	LocalStorage   int            `json:"localStorage"`
	SessionStorage int            `json:"sessionStorage"`
	IndexedDB      *CarriedIDB    `json:"indexeddb,omitempty"`
	Forms          *CarriedFields `json:"forms,omitempty"`
	Scroll         *CarriedScroll `json:"scroll,omitempty"`
	Skipped        []CarrySkip    `json:"skipped"`
}

// CarriedIDB counts the IndexedDB databases and records written.
type CarriedIDB struct {
	Databases int `json:"databases"`
	Records   int `json:"records"`
}

// CarriedFields counts the form fields set.
type CarriedFields struct {
	Fields int `json:"fields"`
}

// CarriedScroll counts the tabs scrolled back to their position.
type CarriedScroll struct {
	Tabs int `json:"tabs"`
}

// Validate bounds a seed from another sandbox before it is used.
func (s Seed) Validate() error {
	if len(s.Tabs) > MaxSeedTabs {
		return errors.New("too many tabs")
	}
	if c := bytes.TrimSpace(s.Cookies); len(c) > 0 && c[0] != '[' {
		return errors.New("cookies must be a list")
	}
	if len(s.Carry) > len(CarryItems) || len(s.Skipped) > MaxCarrySkips {
		return errors.New("invalid carry")
	}
	for _, c := range s.Carry {
		if !slices.Contains(CarryItems, c) {
			return errors.New("invalid carry")
		}
	}
	idb, forms := 0, 0
	for _, t := range s.Tabs {
		if len(t.URL) > 8<<10 || len(t.Local)+len(t.Session) > 10000 || strings.ContainsAny(t.URL, "\x00\r\n") {
			return errors.New("invalid tab")
		}
		if !jsonList(t.IndexedDB) || !jsonList(t.Forms) {
			return errors.New("invalid tab page state")
		}
		if t.Scroll != nil && (math.IsNaN(t.Scroll[0]) || math.IsNaN(t.Scroll[1]) || math.Abs(t.Scroll[0]) > 1e9 || math.Abs(t.Scroll[1]) > 1e9) {
			return errors.New("invalid tab scroll")
		}
		idb += len(t.IndexedDB)
		forms += len(t.Forms)
	}
	if idb > MaxCarryIndexedDBBytes || forms > MaxCarryFormBytes {
		return errors.New("page state too large")
	}
	return nil
}

// MarshalSeed encodes a seed as every hop sends it: without HTML escaping,
// so page state in CanonicalJSON form is sent byte for byte and its size on
// the wire is the size the caps measure.
func MarshalSeed(s Seed) ([]byte, error) {
	return marshalNoHTML(s)
}

// CanonicalJSON is raw as MarshalSeed sends it (compact, the escapes the
// encoder always writes). Page state is kept in this form from the moment
// it is read, so no hop changes its size.
func CanonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	return marshalNoHTML(raw)
}

func marshalNoHTML(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// FitPageState leaves out, tab by tab, the IndexedDB and form fields that
// would take the seed over MaxCarryIndexedDBBytes or MaxCarryFormBytes, and
// reports each as skipped (limit). It also cleans Skipped (CleanSkips). Page
// state that does not fit never fails a fork.
func (s *Seed) FitPageState() {
	s.Skipped = CleanSkips(s.Skipped)
	idb, forms := 0, 0
	for i := range s.Tabs {
		t := &s.Tabs[i]
		if n := len(t.IndexedDB); n > 0 && idb+n > MaxCarryIndexedDBBytes {
			t.IndexedDB = nil
			s.Skipped = addSkip(s.Skipped, CarrySkip{Item: CarryIndexedDB, Tab: i, Reason: "limit", Count: 1})
		} else {
			idb += n
		}
		if n := len(t.Forms); n > 0 && forms+n > MaxCarryFormBytes {
			t.Forms = nil
			s.Skipped = addSkip(s.Skipped, CarrySkip{Item: CarryForms, Tab: i, Reason: "limit", Count: 1})
		} else {
			forms += n
		}
	}
}

// addSkip adds k to skips; at MaxCarrySkips it takes the last entry's place,
// so a skip for page state left out is always reported.
func addSkip(skips []CarrySkip, k CarrySkip) []CarrySkip {
	if len(skips) >= MaxCarrySkips {
		skips[MaxCarrySkips-1] = k
		return skips[:MaxCarrySkips]
	}
	return append(skips, k)
}

// ClipWhat makes text from a page fit CarrySkip.What: valid UTF-8 without
// control characters, at most MaxCarryWhat bytes.
func ClipWhat(what string) string {
	what = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, strings.ToValidUTF8(what, ""))
	for len(what) > MaxCarryWhat {
		_, size := utf8.DecodeLastRuneInString(what)
		what = what[:len(what)-size]
	}
	return what
}

// CleanSkips bounds skip reports that come from a sandbox: at most
// MaxCarrySkips entries, known items and reasons only, What clipped
// (ClipWhat), Tab and Count within range.
func CleanSkips(in []CarrySkip) []CarrySkip {
	out := make([]CarrySkip, 0, min(len(in), MaxCarrySkips))
	for _, k := range in {
		if len(out) == MaxCarrySkips {
			break
		}
		if (!slices.Contains(CarryItems, k.Item) && k.Item != "page") || !slices.Contains(CarryReasons, k.Reason) {
			continue
		}
		k.What = ClipWhat(k.What)
		k.Tab = min(max(k.Tab, 0), MaxSeedTabs-1)
		k.Count = min(max(k.Count, 1), math.MaxInt32)
		out = append(out, k)
	}
	return out
}

// Clean bounds what a fork's agent reported it carried of seed: counts
// between zero and what the seed held or the limits allow, page-state items
// only when the seed carried them, and Skipped cleaned (CleanSkips).
func (c *Carried) Clean(seed Seed) {
	var cookies []json.RawMessage
	_ = json.Unmarshal(seed.Cookies, &cookies)
	local, session := 0, 0
	for _, t := range seed.Tabs {
		local += len(t.Local)
		session += len(t.Session)
	}
	tabs := len(seed.Tabs)
	clamp := func(n *int, most int) { *n = min(max(*n, 0), most) }
	clamp(&c.Cookies, len(cookies))
	clamp(&c.Tabs, tabs)
	clamp(&c.LocalStorage, local)
	clamp(&c.SessionStorage, session)
	if c.IndexedDB != nil {
		if !slices.Contains(seed.Carry, CarryIndexedDB) {
			c.IndexedDB = nil
		} else {
			clamp(&c.IndexedDB.Databases, MaxCarryDatabases*tabs)
			clamp(&c.IndexedDB.Records, MaxCarryIndexedDBBytes)
		}
	}
	if c.Forms != nil {
		if !slices.Contains(seed.Carry, CarryForms) {
			c.Forms = nil
		} else {
			clamp(&c.Forms.Fields, MaxCarryFields*tabs)
		}
	}
	if c.Scroll != nil {
		if !slices.Contains(seed.Carry, CarryScroll) {
			c.Scroll = nil
		} else {
			clamp(&c.Scroll.Tabs, tabs)
		}
	}
	c.Skipped = CleanSkips(c.Skipped)
}

// jsonList is true for nothing or a JSON list.
func jsonList(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || (raw[0] == '[' && json.Valid(raw))
}

// SelfConnect describes the session's public connect endpoint so the agent can
// answer it inside the container. SigningKeySHA256 is the hex SHA-256 of the
// session's signingKey: the key itself never enters the container.
type SelfConnect struct {
	ConnectURL       string `json:"connectUrl"`
	SigningKeySHA256 string `json:"signingKeySha256"`
}

// Viewport is the browser window size in CSS pixels.
type Viewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// DefaultViewport is the window of a session created without one, and of
// a warm pool that names none. At 1024 pixels wide many sites switch to
// their tablet layout and fold search boxes and menus away.
var DefaultViewport = Viewport{Width: 1280, Height: 800}

// ExtensionRef points the agent at an extension archive (a .zip of an unpacked
// extension). The agent downloads it from ArchiveURL with its own bearer token.
type ExtensionRef struct {
	ID         string `json:"id"`
	ArchiveURL string `json:"archiveUrl"`
}

// Agent exit codes, read by the runtime to give a session a failure reason.
const (
	AgentExitOK             = 0
	AgentExitConfigInvalid  = 64
	AgentExitBrowserStart   = 69
	AgentExitBrowserCrashed = 70
	// AgentExitOrphaned: the agent's watchdog stopped the sandbox because
	// the control plane said its session ended, or did not answer its
	// heartbeat for ten minutes.
	AgentExitOrphaned = 75
)

// FailureReason is the structured reason a session ended badly, exposed under
// /v1/x/sessions/{id} so agents can branch on it.
type FailureReason string

// Failure reasons recorded on sessions that end in ERROR.
const (
	FailureNone           FailureReason = ""
	FailureBrowserStart   FailureReason = "browser_start_failed"
	FailureBrowserCrashed FailureReason = "browser_crashed"
	FailureOOM            FailureReason = "out_of_memory"
	FailureRuntime        FailureReason = "runtime_error"
	FailureLost           FailureReason = "session_lost"
	// FailureUnsupported is a create the runtime refused because it cannot
	// enforce one of the session's settings; the detail says which.
	FailureUnsupported FailureReason = "unsupported_setting"
	// FailureCapacity is a create admitted for a warm pool, or a start
	// retried, that waited in vain for a start slot or for the session
	// host's memory; the create is refused with 429 and Retry-After.
	FailureCapacity FailureReason = "capacity"
)
