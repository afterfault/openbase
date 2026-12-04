// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package passkey holds the passkey relay extension (docs/passkeys.md): the
// agent loads it into Chromium for a session with browserSettings.passkeys,
// and the control plane's browser connection answers its requests with the
// person's authenticator.
package passkey

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ExtensionID is the relay extension's ID, fixed by the key in its manifest.
const ExtensionID = "bkomhgkiiganilocbaangkdmfhjffhmm"

// Binding is the CDP binding the extension calls when a request comes or
// ends.
const Binding = "__obPasskeyEvent"

// Permission is the extension permission that proxies WebAuthn requests.
// Only one extension can hold the proxy, so a session with the relay loads
// no other extension that asks for it.
const Permission = "webAuthenticationProxy"

//go:embed ext
var files embed.FS

// Write writes the unpacked extension into dir/openbase-passkeys and
// returns that directory.
func Write(dir string) (string, error) {
	dest := filepath.Join(dir, "openbase-passkeys")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", err
	}
	err := fs.WalkDir(files, "ext", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := files.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dest, filepath.Base(name)), data, 0o600)
	})
	if err != nil {
		return "", err
	}
	return dest, nil
}

// Request is a passkey request the relay holds for the person in control.
// Options, the request's PublicKeyCredentialCreationOptionsJSON or
// PublicKeyCredentialRequestOptionsJSON, is read only on demand and never
// goes into the activity stream.
type Request struct {
	ID int64 `json:"requestId,string"`
	// Kind is create (register a passkey) or get (sign in with one).
	Kind string `json:"kind"`
	// RPID is the relying party the credential is for; Origin is the page
	// that asked, as the browser reports it. CrossOrigin: an iframe asked,
	// from an origin other than its page's.
	RPID        string `json:"rpId"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
	// UserName is the account a create request registers.
	UserName string `json:"userName,omitempty"`
	// PageID and Tab are the tab the request came from, when known.
	PageID    string    `json:"pageId,omitempty"`
	Tab       string    `json:"tab,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Challenge is the request's challenge (base64url).
	Challenge string          `json:"-"`
	Options   json.RawMessage `json:"options,omitempty"`
}

// ParseOptions reads a request's relying party, origin, user and
// challenge from its options JSON. The browser sets the origin itself (the
// remoteDesktopClientOverride extension), so a request without one is not
// a browser's and is refused.
func ParseOptions(kind string, raw []byte) (Request, error) {
	var o struct {
		RP *struct {
			ID string `json:"id"`
		} `json:"rp"`
		RPID string `json:"rpId"`
		User *struct {
			Name string `json:"name"`
		} `json:"user"`
		Challenge  string `json:"challenge"`
		Extensions struct {
			Override *struct {
				Origin                  string `json:"origin"`
				SameOriginWithAncestors bool   `json:"sameOriginWithAncestors"`
			} `json:"remoteDesktopClientOverride"`
		} `json:"extensions"`
	}
	r := Request{Kind: kind, Options: raw}
	if kind != "create" && kind != "get" {
		return r, errors.New("unknown passkey request kind")
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return r, errors.New("unreadable passkey request")
	}
	ov := o.Extensions.Override
	if ov == nil || ov.Origin == "" {
		return r, errors.New("the passkey request carries no origin")
	}
	u, err := url.Parse(ov.Origin)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return r, errors.New("the passkey request's origin is not a web origin")
	}
	r.Origin, r.CrossOrigin, r.Challenge = ov.Origin, !ov.SameOriginWithAncestors, o.Challenge
	if kind == "create" {
		if o.RP != nil {
			r.RPID = o.RP.ID
		}
		if o.User != nil {
			r.UserName = o.User.Name
		}
	} else {
		r.RPID = o.RPID
	}
	if r.RPID == "" {
		// The default RP ID is the origin's host.
		r.RPID = u.Hostname()
	}
	return r, nil
}

// CheckResponse checks that response, a PublicKeyCredential's toJSON(),
// answers the request: a public-key credential whose client data is of the
// request's kind and carries its challenge.
func CheckResponse(r Request, response []byte) error {
	var c struct {
		ID       string `json:"id"`
		RawID    string `json:"rawId"`
		Type     string `json:"type"`
		Response struct {
			ClientDataJSON    string `json:"clientDataJSON"`
			AttestationObject string `json:"attestationObject"`
			AuthenticatorData string `json:"authenticatorData"`
			Signature         string `json:"signature"`
		} `json:"response"`
	}
	if json.Unmarshal(response, &c) != nil || c.Type != "public-key" || c.ID == "" || c.RawID == "" {
		return errors.New("response must be the JSON of a public-key credential (PublicKeyCredential.toJSON())")
	}
	if r.Kind == "create" && c.Response.AttestationObject == "" {
		return errors.New("a create response needs response.attestationObject")
	}
	if r.Kind == "get" && (c.Response.AuthenticatorData == "" || c.Response.Signature == "") {
		return errors.New("a get response needs response.authenticatorData and response.signature")
	}
	cd, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(c.Response.ClientDataJSON, "="))
	if err != nil {
		return errors.New("response.clientDataJSON must be base64url")
	}
	var d struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(cd, &d) != nil {
		return errors.New("response.clientDataJSON is not JSON")
	}
	if d.Type != "webauthn."+r.Kind {
		return errors.New("the response is not for a " + r.Kind + " request")
	}
	if r.Challenge == "" || strings.TrimRight(d.Challenge, "=") != strings.TrimRight(r.Challenge, "=") {
		return errors.New("the response answers another request's challenge")
	}
	return nil
}

// ErrConflict is an extension that asks to proxy WebAuthn requests in a
// session that runs the relay.
var ErrConflict = errors.New("an extension asks for webAuthenticationProxy, which the passkey relay needs")

// Conflicts checks the unpacked extensions in dirs for one that asks for
// the WebAuthn proxy.
func Conflicts(dirs []string) error {
	for _, d := range dirs {
		raw, err := os.ReadFile(filepath.Join(d, "manifest.json"))
		if err != nil {
			continue
		}
		var m struct {
			Permissions         []any `json:"permissions"`
			OptionalPermissions []any `json:"optional_permissions"`
		}
		if json.Unmarshal(raw, &m) != nil {
			// Chromium reads manifests with comments that JSON cannot;
			// such a manifest that names the permission anywhere counts.
			if bytes.Contains(raw, []byte(Permission)) {
				return ErrConflict
			}
			continue
		}
		if slices.Contains(m.Permissions, any(Permission)) || slices.Contains(m.OptionalPermissions, any(Permission)) {
			return ErrConflict
		}
	}
	return nil
}
