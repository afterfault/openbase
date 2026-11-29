// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wire

import (
	"strings"
	"testing"
	"time"
)

// Without wireTiming the agent records no host, only the URL; requests still
// group by host instead of all landing under "(no host)".
func TestExplainGroupsByHostWithoutWireTiming(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	ms := float64(base.UnixMilli())
	reqs := []Request{
		{URL: "https://news.example/", Started: ms, Duration: 300},
		{URL: "https://news.example/style.css", Started: ms + 10, Duration: 40},
		{URL: "https://cdn.example:8443/app.js", Started: ms + 20, Duration: 90},
	}
	r := Explain(reqs, nil, nil, base, base.Add(time.Second), DefaultThresholds)
	got := map[string]int{}
	for _, h := range r.Network.ByHost {
		got[h.Host] = h.Requests
	}
	if got["news.example"] != 2 || got["cdn.example:8443"] != 1 || len(got) != 2 {
		t.Fatalf("byHost = %+v", r.Network.ByHost)
	}
	if strings.Contains(r.Text(), "(no host)") {
		t.Fatalf("text still groups under (no host):\n%s", r.Text())
	}
}
