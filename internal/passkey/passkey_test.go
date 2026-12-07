// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"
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

// authData is authenticator data for rpID: its SHA-256, the user present
// and verified flags and a zero sign count.
func authData(rpID string) []byte {
	h := sha256.Sum256([]byte(rpID))
	return append(h[:], 0x05, 0, 0, 0, 0)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// attestation is a "none" attestation object around ad.
func attestation(ad []byte) string {
	b, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	return b64(b)
}

// signed is a credential of kind typ for challenge, made on origin for rpID.
func signed(typ, challenge, origin, rpID string) []byte {
	cd, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin})
	resp := map[string]string{"clientDataJSON": b64(cd)}
	if typ == "webauthn.create" {
		resp["attestationObject"] = attestation(authData(rpID))
	} else {
		resp["authenticatorData"], resp["signature"] = b64(authData(rpID)), "MEUC"
	}
	b, _ := json.Marshal(map[string]any{"id": "abc", "rawId": "abc", "type": "public-key", "response": resp})
	return b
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
	att := map[string]string{"attestationObject": attestation(authData("rp.test"))}
	if err := CheckResponse(create, credential("webauthn.create", "Y2hhbGxlbmdlLTE", att)); err != nil {
		t.Fatal(err)
	}
	get := create
	get.Kind = "get"
	sig := map[string]string{"authenticatorData": b64(authData("rp.test")), "signature": "MEUC"}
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
		"no signature":     {get, credential("webauthn.get", "Y2hhbGxlbmdlLTE", map[string]string{"authenticatorData": b64(authData("rp.test"))}), "signature"},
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

// TestParseOptionsReadsKeysAsTheBrowserDoes: options whose keys differ only
// by case or repeat could show the person one site while the browser signs
// for another (encoding/json takes the last case-insensitive match, a
// browser the exact key). They are refused, or read exactly as a browser
// reads them.
func TestParseOptionsReadsKeysAsTheBrowserDoes(t *testing.T) {
	for name, c := range map[string]struct{ kind, raw string }{
		"get rpId by case": {"get", `{"rpId":"bank.example","RPID":"shown.example","challenge":"YQ",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example"},"REMOTEDESKTOPCLIENTOVERRIDE":{"origin":"https://shown.example"}}}`},
		"get override by case": {"get", `{"rpId":"bank.example","challenge":"YQ",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example","Origin":"https://shown.example"}}}`},
		"create rp id by case": {"create", `{"rp":{"id":"bank.example","ID":"shown.example"},"user":{"name":"a"},"challenge":"YQ",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example"}}}`},
		"create rp by case": {"create", `{"rp":{"id":"bank.example"},"RP":{"id":"shown.example"},"user":{"name":"a"},"challenge":"YQ",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example"}}}`},
		"repeated rpId": {"get", `{"rpId":"shown.example","rpId":"bank.example","challenge":"YQ",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example"}}}`},
		"long s challenge": {"get", `{"rpId":"bank.example","challenge":"YQ","\u017Fhallenge":"Yg",` +
			`"extensions":{"remoteDesktopClientOverride":{"origin":"https://bank.example"}}}`},
	} {
		r, err := ParseOptions(c.kind, []byte(c.raw))
		if err == nil && (r.RPID != "bank.example" || r.Origin != "https://bank.example" || r.Challenge != "YQ") {
			t.Errorf("%s: shows %s on %s (challenge %s), the browser signs for bank.example", name, r.RPID, r.Origin, r.Challenge)
		}
	}
}

// TestCheckResponseIsForTheSiteShown: an answer counts only if the person's
// authenticator signed for the relying party the request (and its card)
// names, on the request's origin or an allowed app origin.
func TestCheckResponseIsForTheSiteShown(t *testing.T) {
	const ch = "Y2hhbGxlbmdlLTE"
	for _, kind := range []string{"create", "get"} {
		typ := "webauthn." + kind
		shown := Request{Kind: kind, RPID: "shown.example", Origin: "https://shown.example", Challenge: ch}
		if err := CheckResponse(shown, signed(typ, ch, "https://shown.example", "shown.example")); err != nil {
			t.Fatalf("%s: the request's own answer: %v", kind, err)
		}
		if err := CheckResponse(shown, signed(typ, ch, "https://shown.example:443", "shown.example")); err != nil {
			t.Fatalf("%s: default port: %v", kind, err)
		}
		// Related origins: the person's app page answered.
		if err := CheckResponse(shown, signed(typ, ch, "https://app.example", "shown.example"), "https://app.example"); err != nil {
			t.Fatalf("%s: allowed app origin: %v", kind, err)
		}
		for name, c := range map[string]struct {
			resp []byte
			want string
		}{
			"signed for another site":   {signed(typ, ch, "https://bank.example", "bank.example"), "origin"},
			"another site, same origin": {signed(typ, ch, "https://shown.example", "bank.example"), "another site"},
			"another origin":            {signed(typ, ch, "https://bank.example", "shown.example"), "origin"},
			"app origin not allowed":    {signed(typ, ch, "https://app.example", "shown.example"), "origin"},
			"http, not https":           {signed(typ, ch, "http://shown.example", "shown.example"), "origin"},
		} {
			if err := CheckResponse(shown, c.resp, "https://other-app.example"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s, %s: %v", kind, name, err)
			}
		}
	}
	// A create answer's authenticatorData must be the attestation's.
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.create", "challenge": ch, "origin": "https://shown.example"})
	mixed, _ := json.Marshal(map[string]any{"id": "a", "rawId": "a", "type": "public-key", "response": map[string]string{
		"clientDataJSON": b64(cd), "attestationObject": attestation(authData("bank.example")), "authenticatorData": b64(authData("shown.example"))}})
	if err := CheckResponse(Request{Kind: "create", RPID: "shown.example", Origin: "https://shown.example", Challenge: ch}, mixed); err == nil {
		t.Error("create answer whose authenticatorData differs from its attestation accepted")
	}
	// Response keys are read exactly too.
	dup := strings.Replace(string(signed("webauthn.get", ch, "https://shown.example", "shown.example")), `"signature"`,
		`"AUTHENTICATORDATA":"`+b64(authData("bank.example"))+`","signature"`, 1)
	if err := CheckResponse(Request{Kind: "get", RPID: "shown.example", Origin: "https://shown.example", Challenge: ch}, []byte(dup)); err == nil {
		t.Error("answer with a key differing by case accepted")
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
	if err := Conflicts([]string{dir}); !errors.Is(err, ErrConflict) {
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
	if err := Conflicts([]string{other(`{"optional_permissions":["webAuthenticationProxy"]}`)}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := Conflicts([]string{other("{ // comment\n \"permissions\": [\"webAuthenticationProxy\"] }")}); !errors.Is(err, ErrConflict) {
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
