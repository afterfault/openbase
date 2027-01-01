// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

// embedMetaTTL is how long the view token in session_create's and
// session_use's _meta lasts.
const embedMetaTTL = 15 * time.Minute

// drivingTools are the tools that act on the page. While a person holds
// control of the browser they are refused with human_in_control; the rest
// (snapshot, screenshot, extract, logs...) keep working.
var drivingTools = map[string]bool{
	"navigate": true, "click": true, "hover": true, "type": true, "fill": true, "select_option": true, "press": true,
	"scroll": true, "drag": true, "evaluate": true, "handle_dialog": true, "upload_file": true, "record_flow": true, "check_page": true,
	"visual_baseline_save": true, "visual_compare": true, "perf_trace": true, "verify_run": true, "audio_play": true, "camera_set": true, "permissions_grant": true,
	"site_tool_call": true,
}

// drives reports whether a call to the tool with these arguments drives the
// browser. tabs drives it unless it only lists the tabs.
func drives(tool string, args json.RawMessage) bool {
	if tool == "tabs" {
		var in struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(args, &in)
		return in.Action != "" && in.Action != "list"
	}
	return drivingTools[tool]
}

// humanInControl refuses a driving call while a person holds the browser.
// The call returns at once; it never waits for the person.
type humanInControl struct {
	session string
	ctl     store.Control
}

func (e *humanInControl) Error() string {
	who := e.ctl.By
	if who == "" {
		who = "a person"
	}
	return fmt.Sprintf("human_in_control: %s took control of session %s at %s, so the agent cannot drive the browser now. "+
		"Call wait_for_human (without handoffId) to wait until they give control back, or retry later. "+
		"snapshot, screenshot and other read-only tools still work.", who, e.session, sinceText(e.ctl))
}

func (e *humanInControl) structured() map[string]any {
	return map[string]any{"error": "human_in_control", "sessionId": e.session, "holder": e.ctl.Holder, "by": e.ctl.By,
		"since": e.ctl.Since, "next": []string{"wait_for_human", "retry"}}
}

// gate refuses a driving call while a person holds the browser.
func (k *call) gate(ctx context.Context, r store.Session) error {
	if !k.driving {
		return nil
	}
	c, err := k.s.d.DB.Control(ctx, r.ID)
	if err != nil {
		return err
	}
	if c.Holder == store.HolderHuman {
		return &humanInControl{session: r.ID, ctl: c}
	}
	return nil
}

// controlPoll is how often a running driving call checks that the agent
// still has control.
var controlPoll = 300 * time.Millisecond

// watchControl stops the call, once, if a person takes control of session
// while it runs: long tools (navigate, fill, record_flow, check_page...)
// then stop before their next step and return human_in_control.
func (k *call) watchControl(ctx context.Context, session string) {
	if !k.driving || k.halt == nil {
		return
	}
	halt := k.halt
	k.halt = nil // one watcher per call, even when it resolves several sessions
	go func() {
		tick := time.NewTicker(controlPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				c, err := k.s.d.DB.Control(ctx, session)
				if err == nil && c.Holder == store.HolderHuman {
					halt(&humanInControl{session: session, ctl: c})
					return
				}
				if err := k.watchTab(ctx); err != nil {
					halt(err)
					return
				}
			}
		}
	}()
}

// freeText are argument fields whose values step.started leaves out: what
// is typed, run or written. step.finished has them, with secrets masked.
var freeText = map[string]bool{"text": true, "value": true, "values": true, "expression": true, "script": true,
	"code": true, "message": true, "note": true, "body": true, "password": true, "files": true}

// summary is a call's arguments for its activity events: secret values
// masked and, when hide is set, free text replaced by its length.
func summary(args json.RawMessage, secrets []string, hide bool) map[string]any {
	var m map[string]any
	if json.Unmarshal(redact(args, secrets), &m) != nil || m == nil {
		return map[string]any{}
	}
	for key, v := range m {
		switch x := v.(type) {
		case string:
			if hide && freeText[key] {
				m[key] = fmt.Sprintf("[%d characters]", len([]rune(x)))
			} else {
				m[key] = clip(x, 300)
			}
		default:
			if hide && freeText[key] {
				m[key] = "[hidden]"
			}
		}
	}
	return m
}

// started publishes step.started once the call has a session.
func (k *call) started() {
	if k.step != "" || k.s.d.API == nil || k.session == "" || k.tool == "" {
		return
	}
	k.step = newStepID()
	var args json.RawMessage
	if k.req != nil {
		args = k.req.Params.Arguments
	}
	k.s.d.API.Publish(k.session, api.EventStepStarted, map[string]any{"stepId": k.step, "tool": k.tool, "args": summary(args, nil, true)})
	k.s.noteStep(k.session, k.step, k.tool, nil)
}

