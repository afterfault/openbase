// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/resmap"
)

const testAgent = "https://agent.test/.well-known/http-message-signatures-directory"

func testKey(t *testing.T, b byte) *botauth.Signer {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	priv := ed25519.NewKeyFromSeed(seed)
	id := botauth.Thumbprint(priv.Public().(ed25519.PublicKey))
	return &botauth.Signer{Key: secret.New(priv), KeyID: id, Agent: testAgent, Format: botauth.FormatCloudflare}
}

func testSigner(t *testing.T, all bool, hosts ...string) *botSigner {
	t.Helper()
	scope, err := botauth.NewScope(all, hosts)
	if err != nil {
		t.Fatal(err)
	}
	s := &botSigner{scope: scope, agent: testAgent, format: botauth.FormatCloudflare, log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now}
	s.key.Store(&signingKey{signer: testKey(t, 1), fetched: time.Now()})
	return s
}

// header returns a header from a continueRequest header list.
func header(list []any, name string) (string, bool) {
	for _, h := range list {
		m, _ := h.(map[string]any)
		if strings.EqualFold(m["name"].(string), name) {
			return m["value"].(string), true
		}
	}
	return "", false
}

// verifyCloudflare checks a cloudflare-format request signature from first
// principles: the RFC 9421 signature base over @authority and
// signature-agent, verified with the public key.
func verifyCloudflare(t *testing.T, list []any, authority string, pub ed25519.PublicKey) {
	t.Helper()
	agent, _ := header(list, "Signature-Agent")
	input, _ := header(list, "Signature-Input")
	sig, _ := header(list, "Signature")
	if agent != `"`+testAgent+`"` {
		t.Fatalf("Signature-Agent %q", agent)
	}
	params, ok := strings.CutPrefix(input, "sig1=")
	if !ok || !strings.HasPrefix(params, `("@authority" "signature-agent");created=`) || !strings.Contains(params, `;tag="web-bot-auth"`) || !strings.Contains(params, ";nonce=") {
		t.Fatalf("Signature-Input %q", input)
	}
	raw, ok := strings.CutPrefix(sig, "sig1=:")
	if !ok || !strings.HasSuffix(raw, ":") {
		t.Fatalf("Signature %q", sig)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(raw, ":"))
	if err != nil {
		t.Fatal(err)
	}
	base := "\"@authority\": " + authority + "\n\"signature-agent\": " + agent + "\n\"@signature-params\": " + params
	if !ed25519.Verify(pub, []byte(base), b) {
		t.Fatalf("signature does not verify over %q", base)
	}
}

