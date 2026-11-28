// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"testing"
)

const key = "ob_live_0123456789abcdefABCDEF0123456789"

type withExported struct {
	Name string
	Key  Secret
	Ptr  *Secret
}

type withUnexported struct {
	name string
	key  Secret
	ptr  *Secret
}

type withXML struct {
	XMLName xml.Name `xml:"c"`
	Key     Secret   `xml:"key,attr"`
	Body    Secret   `xml:"body"`
}

// leaks reports the form of raw that out contains, if any.
func leaks(out string, raw []byte) string {
	for _, form := range []string{
		string(raw),
		hex.EncodeToString(raw),
		strings.ToUpper(hex.EncodeToString(raw)),
		base64.StdEncoding.EncodeToString(raw),
		base64.RawURLEncoding.EncodeToString(raw),
		strings.Trim(fmt.Sprintf("%d", raw), "[]"),
		string(raw[:len(raw)/2]),
	} {
		if form != "" && strings.Contains(out, form) {
			return form
		}
	}
	return ""
}

func TestValuePrintsRedactedEveryWay(t *testing.T) {
	s := New(key)
	p := &s
	ex := withExported{Name: "n", Key: s, Ptr: p}
	un := withUnexported{name: "n", key: s, ptr: p}
	var outs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10.3s", "%-20v", "%T"} {
		for _, arg := range []any{s, p, ex, &ex, un, &un, []Secret{s}, map[string]Secret{"k": s}, [1]Secret{s}, any(s)} {
			outs = append(outs, fmt.Sprintf(verb, arg))
		}
	}
	outs = append(outs, s.String(), s.GoString(), fmt.Sprint(s), fmt.Sprintln(s, p), fmt.Errorf("wrapped: %w (%v)", errors.New("x"), s).Error())

	for _, v := range []any{s, p, ex, &ex, map[string]Secret{"k": s}, []Secret{s}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		outs = append(outs, string(b))
		b, err = json.MarshalIndent(v, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		outs = append(outs, string(b))
	}
	if b, err := s.MarshalText(); err != nil {
		t.Fatal(err)
	} else {
		outs = append(outs, string(b))
	}
	if b, err := xml.Marshal(withXML{Key: s, Body: s}); err != nil {
		t.Fatal(err)
	} else {
		outs = append(outs, string(b))
	}

	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		l := slog.New(h)
		l.Info("connect", "key", s, "ptr", p, "struct", ex, "unexported", un, slog.Any("any", s), slog.Group("g", "key", s))
		l.With("key", s).Error("failed", "err", fmt.Errorf("auth with %v failed", s))
	}
	std := log.New(&buf, "", 0)
	std.Printf("key=%v %+v %#v", s, ex, un)
	outs = append(outs, buf.String())

	for _, out := range outs {
		if f := leaks(out, []byte(key)); f != "" {
			t.Errorf("the key leaked as %q in %q", f, out)
		}
	}
	if !strings.Contains(fmt.Sprintf("%v", s), Redacted) || !strings.Contains(buf.String(), Redacted) {
		t.Error("the redacted marker is missing")
	}
	if s.Reveal() != key {
		t.Fatal("Reveal lost the value")
	}
}

func TestSigningKeyPrintsRedacted(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	k := New(priv)
	type signer struct {
		Key   Value[ed25519.PrivateKey]
		KeyID string
	}
	var outs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%x", "%s", "%d"} {
		outs = append(outs, fmt.Sprintf(verb, k), fmt.Sprintf(verb, signer{Key: k, KeyID: "kid"}), fmt.Sprintf(verb, &signer{Key: k}))
	}
	b, _ := json.Marshal(signer{Key: k})
	outs = append(outs, string(b))
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("sign", "signer", signer{Key: k}, "key", k)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("sign", "signer", signer{Key: k}, "key", k)
	outs = append(outs, buf.String())
	for _, out := range outs {
		for _, raw := range [][]byte{priv, priv.Seed()} {
			if f := leaks(out, raw); f != "" {
				t.Errorf("the signing key leaked as %q in %q", f, out)
			}
		}
	}
	if !bytes.Equal(k.Reveal(), priv) {
		t.Fatal("Reveal lost the key")
	}
}

func TestUnmarshalAndZero(t *testing.T) {
	var c struct {
		APIKey Secret `json:"apiKey"`
	}
	if err := json.Unmarshal([]byte("{\"apiKey\":\""+key+"\"}"), &c); err != nil {
		t.Fatal(err)
	}
	if c.APIKey.Reveal() != key || c.APIKey.IsZero() {
		t.Fatal("UnmarshalJSON lost the value")
	}
	if b, _ := json.Marshal(c); strings.Contains(string(b), key) {
		t.Fatalf("round trip leaked: %s", b)
	}
	var z Secret
	if !z.IsZero() || z.Reveal() != "" || !New("").IsZero() || New("x").IsZero() {
		t.Fatal("IsZero")
	}
	if !Equal(New("a"), New("a")) || Equal(New("a"), New("b")) {
		t.Fatal("Equal")
	}
}
