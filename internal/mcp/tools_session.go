// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

type sessionIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
}

type createIn struct {
	ContextID       string         `json:"contextId,omitempty" jsonschema:"browser context (cookies, storage, logins) to load: its id or name; with persistContext a new name creates it"`
	PersistContext  bool           `json:"persistContext,omitempty" jsonschema:"save the context back when the session ends"`
	Viewport        string         `json:"viewport,omitempty" jsonschema:"mobile, tablet, desktop or WIDTHxHEIGHT (default 1280x800)"`
	TimeoutSeconds  int            `json:"timeoutSeconds,omitempty" jsonschema:"idle timeout in seconds, 60 to 21600 (a value outside is clamped): the session ends this long after its last tool call (default 1800; session_extend changes it)"`
	KeepAlive       *bool          `json:"keepAlive,omitempty" jsonschema:"keep running with no CDP client attached (default true)"`
	RecordSession   *bool          `json:"recordSession,omitempty" jsonschema:"record the session (default true)"`
	Proxies         any            `json:"proxies,omitempty" jsonschema:"proxies, as in POST /v1/sessions: true or a list of proxy objects"`
	ResourceMapID   string         `json:"resourceMapId,omitempty" jsonschema:"answer the browser's requests from this stored resource map (see resourceMapMode)"`
	ResourceMapMode string         `json:"resourceMapMode,omitempty" jsonschema:"strict (unmapped requests fail), passthrough (unmapped requests go to the network) or record (capture responses for a new map; no resourceMapId)"`
	WireTiming      bool           `json:"wireTiming,omitempty" jsonschema:"record per-phase network timing for explain_slow"`
	StatsTimeline   bool           `json:"statsTimeline,omitempty" jsonschema:"sample browser memory, JS heap, CPU and open tabs every second"`
	SafeActions     map[string]any `json:"safeActions,omitempty" jsonschema:"hold state-changing requests (form posts, purchases, sends) for a decision: {mode: hold or block, rules, timeoutMs, onTimeout, mcpApprove (lets decide_action approve; off by default)}; see list_pending_actions"`
	Stealth         *bool          `json:"stealth,omitempty" jsonschema:"look like the person's own browser, not a headless default (docs/stealth.md); default: the project's setting, which is on for a personal context or mode personal"`
	Mode            string         `json:"mode,omitempty" jsonschema:"personal (a person's own browsing: stealth by default) or automation (never stealth by default)"`
	HumanInput      bool           `json:"humanInput,omitempty" jsonschema:"pace typing, clicks and scrolls like a person's"`
	Passkeys        bool           `json:"passkeys,omitempty" jsonschema:"relay the pages' passkey requests to a person who takes control (handoff), who answers them with their own authenticator (docs/passkeys.md)"`
	Audio           bool           `json:"audio,omitempty" jsonschema:"give the browser a virtual speaker and microphone: pages play sound and get the microphone without a prompt; see audio_record and audio_play"`
	Camera          bool           `json:"camera,omitempty" jsonschema:"give the browser a camera that shows what camera_set sends it; see permissions_grant"`
	Options         map[string]any `json:"options,omitempty" jsonschema:"any other POST /v1/sessions fields"`
}

type listIn struct {
	Status string `json:"status,omitempty" jsonschema:"RUNNING, PENDING, COMPLETED, ERROR or TIMED_OUT (default all)"`
	All    bool   `json:"all,omitempty" jsonschema:"also list sessions other clients and keys of the project started"`
}

type useIn struct {
	SessionID string `json:"sessionId" jsonschema:"session to make current"`
	Force     bool   `json:"force,omitempty" jsonschema:"use a session another client started"`
}

// stealthSettings adds the stealth fields to the session's browserSettings.
func (in createIn) stealthSettings(bs map[string]any) {
	if in.Stealth != nil {
		bs["stealth"] = *in.Stealth
	}
	if in.Mode != "" {
		bs["mode"] = in.Mode
	}
	if in.HumanInput {
		bs["humanInput"] = true
	}
	if in.Passkeys {
		bs["passkeys"] = true
	}
}

