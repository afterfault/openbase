// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/safeaction"
)

// Idle sleep must not freeze a sandbox while a client awaits a command's
// reply (Runtime.evaluate of a slow promise, a waitForSelector that polls
// in the page): the client sends nothing meanwhile, so nothing would wake
// it. Each CDP connection counts the commands it forwarded to Chromium and
// not yet answered, and the sandbox reports no idle time while any is
// outstanding. A command holds the sandbox awake for at most holdLimit, so
// one Chromium never answers cannot keep it awake forever.

// holdLimit is the longest one unanswered command counts as activity.
const holdLimit = 30 * time.Minute

// maxInflight bounds the commands one connection tracks.
const maxInflight = 10000

// inflight is one client connection's unanswered commands, by id.
type inflight struct {
	mu  sync.Mutex
	ids map[int64]time.Time
}

// sent records a command forwarded to Chromium.
func (f *inflight) sent(msg []byte) {
	var c struct {
		ID *int64 `json:"id"`
	}
	if json.Unmarshal(msg, &c) != nil || c.ID == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ids == nil {
		f.ids = map[int64]time.Time{}
	}
	if len(f.ids) < maxInflight {
		f.ids[*c.ID] = time.Now()
	}
}

// answered forgets the command a reply from Chromium answers. Chromium
// writes a reply's id first ({"id":N,"result":...}); events start with
// "method" and are ignored.
func (f *inflight) answered(head []byte) {
	rest, ok := bytes.CutPrefix(head, []byte(`{"id":`))
	if !ok {
		return
	}
	end := bytes.IndexAny(rest, ",}")
	if end < 0 {
		return
	}
	id, err := strconv.ParseInt(string(rest[:end]), 10, 64)
	if err != nil {
		return
	}
	f.mu.Lock()
	delete(f.ids, id)
	f.mu.Unlock()
}

// busy reports whether a command younger than holdLimit is unanswered.
func (f *inflight) busy(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, at := range f.ids {
		if now.Sub(at) < holdLimit {
			return true
		}
		delete(f.ids, id)
	}
	return false
}

// tap returns a Tap that reads a reply's head for answered.
func (f *inflight) tap() wsrelay.Tap { return &replyTap{f: f} }

type replyTap struct {
	f    *inflight
	head []byte
}

func (t *replyTap) Write(p []byte) (int, error) {
	if room := 32 - len(t.head); room > 0 {
		t.head = append(t.head, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (t *replyTap) Finish() { t.f.answered(t.head) }
func (t *replyTap) Abort()  {}

// bothTaps feeds one message to two taps; either may be nil.
type bothTaps struct{ a, b wsrelay.Tap }

func (t bothTaps) Write(p []byte) (int, error) {
	if t.a != nil {
		_, _ = t.a.Write(p)
	}
	if t.b != nil {
		_, _ = t.b.Write(p)
	}
	return len(p), nil
}

func (t bothTaps) Finish() {
	if t.a != nil {
		t.a.Finish()
	}
	if t.b != nil {
		t.b.Finish()
	}
}

func (t bothTaps) Abort() {
	if t.a != nil {
		t.a.Abort()
	}
	if t.b != nil {
		t.b.Abort()
	}
}

// awaited reports whether any client connection awaits a reply.
func (s *api) awaited() bool {
	now := time.Now()
	busy := false
	s.inflight.Range(func(k, _ any) bool {
		busy = k.(*inflight).busy(now)
		return !busy
	})
	return busy
}

// holdAwakeLimit is how long after a client's last activity held requests
// keep the sandbox awake: one hold's longest timeout and a margin, so a
// page that keeps making held requests cannot keep it awake forever.
const holdAwakeLimit = safeaction.MaxTimeout + 5*time.Minute

// idleMS is how long no client has been active: 0 while a command is
// outstanding or, for up to holdAwakeLimit after the client's last activity,
// while a held request awaits a decision (a frozen sandbox could not take
// the decision or run its timeout); else the time since a client last
// connected or sent one.
func (s *api) idleMS() int64 {
	if s.awaited() || s.audio.Load().streaming() || s.camera.Load().streaming() {
		// An open audio stream is a session in use, as a meeting is.
		return 0
	}
	idle := max(time.Since(time.Unix(0, s.lastCDP.Load())).Milliseconds(), 0)
	if h := s.safeHold(); h != nil && h.book.Pending() > 0 && idle < holdAwakeLimit.Milliseconds() {
		return 0
	}
	return idle
}
