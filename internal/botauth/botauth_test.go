// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/secret"
)

// rfc9421Key is the Ed25519 test key of RFC 9421 appendix B.1.4, which the
// Web Bot Auth drafts' examples sign with.
func rfc9421Key(t testing.TB) ed25519.PrivateKey {
	t.Helper()
	seed, err := base64.RawURLEncoding.DecodeString("n4Ni-HpISpVObnQMW0wOhCKROaIKqKtW_2ZYb2p9KcU")
	if err != nil {
		t.Fatal(err)
	}
	k := ed25519.NewKeyFromSeed(seed)
	if x := base64.RawURLEncoding.EncodeToString(k.Public().(ed25519.PublicKey)); x != "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs" {
		t.Fatalf("public key %s", x)
	}
	return k
}

const vectorKeyID = "poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U"

func TestThumbprint(t *testing.T) {
	// RFC 8037 appendix A.3.
	x, _ := base64.RawURLEncoding.DecodeString("11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo")
	if got := Thumbprint(x); got != "kPrK_qmxVWaYVA9wwBF6Iuo3vVzz7TxHCTwXBygrS4k" {
		t.Fatalf("RFC 8037 thumbprint = %s", got)
	}
	if got := Thumbprint(rfc9421Key(t).Public().(ed25519.PublicKey)); got != vectorKeyID {
		t.Fatalf("RFC 9421 key thumbprint = %s", got)
	}
}

// Draft-ietf-webbotauth-httpsig-protocol-01 appendix E.2.1: dictionary
// Signature-Agent. Ed25519 is deterministic, so the signature must match.
func TestSignRequestDictionaryVector(t *testing.T) {
	h, err := SignRequest(rfc9421Key(t), "example.com", RequestParams{Label: "sig2", Agent: "https://signature-agent.test", KeyID: vectorKeyID, Format: FormatIETF,
		Created: 1735689600, Expires: 4889289600, Nonce: "n9p433xm+NJ3ph3upfBIGmsuwHw387YV7Q/F+6BSpGCVjYCqQw6rznNA8PVVLySrAWsv0hQtFioQb6E1YsauiA=="})
	if err != nil {
		t.Fatal(err)
	}
	want := Headers{
		SignatureAgent: `sig2="https://signature-agent.test"`,
		SignatureInput: `sig2=("@authority" "signature-agent";key="sig2");created=1735689600;keyid="poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U";alg="ed25519";expires=4889289600;nonce="n9p433xm+NJ3ph3upfBIGmsuwHw387YV7Q/F+6BSpGCVjYCqQw6rznNA8PVVLySrAWsv0hQtFioQb6E1YsauiA==";tag="web-bot-auth"`,
		Signature:      "sig2=:CGokAoY/FrPpyuzTe1Fb2kLTAH9Idw6qSFd1+D77r1firsMRCxeuLu5e6O+ek3zQgDMAzjiXtLVfqE00xnABCQ==:",
	}
	if h != want {
		t.Fatalf("got %+v\nwant %+v", h, want)
	}
}

// Appendix E.2.2: the bare String Signature-Agent Cloudflare verifies.
func TestSignRequestLegacyVector(t *testing.T) {
	h, err := SignRequest(rfc9421Key(t), "example.com", RequestParams{Label: "sig2", Agent: "https://signature-agent.test", KeyID: vectorKeyID, Format: FormatCloudflare,
		Created: 1735689600, Expires: 1735693200, Nonce: "e8N7S2MFd/qrd6T2R3tdfAuuANngKI7LFtKYI/vowzk4lAZYadIX6wW25MwG7DCT9RUKAJ0qVkU0mEeLElW1qg=="})
	if err != nil {
		t.Fatal(err)
	}
	want := Headers{
		SignatureAgent: `"https://signature-agent.test"`,
		SignatureInput: `sig2=("@authority" "signature-agent");created=1735689600;keyid="poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U";alg="ed25519";expires=1735693200;nonce="e8N7S2MFd/qrd6T2R3tdfAuuANngKI7LFtKYI/vowzk4lAZYadIX6wW25MwG7DCT9RUKAJ0qVkU0mEeLElW1qg==";tag="web-bot-auth"`,
		Signature:      "sig2=:jdq0SqOwHdyHr9+r5jw3iYZH6aNGKijYp/EstF4RQTQdi5N5YYKrD+mCT1HA1nZDsi6nJKuHxUi/5Syp3rLWBA==:",
	}
	if h != want {
		t.Fatalf("got %+v\nwant %+v", h, want)
	}
}

