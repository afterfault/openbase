// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package wire explains where a browser session's time went: network phases
// per request and per host, the page's main thread, Chromium answering CDP
// commands, and the OpenBase gateway in between. It is pure: the API feeds it
// the session's network log, stats samples and command timings.
package wire

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"time"
)

// Phases is a request's time by phase, in milliseconds, as in HAR: blocked
// (queued or stalled before the network), dns, connect (TCP, without TLS),
// tls, send, wait (time to first byte after the request was sent) and
// receive (the body).
type Phases struct {
	Blocked float64 `json:"blocked"`
	DNS     float64 `json:"dns"`
	Connect float64 `json:"connect"`
	TLS     float64 `json:"tls"`
	Send    float64 `json:"send"`
	Wait    float64 `json:"wait"`
	Receive float64 `json:"receive"`
}

// Total is the sum of the phases.
func (p Phases) Total() float64 {
	return p.Blocked + p.DNS + p.Connect + p.TLS + p.Send + p.Wait + p.Receive
}

func (p *Phases) add(q Phases) {
	p.Blocked += q.Blocked
	p.DNS += q.DNS
	p.Connect += q.Connect
	p.TLS += q.TLS
	p.Send += q.Send
	p.Wait += q.Wait
	p.Receive += q.Receive
}

// Request is one network log entry as the agent writes it.
type Request struct {
	URL          string  `json:"url"`
	Method       string  `json:"method"`
	ResourceType string  `json:"resourceType"`
	Status       int     `json:"status"`
	Started      float64 `json:"startedAt"` // Unix milliseconds
	Duration     float64 `json:"durationMs"`
	Bytes        float64 `json:"encodedBytes"`
	Failed       string  `json:"errorText"`
	FromCache    bool    `json:"fromCache"`
	Host         string  `json:"host"`
	Timing       *Phases `json:"timing"`
	StallMS      float64 `json:"stallMs"`
}

// Sample is one stats line from the agent.
type Sample struct {
	Wall     int64   `json:"wall"`
	Event    string  `json:"event"`
	TaskMS   float64 `json:"taskMs"`
	ScriptMS float64 `json:"scriptMs"`
	Targets  int     `json:"targets"`
}

// Command is one CDP command: its total time through the gateway and, when
// the agent measured it, the time the agent and Chromium took.
type Command struct {
	Method    string    `json:"method"`
	At        time.Time `json:"at"`
	GatewayMS float64   `json:"gatewayMs"`
	AgentMS   *float64  `json:"agentMs,omitempty"`
}

// AgentTiming is one cdptiming line.
type AgentTiming struct {
	Method  string  `json:"method"`
	At      int64   `json:"at"`
	AgentMS float64 `json:"agentMs"`
}

// Pair joins gateway commands with the agent's timings: same method, the
// agent's receipt inside the gateway's request/response span (the journal
// keeps millisecond times, so 1 ms of slack each side). Each timing is used
// once, in order.
func Pair(cmds []Command, timings []AgentTiming) {
	used := make([]bool, len(timings))
	sort.SliceStable(timings, func(i, j int) bool { return timings[i].At < timings[j].At })
	start := 0
	for i := range cmds {
		c := &cmds[i]
		from, to := c.At.UnixMilli()-1, c.At.Add(time.Duration(c.GatewayMS*float64(time.Millisecond))).UnixMilli()+1
		for start < len(timings) && timings[start].At < from-60_000 {
			start++
		}
		for j := start; j < len(timings) && timings[j].At <= to; j++ {
			if used[j] || timings[j].Method != c.Method || timings[j].At < from {
				continue
			}
			used[j] = true
			v := timings[j].AgentMS
			c.AgentMS = &v
			break
		}
	}
}

// Thresholds decide which findings are flagged.
type Thresholds struct {
	StallMS     float64 `json:"stallMs"`
	BurstCount  int     `json:"burstCount"`
	BurstWindow float64 `json:"burstWindowMs"`
	TTFBMS      float64 `json:"ttfbMs"`
	DNSMS       float64 `json:"dnsMs"`
}

// DefaultThresholds flags a stall over 1 s without bytes, a burst of 20
// requests starting within 100 ms, a TTFB over 1 s and DNS over 200 ms.
var DefaultThresholds = Thresholds{StallMS: 1000, BurstCount: 20, BurstWindow: 100, TTFBMS: 1000, DNSMS: 200}

// Flag is one finding.
type Flag struct {
	Kind    string    `json:"kind"` // stall, burst, long_ttfb, slow_dns
	At      time.Time `json:"at"`
	Host    string    `json:"host,omitempty"`
	URL     string    `json:"url,omitempty"`
	ValueMS float64   `json:"valueMs,omitempty"`
	Count   int       `json:"count,omitempty"`
	Detail  string    `json:"detail"`
}

