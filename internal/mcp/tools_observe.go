// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type explainIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	Step      string `json:"step,omitempty" jsonschema:"one CDP command from the session's journal: its 1-based number or slowest (needs browserSettings.logSession)"`
	From      string `json:"from,omitempty" jsonschema:"window start, RFC 3339 or Unix milliseconds (default the session's start)"`
	To        string `json:"to,omitempty" jsonschema:"window end, RFC 3339 or Unix milliseconds (default now or the session's end)"`
}

type crashIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"only this session's reports (default all of the project's, newest first)"`
}

// currentID is the given session id, or the connection's current session.
func (k *call) currentID(id string) (string, error) {
	if id != "" {
		return id, nil
	}
	k.c.mu.Lock()
	defer k.c.mu.Unlock()
	if k.c.session == "" {
		return "", fmt.Errorf("no current session: pass sessionId")
	}
	return k.c.session, nil
}

func (s *Server) observeTools() {
	add(s, &sdk.Tool{Name: "explain_slow", Description: "Explain where a session's (or one step's) time went: network by phase (blocked, DNS, connect, TLS, send, wait, receive) and by host, main-thread work, the browser answering CDP and OpenBase's own overhead, with flags for stalls, request bursts, long time to first byte and slow DNS. Phase detail needs a session created with browserSettings.wireTiming.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in explainIn) (result, error) {
			id, err := k.currentID(in.SessionID)
			if err != nil {
				return result{}, err
			}
			q := url.Values{}
			for key, v := range map[string]string{"step": in.Step, "from": in.From, "to": in.To} {
				if v != "" {
					q.Set(key, v)
				}
			}
			rep, err := s.d.API.ExplainSlow(ctx, k.c.project, id, q)
			if err != nil {
				return result{}, err
			}
			return result{text: rep.Text()}, nil
		})

	add(s, &sdk.Tool{Name: "crash_reports", Description: "List crash reports: renderer or browser crashes, out-of-memory kills and lost sandboxes, with exit code or signal, memory, uptime, the last CDP method names and the Chromium version. Reports hold no page content, URLs or cookies.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in crashIn) (result, error) {
			list, err := s.d.DB.CrashReports(ctx, k.c.project.ID, in.SessionID, 20)
			if err != nil {
				return result{}, err
			}
			if len(list) == 0 {
				return textf("no crash reports"), nil
			}
			var b strings.Builder
			for _, c := range list {
				how := c.Status
				if c.Signal != "" {
					how += " " + c.Signal
				} else if c.ExitCode != nil {
					how += fmt.Sprintf(" exit %d", *c.ExitCode)
				}
				fmt.Fprintf(&b, "%s session %s %s %s (%s) oom=%t memory %d/%d bytes, up %s, %s\n", c.ID, c.SessionID,
					c.CreatedAt.UTC().Format(time.RFC3339), c.Kind, strings.TrimSpace(how), c.OOM, c.MemoryBytes, c.MemoryLimitBytes,
					(time.Duration(c.UptimeMS) * time.Millisecond).Round(time.Second), c.BrowserVersion)
				if n := len(c.LastMethods); n > 0 {
					fmt.Fprintf(&b, "  last CDP methods: %s\n", strings.Join(c.LastMethods[max(0, n-10):], ", "))
				}
			}
			return result{text: strings.TrimRight(b.String(), "\n")}, nil
		})
}
