// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"io"
	"testing"
)

// consoleStub returns what Go's Windows console reader gives for each read.
type consoleStub struct{ reads []func(p []byte) (int, error) }

func (c *consoleStub) Read(p []byte) (int, error) {
	f := c.reads[0]
	c.reads = c.reads[1:]
	return f(p)
}

func TestReadConsoleKeepsCtrlZ(t *testing.T) {
	c := &consoleStub{reads: []func([]byte) (int, error){
		func(p []byte) (int, error) { return copy(p, "ab"), nil },
		func([]byte) (int, error) { return 0, io.EOF }, // Ctrl+Z
		func(p []byte) (int, error) { return copy(p, "c"), nil },
	}}
	var p Parser
	var keys []string
	for range 3 {
		buf := make([]byte, 16)
		n, err := readConsole(c, buf)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		for _, ev := range p.Feed(buf[:n]) {
			keys = append(keys, ev.Key)
			if ev.Rune == 'z' && ev.Mods != ModCtrl {
				t.Fatalf("Ctrl+Z decoded as %+v", ev)
			}
		}
	}
	if got := len(keys); got != 4 || keys[2] != "z" {
		t.Fatalf("keys %q, want a b z c", keys)
	}
}
