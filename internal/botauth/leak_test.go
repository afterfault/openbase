// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/secret"
)

// TestSignerKeyNeverPrints: the private key inside a Signer or DirectoryKey
// never reaches fmt, JSON or slog output, in any encoding.
func TestSignerKeyNeverPrints(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := Signer{Key: secret.New(priv), KeyID: "kid", Agent: "https://bots.example", Format: FormatCloudflare}
	d := DirectoryKey{Key: secret.New(priv), Nbf: 1}
	var outs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d"} {
		outs = append(outs, fmt.Sprintf(verb, s), fmt.Sprintf(verb, &s), fmt.Sprintf(verb, d))
	}
	for _, v := range []any{s, d} {
		b, _ := json.Marshal(v)
		outs = append(outs, string(b))
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("sign", "signer", s, "dir", d)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("sign", "signer", s, "key", s.Key)
	outs = append(outs, buf.String())
	seed := priv.Seed()
	for _, o := range outs {
		for _, enc := range []string{fmt.Sprintf("%x", seed[:8]), fmt.Sprint(seed[:4])[1:12], string(seed[:6])} {
			if strings.Contains(o, enc) {
				t.Fatalf("key printed (%q): %s", enc, o)
			}
		}
	}
}
