// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/inbox"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/tunnel"
	"github.com/afterfault/openbase/internal/visual"
)

type checkIn struct {
	URL         string   `json:"url,omitempty" jsonschema:"page to check; default reloads the current page"`
	Viewports   []string `json:"viewports,omitempty" jsonschema:"mobile, tablet, desktop or WIDTHxHEIGHT (default all three presets)"`
	Screenshots *bool    `json:"screenshots,omitempty" jsonschema:"return a screenshot per viewport (default true)"`
	TimeoutMs   int      `json:"timeoutMs,omitempty" jsonschema:"load timeout per viewport (default 30000)"`
	InTab       bool     `json:"inTab,omitempty" jsonschema:"check in the tab itself instead of a throwaway context (it then ends on the checked page)"`
	SessionID   string   `json:"sessionId,omitempty"`
	Tab         string   `json:"tab,omitempty"`
}

type baselineIn struct {
	Name      string   `json:"name" jsonschema:"baseline set name, like main or checkout-v2"`
	URL       string   `json:"url,omitempty" jsonschema:"page to capture; default the current page"`
	Label     string   `json:"label,omitempty" jsonschema:"what the page is within the set, like home or pricing (default page)"`
	Viewports []string `json:"viewports,omitempty" jsonschema:"default desktop"`
	FullPage  bool     `json:"fullPage,omitempty"`
	Force     bool     `json:"force,omitempty" jsonschema:"save even when the page is an error page, a rate limit, a bot check or a sign-in wall"`
	SessionID string   `json:"sessionId,omitempty"`
	Tab       string   `json:"tab,omitempty"`
}

type compareIn struct {
	Name         string   `json:"name" jsonschema:"baseline set to compare against"`
	URL          string   `json:"url,omitempty" jsonschema:"page to capture; default the current page"`
	Label        string   `json:"label,omitempty" jsonschema:"default page"`
	Viewports    []string `json:"viewports,omitempty" jsonschema:"default every viewport the baseline has for this label"`
	FullPage     bool     `json:"fullPage,omitempty"`
	Tolerance    *int     `json:"tolerance,omitempty" jsonschema:"per-channel difference ignored, 0-255 (default 8)"`
	MaxDiffRatio *float64 `json:"maxDiffRatio,omitempty" jsonschema:"share of differing pixels that still passes (default 0.001)"`
	SessionID    string   `json:"sessionId,omitempty"`
	Tab          string   `json:"tab,omitempty"`
}

type handoffIn struct {
	Message    string `json:"message" jsonschema:"what the person should do, like: log in with your SSO account, then press Done"`
	AllowInput *bool  `json:"allowInput,omitempty" jsonschema:"let the person control the browser (default true); false only lets them watch"`
	TTLSeconds int    `json:"ttlSeconds,omitempty" jsonschema:"link lifetime (default 900, at most 3600)"`
	SessionID  string `json:"sessionId,omitempty"`
}

type waitHumanIn struct {
	HandoffID      string `json:"handoffId,omitempty" jsonschema:"id from handoff; leave it out to wait until a person who took control gives it back"`
	SessionID      string `json:"sessionId,omitempty" jsonschema:"without handoffId: the session (default the current one)"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" jsonschema:"default 600, at most 3600"`
}

type flowStep struct {
	Action         string   `json:"action" jsonschema:"navigate, click, fill, type, press, select, hover, drag, scroll, wait or pause"`
	URL            string   `json:"url,omitempty" jsonschema:"for navigate"`
	Ref            string   `json:"ref,omitempty"`
	Selector       string   `json:"selector,omitempty"`
	Value          string   `json:"value,omitempty" jsonschema:"for fill and select"`
	Text           string   `json:"text,omitempty" jsonschema:"for type; for wait, text to wait for"`
	Key            string   `json:"key,omitempty" jsonschema:"for press"`
	DX             float64  `json:"dx,omitempty" jsonschema:"for drag with no target"`
	DY             float64  `json:"dy,omitempty" jsonschema:"for scroll, and for drag with no target"`
	TargetRef      string   `json:"targetRef,omitempty" jsonschema:"for drag: the drop element's ref"`
	TargetSelector string   `json:"targetSelector,omitempty" jsonschema:"for drag: the drop element's CSS selector"`
	Values         []string `json:"values,omitempty" jsonschema:"for select"`
	Caption        string   `json:"caption,omitempty" jsonschema:"caption shown on screen during this step"`
	HoldMs         int      `json:"holdMs,omitempty" jsonschema:"pause after the step (default 700)"`
	Ms             int      `json:"ms,omitempty" jsonschema:"for wait: milliseconds to wait (at most 30000) instead of a selector or text"`
}

type recordIn struct {
	Steps       []flowStep `json:"steps" jsonschema:"the flow, at most 60 steps"`
	GIF         *bool      `json:"gif,omitempty" jsonschema:"also make a GIF (default true)"`
	Screenshots *bool      `json:"screenshots,omitempty" jsonschema:"save a screenshot after each step (default true)"`
	Width       int        `json:"width,omitempty" jsonschema:"video width at most (default 1280)"`
	SessionID   string     `json:"sessionId,omitempty"`
	Tab         string     `json:"tab,omitempty"`
}

