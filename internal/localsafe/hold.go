// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package localsafe is safe-action mode in local mode (docs/safe-actions.md,
// docs/local-mode.md): the local browser daemon pauses the state-changing
// requests of a browser context with a CDP Fetch interceptor and holds them
// for a decision. What is held, and how a decision ends it, is
// internal/safeaction's, as in a session sandbox. The daemon keeps the
// holds, so the MCP tools and openbase b see and decide the same records.
package localsafe

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Limits of the interceptor.
const (
	attachWait  = 10 * time.Second // how long Start waits for the context's open targets
	releaseWait = 10 * time.Second // how long a Fetch continue or fail may take
	detailWait  = 600 * time.Millisecond
)

// interceptTypes are the targets whose requests are paused. Workers and
// service workers fetch on their own, outside any page.
var interceptTypes = map[string]bool{"page": true, "iframe": true, "worker": true, "shared_worker": true, "service_worker": true, "webview": true}

// Hold is safe-action mode for one browser context.
type Hold struct {
	ID       string
	Session  string // the session its records name
	Owner    string // who asked for it, for openbase b pending
	Settings contract.SafeActions
	Created  time.Time

	context string
	policy  *safeaction.Policy
	book    *safeaction.Book
	raw     *browser.Raw
	ctx     context.Context
	cancel  context.CancelFunc
	attach  sync.WaitGroup

	mu      sync.Mutex
	targets map[string]target // CDP session -> what it is attached to
}

type target struct{ kind, id, parent string }

// pausedRequest is the part of Fetch.requestPaused the interceptor reads.
type pausedRequest struct {
	RequestID string
	FrameID   string
	Request   struct {
		URL, Method     string
		Headers         map[string]string
		HasPostData     bool
		PostDataEntries []struct{ Bytes string }
	}
	ResourceType        string
	ResponseStatusCode  int
	ResponseErrorReason string
}

// Start holds the state-changing requests of browser context contextID of
// the browser at endpoint, as settings say, until Close; session is the
// session its records name. It returns once
// the context's open targets are paused by it, so nothing the caller does
// next escapes it. Settings with mode off are an error: there is nothing
// to hold.
func Start(ctx context.Context, endpoint, contextID, session string, settings *contract.SafeActions) (*Hold, error) {
	n, err := safeaction.Normalize(settings)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, errors.New("safeActions.mode is off: nothing to hold")
	}
	if contextID == "" {
		return nil, errors.New("safe-action mode needs the session's browser context")
	}
	p, err := safeaction.Compile(n)
	if err != nil {
		return nil, err
	}
	h := &Hold{Session: session, Settings: *n, Created: time.Now().UTC(), context: contextID, policy: p, targets: map[string]target{}}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.book = safeaction.NewBook(p, time.Now, func(contract.ActionReport) {})
	raw, err := browser.DialRaw(ctx, endpoint, h.event)
	if err != nil {
		h.cancel()
		return nil, fmt.Errorf("connect the safe-action interceptor: %w", err)
	}
	h.raw = raw
	go func() {
		select {
		case <-raw.Done():
		case <-h.ctx.Done():
		}
		h.cancel()
	}()
	// Every target, existing ones included, is attached paused; the
	// context's own get the interceptor before they run on, the others
	// run on at once.
	if err := raw.Call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		h.Close()
		return nil, fmt.Errorf("start the safe-action interceptor: %w", err)
	}
	done := make(chan struct{})
	go func() { h.attach.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(attachWait):
		h.Close()
		return nil, errors.New("start the safe-action interceptor: the browser's tabs did not answer")
	case <-ctx.Done():
		h.Close()
		return nil, ctx.Err()
	}
	return h, nil
}

// Close stops holding: pending requests are rejected (their page sees the
// blocked-request error, or is gone with the context) and the interceptor
// disconnects.
func (h *Hold) Close() {
	h.book.RejectAll("openbase", "the session ended")
	h.cancel()
	if h.raw != nil {
		h.raw.Close()
	}
}

// Alive reports whether the interceptor still runs. Chromium drops the
// interception of a connection that ends, so a hold that is not alive
// guards nothing: its owner must end the session.
func (h *Hold) Alive() bool { return h.ctx.Err() == nil }

// List returns the hold's records, oldest first; only those with status
// when it is not "".
func (h *Hold) List(status string) []contract.Action { return h.book.List(status) }

// Decide makes the decision on one held request (safeaction.Book.Decide).
func (h *Hold) Decide(id string, d contract.ActionDecision) (contract.Action, error) {
	return h.book.Decide(id, d)
}

// Changed is closed at the next change to any record.
func (h *Hold) Changed() <-chan struct{} { return h.book.Changed() }