func (s *Server) sessionTools() {
	add(s, &sdk.Tool{Name: "session_create", Description: "Start a cloud browser session and make it current for this MCP connection. Returns its id, plus the CDP connect URL when the project enables evaluate; live_view gives a link to watch it.", Meta: uiMeta(liveAppURI)},
		func(ctx context.Context, k *call, in createIn) (result, error) {
			body := map[string]any{}
			for key, v := range in.Options {
				body[key] = v
			}
			bs, _ := body["browserSettings"].(map[string]any)
			if bs == nil {
				bs = map[string]any{}
			}
			contextID := ""
			if in.ContextID != "" {
				var err error
				if contextID, err = s.contextID(ctx, k.project.ID, in.ContextID, in.PersistContext); err != nil {
					return result{}, err
				}
				bs["context"] = map[string]any{"id": contextID, "persist": in.PersistContext}
			}
			if in.Viewport != "" {
				v, err := browser.ParseViewport(in.Viewport)
				if err != nil {
					return result{}, err
				}
				bs["viewport"] = map[string]any{"width": v.Width, "height": v.Height}
			}
			if in.RecordSession != nil {
				bs["recordSession"] = *in.RecordSession
			}
			if in.ResourceMapID != "" || in.ResourceMapMode != "" {
				mode := in.ResourceMapMode
				if mode == "" {
					mode = "strict"
				}
				bs["resourceMap"] = map[string]any{"id": in.ResourceMapID, "mode": mode}
			}
			if in.WireTiming {
				bs["wireTiming"] = true
			}
			if in.StatsTimeline {
				bs["statsTimeline"] = true
			}
			if in.SafeActions != nil {
				bs["safeActions"] = in.SafeActions
			}
			if in.Audio {
				bs["audio"] = true
			}
			if in.Camera {
				bs["camera"] = true
			}
			in.stealthSettings(bs)
			if len(bs) > 0 {
				body["browserSettings"] = bs
			}
			window, clamped := clampWindow(cmpOr(in.TimeoutSeconds, defaultIdleWindow), "timeoutSeconds")
			if _, set := body["timeout"]; !set {
				body["timeout"] = window
			}
			// An audio or camera session may be in a call between tool calls,
			// so it does not sleep.
			if _, set := body["idleTimeoutSec"]; !set && idleSleep(s.d.Config) && !in.Audio && !in.Camera {
				body["idleTimeoutSec"] = sandboxSleepSec
			}
			body["keepAlive"] = in.KeepAlive == nil || *in.KeepAlive
			if in.Proxies != nil {
				body["proxies"] = in.Proxies
			}
			raw, _ := json.Marshal(body)
			r, err := createRetrying(ctx, func() (store.Session, error) { return s.d.API.CreateSession(ctx, k.project, raw, k.c.key, k.c.label) })
			if in.ContextID != "" && errors.Is(err, store.ErrContextInUse) {
				err = k.contextHeld(ctx, in.ContextID, contextID)
			}
			if err != nil {
				return result{}, err
			}
			k.c.mu.Lock()
			prev := k.c.session
			k.c.mu.Unlock()
			k.use(ctx, r.ID)
			if err := s.d.DB.AddMCPStarted(ctx, k.c.id, r.ID); err != nil {
				s.log.Warn("could not record the session an MCP connection created; it will not be released when the connection ends", "session", r.ID, "error", err.Error())
			}
			if _, set := in.Options["timeout"]; !set {
				// Ends on inactivity: each tool call moves the end forward.
				if r.ExpiresAt, err = s.d.DB.ExtendSession(ctx, k.project.ID, r.ID, window, true); err != nil {
					return result{}, err
				}
			}
			k.embed = true
			connect, _, _ := s.d.API.Links(r)
			// The live view link is long and signed; live_view gives it when a
			// person needs it.
			text := fmt.Sprintf("session %s %s (now current on this connection), ends %s unless used: each tool call keeps it %d s more\nlive view: call live_view for a link", r.ID, r.Status, r.ExpiresAt.UTC().Format(time.RFC3339), window)
			if _, set := in.Options["timeout"]; set {
				text = fmt.Sprintf("session %s %s (now current on this connection), expires %s (fixed lifetime; session_extend moves it)\nlive view: call live_view for a link", r.ID, r.Status, r.ExpiresAt.UTC().Format(time.RFC3339))
			}
			if clamped != "" {
				text += "\n" + clamped
			}
			if prev != "" && prev != r.ID {
				text += fmt.Sprintf("\nsession %s was current before and keeps running; calls without sessionId now go to %s, so pass sessionId when you drive several sessions", prev, r.ID)
			}
			// A CDP connection can run any script, so it is offered over MCP
			// only where evaluate is on. Key holders can still get it from
			// the REST API.
			on, err := s.d.DB.MCPEvaluate(ctx, k.project.ID)
			if err != nil {
				return result{}, err
			}
			if on {
				text += "\nCDP connect URL (Playwright connectOverCDP, Puppeteer connect): " + connect
			}
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "sessions_list", Description: "List the sessions this client started, newest first (at most 20); all=true lists every session of the project, with who started it.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in listIn) (result, error) {
			list, err := s.d.DB.List(ctx, k.project.ID, strings.ToUpper(in.Status))
			if err != nil {
				return result{}, err
			}
			k.c.mu.Lock()
			current := k.c.session
			used := maps.Clone(k.c.owned)
			k.c.mu.Unlock()
			others := 0
			if !in.All {
				list = slices.DeleteFunc(list, func(r store.Session) bool {
					mine := used[r.ID] || owns(r, k.c.key, k.c.label)
					if !mine {
						others++
					}
					return !mine
				})
			}
			var b strings.Builder
			for i, r := range list {
				if i == 20 {
					fmt.Fprintf(&b, "… %d more\n", len(list)-20)
					break
				}
				mark := ""
				if r.ID == current {
					mark = " (current)"
				}
				if in.All && !used[r.ID] && !owns(r, k.c.key, k.c.label) {
					mark += ", started by " + ownerName(r)
				}
				fmt.Fprintf(&b, "%s %s created %s%s\n", r.ID, r.Status, r.CreatedAt.UTC().Format(time.RFC3339), mark)
			}
			if others > 0 {
				fmt.Fprintf(&b, "%d session(s) other clients started are not listed; all=true lists them\n", others)
			}
			if b.Len() == 0 {
				return textf("no sessions; start one with session_create"), nil
			}
			return result{text: strings.TrimRight(b.String(), "\n")}, nil
		})

	add(s, &sdk.Tool{Name: "session_use", Description: "Make an existing running session the current one. A session another client started needs force=true."},
		func(ctx context.Context, k *call, in useIn) (result, error) {
			r, err := k.sessionFor(ctx, in.SessionID, "session_use", in.Force)
			if err != nil {
				return result{}, err
			}
			k.embed = true
			if !owns(r, k.c.key, k.c.label) {
				return textf("session %s is now current (started by %s)", r.ID, ownerName(r)), nil
			}
			return textf("session %s is now current", r.ID), nil
		})

	add(s, &sdk.Tool{Name: "session_info", Description: "Show a session's status, expiry and open tabs.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in sessionIn) (result, error) {
			id := in.SessionID
			if id == "" {
				k.c.mu.Lock()
				id = k.c.session
				k.c.mu.Unlock()
			}
			if id == "" {
				return result{}, errors.New(noSession)
			}
			r, err := s.d.DB.Get(ctx, k.project.ID, id)
			if err != nil {
				return result{}, err
			}
			k.session = r.ID
			text := fmt.Sprintf("session %s %s, created %s, expires %s", r.ID, r.Status, r.CreatedAt.UTC().Format(time.RFC3339), r.ExpiresAt.UTC().Format(time.RFC3339))
			if r.Status == store.Running {
				if c, err := s.d.DB.Control(ctx, r.ID); err == nil {
					text += "\n" + controlLine(c)
				}
				if b, err := s.driver.Get(ctx, r.ID); err == nil {
					text += "\n" + k.ownedTabList(ctx, r.ID, b)
				}
			}
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "session_release", Description: "End a session now (default the current one). Its recording renders afterwards.", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)}},
		func(ctx context.Context, k *call, in sessionIn) (result, error) {
			id := in.SessionID
			k.c.mu.Lock()
			if id == "" {
				id = k.c.session
			}
			k.c.mu.Unlock()
			if id == "" {
				return result{}, fmt.Errorf("no current session to release; pass sessionId")
			}
			r, err := s.d.Sessions.Release(ctx, k.project.ID, id)
			if err != nil {
				return result{}, err
			}
			s.driver.Forget(r.ID)
			k.session = r.ID
			k.c.mu.Lock()
			if k.c.session == r.ID {
				k.c.session = ""
			}
			k.c.mu.Unlock()
			if !r.RecordSession {
				return textf("session %s released (%s); it was not recorded (recordSession was false)", r.ID, r.Status), nil
			}
			return textf("session %s released (%s); its recording renders now and shows in the dashboard: %s (or call recording sessionId=%s)", r.ID, r.Status, s.d.API.DashboardURL(r.ProjectID, r.ID), r.ID), nil
		})

	add(s, &sdk.Tool{Name: "live_view", Description: "Get live-view links: one that only watches and one that can also send input. Each opens a view for 15 minutes. The control link cannot take control as a person, answer passkey requests or approve held actions; for a person to do those, use handoff.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}, Meta: uiMeta(liveAppURI)},
		func(ctx context.Context, k *call, in sessionIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			_, watch, control := s.d.API.Links(r)
			if k.req != nil && appsReq(k.req) {
				return textf("%s\nlinks for a browser, each opens a view for 15 minutes:\nwatch only: %s\nwatch and control: %s\ndashboard: %s", liveViewNote, watch, control, s.d.API.DashboardURL(r.ProjectID, r.ID)), nil
			}
			return textf("live view links, each opens a view for 15 minutes (call live_view again for fresh ones):\nwatch only: %s\nwatch and control: %s\ndashboard: %s", watch, control, s.d.API.DashboardURL(r.ProjectID, r.ID)), nil
		})

	add(s, &sdk.Tool{Name: "recording", Description: "Get a session's recording: pages, timing and the dashboard link. Recordings render after the session ends.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in sessionIn) (result, error) {
			id := in.SessionID
			if id == "" {
				k.c.mu.Lock()
				id = k.c.session
				k.c.mu.Unlock()
			}
			if id == "" {
				return result{}, fmt.Errorf("pass sessionId")
			}
			r, err := s.d.DB.Get(ctx, k.project.ID, id)
			if err != nil {
				return result{}, err
			}
			k.session = r.ID
			dash := s.d.API.DashboardURL(r.ProjectID, r.ID)
			if !r.RecordSession {
				return textf("session %s was not recorded (recordSession was false)", r.ID), nil
			}
			if r.Live() {
				return textf("session %s is still %s; its recording renders after it ends (session_release ends it now)\ndashboard: %s", r.ID, r.Status, dash), nil
			}
			pages, err := s.d.DB.ReplayPages(ctx, r.ID)
			if err != nil {
				return result{}, err
			}
			var b strings.Builder
			fmt.Fprintf(&b, "recording of %s: %d page(s)\ndashboard (video and timeline): %s\n", r.ID, len(pages), dash)
			for _, p := range pages {
				fmt.Fprintf(&b, "page %d %s %.1fs-%.1fs\n", p.Index, p.URL, float64(p.StartMs)/1000, float64(p.EndMs)/1000)
			}
			if len(pages) == 0 {
				b.WriteString("no pages rendered yet; try again shortly\n")
			}
			b.WriteString("HLS and MP4: GET /v1/sessions/" + r.ID + "/replays and /recording/downloads with your API key")
			return result{text: b.String()}, nil
		})
}

