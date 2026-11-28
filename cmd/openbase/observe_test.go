// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"io"
	"testing"
)

func TestObserveFlags(t *testing.T) {
	parse := func(args ...string) (map[string]any, error) {
		var o observeFlags
		f := flag.NewFlagSet("t", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		o.register(f)
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		return o.settings()
	}
	bs, err := parse("--resource-map", "m1", "--wire-timing", "--stats", "--bot-auth")
	if err != nil {
		t.Fatal(err)
	}
	rm, _ := bs["resourceMap"].(map[string]any)
	if rm["id"] != "m1" || rm["mode"] != "strict" || bs["wireTiming"] != true || bs["statsTimeline"] != true || bs["botAuth"].(map[string]any)["enabled"] != true {
		t.Fatalf("settings = %v", bs)
	}
	if bs, err := parse(); err != nil || len(bs) != 0 {
		t.Fatalf("no flags = %v, %v", bs, err)
	}
	if bs, err := parse("--resource-map-mode", "record"); err != nil || bs["resourceMap"].(map[string]any)["mode"] != "record" {
		t.Fatalf("record = %v, %v", bs, err)
	}
	if bs, err := parse("--safe-actions", "hold"); err != nil || bs["safeActions"].(map[string]any)["mode"] != "hold" {
		t.Fatalf("safe actions = %v, %v", bs, err)
	}
	if bs, err := parse("--safe-actions", "off"); err != nil || len(bs) != 0 {
		t.Fatalf("safe actions off = %v, %v", bs, err)
	}
	for _, args := range [][]string{{"--resource-map-mode", "record", "--resource-map", "m1"}, {"--resource-map-mode", "passthrough"}, {"--resource-map", "m1", "--resource-map-mode", "bogus"}, {"--safe-actions", "allow"}} {
		if _, err := parse(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}
