// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/contract"
)

type challengesIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
}

func challengeText(c contract.Challenge) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s %s on %s", c.ID, c.Vendor, c.Kind, c.URL)
	if c.Box != nil {
		fmt.Fprintf(&b, " at x=%.0f y=%.0f %.0fx%.0f", c.Box.X, c.Box.Y, c.Box.Width, c.Box.Height)
	}
	b.WriteString("\n")
	return b.String()
}

// challengeTools find the CAPTCHAs and bot challenges on a session's pages
// (docs/stealth.md). OpenBase does not solve them: the agent can click a
// checkbox or wait out an interstitial, else hand the step to a person
// (handoff, then wait_for_human).
func (s *Server) challengeTools() {
	add(s, &sdk.Tool{Name: "list_challenges", Description: "Find the CAPTCHAs and bot challenges (Cloudflare, Turnstile, reCAPTCHA, hCaptcha, DataDome, HUMAN/PerimeterX) on the session's pages now, with where each is on the page and a screenshot. OpenBase does not solve them: click a checkbox or wait out an interstitial, else handoff to a person and wait_for_human.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in challengesIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			list, err := s.d.Sessions.Challenges(ctx, r, true)
			if err != nil {
				return result{}, err
			}
			if len(list) == 0 {
				return textf("no challenges on session %s's pages", r.ID), nil
			}
			var b strings.Builder
			var out result
			shot := map[string]bool{}
			for _, c := range list {
				b.WriteString(challengeText(c))
				if c.Screenshot != "" && !shot[c.TargetID] && len(out.images) < 3 {
					if data, err := base64.StdEncoding.DecodeString(c.Screenshot); err == nil {
						shot[c.TargetID] = true
						out.images = append(out.images, image{data: data, mime: "image/jpeg"})
					}
				}
			}
			b.WriteString("OpenBase does not solve challenges: click a checkbox or wait out an interstitial in the page, else handoff to a person and wait_for_human")
			out.text = b.String()
			return out, nil
		})

}