// Appendix E.2.3: the signed directory response.
func TestDirectoryVector(t *testing.T) {
	body, h, err := directory([]DirectoryKey{{Key: secret.New(rfc9421Key(t))}}, "signature-agent.test", 1735689600, 4889289600, func(int) string { return "binding" })
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`; string(body) != want {
		t.Fatalf("body %s", body)
	}
	want := DirectoryHeaders{
		ContentDigest:  "sha-256=:CADMT2aBdV/rqQr/NIru64ERQkCobVvllA4V0fLFDu0=:",
		SignatureInput: `binding=("@authority";req "content-digest");created=1735689600;expires=4889289600;keyid="poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U";tag="http-message-signatures-directory"`,
		Signature:      "binding=:l6P8R67tm3kujAxbHWio7ll01qrEZ0dKD/WWlGhNYEmTnFZM8Wt0VQ9zqGfvo7T/UMkBxsigzChM1Gpz7gOVBg==:",
	}
	if h != want {
		t.Fatalf("got %+v\nwant %+v", h, want)
	}
}

func TestDirectoryManyKeys(t *testing.T) {
	a, b := rfc9421Key(t), ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	body, h, err := Directory([]DirectoryKey{{Key: secret.New(a), Nbf: 10}, {Key: secret.New(b), Nbf: 20, Exp: 30}}, "bots.example", 100, 200)
	if err != nil {
		t.Fatal(err)
	}
	var set struct{ Keys []JWK }
	if err := json.Unmarshal(body, &set); err != nil || len(set.Keys) != 2 || set.Keys[1].Exp != 30 || set.Keys[0].Exp != 0 || set.Keys[1].Kid != Thumbprint(b.Public().(ed25519.PublicKey)) {
		t.Fatalf("directory %s", body)
	}
	if !strings.HasPrefix(h.Signature, "binding0=:") || !strings.Contains(h.Signature, ", binding1=:") || strings.Count(h.SignatureInput, "binding") != 2 {
		t.Fatalf("headers %+v", h)
	}
	// Each signature verifies with its own key over its own base.
	for i, k := range []ed25519.PrivateKey{a, b} {
		in := strings.Split(h.SignatureInput, ", ")[i]
		_, list, _ := strings.Cut(in, "=")
		base := "\"@authority\";req: bots.example\n\"content-digest\": " + h.ContentDigest + "\n\"@signature-params\": " + list
		_, sig, _ := strings.Cut(strings.Split(h.Signature, ", ")[i], "=")
		raw, _ := base64.StdEncoding.DecodeString(strings.Trim(sig, ":"))
		if !ed25519.Verify(k.Public().(ed25519.PublicKey), []byte(base), raw) {
			t.Fatalf("signature %d does not verify", i)
		}
	}
	if _, _, err := Directory(nil, "x", 2, 2); err == nil {
		t.Fatal("expires equal to created accepted")
	}
	if body, _, err := Directory(nil, "x", 1, 2); err != nil || string(body) != `{"keys":[]}` {
		t.Fatalf("empty directory %s %v", body, err)
	}
}

func TestSignerFreshNonceAndWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := Signer{Key: secret.New(rfc9421Key(t)), KeyID: vectorKeyID, Agent: "https://bots.example/.well-known/http-message-signatures-directory", Format: FormatCloudflare, Now: func() time.Time { return now }}
	u, _ := url.Parse("https://Shop.Example:443/a?b=1")
	h1, err := s.Sign(u)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := s.Sign(u)
	if h1.Signature == h2.Signature || h1.SignatureInput == h2.SignatureInput {
		t.Fatal("two signatures share a nonce")
	}
	m := regexp.MustCompile(`^sig1=\("@authority" "signature-agent"\);created=1800000000;keyid="` + vectorKeyID + `";alg="ed25519";expires=1800000060;nonce="([A-Za-z0-9+/=]+)";tag="web-bot-auth"$`).FindStringSubmatch(h1.SignatureInput)
	if m == nil {
		t.Fatalf("input %s", h1.SignatureInput)
	}
	if n, err := base64.StdEncoding.DecodeString(m[1]); err != nil || len(n) != NonceBytes {
		t.Fatalf("nonce %q", m[1])
	}
	// The base uses the normalised authority.
	base := "\"@authority\": shop.example\n\"signature-agent\": \"" + s.Agent + "\"\n\"@signature-params\": " + strings.TrimPrefix(h1.SignatureInput, "sig1=")
	raw, _ := base64.StdEncoding.DecodeString(strings.Trim(strings.TrimPrefix(h1.Signature, "sig1="), ":"))
	if !ed25519.Verify(s.Key.Reveal().Public().(ed25519.PublicKey), []byte(base), raw) {
		t.Fatal("signature does not verify over the expected base")
	}
}

func TestAuthority(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.COM/x":     "example.com",
		"https://example.com:443/":  "example.com",
		"http://example.com:80/":    "example.com",
		"http://example.com:443/":   "example.com:443",
		"https://example.com:8443/": "example.com:8443",
		"http://[::1]:8080/":        "[::1]:8080",
		"https://[2001:DB8::1]/":    "[2001:db8::1]",
		"http://10.0.0.1/":          "10.0.0.1",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Authority(u); err != nil || got != want {
			t.Errorf("Authority(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Authority(&url.URL{Scheme: "https", Host: "bücher.example"}); err == nil {
		t.Error("non-ASCII authority accepted")
	}
}

func TestSignRequestRejects(t *testing.T) {
	k := rfc9421Key(t)
	ok := RequestParams{Label: "sig1", Agent: "https://a.example", KeyID: vectorKeyID, Format: FormatCloudflare, Created: 1, Expires: 2}
	for name, p := range map[string]RequestParams{
		"no label":        {Agent: ok.Agent, KeyID: ok.KeyID, Format: ok.Format, Created: 1, Expires: 2},
		"no key id":       {Label: "sig1", Agent: ok.Agent, Format: ok.Format, Created: 1, Expires: 2},
		"expired window":  {Label: "sig1", Agent: ok.Agent, KeyID: ok.KeyID, Format: ok.Format, Created: 2, Expires: 2},
		"control in URL":  {Label: "sig1", Agent: "https://a.example/\n", KeyID: ok.KeyID, Format: ok.Format, Created: 1, Expires: 2},
		"unknown format":  {Label: "sig1", Agent: ok.Agent, KeyID: ok.KeyID, Format: "x", Created: 1, Expires: 2},
		"non-ASCII agent": {Label: "sig1", Agent: "https://ä.example", KeyID: ok.KeyID, Format: ok.Format, Created: 1, Expires: 2},
	} {
		if _, err := SignRequest(k, "a.example", p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := SignRequest(k, "a.example\r\nx: y", ok); err == nil {
		t.Error("CRLF in authority accepted")
	}
	// Quotes and backslashes are escaped, never closing the string.
	h, err := SignRequest(k, "a.example", RequestParams{Label: "sig1", Agent: `https://a.example/"x\`, KeyID: vectorKeyID, Format: FormatCloudflare, Created: 1, Expires: 2})
	if err != nil || h.SignatureAgent != `"https://a.example/\"x\\"` {
		t.Fatalf("escaped agent %q %v", h.SignatureAgent, err)
	}
}