type perfIn struct {
	URL       string `json:"url,omitempty" jsonschema:"page to load; default reloads the current page"`
	SettleMs  int    `json:"settleMs,omitempty" jsonschema:"how long to keep measuring after load (default 3000)"`
	HAR       *bool  `json:"har,omitempty" jsonschema:"save a HAR file of the load (default true)"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type inboxCreateIn struct {
	TTLMinutes int `json:"ttlMinutes,omitempty" jsonschema:"lifetime (default 1440, at most 10080)"`
}

type inboxReadIn struct {
	Inbox           string `json:"inbox" jsonschema:"inbox id or address"`
	WaitSeconds     int    `json:"waitSeconds,omitempty" jsonschema:"wait up to this long for a first message (at most 120)"`
	SubjectContains string `json:"subjectContains,omitempty"`
	Since           string `json:"since,omitempty" jsonschema:"only messages after this RFC 3339 time"`
	Limit           int    `json:"limit,omitempty" jsonschema:"default 5"`
}

type attachIn struct {
	TunnelID  string `json:"tunnelId,omitempty" jsonschema:"tunnel to attach; may be omitted when there is exactly one"`
	SessionID string `json:"sessionId,omitempty"`
	Force     bool   `json:"force,omitempty" jsonschema:"attach to a session another client started"`
}

func viewports(names []string, def []string) ([]browser.Viewport, error) {
	if len(names) == 0 {
		names = def
	}
	var out []browser.Viewport
	seen := map[string]bool{}
	for _, n := range names {
		v, err := browser.ParseViewport(strings.ToLower(strings.TrimSpace(n)))
		if err != nil {
			return nil, err
		}
		if !seen[v.Name] {
			seen[v.Name] = true
			out = append(out, v)
		}
	}
	return out, nil
}

func shotName(label string, v string) string {
	if label == "" {
		label = "page"
	}
	return label + "@" + v
}

// errCheckHeld refuses a check outside the session's browser context while
// safe actions are on in local mode.
var errCheckHeld = errors.New("this session holds unsafe requests for approval (safeActions), and a throwaway browser context is not covered by that: pass inTab=true to check the page in the tab itself")

func (s *Server) devTools() {
	add(s, &sdk.Tool{Name: "check_page", Description: "Load a page at mobile, tablet and desktop sizes and report console errors, exceptions, failed requests, horizontal overflow, low-contrast text and accessibility problems, with a screenshot per size. Each size reports the URL the load ended on and its verdict (ok, http_error, rate_limited, challenge, login_wall), so a redirect to a sign-in page is not mistaken for the page. It runs in a throwaway browser context with a copy of the tab's cookies (and, for the same site, its local storage), so it checks the page as the tab is signed in, and the tab, its cookies and its history stay as they were."},
		func(ctx context.Context, k *call, in checkIn) (result, error) {
			vs, err := viewports(in.Viewports, []string{"mobile", "tablet", "desktop"})
			if err != nil {
				return result{}, err
			}
			var opening browser.Opening // a check in the tab itself loads the page there
			if in.InTab {
				opening = browser.Opening{Tab: in.Tab, URL: in.URL}
			}
			b, err := k.browser(ctx, in.SessionID, opening)
			if err != nil {
				return result{}, err
			}
			// The daemon holds the session's own browser context with the
			// session's settings; a throwaway one gets the person's policy at
			// most, and its held requests are on no list the agent can see.
			if s.local != nil && !in.InTab {
				if eff, _, _ := s.local.safeState(); eff != nil {
					return result{}, errCheckHeld
				}
			}
			timeout := 30 * time.Second
			if in.TimeoutMs > 0 {
				timeout = time.Duration(min(in.TimeoutMs, 120000)) * time.Millisecond
			}
			shots := in.Screenshots == nil || *in.Screenshots
			if err := s.openable(ctx, k, in.URL); err != nil {
				return result{}, err
			}
			reports, err := b.CheckPage(ctx, in.Tab, browser.CheckOptions{InTab: in.InTab, URL: in.URL, Viewports: vs, Screenshot: shots, Timeout: timeout})
			if err != nil {
				return result{}, err
			}
			var res result
			var sb strings.Builder
			total := 0
			for _, r := range reports {
				total += r.Issues()
				fmt.Fprintf(&sb, "%s %dx%d: %d issue(s)", r.Viewport, r.Width, r.Height, r.Issues())
				if r.FinalURL != "" {
					fmt.Fprintf(&sb, "; loaded %s", r.FinalURL)
					if r.Status > 0 {
						fmt.Fprintf(&sb, " (HTTP %d)", r.Status)
					}
					fmt.Fprintf(&sb, ", verdict %s", r.Verdict)
					if r.VerdictReason != "" {
						fmt.Fprintf(&sb, " (%s)", r.VerdictReason)
					}
					if asked := in.URL; asked != "" && strings.TrimSuffix(r.FinalURL, "/") != strings.TrimSuffix(asked, "/") {
						fmt.Fprintf(&sb, "; redirected from %s", asked)
					}
				}
				sb.WriteString("\n")
				if r.Verdict != "" && r.Verdict != browser.VerdictOK {
					fmt.Fprintf(&sb, "  the issues above are for this %s page, not the page asked for\n", r.Verdict)
				}
				if r.Screenshot != nil {
					res.images = append(res.images, image{r.Screenshot, "image/jpeg"})
				}
			}
			if total == 0 {
				sb.WriteString("no issues found\n")
			}
			details, _ := json.Marshal(reports)
			sb.WriteString(clip(string(details), 12000))
			res.text = sb.String()
			return res, nil
		})

	add(s, &sdk.Tool{Name: "visual_baseline_save", Description: "Capture a page and store it in a named visual baseline set (per viewport), replacing that page's earlier shots. Refuses an error page, rate limit, bot check or sign-in wall unless force is set."},
		func(ctx context.Context, k *call, in baselineIn) (result, error) {
			if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 {
				return result{}, errors.New("name must be 1-100 characters")
			}
			vs, err := viewports(in.Viewports, []string{"desktop"})
			if err != nil {
				return result{}, err
			}
			b, err := k.browser(ctx, in.SessionID, browser.Opening{Tab: in.Tab, URL: in.URL})
			if err != nil {
				return result{}, err
			}
			if err := s.openable(ctx, k, in.URL); err != nil {
				return result{}, err
			}
			if k.strict(ctx) {
				return result{}, errStrictShots
			}
			// Every viewport is captured and judged before anything is saved, so
			// a refusal leaves the set as it was.
			pngs := make([][]byte, len(vs))
			for i, v := range vs {
				png, err := b.Capture(ctx, in.Tab, in.URL, v, in.FullPage, true)
				if err != nil {
					return result{}, fmt.Errorf("%s: %w", v.Name, err)
				}
				if err := baselineRefusal(judge(ctx, b, in.Tab, in.URL, 0)); err != nil && !in.Force {
					return result{}, fmt.Errorf("%s: %w", v.Name, err)
				}
				pngs[i] = png
			}
			var shots []store.Shot
			var lines []string
			for i, v := range vs {
				png := pngs[i]
				w, h, err := visual.Size(png)
				if err != nil {
					return result{}, err
				}
				name := shotName(in.Label, v.Name)
				a, err := s.saveArtifact(ctx, k.project.ID, k.session, "screenshot", name+".png", "image/png", bytes.NewReader(png))
				if err != nil {
					return result{}, err
				}
				shots = append(shots, store.Shot{Shot: name, ArtifactID: a.ID, Width: w, Height: h})
				lines = append(lines, fmt.Sprintf("%s %dx%d (artifact %s)", name, w, h, a.ID))
			}
			removed, total, err := s.d.DB.SaveBaseline(ctx, k.project.ID, in.Name, shots)
			if err != nil {
				return result{}, err
			}
			for _, id := range removed {
				if err := s.d.Blobs.Remove(context.WithoutCancel(ctx), id); err != nil {
					s.log.Warn("could not remove a superseded baseline image", "artifact", id, "error", err.Error())
				}
			}
			return textf("baseline %q now has %d shot(s); saved:\n%s", in.Name, total, strings.Join(lines, "\n")), nil
		})

	add(s, &sdk.Tool{Name: "visual_compare", Description: "Capture a page and compare it pixel by pixel with a baseline set. Fails with a diff image (changed pixels in red) when more than maxDiffRatio of pixels differ."},
		func(ctx context.Context, k *call, in compareIn) (result, error) {
			shots, err := s.d.DB.Baseline(ctx, k.project.ID, in.Name)
			if errors.Is(err, contract.ErrNotFound) {
				return result{}, fmt.Errorf("no baseline named %q; save one with visual_baseline_save", in.Name)
			}
			if err != nil {
				return result{}, err
			}
			label := in.Label
			if label == "" {
				label = "page"
			}
			var names []string
			for _, sh := range shots {
				if l, v, ok := strings.Cut(sh.Shot, "@"); ok && l == label {
					names = append(names, v)
				}
			}
			if len(names) == 0 {
				return result{}, fmt.Errorf("baseline %q has no shots labelled %q", in.Name, label)
			}
			vs, err := viewports(in.Viewports, names)
			if err != nil {
				return result{}, err
			}
			tol := 8
			if in.Tolerance != nil {
				tol = *in.Tolerance
			}
			if tol < 0 || tol > 255 {
				return result{}, errors.New("tolerance must be 0-255")
			}
			maxRatio := 0.001
			if in.MaxDiffRatio != nil {
				maxRatio = *in.MaxDiffRatio
			}
			if err := s.openable(ctx, k, in.URL); err != nil {
				return result{}, err
			}
			b, err := k.browser(ctx, in.SessionID, browser.Opening{Tab: in.Tab, URL: in.URL})
			if err != nil {
				return result{}, err
			}
			var res result
			var sb strings.Builder
			failed := 0
			for _, v := range vs {
				name := shotName(label, v.Name)
				i := slices.IndexFunc(shots, func(x store.Shot) bool { return x.Shot == name })
				if i < 0 {
					return result{}, fmt.Errorf("baseline %q has no %s shot", in.Name, name)
				}
				base, err := s.readArtifact(ctx, shots[i].ArtifactID)
				if err != nil {
					return result{}, fmt.Errorf("baseline %s: %w", name, err)
				}
				cur, err := b.Capture(ctx, in.Tab, in.URL, v, in.FullPage, true)
				if err != nil {
					return result{}, fmt.Errorf("%s: %w", v.Name, err)
				}
				r, diff, err := visual.ComparePNG(base, cur, uint8(tol))
				if err != nil {
					return result{}, err
				}
				pass := !r.SizeChanged && r.Ratio <= maxRatio
				verdict := "pass"
				if !pass {
					verdict = "FAIL"
					failed++
				}
				fmt.Fprintf(&sb, "%s %s: %d of %d pixels differ (%.4f%%)", name, verdict, r.DiffPixels, r.Width*r.Height, r.Ratio*100)
				if r.SizeChanged {
					sw, sh, _ := visual.Size(base)
					cw, ch, _ := visual.Size(cur)
					fmt.Fprintf(&sb, ", size changed from %dx%d to %dx%d", sw, sh, cw, ch)
				}
				if r.DiffPixels > 0 {
					fmt.Fprintf(&sb, ", changes within x=%d..%d y=%d..%d", r.Bounds.Min.X, r.Bounds.Max.X, r.Bounds.Min.Y, r.Bounds.Max.Y)
					if !k.strict(ctx) {
						a, err := s.saveArtifact(ctx, k.project.ID, k.session, "diff", name+"-diff.png", "image/png", bytes.NewReader(diff))
						if err != nil {
							return result{}, err
						}
						fmt.Fprintf(&sb, "\n  diff image: %s", s.d.API.ArtifactURL(a.ID))
					}
					if !pass {
						res.images = append(res.images, image{diff, "image/png"})
					}
				}
				sb.WriteString("\n")
			}
			if failed == 0 {
				fmt.Fprintf(&sb, "all %d shot(s) match baseline %q", len(vs), in.Name)
			} else {
				fmt.Fprintf(&sb, "%d of %d shot(s) differ from baseline %q (tolerance %d, maxDiffRatio %g); if the change is intended, save a new baseline", failed, len(vs), in.Name, tol, maxRatio)
			}
			res.text = sb.String()
			return res, nil
		})

	add(s, &sdk.Tool{Name: "handoff", Description: "Create a time-limited link a person can open to watch the session and take over (log in, solve a CAPTCHA, approve something). Show the person the link in your reply, then call wait_for_human."},
		func(ctx context.Context, k *call, in handoffIn) (result, error) {
			if strings.TrimSpace(in.Message) == "" || len(in.Message) > 2000 {
				return result{}, errors.New("message must be 1-2000 characters")
			}
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			ttl := 15 * time.Minute
			if in.TTLSeconds > 0 {
				ttl = time.Duration(min(max(in.TTLSeconds, 60), 3600)) * time.Second
			}
			h, link, err := s.d.API.CreateHandoff(ctx, store.Handoff{ProjectID: k.project.ID, SessionID: r.ID, Message: in.Message, AllowInput: in.AllowInput == nil || *in.AllowInput, ByAgent: true}, ttl)
			if err != nil {
				return result{}, err
			}
			return textf("%s\n\n%s", link, handoffNext(h.ID, h.AllowInput, h.ExpiresAt)), nil
		})

	add(s, &sdk.Tool{Name: "wait_for_human", Description: "Wait until the person presses Done on a handoff link, or the timeout passes. Returns their note. Without handoffId, waits until a person who took control of the browser gives it back."},
		func(ctx context.Context, k *call, in waitHumanIn) (result, error) {
			timeout := 10 * time.Minute
			if in.TimeoutSeconds > 0 {
				timeout = time.Duration(min(in.TimeoutSeconds, 3600)) * time.Second
			}
			if strings.HasPrefix(k.keyID(), store.OAuthMCPKey("")) {
				timeout = min(timeout, assistantWait)
			}
			if in.HandoffID == "" {
				return s.waitControl(ctx, k, in.SessionID, timeout)
			}
			h, err := s.d.DB.Handoff(ctx, k.project.ID, in.HandoffID)
			if err != nil {
				return result{}, err
			}
			k.session = h.SessionID
			defer k.hold(ctx, h.SessionID)()
			start := time.Now()
			deadline := start.Add(timeout)
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			lastProgress := start
			for {
				if h.DoneAt != nil {
					note := h.Note
					if note == "" {
						note = "(no note)"
					}
					return result{text: fmt.Sprintf("the person pressed Done at %s after %s; note: %s\ncontinue with snapshot to see the page", h.DoneAt.UTC().Format(time.RFC3339), time.Since(start).Round(time.Second), note), step: true}, nil
				}
				now := time.Now()
				if now.After(h.ExpiresAt) {
					return result{}, fmt.Errorf("handoff %s expired at %s before anyone pressed Done; create a new one with handoff", h.ID, h.ExpiresAt.UTC().Format(time.RFC3339))
				}
				if now.After(deadline) {
					return result{}, fmt.Errorf("no one pressed Done within %s; the link stays valid until %s, call wait_for_human again to keep waiting", timeout, h.ExpiresAt.UTC().Format(time.RFC3339))
				}
				if tok := k.req.Params.GetProgressToken(); tok != nil && now.Sub(lastProgress) >= 10*time.Second {
					lastProgress = now
					_ = k.req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: tok, Progress: now.Sub(start).Seconds(), Total: timeout.Seconds(), Message: "waiting for the person to press Done"})
				}
				select {
				case <-ctx.Done():
					return result{}, ctx.Err()
				case <-tick.C:
				}
				if h, err = s.d.DB.Handoff(ctx, k.project.ID, h.ID); err != nil {
					return result{}, err
				}
			}
		})

	add(s, &sdk.Tool{Name: "record_flow", Description: "Run a flow of steps while recording it, with optional on-screen captions. Returns links to an MP4, a GIF and a screenshot per step."},
		func(ctx context.Context, k *call, in recordIn) (result, error) {
			return s.recordFlow(ctx, k, in)
		})

	add(s, &sdk.Tool{Name: "perf_trace", Description: "Load a page and measure TTFB, FCP, LCP, CLS, long tasks and transfer size; saves a HAR file of every request (no request bodies; timings only under the strict privacy setting)."},
		func(ctx context.Context, k *call, in perfIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID, browser.Opening{Tab: in.Tab, URL: in.URL})
			if err != nil {
				return result{}, err
			}
			settle := 3 * time.Second
			if in.SettleMs > 0 {
				settle = time.Duration(min(in.SettleMs, 30000)) * time.Millisecond
			}
			if err := s.openable(ctx, k, in.URL); err != nil {
				return result{}, err
			}
			m, reqs, err := b.Trace(ctx, in.Tab, in.URL, settle)
			if err != nil {
				return result{}, err
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "TTFB %.0fms, FCP %.0fms, LCP %.0fms, CLS %.3f, DOMContentLoaded %.0fms, load %.0fms\nlong tasks %d (longest %.0fms, blocking %.0fms), %d requests, %d bytes, %d failed\n",
				m.TTFB, m.FCP, m.LCP, m.CLS, m.DOMContentLoaded, m.Load, m.LongTasks, m.LongestTask, m.TotalBlockingTime, m.Requests, m.TransferBytes, m.FailedRequests)
			slow := slices.Clone(reqs)
			slices.SortFunc(slow, func(a, b browser.Request) int { return int(b.DurationMs - a.DurationMs) })
			for i, r := range slow {
				if i == 5 {
					break
				}
				fmt.Fprintf(&sb, "slow: %.0fms %s %d %s\n", r.DurationMs, r.Method, r.Status, clip(r.URL, 200))
			}
			if in.HAR == nil || *in.HAR {
				// The strict setting keeps timings only: no headers, query
				// strings or bodies. Request bodies are never stored.
				detail := browser.HARStandard
				if k.strict(ctx) {
					detail = browser.HARTimings
				}
				har, err := json.Marshal(browser.HAR(reqs, "Chromium", detail))
				if err != nil {
					return result{}, err
				}
				a, err := s.saveArtifact(ctx, k.project.ID, k.session, "har", "trace.har", "application/json", bytes.NewReader(har))
				if err != nil {
					return result{}, err
				}
				fmt.Fprintf(&sb, "HAR: %s", s.d.API.ArtifactURL(a.ID))
			}
			return result{text: strings.TrimRight(sb.String(), "\n"), step: true}, nil
		})

	if s.d.Inbox != nil {
		add(s, &sdk.Tool{Name: "inbox_create", Description: inboxDescription(s.d.Config.InboxDomain)},
			func(ctx context.Context, k *call, in inboxCreateIn) (result, error) {
				ttl := time.Duration(0)
				if in.TTLMinutes > 0 {
					ttl = time.Duration(in.TTLMinutes) * time.Minute
				}
				ib, err := s.d.Inbox.Create(ctx, k.project.ID, ttl)
				if err != nil {
					return result{}, err
				}
				return textf("address: %s\ninbox id: %s, expires %s", ib.Address, ib.ID, ib.ExpiresAt.UTC().Format(time.RFC3339)), nil
			})

		add(s, &sdk.Tool{Name: "inbox_messages", Description: "Read mail sent to a test inbox, newest first, with the links in each message. waitSeconds waits for mail to arrive.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
			func(ctx context.Context, k *call, in inboxReadIn) (result, error) {
				q := inbox.Query{Wait: time.Duration(min(max(in.WaitSeconds, 0), 120)) * time.Second, SubjectContains: in.SubjectContains, Limit: in.Limit, Newest: true}
				if q.Limit <= 0 {
					q.Limit = 5
				}
				if in.Since != "" {
					t, err := time.Parse(time.RFC3339, in.Since)
					if err != nil {
						return result{}, errors.New("since must be an RFC 3339 time, like 2026-01-02T15:04:05Z")
					}
					q.Since = t
				}
				msgs, err := s.d.Inbox.Messages(ctx, k.project.ID, in.Inbox, q)
				if err != nil {
					return result{}, err
				}
				if len(msgs) == 0 {
					return textf("no messages yet; pass waitSeconds to wait for one"), nil
				}
				var sb strings.Builder
				for _, m := range msgs {
					fmt.Fprintf(&sb, "message %s at %s\nfrom: %s\nsubject: %s\n", m.ID, m.ReceivedAt.UTC().Format(time.RFC3339), m.From, m.Subject)
					for i, l := range m.Links {
						if i == 15 {
							fmt.Fprintf(&sb, "… %d more links\n", len(m.Links)-15)
							break
						}
						fmt.Fprintf(&sb, "link: %s\n", l)
					}
					fmt.Fprintf(&sb, "%s\n\n", clip(strings.TrimSpace(m.Text), 2000))
				}
				return result{text: strings.TrimRight(sb.String(), "\n")}, nil
			})
	}

	if s.d.Tunnels != nil {
		add(s, &sdk.Tool{Name: "tunnels_list", Description: "List developer tunnels (from 'openbase tunnel <port>') open for this project.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, k *call, _ struct{}) (result, error) {
				list := s.d.Tunnels.List(k.project.ID, k.keyID())
				if len(list) == 0 {
					return textf("no tunnels; call tunnel_open with the dev server's port, or run 'openbase tunnel <port>' on the machine with the dev server"), nil
				}
				var sb strings.Builder
				for _, t := range list {
					note := ""
					if !t.Attachable {
						note = " (opened by another API key without --share; you cannot attach it)"
					}
					fmt.Fprintf(&sb, "%s %s port %d attached to %d session(s)%s\n", t.ID, t.Name, t.Port, len(t.Attached), note)
				}
				return result{text: strings.TrimRight(sb.String(), "\n")}, nil
			})

		add(s, &sdk.Tool{Name: "tunnel_attach", Description: "Make a developer tunnel reachable in a session as http://localhost:<port>."},
			func(ctx context.Context, k *call, in attachIn) (result, error) {
				r, err := k.sessionFor(ctx, in.SessionID, "tunnel_attach", in.Force)
				if err != nil {
					return result{}, err
				}
				id := in.TunnelID
				if id == "" {
					list := slices.DeleteFunc(s.d.Tunnels.List(k.project.ID, k.keyID()), func(t tunnel.Info) bool { return !t.Attachable })
					if len(list) != 1 {
						return result{}, fmt.Errorf("%d tunnels you can attach are open; pass tunnelId (tunnels_list shows them)", len(list))
					}
					id = list[0].ID
				}
				t, err := s.d.Tunnels.Attach(ctx, k.project.ID, k.keyID(), id, r.ID)
				if err != nil {
					return result{}, err
				}
				return textf("tunnel %s attached: open http://localhost:%d in session %s", t.ID, t.Port, r.ID), nil
			})
	}
}

// caption shows (or with empty text, removes) a caption bar over the page.
const captionJS = `((t) => {
  let el = document.getElementById("__openbase_caption");
  if (!t) { if (el) el.remove(); return true; }
  if (!el) {
    el = document.createElement("div");
    el.id = "__openbase_caption";
    el.style.cssText = "position:fixed;left:50%;bottom:24px;transform:translateX(-50%);z-index:2147483647;max-width:80vw;padding:10px 16px;background:#111;color:#fff;font:500 18px/1.35 system-ui,sans-serif;border-radius:6px;pointer-events:none;text-align:center";
    (document.body || document.documentElement).appendChild(el);
  }
  el.textContent = t;
  return true;
})(CAPTION)`

func (s *Server) recordFlow(ctx context.Context, k *call, in recordIn) (result, error) {
	if len(in.Steps) == 0 || len(in.Steps) > 60 {
		return result{}, errors.New("pass 1-60 steps")
	}
	var opening browser.Opening // a flow that starts by opening a page replaces the tab's
	if in.Steps[0].Action == "navigate" {
		opening = browser.Opening{Tab: in.Tab, URL: in.Steps[0].URL}
	}
	r, b, pending, err := k.browserSession(ctx, in.SessionID, opening)
	if err != nil {
		return result{}, err
	}
	// In a safe-action session each step runs under the hold watcher
	// (holds.go): the flow stops at the first page load that gets held.
	safe := r.Observe.SafeActions != nil
	known := actionIDs(pending)
	var held []contract.Action
	stoppedAt := -1
	var stepErr error // what the step that got its page load held reported
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "openbase-flow-")
	if err != nil {
		return result{}, err
	}
	keepDir := false // finishHeld removes it
	defer func() {
		if !keepDir {
			_ = os.RemoveAll(dir)
		}
	}()
	width := in.Width
	if width <= 0 {
		width = 1280
	}
	if k.strict(ctx) {
		return result{}, errStrictShots
	}
	rec, err := b.StartRecording(ctx, in.Tab, dir, min(max(width, 320), 1920), 3000, true)
	if err != nil {
		return result{}, err
	}
	stopped := false
	defer func() {
		if stopped {
			return
		}
		if slices.ContainsFunc(held, blocksPage) {
			_, _ = rec.StopUnresponsive(context.WithoutCancel(ctx))
		} else {
			_, _ = rec.Stop(context.WithoutCancel(ctx))
		}
	}()
	caption := func(text string) {
		_, _ = b.Evaluate(ctx, in.Tab, strings.Replace(captionJS, "CAPTION", jsonText(text), 1))
	}
	saveShots := in.Screenshots == nil || *in.Screenshots
	var shots []string
	_ = rec.Mark(ctx)
	for i, st := range in.Steps {
		if st.Caption != "" {
			caption(st.Caption)
			_ = rec.Mark(ctx)
		}
		step := func(ctx context.Context) error {
			navs := b.Navs(in.Tab)
			if err := s.flowStep(ctx, k, b, in.Tab, st); err != nil {
				return err
			}
			_ = b.Settle(ctx, in.Tab, navs, 10*time.Second)
			return nil
		}
		var err error
		blocked := false
		if safe {
			var got []contract.Action
			got, blocked, err = s.watchHolds(ctx, r, known, step)
			for _, a := range got {
				known[a.ID] = true
			}
			held = append(held, got...)
			k.c.track(r.ID, got...)
			if !blocked && slices.ContainsFunc(got, blocksPage) {
				// The step got its page load held, which stops the page
				// whatever the step then said (even when it finished just
				// before the hold showed up): the flow stops there.
				stepErr, blocked, err = err, true, nil
			}
		} else {
			err = step(ctx)
		}
		if err != nil || blocked {
			// Steps not reached were never checked for secret fields: mask
			// what they would have typed.
			for _, rest := range in.Steps[i:] {
				if rest.Action == "fill" || rest.Action == "type" {
					k.secrets = append(k.secrets, rest.Value, rest.Text)
				}
			}
		}
		if err != nil {
			err = fmt.Errorf("step %d (%s): %w", i+1, st.Action, err)
			if len(held) > 0 {
				return result{text: heldText(held, time.Now()) + "\n" + describe(err)}, nil
			}
			return result{}, err
		}
		if blocked {
			stoppedAt = i
			break
		}
		if st.Caption != "" {
			caption(st.Caption) // a navigation drops the caption
		}
		_ = rec.Mark(ctx)
		hold := 700
		if st.HoldMs > 0 {
			hold = min(st.HoldMs, 10000)
		}
		select {
		case <-ctx.Done():
			return result{}, ctx.Err()
		case <-time.After(time.Duration(hold) * time.Millisecond):
		}
		if saveShots {
			img, err := b.Screenshot(ctx, in.Tab, browser.ScreenshotOptions{Format: "jpeg", Quality: 70, Mask: true})
			if err == nil {
				a, err := s.saveArtifact(ctx, k.project.ID, k.session, "screenshot", fmt.Sprintf("step-%02d.jpg", i+1), "image/jpeg", bytes.NewReader(img))
				if err != nil {
					return result{}, err
				}
				shots = append(shots, fmt.Sprintf("step %d: %s", i+1, s.d.API.ArtifactURL(a.ID)))
			}
		}
		_ = rec.Mark(ctx)
	}
	if safe && stoppedAt < 0 {
		// The last step's page load can be held after its watch ended
		// (a form posted from a timer): stopping the recording would then
		// wait on the frozen page.
		if got := s.heldSince(ctx, r, known); slices.ContainsFunc(got, blocksPage) {
			held = append(held, got...)
			k.c.track(r.ID, got...)
			stoppedAt = len(in.Steps) - 1
		}
	}
	if stoppedAt >= 0 {
		// The agent must hear about the hold while it can still decide it.
		// Stopping the frozen page's screencast and encoding the video take
		// seconds, more than a short hold timeout on a busy host, so they
		// run after the call returns and the next call to the session
		// reports the video.
		stopped, keepDir = true, true
		go s.finishHeld(context.WithoutCancel(ctx), k, rec, dir, time.Now(), in.GIF == nil || *in.GIF)
		st := in.Steps[stoppedAt]
		text := fmt.Sprintf("%s\nrecorded %d of %d steps: step %d (%s) got a page load held, so the flow stopped there", heldText(held, time.Now()), stoppedAt, len(in.Steps), stoppedAt+1, st.Action)
		if stepErr != nil {
			text += " (the step reported: " + describe(stepErr) + ")"
		}
		text += "\nthe video is still being saved: your next call to this session gives its links"
		if len(shots) > 0 {
			text += "\n" + strings.Join(shots, "\n")
		}
		return result{text: text}, nil
	}
	var frames []browser.Frame
	caption("")
	frames, err = rec.Stop(ctx)
	stopped = true
	if err != nil {
		return result{}, err
	}
	if len(frames) == 0 {
		return result{}, errors.New("the recording captured no frames")
	}
	clip, err := s.saveClip(ctx, k, dir, frames, in.GIF == nil || *in.GIF)
	if err != nil {
		return result{}, err
	}
	var sb strings.Builder
	if len(held) > 0 {
		sb.WriteString(heldText(held, time.Now()) + "\n")
	}
	fmt.Fprintf(&sb, "recorded %d step(s), %s", len(in.Steps), clip)
	for _, l := range shots {
		sb.WriteString(l + "\n")
	}
	return result{text: strings.TrimRight(sb.String(), "\n")}, nil
}

// finishHeld stops the recording of a flow that stopped at a held page
// load, saves its video and leaves the links for the connection's next call
// to the session. It runs after record_flow has returned, and removes dir.
func (s *Server) finishHeld(ctx context.Context, k *call, rec *browser.Recording, dir string, heldAt time.Time, gif bool) {
	defer func() { _ = os.RemoveAll(dir) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	const what = "record_flow video of the flow up to the held page load"
	// The held page answers nothing until the decision: keep what was
	// recorded up to it, if the recorder still stops.
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	frames, err := rec.StopUnresponsive(sctx)
	scancel()
	// Frames from after the hold show what the decision did, not the flow.
	if i := slices.IndexFunc(frames, func(f browser.Frame) bool { return f.At.After(heldAt.Add(time.Second)) }); i > 0 {
		frames = frames[:i]
	}
	if err != nil || len(frames) == 0 {
		k.c.later(k.session, what+": none was saved, the recording did not stop")
		return
	}
	clip, err := s.saveClip(ctx, k, dir, frames, gif)
	if err != nil {
		k.c.later(k.session, what+": none was saved: "+describe(err))
		return
	}
	k.c.later(k.session, what+": "+strings.TrimRight(clip, "\n"))
}

// saveClip encodes a recording's frames to an MP4 (and a GIF) and saves
// them as artifacts. It returns the frame count and duration, then a line
// per file.
func (s *Server) saveClip(ctx context.Context, k *call, dir string, frames []browser.Frame, gif bool) (string, error) {
	stamps := make([]float64, len(frames))
	for i, f := range frames {
		stamps[i] = float64(f.At.Sub(frames[0].At).Milliseconds())
		if i > 0 && stamps[i] < stamps[i-1] {
			stamps[i] = stamps[i-1]
		}
	}
	if err := s.d.Sessions.EncodeClip(ctx, dir, stamps, gif); err != nil {
		return "", err
	}
	var sb strings.Builder
	dur := time.Duration(stamps[len(stamps)-1]) * time.Millisecond
	fmt.Fprintf(&sb, "%d frames, %s\n", len(frames), dur.Round(100*time.Millisecond))
	outputs := []struct{ file, kind, mime string }{{"flow.mp4", "video", "video/mp4"}}
	if gif {
		outputs = append(outputs, struct{ file, kind, mime string }{"flow.gif", "gif", "image/gif"})
	}
	for _, o := range outputs {
		f, err := os.Open(filepath.Join(dir, o.file)) // #nosec G304 -- our temp dir
		if err != nil {
			return "", err
		}
		a, err := s.saveArtifact(ctx, k.project.ID, k.session, o.kind, o.file, o.mime, f)
		_ = f.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "%s (%d KB): %s\n", o.file, a.Size/1024, s.d.API.ArtifactURL(a.ID)+"&download=1")
	}
	return sb.String(), nil
}

func (s *Server) flowStep(ctx context.Context, k *call, b *browser.Browser, tab string, st flowStep) error {
	t := browser.Target{Ref: st.Ref, Selector: st.Selector}
	need := func() error {
		if st.Ref == "" && st.Selector == "" {
			return errors.New("needs ref or selector")
		}
		return nil
	}
	switch st.Action {
	case "navigate":
		if st.URL == "" {
			return errors.New("needs url")
		}
		if err := s.openable(ctx, k, st.URL); err != nil {
			return err
		}
		_, err := b.Navigate(ctx, tab, st.URL, 30*time.Second)
		return err
	case "click":
		if err := need(); err != nil {
			return err
		}
		return b.Click(ctx, tab, t, browser.ClickOptions{})
	case "hover":
		if err := need(); err != nil {
			return err
		}
		return b.Hover(ctx, tab, t)
	case "drag":
		if err := need(); err != nil {
			return err
		}
		_, err := b.Drag(ctx, tab, t, browser.DragOptions{Target: browser.Target{Ref: st.TargetRef, Selector: st.TargetSelector}, DX: st.DX, DY: st.DY})
		return err
	case "fill":
		if err := need(); err != nil {
			return err
		}
		k.typed(ctx, b, tab, t, st.Value)
		k.describeTarget(ctx, b, tab, t, &st.Value)
		return b.Fill(ctx, tab, t, st.Value)
	case "type":
		if err := need(); err != nil {
			return err
		}
		k.typed(ctx, b, tab, t, st.Text)
		k.describeTarget(ctx, b, tab, t, &st.Text)
		return b.Type(ctx, tab, t, st.Text, false)
	case "press":
		if st.Key == "" {
			return errors.New("needs key")
		}
		var pt browser.Target
		if st.Ref != "" || st.Selector != "" {
			pt = t
		}
		return b.Press(ctx, tab, pt, st.Key)
	case "select":
		if err := need(); err != nil {
			return err
		}
		vals := st.Values
		if len(vals) == 0 && st.Value != "" {
			vals = []string{st.Value}
		}
		_, err := b.Select(ctx, tab, t, vals)
		return err
	case "scroll":
		dy := st.DY
		if dy == 0 && st.Ref == "" && st.Selector == "" {
			dy = 600
		}
		_, err := b.Scroll(ctx, tab, t, 0, dy)
		return err
	case "wait":
		if st.Ms > 0 && st.Selector == "" && st.Text == "" {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(min(st.Ms, 30000)) * time.Millisecond):
			}
			return nil
		}
		o := browser.WaitOptions{Selector: st.Selector, Text: st.Text, Timeout: 15 * time.Second}
		if st.Selector == "" && st.Text == "" {
			o.NetworkIdle = true
		}
		_, err := b.Wait(ctx, tab, o)
		return err
	case "pause":
		return nil
	}
	return fmt.Errorf("unknown action %q", st.Action)
}

// assistantWait is the longest wait_for_human waits for a hosted assistant,
// which gives up on a tool call after a few minutes (Claude: 240 seconds)
// and would never see a later answer. The result says to call it again.
const assistantWait = 200 * time.Second

// handoffNext is what a handoff result says after the link, which comes
// first on a line of its own: people often see only the agent's reply, not
// its tool results, so the agent is told to put the link there.
func handoffNext(id string, input bool, expires time.Time) string {
	can := map[bool]string{true: "control the browser", false: "watch the browser"}[input]
	return fmt.Sprintf("Show the person the link above in your reply, as a clickable link on its own line, with one sentence on what to do there: they reach the browser only through it. Anyone with the link can %s until %s.\nThen call wait_for_human handoffId=%s (handoff %s).",
		can, expires.UTC().Format(time.RFC3339), id, id)
}