// HostTime is the network time of one host.
type HostTime struct {
	Host     string  `json:"host"`
	Requests int     `json:"requests"`
	Phases   Phases  `json:"phases"`
	TotalMS  float64 `json:"totalMs"`
	Bytes    float64 `json:"bytes"`
}

// MainThread is the pages' main-thread time from Performance metrics:
// all tasks, and the script part of them.
type MainThread struct {
	TaskMS   float64 `json:"taskMs"`
	ScriptMS float64 `json:"scriptMs"`
}

// Report is the breakdown of one window.
type Report struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	WindowMS float64   `json:"windowMs"`
	Step     *Command  `json:"step,omitempty"`
	Network  struct {
		Requests int        `json:"requests"`
		Timed    int        `json:"timed"`
		BusyMS   float64    `json:"busyMs"` // time at least one request was in flight
		Phases   Phases     `json:"phases"`
		ByHost   []HostTime `json:"byHost"`
		Slowest  []Request  `json:"slowest"`
	} `json:"network"`
	MainThread *MainThread `json:"mainThread,omitempty"`
	Browser    struct {
		Commands int     `json:"commands"`
		AgentMS  float64 `json:"agentMs"` // agent and Chromium answering CDP commands
	} `json:"browser"`
	Gateway struct {
		Commands int     `json:"commands"`
		Measured int     `json:"measured"`
		TotalMS  float64 `json:"totalMs"`
		// OverheadMS is the sum of gateway time minus agent time over the
		// measured commands. The journal keeps whole milliseconds, so each
		// difference is off by up to 1 ms either way; the signed sum lets
		// those errors cancel instead of clamping each at zero.
		OverheadMS float64 `json:"overheadMs"`
	} `json:"gateway"`
	Flags []Flag   `json:"flags"`
	Notes []string `json:"notes,omitempty"`
}

// Explain breaks down the window [from, to].
func Explain(reqs []Request, cmds []Command, samples []Sample, from, to time.Time, th Thresholds) Report {
	var r Report
	r.From, r.To = from, to
	r.WindowMS = float64(to.Sub(from).Microseconds()) / 1000
	r.Flags = []Flag{}
	r.Network.ByHost = []HostTime{}
	r.Network.Slowest = []Request{}
	in := func(startMS, durMS float64) bool {
		s := time.UnixMicro(int64(startMS * 1000))
		e := s.Add(time.Duration(durMS * float64(time.Millisecond)))
		return !e.Before(from) && !s.After(to)
	}
	hosts := map[string]*HostTime{}
	var spans [][2]float64
	var window []Request
	for _, q := range reqs {
		if !in(q.Started, q.Duration) {
			continue
		}
		window = append(window, q)
		r.Network.Requests++
		spans = append(spans, [2]float64{q.Started, q.Started + q.Duration})
		host := q.Host
		if host == "" {
			// Journals that keep only the URL still group by host.
			if u, err := url.Parse(q.URL); err == nil {
				host = u.Host
			}
		}
		h := hosts[host]
		if h == nil {
			h = &HostTime{Host: host}
			hosts[host] = h
		}
		h.Requests++
		h.Bytes += q.Bytes
		at := time.UnixMicro(int64(q.Started * 1000)).UTC()
		if q.Timing != nil {
			r.Network.Timed++
			r.Network.Phases.add(*q.Timing)
			h.Phases.add(*q.Timing)
			h.TotalMS += q.Timing.Total()
			if q.Timing.Wait > th.TTFBMS {
				r.Flags = append(r.Flags, Flag{Kind: "long_ttfb", At: at, Host: q.Host, URL: q.URL, ValueMS: round(q.Timing.Wait),
					Detail: fmt.Sprintf("first byte after %.0f ms", q.Timing.Wait)})
			}
			if q.Timing.DNS > th.DNSMS {
				r.Flags = append(r.Flags, Flag{Kind: "slow_dns", At: at, Host: q.Host, ValueMS: round(q.Timing.DNS),
					Detail: fmt.Sprintf("DNS lookup took %.0f ms", q.Timing.DNS)})
			}
		} else {
			h.TotalMS += q.Duration
		}
		if q.StallMS > th.StallMS {
			r.Flags = append(r.Flags, Flag{Kind: "stall", At: at, Host: q.Host, URL: q.URL, ValueMS: round(q.StallMS),
				Detail: fmt.Sprintf("no bytes for %.0f ms", q.StallMS)})
		}
	}
	r.Network.BusyMS = round(union(spans))
	for _, h := range hosts {
		h.TotalMS = round(h.TotalMS)
		r.Network.ByHost = append(r.Network.ByHost, *h)
	}
	slices.SortFunc(r.Network.ByHost, func(a, b HostTime) int {
		return cmp.Or(cmp.Compare(b.TotalMS, a.TotalMS), cmp.Compare(a.Host, b.Host))
	})
	slices.SortStableFunc(window, func(a, b Request) int { return cmp.Compare(b.Duration, a.Duration) })
	r.Network.Slowest = append(r.Network.Slowest, window[:min(5, len(window))]...)
	r.Flags = append(r.Flags, bursts(window, th)...)
	slices.SortStableFunc(r.Flags, func(a, b Flag) int { return a.At.Compare(b.At) })

	r.MainThread = mainThread(samples, from, to)
	for _, c := range cmds {
		if c.At.Before(from) || c.At.After(to) {
			continue
		}
		r.Gateway.Commands++
		r.Gateway.TotalMS += c.GatewayMS
		if c.AgentMS != nil {
			r.Browser.Commands++
			r.Browser.AgentMS += *c.AgentMS
			r.Gateway.Measured++
			r.Gateway.OverheadMS += c.GatewayMS - *c.AgentMS
		}
	}
	r.Gateway.TotalMS, r.Gateway.OverheadMS, r.Browser.AgentMS = round(r.Gateway.TotalMS), round(max(0, r.Gateway.OverheadMS)), round(r.Browser.AgentMS)
	if r.Network.Requests > 0 && r.Network.Timed == 0 {
		r.Notes = append(r.Notes, "no per-phase timing: create the session with browserSettings.wireTiming")
	}
	if r.Gateway.Commands > 0 && r.Gateway.Measured == 0 {
		r.Notes = append(r.Notes, "gateway overhead needs browserSettings.wireTiming")
	}
	if r.Gateway.Commands == 0 {
		r.Notes = append(r.Notes, "no CDP commands in the window (the gateway journal needs browserSettings.logSession)")
	}
	return r
}