// createTries is how many creates session_create makes when the browser
// does not start for a reason a busy host explains. The server has already
// tried fresh sandboxes for each (OPENBASE_SESSION_START_ATTEMPTS).
const createTries = 2

// createBackoff is the pause before session_create's next create.
var createBackoff = 3 * time.Second

// startFailed is session_create's error once its creates are used up.
type startFailed struct {
	tries int
	err   session.StartError
}

func (e startFailed) Error() string {
	return fmt.Sprintf("the browser did not start (%d creates tried): %s. The host that runs the browsers is probably busy: "+
		"wait a minute, then call session_create again. If this keeps happening, the operator can raise "+
		"OPENBASE_SESSION_START_TIMEOUT or keep browsers ready with OPENBASE_WARM_POOL_SIZE", e.tries, e.err.Detail)
}
func (e startFailed) Unwrap() error { return e.err }

// createRetrying runs create, and again after a pause when the browser did
// not start for a reason that may pass.
// capacityWait is how long a create waits for a free slot before it
// reports the server or project full; capacityPoll the shortest wait
// between tries.
var (
	capacityWait = 60 * time.Second
	capacityPoll = time.Second
	// createRetryBudget: a create that took longer than this before it
	// failed already retried its start with more time on the server, so
	// session_create reports it instead of running the whole start again
	// and keeping the agent waiting minutes for the same answer.
	createRetryBudget = 45 * time.Second
)

