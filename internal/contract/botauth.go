// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

// BotAuth signs a session's outgoing browser requests with Web Bot Auth
// (botauth track): HTTP Message Signatures (RFC 9421) over the request's
// authority and Signature-Agent, with an Ed25519 key the agent fetches from
// KeyURL with its session token and keeps in memory only.
type BotAuth struct {
	KeyURL         string   `json:"keyUrl"`
	SignatureAgent string   `json:"signatureAgent"`
	Format         string   `json:"format"`
	All            bool     `json:"all,omitempty"`
	Hosts          []string `json:"hosts,omitempty"`
	// InsecureHTTP also signs plain-http requests to IP-literal hosts in
	// scope, for test sites without TLS (OPENBASE_BOTAUTH_INSECURE_HTTP).
	InsecureHTTP bool `json:"insecureHttp,omitempty"`
}

// BotAuthKey is the signing key the control plane gives a session's agent:
// its keyid (JWK thumbprint) and its base64url Ed25519 seed.
type BotAuthKey struct {
	KeyID string `json:"keyId"`
	Seed  string `json:"seed"`
}
