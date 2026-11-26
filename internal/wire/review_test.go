// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wire

import (
	"testing"
	"time"
)

// One sample whose Performance.getMetrics timed out (sum 0) must not make
// the next sample count the page's whole cumulative task time.
func TestMainThreadSpike(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	w := func(s int) int64 { return base.Add(time.Duration(s) * time.Second).UnixMilli() }
	samples := []Sample{{Wall: w(0), TaskMS: 30000, Targets: 1}, {Wall: w(1), TaskMS: 0, Targets: 1}, {Wall: w(2), TaskMS: 30100, Targets: 1}}
	r := Explain(nil, nil, samples, base, base.Add(2*time.Second), DefaultThresholds)
	if r.MainThread == nil || r.MainThread.TaskMS > r.WindowMS {
		t.Errorf("main-thread task time %+v ms in a %v ms window (real growth 100 ms)", r.MainThread, r.WindowMS)
	}
}

// Gateway overhead sums signed differences: millisecond rounding in the
// journal must not add up to overhead that is not there.
func TestOverheadSigned(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var cmds []Command
	var timings []AgentTiming
	for i := range 1000 {
		at := base.Add(time.Duration(i) * 10 * time.Millisecond)
		g := float64(i % 2) // 0.8 ms true time, journalled as 0 or 1
		cmds = append(cmds, Command{Method: "Runtime.evaluate", At: at, GatewayMS: g})
		timings = append(timings, AgentTiming{Method: "Runtime.evaluate", At: at.UnixMilli(), AgentMS: 0.7})
	}
	Pair(cmds, timings)
	r := Explain(nil, cmds, nil, base, base.Add(10*time.Second), DefaultThresholds)
	if r.Gateway.OverheadMS > 120 {
		t.Errorf("overhead %v ms for 1000 commands with about 0.1 ms each", r.Gateway.OverheadMS)
	}
}