// event runs on the read loop, so anything that calls the browser runs on
// its own goroutine.
func (h *Hold) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var v struct {
			SessionID  string
			TargetInfo struct {
				TargetID, Type   string
				BrowserContextID string
			}
			WaitingForDebugger bool
		}
		if json.Unmarshal(params, &v) != nil {
			return
		}
		h.attach.Add(1)
		if session == "" && v.TargetInfo.BrowserContextID != h.context {
			// Another session's target: it runs on, unwatched.
			go func() {
				defer h.attach.Done()
				h.leave(v.SessionID, v.WaitingForDebugger)
			}()
			return
		}
		h.mu.Lock()
		h.targets[v.SessionID] = target{kind: v.TargetInfo.Type, id: v.TargetInfo.TargetID, parent: session}
		h.mu.Unlock()
		go func() {
			defer h.attach.Done()
			h.watch(v.SessionID, v.TargetInfo.TargetID, v.TargetInfo.Type, v.WaitingForDebugger)
		}()
	case "Target.detachedFromTarget":
		var v struct{ SessionID string }
		if json.Unmarshal(params, &v) == nil {
			h.mu.Lock()
			_, ours := h.targets[v.SessionID]
			delete(h.targets, v.SessionID)
			h.mu.Unlock()
			if ours {
				// Chromium dropped the target's paused requests.
				go h.book.Detach(v.SessionID)
			}
		}
	case "Fetch.requestPaused":
		var v pausedRequest
		if json.Unmarshal(params, &v) == nil {
			go h.paused(session, v)
		}
	}
}

// leave lets a target of another browser context run on and detaches from it.
func (h *Hold) leave(session string, waiting bool) {
	ctx, cancel := context.WithTimeout(h.ctx, releaseWait)
	defer cancel()
	if waiting {
		_ = h.raw.Call(ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
	_ = h.raw.Call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": session}, nil)
}

// watch pauses a target's requests, and its children's, before it runs on.
func (h *Hold) watch(session, targetID, kind string, waiting bool) {
	ctx, cancel := context.WithTimeout(h.ctx, attachWait)
	defer cancel()
	if interceptTypes[kind] {
		err := h.raw.Call(ctx, session, "Fetch.enable", map[string]any{"patterns": h.policy.FetchPatterns()}, nil)
		if err != nil && kind == "worker" && strings.Contains(err.Error(), "wasn't found") {
			// Chromium has no Fetch domain on dedicated workers: their
			// requests pause at the parent page's session.
			err = nil
		}
		if err != nil {
			// A target that refused interception must not run unchecked.
			_ = h.raw.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": targetID}, nil)
			return
		}
		_ = h.raw.Call(ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	}
	if waiting {
		_ = h.raw.Call(ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
}

// paused decides one paused request: allowed ones continue, the others are
// held or blocked as the policy says.
func (h *Hold) paused(session string, v pausedRequest) {
	ctx, cancel := context.WithTimeout(h.ctx, releaseWait)
	defer cancel()
	if v.ResponseStatusCode != 0 || v.ResponseErrorReason != "" {
		_ = h.raw.Call(ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
		return
	}
	verdict, rule, warnings := h.policy.ClassifyRequest(v.Request.Method, v.Request.URL, v.Request.Headers)
	if verdict == safeaction.Allow {
		_ = h.raw.Call(ctx, session, "Fetch.continueRequest", map[string]any{"requestId": v.RequestID}, nil)
		return
	}
	rec := h.book.Hold(safeaction.Record(safeaction.Request{SessionID: h.Session, Method: v.Request.Method, URL: v.Request.URL, ResourceType: v.ResourceType,
		Headers: v.Request.Headers, HasPostData: v.Request.HasPostData, Body: postData(v)}, rule, warnings),
		verdict, session, &release{h: h, session: session, v: v})
	if rec.Status == contract.ActionPending {
		go h.details(rec.ID, session)
	}
}

// details adds the page and frame URLs of a held request.
func (h *Hold) details(id, session string) {
	ctx, cancel := context.WithTimeout(h.ctx, detailWait)
	defer cancel()
	h.mu.Lock()
	own := h.targets[session]
	page := own
	for range 8 {
		if page.kind == "page" || page.parent == "" {
			break
		}
		page = h.targets[page.parent]
	}
	h.mu.Unlock()
	url := func(t target) string {
		if t.id == "" {
			return ""
		}
		var info struct{ TargetInfo struct{ URL string } }
		if h.raw.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": t.id}, &info) != nil {
			return ""
		}
		return info.TargetInfo.URL
	}
	var frameURL, pageURL string
	if page.kind == "page" {
		pageURL = url(page)
	}
	if own.kind == "iframe" {
		frameURL = url(own)
	}
	h.book.Describe(id, "", frameURL, pageURL, nil)
}

// postData is the request body Chromium handed over, nil when it did not.
func postData(v pausedRequest) []byte {
	if !v.Request.HasPostData || len(v.Request.PostDataEntries) == 0 {
		return nil
	}
	var out []byte
	for _, e := range v.Request.PostDataEntries {
		b, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return nil
		}
		out = append(out, b...)
	}
	if out == nil {
		out = []byte{}
	}
	return out
}

// release ends one paused request (safeaction.Release).
type release struct {
	h       *Hold
	session string
	v       pausedRequest
}

func (r *release) Continue() error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	return r.h.raw.Call(ctx, r.session, "Fetch.continueRequest", map[string]any{"requestId": r.v.RequestID}, nil)
}

func (r *release) Fail() error {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	if r.v.ResourceType == "Document" {
		return r.h.raw.Call(ctx, r.session, "Fetch.fulfillRequest", safeaction.BlockedPage(r.v.RequestID, r.v.Request.Method, r.v.Request.URL), nil)
	}
	return r.h.raw.Call(ctx, r.session, "Fetch.failRequest", map[string]any{"requestId": r.v.RequestID, "errorReason": "BlockedByClient"}, nil)
}
