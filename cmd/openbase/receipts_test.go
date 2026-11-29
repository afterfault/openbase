// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReceiptsVerifyOffline(t *testing.T) {
	vector := filepath.Join("..", "..", "internal", "receipt", "testdata")
	file, key := filepath.Join(vector, "vector-receipt.json"), filepath.Join(vector, "vector-key.json")
	out := &bytes.Buffer{}
	if err := receiptsCommand(t.Context(), []string{"verify", file, "--key", key}, out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Valid receipt rcp_00112233445566778899aabbccddeeff", "order 1001 (from the text)", "approved by live-view", "Electric kettle, 1.7 l at https://shop.example"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, bytes.Replace(data, []byte("\"1001\""), []byte("\"1002\""), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := receiptsCommand(t.Context(), []string{"verify", bad, "--key", key}, &bytes.Buffer{}); err == nil {
		t.Fatal("a changed order ID verified")
	}
	for _, args := range [][]string{{"verify"}, {"show", "s"}, {"verify", file, "--key", key, "--directory", "https://x"}, {"nope", "x"}, {"verify", file, "extra"}} {
		if err := receiptsCommand(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
}
