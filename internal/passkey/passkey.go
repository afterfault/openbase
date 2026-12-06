// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package passkey holds the passkey relay extension (docs/passkeys.md): the
// agent loads it into Chromium for a session with browserSettings.passkeys,
// and the control plane's browser connection answers its requests with the
// person's authenticator.
package passkey

import (
	"bytes"
	"crypto/sha256"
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

	"github.com/fxamacker/cbor/v2"

	"github.com/afterfault/openbase/internal/exactjson"
	"github.com/afterfault/openbase/internal/safefile"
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
		return safefile.WriteAtomic(filepath.Join(dest, filepath.Base(name)), data, 0o600)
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
// a browser's and is refused. Keys are read exactly, as the browsers that
// run the ceremony read them (package exactjson): options with a repeated
// key, or a key that differs from a field this reads only by case, are
// refused, so the card never shows another site than the one signed for.
func ParseOptions(kind string, raw []byte) (Request, error) {
	r := Request{Kind: kind, Options: raw}
	if kind != "create" && kind != "get" {
		return r, errors.New("unknown passkey request kind")
	}
	o, err := exactjson.Object(raw)
	if err != nil {
		return r, errors.New("unreadable passkey request")
	}
	ext, err := o.Object("extensions")
	if err != nil {
		return r, err
	}
	ov, err := ext.Object("remoteDesktopClientOverride")
	if err != nil {
		return r, err
	}
	origin, err := ov.String("origin")
	if err != nil {
		return r, err
	}
	if origin == "" {
		return r, errors.New("the passkey request carries no origin")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return r, errors.New("the passkey request's origin is not a web origin")
	}
	same, err := ov.Bool("sameOriginWithAncestors")
	if err != nil {
		return r, err
	}
	if r.Challenge, err = o.String("challenge"); err != nil {
		return r, err
	}
	r.Origin, r.CrossOrigin = origin, !same
	if kind == "create" {
		rp, err := o.Object("rp")
		if err != nil {
			return r, err
		}
		if r.RPID, err = rp.String("id"); err != nil {
			return r, err
		}
		user, err := o.Object("user")
		if err != nil {
			return r, err
		}
		if r.UserName, err = user.String("name"); err != nil {
			return r, err
		}
	} else if r.RPID, err = o.String("rpId"); err != nil {
		return r, err
	}
	if r.RPID == "" {
		// The default RP ID is the origin's host.
		r.RPID = u.Hostname()
	}
	return r, nil
}

// CheckResponse checks that response, a PublicKeyCredential's toJSON(),
// answers the request: a public-key credential whose client data is of the
// request's kind, carries its challenge and comes from the request's origin
// or one of appOrigins (the app pages a person answers from with related
// origins, docs/passkeys.md), and whose authenticator data is for the
// request's relying party (its rpIdHash is SHA-256 of the RP ID).
func CheckResponse(r Request, response []byte, appOrigins ...string) error {
	notCredential := errors.New("response must be the JSON of a public-key credential (PublicKeyCredential.toJSON())")
	c, err := exactjson.Object(response)
	if err != nil {
		return notCredential
	}
	id, err1 := c.String("id")
	rawID, err2 := c.String("rawId")
	typ, err3 := c.String("type")
	res, err4 := c.Object("response")
	if err := errors.Join(err1, err2, err3, err4); err != nil || typ != "public-key" || id == "" || rawID == "" || res == nil {
		return notCredential
	}
	field := func(name string) ([]byte, error) {
		s, err := res.String(name)
		if err != nil {
			return nil, err
		}
		if s == "" {
			return nil, nil
		}
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			return nil, errors.New("response." + name + " must be base64url")
		}
		return b, nil
	}
	cd, err := field("clientDataJSON")
	if err != nil {
		return err
	}
	authData, err := field("authenticatorData")
	if err != nil {
		return err
	}
	switch r.Kind {
	case "create":
		att, err := field("attestationObject")
		if err != nil {
			return err
		}
		if len(att) == 0 {
			return errors.New("a create response needs response.attestationObject")
		}
		fromAtt, err := attestedAuthData(att)
		if err != nil {
			return err
		}
		if authData != nil && !bytes.Equal(authData, fromAtt) {
			return errors.New("response.authenticatorData differs from the attestation object's")
		}
		authData = fromAtt
	case "get":
		sig, err := field("signature")
		if err != nil {
			return err
		}
		if len(authData) == 0 || len(sig) == 0 {
			return errors.New("a get response needs response.authenticatorData and response.signature")
		}
	default:
		return errors.New("unknown passkey request kind")
	}
	d, err := exactjson.Object(cd)
	if err != nil {
		return errors.New("response.clientDataJSON is not JSON")
	}
	dType, err1 := d.String("type")
	challenge, err2 := d.String("challenge")
	origin, err3 := d.String("origin")
	if err := errors.Join(err1, err2, err3); err != nil {
		return errors.New("response.clientDataJSON: " + err.Error())
	}
	if dType != "webauthn."+r.Kind {
		return errors.New("the response is not for a " + r.Kind + " request")
	}
	if r.Challenge == "" || strings.TrimRight(challenge, "=") != strings.TrimRight(r.Challenge, "=") {
		return errors.New("the response answers another request's challenge")
	}
	if !sameOrigin(origin, r.Origin) && !slices.ContainsFunc(appOrigins, func(o string) bool { return sameOrigin(origin, o) }) {
		return errors.New("the response was made for another origin than the request's")
	}
	want := sha256.Sum256([]byte(r.RPID))
	if r.RPID == "" || len(authData) < 37 || !bytes.Equal(authData[:32], want[:]) {
		return errors.New("the response's authenticator data is for another site than the request's (" + r.RPID + ")")
	}
	return nil
}

// attestedAuthData returns the authenticator data inside a create
// response's attestation object (CBOR: {fmt, attStmt, authData}), read with
// exact, unrepeated keys.
func attestedAuthData(att []byte) ([]byte, error) {
	var o struct {
		AuthData []byte `cbor:"authData"`
	}
	if err := attestationCBOR.Unmarshal(att, &o); err != nil || len(o.AuthData) == 0 {
		return nil, errors.New("response.attestationObject is not an attestation object with authData")
	}
	return o.AuthData, nil
}

var attestationCBOR = func() cbor.DecMode {
	m, err := cbor.DecOptions{
		DupMapKey:         cbor.DupMapKeyEnforcedAPF,
		FieldNameMatching: cbor.FieldNameMatchingCaseSensitive,
		MaxNestedLevels:   16,
		MaxArrayElements:  1024,
		MaxMapPairs:       1024,
	}.DecMode()
	if err != nil {
		panic(err)
	}
	return m
}()

// sameOrigin reports whether a and b are the same web origin: scheme, host
// (case-insensitively) and port, a default port matching none.
func sameOrigin(a, b string) bool {
	norm := func(s string) string {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return ""
		}
		host, port := strings.ToLower(u.Hostname()), u.Port()
		if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
			port = ""
		}
		return u.Scheme + "://" + host + ":" + port
	}
	na := norm(a)
	return na != "" && na == norm(b)
}

// ErrConflict is an extension that asks to proxy WebAuthn requests in a
// session that runs the relay.
var ErrConflict = errors.New("an extension asks for webAuthenticationProxy, which the passkey relay needs")

// Conflicts checks the unpacked extensions in dirs for one that asks for
// the WebAuthn proxy.
func Conflicts(dirs []string) error {
	for _, d := range dirs {
		raw, err := os.ReadFile(filepath.Join(d, "manifest.json")) // #nosec G304 -- the operator's extension directories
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