func createRetrying(ctx context.Context, create func() (store.Session, error)) (store.Session, error) {
	// A server or project at capacity frees a slot when another session
	// ends; waiting for it here beats an agent retrying by hand.
	until := time.Now().Add(capacityWait)
	for try := 1; ; try++ {
		began := time.Now()
		r, err := create()
		if busy := (*store.Busy)(nil); errors.As(err, &busy) {
			wait := min(max(busy.RetryAfter, capacityPoll), 5*time.Second)
			if time.Now().Add(wait).After(until) {
				return r, err
			}
			select {
			case <-ctx.Done():
				return r, err
			case <-time.After(wait):
			}
			try--
			continue
		}
		var se session.StartError
		if err == nil || !errors.As(err, &se) || !se.Retryable {
			return r, err
		}
		if try == createTries || time.Since(began) > createRetryBudget {
			return r, startFailed{tries: try, err: se}
		}
		select {
		case <-ctx.Done():
			return r, err
		case <-time.After(createBackoff):
		}
	}
}

func tabList(ctx context.Context, b *browser.Browser) string {
	b.RefreshTabs(ctx)
	tabs, active := b.Tabs()
	var sb strings.Builder
	for _, t := range tabs {
		mark := "  "
		if t.ID == active {
			mark = "* "
		}
		fmt.Fprintf(&sb, "%s%s %q %s\n", mark, t.ID, clip(t.Title, 80), t.URL)
	}
	if sb.Len() == 0 {
		return "no open tabs"
	}
	return strings.TrimRight(sb.String(), "\n")
}

func ptr[T any](v T) *T { return &v }
