// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "time"

// NavigationRules is one layer of a navigation policy: a project's policy or
// a session's override. Empty lists impose nothing.
type NavigationRules struct {
	// AllowedDomains, when set, are the only hosts a page may reach. "example.com"
	// matches the domain and its subdomains; "*.example.com" only subdomains.
	AllowedDomains []string `json:"allowedDomains,omitempty"`
	// BlockedDomains are never reached, with the same matching.
	BlockedDomains []string `json:"blockedDomains,omitempty"`
	// AllowedURLs, when set, are the only URLs a request may load.
	AllowedURLs []string `json:"allowedUrls,omitempty"`
	// BlockedURLs are never loaded. Patterns are scheme://host[:port][/path[?query]]
	// with "*" matching any run of characters.
	BlockedURLs []string `json:"blockedUrls,omitempty"`
	// Downloads is "allow" (the default) or "block".
	Downloads string `json:"downloads,omitempty"`
	// MaxDownloadBytes, when positive, caps each downloaded file.
	MaxDownloadBytes int64 `json:"maxDownloadBytes,omitempty"`
}

// NavigationPolicy is a session's effective policy. A request passes only when
// every layer allows it, so a later layer can narrow but never widen.
type NavigationPolicy struct {
	Layers []NavigationRules `json:"layers"`
}

// BlockDownloads reports whether any layer blocks downloads.
func (p *NavigationPolicy) BlockDownloads() bool {
	if p == nil {
		return false
	}
	for _, l := range p.Layers {
		if l.Downloads == "block" {
			return true
		}
	}
	return false
}

// MaxDownloadBytes is the smallest positive cap of any layer, or 0.
func (p *NavigationPolicy) MaxDownloadBytes() int64 {
	var n int64
	if p == nil {
		return 0
	}
	for _, l := range p.Layers {
		if l.MaxDownloadBytes > 0 && (n == 0 || l.MaxDownloadBytes < n) {
			n = l.MaxDownloadBytes
		}
	}
	return n
}

// Navigation violation kinds and sources.
const (
	ViolationDomain         = "domain"
	ViolationURL            = "url"
	ViolationPrivateNetwork = "private_network"
	ViolationDownload       = "download"
	// ViolationExit: the session's home exit could not carry a connection
	// (offline, paused, deleted, or it refused the destination); the
	// connection failed rather than leave from the server's address.
	ViolationExit = "exit"

	SourceProxy    = "proxy"
	SourceBrowser  = "browser"
	SourceDownload = "download"
)

// NavigationViolation is one refused request or download.
type NavigationViolation struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Source string    `json:"source"`
	// Target is the refused URL without credentials, query or fragment, or
	// host:port for a proxy tunnel, or a download's file name.
	Target string `json:"target"`
	// Rule names the entry that refused it, when one did.
	Rule string `json:"rule,omitempty"`
}
