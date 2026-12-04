// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const createJSON = `{"rp":{"id":"rp.test","name":"RP"},"user":{"id":"dQ","name":"alice","displayName":"Alice"},"challenge":"Y2hhbGxlbmdlLTE","pubKeyCredParams":[{"type":"public-key","alg":-7}],"extensions":{"remoteDesktopClientOverride":{"origin":"https://rp.test","sameOriginWithAncestors":true}}}`

func TestParseOptions(t *testing.T) {
	r, err := ParseOptions("create", []byte(createJSON))
	if err != nil {
		t.Fatal(err)
	}
	if r.RPID != "rp.test" || r.Origin != "https://rp.test" || r.CrossOrigin || r.UserName != "alice" || r.Challenge != "Y2hhbGxlbmdlLTE" {
		t.Fatalf("%+v", r)
	}
	// A get without rpId is for the origin's host; a frame of another
	// origin is cross-origin.
	r, err = ParseOptions("get", []byte(`{"challenge":"YQ","extensions":{"remoteDesktopClientOverride":{"origin":"https://login.rp.test:8443","sameOriginWithAncestors":false}}}`))
	if err != nil || r.RPID != "login.rp.test" || !r.CrossOrigin {
		t.Fatalf("%+v %v", r, err)
	}
	for name, raw := range map[string]string{
		"no origin":     `{"challenge":"YQ","rpId":"rp.test"}`,
		"empty origin":  `{"challenge":"YQ","extensions":{"remoteDesktopClientOverride":{"origin":""}}}`,
		"not web":       `{"challenge":"YQ","extensions":{"remoteDesktopClientOverride":{"origin":"chrome-extension://abc"}}}`,
		"not JSON":      `{`,
		"opaque origin": `{"challenge":"YQ","extensions":{"remoteDesktopClientOverride":{"origin":"null"}}}`,
	} {
		if _, err := ParseOptions("get", []byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseOptions("delete", []byte(createJSON)); err == nil {
		t.Error("unknown kind accepted")
	}
}

func credential(typ, challenge string, extra map[string]string) []byte {
	cd, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": "https://rp.test"})
	resp := map[string]string{"clientDataJSON": base64.RawURLEncoding.EncodeToString(cd)}
	for k, v := range extra {
		resp[k] = v
	}
	b, _ := json.Marshal(map[string]any{"id": "abc", "rawId": "abc", "type": "public-key", "response": resp})
	return b
}

func TestCheckResponse(t *testing.T) {
	create, _ := ParseOptions("create", []byte(createJSON))
	att := map[string]string{"attestationObject": "o2Nm"}
	if err := CheckResponse(create, credential("webauthn.create", "Y2hhbGxlbmdlLTE", att)); err != nil {
		t.Fatal(err)
	}
	get := create
	get.Kind = "get"
	sig := map[string]string{"authenticatorData": "SZYN", "signature": "MEUC"}
	if err := CheckResponse(get, credential("webauthn.get", "Y2hhbGxlbmdlLTE", sig)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		r    Request
		resp []byte
		want string
	}{
		"other challenge":  {create, credential("webauthn.create", "b3RoZXI", att), "challenge"},
		"other kind":       {create, credential("webauthn.get", "Y2hhbGxlbmdlLTE", att), "not for a create"},
		"no attestation":   {create, credential("webauthn.create", "Y2hhbGxlbmdlLTE", nil), "attestationObject"},
		"no signature":     {get, credential("webauthn.get", "Y2hhbGxlbmdlLTE", map[string]string{"authenticatorData": "SZYN"}), "signature"},
		"not a credential": {create, []byte(`{"id":"a"}`), "public-key"},
		"bad client data":  {create, []byte(`{"id":"a","rawId":"a","type":"public-key","response":{"clientDataJSON":"***","attestationObject":"o2Nm"}}`), "base64url"},
	} {
		if err := CheckResponse(c.r, c.resp); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A request with no challenge matches nothing.
	none := create
	none.Challenge = ""
	if err := CheckResponse(none, credential("webauthn.create", "", att)); err == nil {
		t.Error("empty challenge accepted")
	}
}

func TestWriteAndConflicts(t *testing.T) {
	dir, err := Write(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Permissions []string
		Background  struct {
			ServiceWorker string `json:"service_worker"`
		}
		Key string
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, m.Background.ServiceWorker)); err != nil || len(m.Permissions) != 1 || m.Permissions[0] != Permission || m.Key == "" {
		t.Fatalf("%+v %v", m, err)
	}
	// The relay itself conflicts: so does any other extension that asks
	// for the proxy, even optionally or in a manifest JSON cannot read.
	if err := Conflicts([]string{dir}); err != ErrConflict {
		t.Fatal(err)
	}
	other := func(manifest string) string {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "manifest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if err := Conflicts([]string{other(`{"permissions":["storage",{"x":1}]}`), t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := Conflicts([]string{other(`{"optional_permissions":["webAuthenticationProxy"]}`)}); err != ErrConflict {
		t.Fatal(err)
	}
	if err := Conflicts([]string{other("{ // comment\n \"permissions\": [\"webAuthenticationProxy\"] }")}); err != ErrConflict {
		t.Fatal(err)
	}
}

// idFromKey is Chromium's extension ID for a manifest key: the first 16
// bytes of the SHA-256 of the public key, each nibble a letter a-p.
func idFromKey(t *testing.T, key string) string {
	der, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	var b strings.Builder
	for _, c := range sum[:16] {
		b.WriteByte('a' + c>>4)
		b.WriteByte('a' + c&15)
	}
	return b.String()
}

func TestExtensionIDMatchesKey(t *testing.T) {
	raw, err := files.ReadFile("ext/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Key string }
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if got := idFromKey(t, m.Key); got != ExtensionID {
		t.Fatalf("manifest key gives %s, ExtensionID is %s", got, ExtensionID)
	}
}