func continued(t *testing.T, f *fakeCDP, id string) cdpCall {
	t.Helper()
	if got := fetchAnswer(t, f, id); got != "Fetch.continueRequest" {
		t.Fatalf("%s answered with %q", id, got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Session == "S1" && c.Params["requestId"] == id {
			return c
		}
	}
	t.Fatal("unreachable")
	return cdpCall{}
}

// Signing runs last: refused requests and map answers are never signed,
// requests out of scope or already signed continue untouched, and a signed
// request keeps every header it had.
func TestBotAuthInterceptor(t *testing.T) {
	f := newFakeCDP(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sign := testSigner(t, false, "a.test", "mapped.test", "evil.test")
	if err := applyInterception(withNavHooks(ctx, navHooks{report: (&sink{}).add}), f.url, policy(contract.NavigationRules{BlockedDomains: []string{"evil.test"}}),
		mapPin(t, resmap.ModePassthrough, "https://mapped.test/"), sign, nil); err != nil {
		t.Fatal(err)
	}
	attachPage(t, f)
	req := func(id, url string, headers map[string]any) {
		f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": id, "request": map[string]any{"url": url, "method": "GET", "headers": headers}})
	}
	req("r1", "https://a.test:443/page?q=1", map[string]any{"Accept": "text/html", "Cookie": "c=1"})
	c := continued(t, f, "r1")
	list, _ := c.Params["headers"].([]any)
	if v, _ := header(list, "Cookie"); v != "c=1" {
		t.Errorf("signed request lost its Cookie: %+v", list)
	}
	if v, _ := header(list, "Accept"); v != "text/html" {
		t.Errorf("signed request lost its Accept: %+v", list)
	}
	verifyCloudflare(t, list, "a.test", sign.key.Load().signer.Key.Reveal().Public().(ed25519.PublicKey))

	req("r2", "https://b.test/", map[string]any{"Accept": "*/*"})
	if c := continued(t, f, "r2"); c.Params["headers"] != nil {
		t.Errorf("a host out of scope was signed: %+v", c.Params)
	}
	req("r3", "https://evil.test/", nil)
	if got := fetchAnswer(t, f, "r3"); got != "Fetch.failRequest BlockedByClient" {
		t.Errorf("refused request answered with %q", got)
	}
	req("r4", "https://mapped.test/", nil)
	if got := fetchAnswer(t, f, "r4"); got != "Fetch.fulfillRequest" {
		t.Errorf("mapped request answered with %q", got)
	}
	req("r5", "https://a.test/", map[string]any{"signature-agent": "\"https://page.test\""})
	if c := continued(t, f, "r5"); c.Params["headers"] != nil {
		t.Errorf("a request carrying its own signature header was re-signed: %+v", c.Params)
	}
	req("r6", "https://sub.a.test/", nil)
	if c := continued(t, f, "r6"); c.Params["headers"] != nil {
		t.Errorf("a subdomain of an exact host was signed: %+v", c.Params)
	}
	if n := sign.signed.Load(); n != 1 {
		t.Errorf("signed %d requests, want 1", n)
	}
}

// Without a policy or a map, the interceptor pauses only the hosts in scope.
func TestBotAuthPausesOnlyScope(t *testing.T) {
	for name, tc := range map[string]struct {
		sign *botSigner
		want []string
	}{
		"hosts": {testSigner(t, false, "a.test"), []string{"https://a.test/*", "https://a.test:*"}},
		"all":   {testSigner(t, true), []string{"https://*"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCDP(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := applyInterception(ctx, f.url, nil, nil, tc.sign, nil); err != nil {
				t.Fatal(err)
			}
			c := f.wait("", "Fetch.enable")
			pats, _ := c.Params["patterns"].([]any)
			var got []string
			for _, p := range pats {
				m := p.(map[string]any)
				if m["requestStage"] != "Request" {
					t.Errorf("pattern %+v", m)
				}
				got = append(got, m["urlPattern"].(string))
			}
			for _, w := range tc.want {
				found := false
				for _, g := range got {
					// Patterns may be broader than the list; each listed URL
					// prefix must be paused.
					if globMatchCDP(g, strings.TrimSuffix(strings.TrimSuffix(w, "*"), ":")+"/x") {
						found = true
					}
				}
				if !found {
					t.Errorf("no pattern pauses %s: %v", w, got)
				}
			}
			for _, g := range got {
				if g == "*" {
					t.Errorf("signing alone paused every request: %v", got)
				}
				if globMatchCDP(g, "http://a.test/x") {
					t.Errorf("plain http is paused for signing: %v", got)
				}
			}
		})
	}
}

// globMatchCDP is CDP's urlPattern matching: * any run, ? one character.
func globMatchCDP(p, s string) bool {
	if p == "" {
		return s == ""
	}
	switch p[0] {
	case '*':
		for i := 0; i <= len(s); i++ {
			if globMatchCDP(p[1:], s[i:]) {
				return true
			}
		}
		return false
	case '?':
		return s != "" && globMatchCDP(p[1:], s[1:])
	}
	return s != "" && s[0] == p[0] && globMatchCDP(p[1:], s[1:])
}

// A revoked key stops signing at the next refresh, a new key takes over,
// and a key the control plane cannot confirm stops signing botAuthKeyTTL
// after its last confirmation.
func TestBotSignerRefresh(t *testing.T) {
	s := testSigner(t, true)
	now := time.Now()
	s.now = func() time.Time { return now }
	next := struct {
		signer *botauth.Signer
		err    error
	}{}
	s.fetch = func(context.Context) (*botauth.Signer, error) { return next.signer, next.err }
	signedWith := func() string {
		list := s.headers("https://x.test/", nil)
		if list == nil {
			return ""
		}
		in, _ := header(toAny(list), "Signature-Input")
		_, rest, _ := strings.Cut(in, `keyid="`)
		id, _, _ := strings.Cut(rest, `"`)
		return id
	}
	first := s.key.Load().signer.KeyID
	if got := signedWith(); got != first {
		t.Fatalf("signed with %q, want %q", got, first)
	}
	next.err = errNoBotAuthKey
	s.refresh(context.Background())
	if got := signedWith(); got != "" {
		t.Fatalf("revoked key still signs: %q", got)
	}
	if s.skipped.Load() != 1 {
		t.Errorf("skipped %d", s.skipped.Load())
	}
	k2 := testKey(t, 2)
	next.signer, next.err = k2, nil
	s.refresh(context.Background())
	if got := signedWith(); got != k2.KeyID {
		t.Fatalf("signed with %q after rotation, want %q", got, k2.KeyID)
	}
	next.signer, next.err = nil, errors.New("control plane unreachable")
	now = now.Add(botAuthRefresh)
	s.refresh(context.Background())
	if got := signedWith(); got != k2.KeyID {
		t.Fatalf("key dropped before its TTL: %q", got)
	}
	now = now.Add(botAuthKeyTTL - botAuthRefresh + time.Second)
	if got := signedWith(); got != "" {
		t.Fatalf("unconfirmed key still signs: %q", got)
	}
	if botAuthRefresh >= botAuthKeyTTL {
		t.Fatalf("refresh every %v cannot keep a %v key confirmed", botAuthRefresh, botAuthKeyTTL)
	}
}

func toAny(list []map[string]string) []any {
	out := make([]any, 0, len(list))
	for _, m := range list {
		out = append(out, map[string]any{"name": m["name"], "value": m["value"]})
	}
	return out
}
