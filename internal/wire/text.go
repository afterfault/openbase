// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wire

import (
	"fmt"
	"strings"
	"time"
)

// Text renders a report for people and agents: the window, where the time
// went, then the flags.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "window %s to %s (%.0f ms)\n", r.From.UTC().Format(time.RFC3339Nano), r.To.UTC().Format(time.RFC3339Nano), r.WindowMS)
	if r.Step != nil {
		fmt.Fprintf(&b, "step: %s, %.1f ms at the gateway", r.Step.Method, r.Step.GatewayMS)
		if r.Step.AgentMS != nil {
			fmt.Fprintf(&b, " (%.1f ms in the browser)", *r.Step.AgentMS)
		}
		b.WriteString("\n")
	}
	n := r.Network
	fmt.Fprintf(&b, "network: %d requests (%d with phase timing), in flight %.0f ms\n", n.Requests, n.Timed, n.BusyMS)
	if n.Timed > 0 {
		p := n.Phases
		fmt.Fprintf(&b, "  phases (summed): blocked %.0f, dns %.0f, connect %.0f, tls %.0f, send %.0f, wait %.0f, receive %.0f ms\n",
			p.Blocked, p.DNS, p.Connect, p.TLS, p.Send, p.Wait, p.Receive)
	}
	for i, h := range n.ByHost {
		if i == 5 {
			fmt.Fprintf(&b, "  … %d more hosts\n", len(n.ByHost)-5)
			break
		}
		host := h.Host
		if host == "" {
			host = "(no host)"
		}
		fmt.Fprintf(&b, "  %s: %d requests, %.0f ms, %.0f bytes\n", host, h.Requests, h.TotalMS, h.Bytes)
	}
	for _, q := range n.Slowest {
		fmt.Fprintf(&b, "  slow: %.0f ms %s %s\n", q.Duration, q.Method, clipURL(q.URL))
	}
	if m := r.MainThread; m != nil {
		fmt.Fprintf(&b, "main thread: tasks %.0f ms, of which script %.0f ms\n", m.TaskMS, m.ScriptMS)
	}
	fmt.Fprintf(&b, "browser: answered %d CDP commands in %.1f ms\n", r.Browser.Commands, r.Browser.AgentMS)
	fmt.Fprintf(&b, "gateway: %d commands, %.1f ms end to end; OpenBase overhead %.1f ms over %d measured\n",
		r.Gateway.Commands, r.Gateway.TotalMS, r.Gateway.OverheadMS, r.Gateway.Measured)
	if len(r.Flags) == 0 {
		b.WriteString("flags: none\n")
	}
	for _, f := range r.Flags {
		where := f.Host
		if f.URL != "" {
			where = clipURL(f.URL)
		}
		fmt.Fprintf(&b, "flag %s at %s: %s %s\n", f.Kind, f.At.UTC().Format("15:04:05.000"), f.Detail, where)
	}
	for _, note := range r.Notes {
		fmt.Fprintf(&b, "note: %s\n", note)
	}
	return strings.TrimRight(b.String(), "\n")
}

func clipURL(u string) string {
	if len(u) > 160 {
		return u[:157] + "..."
	}
	return u
}