// bursts flags windows where many requests started close together.
func bursts(reqs []Request, th Thresholds) []Flag {
	if th.BurstCount <= 1 || len(reqs) < th.BurstCount {
		return nil
	}
	starts := make([]float64, len(reqs))
	for i, q := range reqs {
		starts[i] = q.Started
	}
	slices.Sort(starts)
	var out []Flag
	for i := 0; i+th.BurstCount-1 < len(starts); {
		j := i + th.BurstCount - 1
		if starts[j]-starts[i] > th.BurstWindow {
			i++
			continue
		}
		for j+1 < len(starts) && starts[j+1]-starts[i] <= th.BurstWindow {
			j++
		}
		n := j - i + 1
		out = append(out, Flag{Kind: "burst", At: time.UnixMicro(int64(starts[i] * 1000)).UTC(), Count: n,
			Detail: fmt.Sprintf("%d requests started within %.0f ms", n, th.BurstWindow)})
		i = j + 1
	}
	return out
}

// mainThread sums the growth of the pages' task and script time between
// samples inside the window. Sums fall when a page closes; those steps count
// as zero. One step can grow by at most its wall time per open target (a
// page's main thread runs at most that long), so a sample that lost a page
// for a moment cannot add that page's whole lifetime when it comes back.
func mainThread(samples []Sample, from, to time.Time) *MainThread {
	var prev *Sample
	var out *MainThread
	for i := range samples {
		s := &samples[i]
		if s.Event != "" {
			continue
		}
		at := time.UnixMilli(s.Wall)
		if prev != nil && !at.Before(from) && !time.UnixMilli(prev.Wall).After(to) {
			if out == nil {
				out = &MainThread{}
			}
			most := float64(s.Wall-prev.Wall) * float64(max(1, s.Targets, prev.Targets))
			out.TaskMS += min(most, max(0, s.TaskMS-prev.TaskMS))
			out.ScriptMS += min(most, max(0, s.ScriptMS-prev.ScriptMS))
		}
		prev = s
	}
	if out != nil {
		out.TaskMS, out.ScriptMS = round(out.TaskMS), round(out.ScriptMS)
	}
	return out
}

// union is the total length covered by the spans.
func union(spans [][2]float64) float64 {
	slices.SortFunc(spans, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
	var total, end float64
	started := false
	var start float64
	for _, s := range spans {
		switch {
		case !started:
			start, end, started = s[0], s[1], true
		case s[0] > end:
			total += end - start
			start, end = s[0], s[1]
		default:
			end = max(end, s[1])
		}
	}
	if started {
		total += end - start
	}
	return total
}

func round(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }
