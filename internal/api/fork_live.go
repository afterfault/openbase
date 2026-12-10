// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// Live fork request bounds: how long forks may wait for a start slot.
const (
	defaultForkWaitSec = 30
	maxForkWaitSec     = 300
	// forkLineTimeout bounds writing one line of a streamed answer to a
	// client that stopped reading; the forks go on without it.
	forkLineTimeout = 10 * time.Second
)

// liveForkRequest is POST /v1/sessions/{id}/fork's body.
type liveForkRequest struct {
	Count *int `json:"count"`
	// WaitSec is how long forks refused only by the start cap or the
	// memory guard wait (0 to maxForkWaitSec; default defaultForkWaitSec).
	WaitSec *int `json:"waitSec"`
	// Carry is the page state to carry (contract.CarryItems); absent
	// carries contract.DefaultCarry, an empty list none.
	Carry *[]string `json:"carry"`
	// Stream answers application/x-ndjson, one line per fork as it starts.
	Stream bool `json:"stream"`
}

// liveForkResponse answers POST /v1/sessions/{id}/fork.
type liveForkResponse struct {
	SourceID string `json:"sourceId"`
	Sessions []any  `json:"sessions"`
	// Failed counts forks that did not start; Error is the first reason.
	Failed int    `json:"failed"`
	Error  string `json:"error,omitempty"`
}

// liveForkSummary is a streamed answer's last line.
type liveForkSummary struct {
	SourceID string `json:"sourceId"`
	Failed   int    `json:"failed"`
	Error    string `json:"error,omitempty"`
}

// forkSession is one fork in the answer: the session, and what its seed
// carried.
type forkSession struct {
	sessionResponse
	Carried *contract.Carried `json:"carried,omitempty"`
}

// options validates the request's wait and carry settings.
func (v liveForkRequest) options() (session.ForkOptions, error) {
	o := session.ForkOptions{Wait: defaultForkWaitSec * time.Second, Carry: contract.DefaultCarry}
	if v.WaitSec != nil {
		if *v.WaitSec < 0 || *v.WaitSec > maxForkWaitSec {
			return o, bad(fmt.Sprintf("waitSec must be 0 to %d", maxForkWaitSec))
		}
		o.Wait = time.Duration(*v.WaitSec) * time.Second
	}
	if v.Carry != nil {
		o.Carry = []string{}
		for _, c := range *v.Carry {
			if !slices.Contains(contract.CarryItems, c) {
				return o, bad(fmt.Sprintf("carry: unknown item %q (use %s)", c, strings.Join(contract.CarryItems, ", ")))
			}
			if !slices.Contains(o.Carry, c) {
				o.Carry = append(o.Carry, c)
			}
		}
	}
	return o, nil
}

// wantsStream is true when the request asks for a streamed answer: the
// body's stream field, or an Accept header that names application/x-ndjson.
func wantsStream(v liveForkRequest, r *http.Request) bool {
	if v.Stream {
		return true
	}
	for _, a := range r.Header.Values("Accept") {
		for part := range strings.SplitSeq(a, ",") {
			if t, _, err := mime.ParseMediaType(strings.TrimSpace(part)); err == nil && t == "application/x-ndjson" {
				return true
			}
		}
	}
	return false
}

// forkLive starts up to session.MaxForks sessions that begin with a running
// session's cookies and open tabs, with each tab's top-frame localStorage,
// sessionStorage and the page state the request carries (Docker runtime),
// or with a copy of its whole running machine (Firecracker: a live
// checkpoint and forks of it). The source keeps running. Forks take the
// source's settings (forkParams) and never persist a context or record.
func (a *API) forkLive(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v liveForkRequest
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	n := 1
	if v.Count != nil {
		n = *v.Count
	}
	if n < 1 || n > session.MaxForks {
		return session.ErrForkCount
	}
	o, err := v.options()
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	src, err := a.db.Get(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	nav, err := a.db.NavigationPolicy(r.Context(), p.ID)
	if err != nil {
		return err
	}
	// A fork gets the project's minimum hold policy like any new session.
	hold, err := a.holdMinimum(r.Context(), p.ID)
	if err != nil {
		return err
	}
	var req createRequest
	in, err := req.params(a.cfg, p, nav, hold)
	if err != nil {
		return err
	}
	in = forkParams(src, in)
	in.PublicBase, in.ConnectBase = a.cfg.PublicURL, a.cfg.ConnectURL
	// The body is read: forks that wait for a start slot may take longer
	// than the server's read timeout, which would otherwise end the request.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	if !wantsStream(v, r) {
		started, err := a.service.ForkLive(r.Context(), p.ID, id, n, in, o)
		if len(started) == 0 {
			return err
		}
		out := liveForkResponse{SourceID: id, Sessions: make([]any, 0, len(started)), Failed: n - len(started)}
		for _, f := range started {
			out.Sessions = append(out.Sessions, a.forkView(f))
		}
		if err != nil {
			_, out.Error = Problem(err)
		}
		write(w, 201, out)
		return nil
	}
	st := &forkStream{w: w, rc: http.NewResponseController(w)}
	o.Started = func(f session.Fork) { st.line(a.forkView(f)) }
	started, err := a.service.ForkLive(r.Context(), p.ID, id, n, in, o)
	if len(started) == 0 {
		return err
	}
	sum := liveForkSummary{SourceID: id, Failed: n - len(started)}
	if err != nil {
		_, sum.Error = Problem(err)
	}
	st.line(sum)
	return nil
}

func (a *API) forkView(f session.Fork) forkSession {
	return forkSession{sessionResponse: a.response(f.Session, true), Carried: f.Carried}
}

// forkStream writes a streamed fork answer: 201 with the first line, then
// one flushed line per call. Lines come from the forks' goroutines. A client
// that stops reading or goes away gets no more lines; the forks go on.
type forkStream struct {
	mu     sync.Mutex
	w      http.ResponseWriter
	rc     *http.ResponseController
	begun  bool
	broken bool
}

func (s *forkStream) line(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return
	}
	if !s.begun {
		h := s.w.Header()
		h.Set("Content-Type", "application/x-ndjson")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(201)
		s.begun = true
	}
	_ = s.rc.SetWriteDeadline(time.Now().Add(forkLineTimeout))
	if _, err := s.w.Write(append(b, '\n')); err != nil {
		s.broken = true
		return
	}
	if err := s.rc.Flush(); err != nil {
		s.broken = true
	}
}

// forkParams gives a fork the source's browser and network settings (so its
// cookies are not replayed from another IP or proxy). Fingerprint settings
// and logSession are not stored per session, so a fork has the defaults.
func forkParams(src store.Session, in store.CreateParams) store.CreateParams {
	in.Viewport, in.KeepAlive, in.Region, in.SoftwareWebGL = src.Viewport, src.KeepAlive, src.Region, src.SoftwareWebGL
	in.Timeout = int(src.ExpiresAt.Sub(src.CreatedAt).Seconds())
	in.Egress, in.BlockResources, in.CACertificates, in.ExtensionID = src.Egress, src.BlockResources, src.CACertificates, src.ExtensionID
	in.RecordSession, in.ContextID, in.ContextPersist = false, "", false
	in.Audio, in.Camera = src.Audio, src.Camera
	return in
}