func newStepID() string {
	return fmt.Sprintf("s%x", time.Now().UnixNano())
}

// finished publishes step.finished for a call that started a step.
func (s *Server) finished(_ context.Context, k *call, args json.RawMessage, err error, start time.Time) {
	if k.step == "" || s.d.API == nil {
		return
	}
	data := map[string]any{"stepId": k.step, "tool": k.tool, "args": summary(args, k.secrets, false),
		"durationMs": time.Since(start).Milliseconds(), "ok": err == nil}
	if err != nil {
		data["error"] = clip(scrub(describe(err), k.secrets), 500)
		var hic *humanInControl
		var owned *tabOwned
		if errors.As(err, &hic) {
			data["errorCode"] = "human_in_control"
		} else if errors.As(err, &owned) {
			data["errorCode"] = owned.code()
		}
	}
	if k.verdict.has {
		v := map[string]any{"verdict": string(k.verdict.verdict), "status": k.verdict.doc.Status, "url": k.verdict.doc.URL}
		if k.verdict.reason != "" {
			v["reason"] = k.verdict.reason
		}
		data["page"] = v
	}
	s.d.API.Publish(k.session, api.EventStepFinished, data)
	ok := err == nil
	s.noteStep(k.session, k.step, k.tool, &ok)
}

// meta is the result's _meta: the session it acted on, a view-scope embed
// token after session_create and session_use, and a connect request when
// the page asks the person to sign in.
func (s *Server) meta(ctx context.Context, k *call) sdk.Meta {
	if k.session == "" {
		return nil
	}
	ob := map[string]any{"sessionId": k.session}
	if k.embed && s.d.API != nil {
		if r, err := s.d.DB.Get(ctx, k.project.ID, k.session); err == nil && r.Status == store.Running {
			l := s.d.API.Embed(r, false, embedMetaTTL)
			ob["viewerUrl"], ob["eventsUrl"], ob["embedToken"], ob["embedTokenExpiresAt"] = l.ViewerURL, l.EventsURL, l.Token, l.ExpiresAt
		}
	}
	if k.verdict.has && k.verdict.verdict == browser.VerdictLoginWall {
		ob["connectRequest"] = map[string]any{"url": k.verdict.doc.URL, "reason": "the page asks to sign in; account_connect lets a person sign in once and saves it to a context"}
	}
	return sdk.Meta{"openbase": ob}
}

func controlLine(c store.Control) string {
	if c.Holder == store.HolderHuman {
		who := c.By
		if who == "" {
			who = "a person"
		}
		return fmt.Sprintf("control: human (%s, since %s); driving tools return human_in_control until they give it back", who, sinceText(c))
	}
	return "control: agent"
}

// waitControl waits until a person who took control of the session's
// browser gives it back.
func (s *Server) waitControl(ctx context.Context, k *call, id string, timeout time.Duration) (result, error) {
	r, err := k.sessionID(ctx, id)
	if err != nil {
		return result{}, err
	}
	start := time.Now()
	deadline := start.Add(timeout)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	lastProgress := start
	waited := false
	for {
		c, err := s.d.DB.Control(ctx, r.ID)
		if err != nil {
			return result{}, err
		}
		if c.Holder == store.HolderAgent {
			if !waited {
				return result{text: "the agent has control; no person is holding the browser"}, nil
			}
			return result{text: fmt.Sprintf("the person gave control back after %s; continue with snapshot to see the page", time.Since(start).Round(time.Second)), step: true}, nil
		}
		waited = true
		now := time.Now()
		if now.After(deadline) {
			return result{}, fmt.Errorf("the person still holds control after %s; call wait_for_human again to keep waiting", timeout)
		}
		if tok := k.req.Params.GetProgressToken(); tok != nil && now.Sub(lastProgress) >= 10*time.Second {
			lastProgress = now
			_ = k.req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: tok, Progress: now.Sub(start).Seconds(), Total: timeout.Seconds(), Message: "waiting for the person to give control back"})
		}
		select {
		case <-ctx.Done():
			return result{}, ctx.Err()
		case <-tick.C:
		}
		if cur, err := s.d.DB.Get(ctx, k.project.ID, r.ID); err != nil {
			return result{}, err
		} else if cur.Status != store.Running {
			return result{}, k.ended(ctx, cur)
		}
	}
}

type controlIn struct {
	SessionID string `json:"sessionId,omitempty"`
}

type connectIn struct {
	URL       string `json:"url" jsonschema:"the sign-in page, such as https://github.com/login"`
	Name      string `json:"name,omitempty" jsonschema:"context name (default the site's host)"`
	ContextID string `json:"contextId,omitempty" jsonschema:"save into this context instead"`
}

