// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "slices"

// WarmBypass says why a session with cfg cannot use a pooled browser that was
// launched with launch, or "" when it can. Everything that changes Chromium's
// command line, profile or trust store must match; egress routes,
// self-connect key, recording and navigation are applied at claim time.
func WarmBypass(launch, cfg SessionConfig) string {
	switch {
	case len(cfg.Extensions) > 0:
		return "extension"
	case len(cfg.BlockResources) > 0:
		// The blocker is an extension Chromium loads at launch.
		return "block_resources"
	case cfg.FunctionSocket != "":
		// A function's session shares a volume with its job container; pooled
		// sandboxes are started without one.
		return "function"
	case cfg.Context != nil:
		return "context"
	case cfg.Observe != nil && cfg.Observe.ResourceMap != nil:
		// The map is loaded and its interceptor attached before Chromium is
		// reported ready, so no request escapes it.
		return "resource_map"
	case cfg.BotAuth != nil:
		// The signer is loaded and its interceptor attached before Chromium
		// is reported ready, so no in-scope request leaves unsigned.
		return "bot_auth"
	case cfg.SafeActions != nil:
		// The hold is attached with the interceptor before Chromium is
		// reported ready, so no state-changing request escapes it.
		return "safe_actions"
	case len(cfg.CACertificates) > 0:
		return "ca_certificates"
	case cfg.Audio:
		// The audio server starts before Chromium, which connects to it at launch.
		return "audio"
	case cfg.Camera:
		// Chromium reads the camera file the agent writes before it starts.
		return "camera"
	case cfg.Passkeys:
		// The relay extension is loaded at launch.
		return "passkeys"
	case cfg.Stealth != nil:
		// Pooled browsers run as automation browsers on a display the size
		// of their viewport; stealth changes the command line and the display.
		return "stealth"
	case launch.UserAgent != cfg.UserAgent, launch.Locale != cfg.Locale, launch.Timezone != cfg.Timezone:
		return "fingerprint"
	case launch.Viewport != cfg.Viewport:
		return "viewport"
	case launch.Headless != cfg.Headless:
		return "headless"
	case launch.DisableSoftwareWebGL != cfg.DisableSoftwareWebGL:
		return "software_webgl"
	case launch.WebMCP != cfg.WebMCP:
		return "webmcp"
	case (launch.Egress == nil) != (cfg.Egress == nil),
		cfg.Egress != nil && (cfg.Egress.IgnoreCertificateErrors != launch.Egress.IgnoreCertificateErrors || !slices.Equal(cfg.Egress.Allow, launch.Egress.Allow)):
		return "egress_settings"
	case (launch.SelfConnect == nil) != (cfg.SelfConnect == nil),
		cfg.SelfConnect != nil && cfg.SelfConnect.ConnectURL != launch.SelfConnect.ConnectURL:
		return "self_connect"
	}
	return ""
}
