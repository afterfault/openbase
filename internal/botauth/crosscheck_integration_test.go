// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package botauth_test

import (
	"crypto/ed25519"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/botauth/botauthtest"
)

const agentURL = "https://agent.test/.well-known/http-message-signatures-directory"

func key(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	priv, id, err := botauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return priv, id
}

func request(t *testing.T, s botauth.Signer, raw string) botauthtest.Message {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Sign(u)
	if err != nil {
		t.Fatal(err)
	}
	return botauthtest.Message{Method: "GET", URL: raw, Headers: [][2]string{{"Signature-Agent", h.SignatureAgent}, {"Signature-Input", h.SignatureInput}, {"Signature", h.Signature}, {"Accept", "*/*"}}}
}

func directory(t *testing.T, authority string, now time.Time, keys ...ed25519.PrivateKey) botauthtest.Message {
	t.Helper()
	var list []botauth.DirectoryKey
	for _, k := range keys {
		list = append(list, botauth.DirectoryKey{Key: secret.New(k)})
	}
	body, h, err := botauth.Directory(list, authority, now.Unix(), now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	return botauthtest.Message{URL: "https://" + authority + botauth.WellKnownPath, Status: 200, Body: string(body), Headers: [][2]string{
		{"Content-Type", botauth.MediaType}, {"Content-Digest", h.ContentDigest}, {"Signature-Input", h.SignatureInput}, {"Signature", h.Signature}}}
}

// What OpenBase signs verifies with Cloudflare's verifier in both formats,
// and the verifier refuses what it must: unknown keys, expired or future
// signatures, a signature moved to another host, a tampered directory.
func TestCloudflareVerifierAgrees(t *testing.T) {
	now := time.Now()
	k1, id1 := key(t)
	k2, id2 := key(t)
	k3, id3 := key(t)
	dir := directory(t, "agent.test", now, k1, k2)
	// Every signer and the verifier share one clock reading, so a second
	// ticking over mid-test cannot make a signature look future-dated.
	at := func() time.Time { return now }
	cf := botauth.Signer{Key: secret.New(k1), KeyID: id1, Agent: agentURL, Format: botauth.FormatCloudflare, Now: at}
	ietf := botauth.Signer{Key: secret.New(k2), KeyID: id2, Agent: agentURL, Format: botauth.FormatIETF, Now: at}
	stranger := botauth.Signer{Key: secret.New(k3), KeyID: id3, Agent: agentURL, Format: botauth.FormatCloudflare, Now: at}
	old := cf
	old.Now = func() time.Time { return now.Add(-3 * time.Minute) }
	future := cf
	future.Now = func() time.Time { return now.Add(30 * time.Second) }
	moved := request(t, cf, "https://a.test/x")
	moved.URL = "https://b.test/x"

	in := botauthtest.Input{Directory: dir, Now: now.Unix(), Requests: []botauthtest.Message{
		request(t, cf, "https://shop.example:8443/p?q=1"),
		request(t, ietf, "http://10.0.0.1/"),
		request(t, stranger, "https://a.test/"),
		request(t, old, "https://a.test/"),
		request(t, future, "https://a.test/"),
		moved,
		{Method: "GET", URL: "https://a.test/", Headers: [][2]string{{"Accept", "*/*"}}},
	}}
	r := botauthtest.Verify(t, in)
	if !r.Directory.OK || !slices.Equal(r.Directory.Keys, []string{id1, id2}) || len(r.Directory.Signed) != 2 {
		t.Fatalf("directory %+v", r.Directory)
	}
	want := []struct {
		ok    bool
		keyid string
		error string
	}{
		{true, id1, ""}, {true, id2, ""}, {false, "", "resolution failed"}, {false, "", "xpire"}, {false, "", ""}, {false, "", ""}, {false, "", "unsigned"},
	}
	for i, w := range want {
		v := r.Requests[i]
		if v.OK != w.ok || (w.ok && v.KeyID != w.keyid) || (!w.ok && !strings.Contains(v.Error, w.error)) {
			t.Errorf("request %d (%s): %+v, want ok=%v %q", i, in.Requests[i].URL, v, w.ok, w.error)
		}
		if w.ok && (len(v.Nonce) < 80 || v.Expires-v.Created != 60 || !strings.Contains(string(v.Agent), "agent.test")) {
			t.Errorf("request %d: nonce, window or agent %+v", i, v)
		}
	}

	// Clock skew: the future signature passes once the verifier allows it,
	// and the expired one does not.
	in.ClockSkew = 60
	in.Requests = in.Requests[3:5]
	r = botauthtest.Verify(t, in)
	if r.Requests[0].OK || !r.Requests[1].OK {
		t.Errorf("with 60 s skew: expired %+v, future %+v", r.Requests[0], r.Requests[1])
	}

	// A directory whose body or authority changed does not verify.
	bad := dir
	bad.Body = dir.Body + " "
	if r := botauthtest.Verify(t, botauthtest.Input{Directory: bad, Now: now.Unix()}); r.Directory.OK {
		t.Error("a tampered directory body verified")
	}
	bad = dir
	bad.URL = "https://elsewhere.test" + botauth.WellKnownPath
	if r := botauthtest.Verify(t, botauthtest.Input{Directory: bad, Now: now.Unix()}); r.Directory.OK {
		t.Error("a directory served from another authority verified")
	}
}