type connectWaitIn struct {
	ConnectID      string `json:"connectId" jsonschema:"id from account_connect"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty" jsonschema:"default 600, at most 1800"`
}

type accountIn struct {
	ContextID string `json:"contextId" jsonschema:"the account's context id, from accounts_list"`
}

func (s *Server) embedTools() {
	add(s, &sdk.Tool{Name: "control_state", Description: "Show who controls the session's browser: the agent, or a person who took control in an embedded viewer. While a person holds it, driving tools return human_in_control.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in controlIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			c, err := s.d.DB.Control(ctx, r.ID)
			if err != nil {
				return result{}, err
			}
			return result{text: controlLine(c)}, nil
		})
	if s.d.API == nil {
		return
	}
	add(s, &sdk.Tool{Name: "account_connect", Description: "Let a person sign in to a site once and save it as a connected account (a context). Returns a link for them; after they press Done, sessions created with the context are signed in. Wait with account_wait."},
		func(ctx context.Context, k *call, in connectIn) (result, error) {
			info, err := s.d.API.ConnectAccount(ctx, k.project, k.c.key, k.c.label, api.ConnectRequest{URL: in.URL, Name: in.Name, ContextID: in.ContextID, ByAgent: true})
			if err != nil {
				return result{}, err
			}
			k.session = info.SessionID
			return textf("%s\n\nShow the person the link above in your reply, as a clickable link on its own line: they sign in to %s there and press Done. Then call account_wait with connectId %s (sign-in %s). The login is saved into context %s.",
				info.HandoffURL, info.URL, info.ID, info.ID, info.ContextID), nil
		})
	add(s, &sdk.Tool{Name: "account_wait", Description: "Wait until a sign-in from account_connect is saved, fails or is cancelled."},
		func(ctx context.Context, k *call, in connectWaitIn) (result, error) {
			timeout := 10 * time.Minute
			if in.TimeoutSeconds > 0 {
				timeout = time.Duration(min(in.TimeoutSeconds, 1800)) * time.Second
			}
			deadline := time.Now().Add(timeout)
			for {
				c, err := s.d.API.ConnectStatus(ctx, k.project.ID, in.ConnectID)
				if err != nil {
					return result{}, err
				}
				switch c.Status {
				case store.ConnectConnected:
					return textf("connected: context %s is signed in to %s\ncreate sessions with browserSettings.context.id = %s to use it", c.ContextID, strings.Join(c.Domains, ", "), c.ContextID), nil
				case store.ConnectFailed:
					return result{}, fmt.Errorf("the sign-in failed: %s", c.Error)
				case store.ConnectCancelled:
					return result{}, errors.New("the sign-in was cancelled; nothing was saved")
				}
				if time.Now().After(deadline) {
					return result{}, fmt.Errorf("the sign-in is still %s after %s; call account_wait again to keep waiting", c.Status, timeout)
				}
				select {
				case <-ctx.Done():
					return result{}, ctx.Err()
				case <-time.After(2 * time.Second):
				}
			}
		})
	add(s, &sdk.Tool{Name: "accounts_list", Description: "List connected accounts: each context with the domains it is signed in to and when it was last used. Never shows cookie values.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, _ struct{}) (result, error) {
			list, err := s.d.DB.Accounts(ctx, k.project.ID)
			if err != nil {
				return result{}, err
			}
			if len(list) == 0 {
				return result{text: "no connected accounts; account_connect adds one"}, nil
			}
			var b strings.Builder
			for _, a := range list {
				name := ""
				if a.Name != nil {
					name = " " + *a.Name
				}
				fmt.Fprintf(&b, "context %s%s: %s, connected %s", a.ContextID, name, strings.Join(a.Domains, ", "), a.ConnectedAt.UTC().Format(time.RFC3339))
				if a.LastUsedAt != nil {
					fmt.Fprintf(&b, ", last used %s", a.LastUsedAt.UTC().Format(time.RFC3339))
				}
				if a.InUse {
					b.WriteString(", in use")
				}
				b.WriteString("\n")
			}
			return result{text: strings.TrimRight(b.String(), "\n")}, nil
		})
	add(s, &sdk.Tool{Name: "account_delete", Description: "Delete a connected account: its context and saved sign-in.", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)}},
		func(ctx context.Context, k *call, in accountIn) (result, error) {
			if err := s.d.API.DeleteAccount(ctx, k.project.ID, in.ContextID); err != nil {
				return result{}, err
			}
			return textf("deleted connected account %s", in.ContextID), nil
		})
}

func sinceText(c store.Control) string {
	if c.Since == nil {
		return "an unknown time"
	}
	return c.Since.UTC().Format(time.RFC3339)
}