func TestCheckAgentURL(t *testing.T) {
	for _, good := range []string{"https://bots.example.com", "https://bots.example.com/.well-known/http-message-signatures-directory", "https://bots.example.com:8443/keys.json"} {
		if _, err := CheckAgentURL(good); err != nil {
			t.Errorf("%s refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", "http://bots.example.com", "https://", "https://user:pw@bots.example.com", "https://bots.example.com/?q", "https://bots.example.com/?",
		"https://bots.example.com/#f", "https://bots.example.com/\x7f", "https://bücher.example/", "data:application/json,{}", "/relative", "https:opaque", "https://bots.example.com/" + strings.Repeat("a", 2048)} {
		if _, err := CheckAgentURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestKeyFromSeed(t *testing.T) {
	seed, _ := base64.RawURLEncoding.DecodeString("n4Ni-HpISpVObnQMW0wOhCKROaIKqKtW_2ZYb2p9KcU")
	if _, err := KeyFromSeed(seed, vectorKeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := KeyFromSeed(seed, "other"); err == nil {
		t.Fatal("mismatched key ID accepted")
	}
	if _, err := KeyFromSeed(seed[:31], ""); err == nil {
		t.Fatal("short seed accepted")
	}
	k, id, err := GenerateKey()
	if err != nil || Thumbprint(k.Public().(ed25519.PublicKey)) != id {
		t.Fatal("generated key's ID is not its thumbprint")
	}
	if f, err := ParseFormat(""); err != nil || f != FormatCloudflare {
		t.Fatal("default format")
	}
	if _, err := ParseFormat("rfc"); err == nil {
		t.Fatal("unknown format accepted")
	}
}
