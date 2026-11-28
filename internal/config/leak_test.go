// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/secret"
)

// TestClientKeyNeverPrints: a Client printed by accident (an error, a log
// line, a debug dump) shows the URL but never the key.
func TestClientKeyNeverPrints(t *testing.T) {
	const key = "bb_live_leakcheck123"
	c := Client{URL: "http://127.0.0.1:8080", APIKey: secret.New(key)}
	var outs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		outs = append(outs, fmt.Sprintf(verb, c), fmt.Sprintf(verb, &c))
	}
	b, _ := json.Marshal(c)
	outs = append(outs, string(b))
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("client", "c", c)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("client", "c", c, "key", c.APIKey)
	outs = append(outs, buf.String())
	for _, o := range outs {
		if strings.Contains(o, key) || strings.Contains(o, fmt.Sprintf("%x", key)) {
			t.Fatalf("key printed: %s", o)
		}
	}
	if c.APIKey.Reveal() != key {
		t.Fatal("Reveal lost the key")
	}
}
