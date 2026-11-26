// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wire

import (
	"strings"
	"testing"
	"time"
)

func TestExplain(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	ms := func(d float64) float64 { return float64(base.UnixMilli()) + d }
	reqs := []Request{
		{URL: "https://slow.test/doc", Host: "slow.test", Started: ms(0), Duration: 1800,
			Timing: &Phases{Blocked: 5, DNS: 300, Connect: 20, TLS: 30, Send: 1, Wait: 1400, Receive: 44}, StallMS: 1200},
		{URL: "https://fast.test/a.js", Host: "fast.test", Started: ms(100), Duration: 50, Timing: &Phases{Wait: 40, Receive: 10}},
		{URL: "https://outside.test/", Host: "outside.test", Started: ms(10_000), Duration: 10},
	}
	for i := range 25 {
		reqs = append(reqs, Request{URL: "https://burst.test/", Host: "burst.test", Started: ms(3000 + float64(i)), Duration: 5})
	}
	r := Explain(reqs, nil, nil, base, base.Add(5*time.Second), DefaultThresholds)
	if r.Network.Requests != 27 || r.Network.Timed != 2 {
		t.Fatalf("requests = %d timed %d", r.Network.Requests, r.Network.Timed)
	}
	if r.Network.ByHost[0].Host != "slow.test" {
		t.Fatalf("byHost = %+v", r.Network.ByHost)
	}
	if r.Network.Phases.Wait != 1440 || r.Network.Phases.DNS != 300 {
		t.Fatalf("phases = %+v", r.Network.Phases)
	}
	if r.Network.BusyMS != 1800+29 {
		t.Fatalf("busy = %v", r.Network.BusyMS)
	}
	kinds := map[string]int{}
	for _, f := range r.Flags {
		kinds[f.Kind]++
	}
	for _, k := range []string{"stall", "long_ttfb", "slow_dns", "burst"} {
		if kinds[k] == 0 {
			t.Errorf("no %s flag in %+v", k, r.Flags)
		}
	}
	if !strings.Contains(r.Text(), "flag long_ttfb") {
		t.Errorf("text misses the flag:\n%s", r.Text())
	}
}

func TestPairAndOverhead(t *testing.T) {
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cmds := []Command{
		{Method: "Page.navigate", At: at, GatewayMS: 120},
		{Method: "Runtime.evaluate", At: at.Add(time.Second), GatewayMS: 10},
		{Method: "DOM.getDocument", At: at.Add(2 * time.Second), GatewayMS: 5},
	}
	timings := []AgentTiming{
		{Method: "Runtime.evaluate", At: at.Add(time.Second + time.Millisecond).UnixMilli(), AgentMS: 7},
		{Method: "Page.navigate", At: at.UnixMilli(), AgentMS: 100},
		{Method: "Page.navigate", At: at.Add(time.Hour).UnixMilli(), AgentMS: 1},
	}
	Pair(cmds, timings)
	if cmds[0].AgentMS == nil || *cmds[0].AgentMS != 100 || cmds[1].AgentMS == nil || *cmds[1].AgentMS != 7 || cmds[2].AgentMS != nil {
		t.Fatalf("paired = %+v", cmds)
	}
	r := Explain(nil, cmds, nil, at, at.Add(3*time.Second), DefaultThresholds)
	if r.Gateway.Commands != 3 || r.Gateway.Measured != 2 || r.Gateway.OverheadMS != 23 || r.Browser.AgentMS != 107 {
		t.Fatalf("gateway = %+v browser = %+v", r.Gateway, r.Browser)
	}
}
