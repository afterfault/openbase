// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

func collect() (*lineWriter, *[]string) {
	var got []string
	return &lineWriter{mu: &sync.Mutex{}, emit: func(b []byte, _ bool) { got = append(got, string(b)) }}, &got
}

// A long line arrives as one line however it is written: it used to be split
// at 64 KiB, cutting control lines and secrets in two.
func TestLineWriterKeepsLongLinesWhole(t *testing.T) {
	w, got := collect()
	line := strings.Repeat("é", 100_000) // 200 KB
	data := []byte(line + "\r\nnext\n")
	for len(data) > 0 {
		n := min(4093, len(data))
		if _, err := w.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if len(*got) != 2 || (*got)[0] != line || (*got)[1] != "next" {
		t.Fatalf("got %d lines, first %d bytes", len(*got), len((*got)[0]))
	}
}

// A line past maxJobLine keeps its first maxJobLine bytes; the rest is
// dropped rather than turned into lines of its own.
func TestLineWriterDropsTheRestOfOverlongLines(t *testing.T) {
	w, got := collect()
	big := bytes.Repeat([]byte("x"), maxJobLine+300_000)
	_, _ = w.Write(big[:maxJobLine-10])
	_, _ = w.Write(big[maxJobLine-10:])
	_, _ = w.Write([]byte("\nafter\nlast"))
	w.flush()
	if len(*got) != 3 || len((*got)[0]) != maxJobLine || (*got)[1] != "after" || (*got)[2] != "last" {
		t.Fatalf("got %d lines: %d bytes first", len(*got), len((*got)[0]))
	}
}
