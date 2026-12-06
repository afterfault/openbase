// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/compile"
)

// Recording for compile (docs/compile.md): a browser step's stored output
// gets a "capture" with the elements it acted on, described so they can be
// found without refs, and the XHR and fetch calls the page made, as
// templates. Typed values stay in the connection's memory; what is stored
// names them t1, t2... Calls are kept as templates, with the values the
// page sent, only in a run started with run_start compile:true; otherwise
// a call keeps only its method, address without query and the types of
// its body's fields. Nothing is captured under the strict privacy level.

// describeTarget notes the element a step is about to act on. value is
// what will be typed or chosen into it, nil for none.
func (k *call) describeTarget(ctx context.Context, b *browser.Browser, tab string, t browser.Target, value *string) {
	if k.s.local != nil || (t.Ref == "" && t.Selector == "") {
		return
	}
	if k.capturing == nil {
		on := !k.strict(ctx)
		k.capturing = &on
	}
	if !*k.capturing {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	e, err := b.Describe(dctx, tab, t)
	if err != nil {
		return
	}
	tg := compile.Target{Element: e}
	if value != nil {
		secret := slices.Contains(k.secrets, *value)
		tg.Secret = secret
		tg.Kind = compile.KindOf(*value)
		if secret {
			tg.Kind = "secret"
		}
		k.c.mu.Lock()
		tg.Typed = k.c.recorder(k.recSession()).Note(*value, secret)
		k.c.mu.Unlock()
	}
	k.targets = append(k.targets, tg)
}

// keepBodies has a recorded session's tabs keep response bodies, so the
// answers of the calls a step makes give the compiled function its output
// shape. Not under the strict privacy level.
func (k *call) keepBodies(ctx context.Context, b *browser.Browser) {
	if k.capturing == nil {
		on := !k.strict(ctx)
		k.capturing = &on
	}
	if *k.capturing {
		b.KeepBodies(ctx)
	}
}

// recSession is the session a browser belongs to, for the recorder.
func (k *call) recSession() string {
	if k.session != "" {
		return k.session
	}
	return "-"
}

// recorder is a session's recorder for compile; c.mu is held.
func (c *conn) recorder(session string) *compile.Recorder {
	if c.rec == nil {
		c.rec = map[string]*compile.Recorder{}
	}
	r := c.rec[session]
	if r == nil {
		r = &compile.Recorder{}
		c.rec[session] = r
	}
	return r
}

// capture is what the step's record keeps for compiling, or nil.
func (s *Server) capture(ctx context.Context, k *call, name string) *compile.Capture {
	if k.b == nil || k.session == "" || s.local != nil {
		return nil
	}
	if k.capturing == nil {
		on := !k.strict(ctx)
		k.capturing = &on
	}
	if !*k.capturing {
		return nil
	}
	k.c.mu.Lock()
	rec := k.c.recorder(k.session)
	if k.c.rec["-"] != nil && k.c.rec["-"] != rec {
		// Values noted before the call knew its session.
		rec.Typed = append(rec.Typed, k.c.rec["-"].Typed...)
		delete(k.c.rec, "-")
	}
	typed := slices.Clone(rec.Typed)
	after := rec.Cursor
	full := k.c.compile
	k.c.mu.Unlock()
	// Secrets this call knows of that the recorder did not note (typed by
	// record_flow, or before a reconnect) still make a call opaque.
	for _, v := range k.secrets {
		if v != "" && !slices.ContainsFunc(typed, func(t compile.Typed) bool { return t.Secret && t.Value == v }) {
			typed = append(typed, compile.Typed{Value: v, Secret: true})
		}
	}
	reqs, cursor := k.b.Calls(after)
	k.c.mu.Lock()
	rec.Cursor = max(rec.Cursor, cursor)
	k.c.mu.Unlock()
	capt := &compile.Capture{Targets: k.targets, Nav: k.navved || name == "navigate", URL: scrub(k.b.URL(""), k.secrets)}
	if capt.Nav {
		if d, ok := k.b.Document(""); ok && d.Method != "" && !strings.EqualFold(d.Method, "GET") {
			capt.NavMethod = strings.ToUpper(d.Method)
		}
	}
	var keep []browser.Request
	for _, r := range reqs {
		if compile.Relevant(r) {
			keep = append(keep, r)
		}
	}
	if len(keep) > compile.MaxCalls {
		keep = keep[len(keep)-compile.MaxCalls:]
	}
	if len(keep) == 0 && len(capt.Targets) == 0 && !capt.Nav {
		return nil
	}
	if !full {
		for _, r := range keep {
			capt.Calls = append(capt.Calls, compile.ShapeCall(r))
		}
		return capt
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var page []browser.PageValue
	if len(keep) > 0 {
		page, _ = k.b.PageValues(cctx, "")
	}
	bodies := 0
	for _, r := range keep {
		var body []byte
		if compile.JSONResponse(r) && r.Status < 400 && bodies < 8 {
			body, _ = k.b.ResponseBodyOf(cctx, r, 2<<20)
			bodies++
		}
		capt.Calls = append(capt.Calls, compile.TemplateCall(r, typed, page, body))
	}
	// A step's record is at most 64 KiB: shapes go first, then calls.
	for len(capt.Calls) > 0 {
		raw, _ := json.Marshal(capt)
		if len(raw) < 48<<10 {
			break
		}
		trimmed := false
		for i := range capt.Calls[:len(capt.Calls)-1] {
			if capt.Calls[i].Response != nil {
				capt.Calls[i].Response, trimmed = nil, true
				break
			}
		}
		if !trimmed {
			capt.Calls = capt.Calls[1:]
		}
	}
	return capt
}

// hideSecrets removes the call's typed secrets from a marshalled capture,
// whatever field carries them. ok is false when the result no longer
// parses (a secret that is JSON syntax): the capture is then not kept.
func hideSecrets(raw []byte, secrets []string) ([]byte, bool) {
	for _, v := range secrets {
		if len(v) < 4 {
			continue
		}
		q, _ := json.Marshal(v)
		raw = bytes.ReplaceAll(raw, q[1:len(q)-1], []byte("[redacted]"))
	}
	return raw, json.Valid(raw)
}
