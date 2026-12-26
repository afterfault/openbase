// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// RecordLimit is how many records a Book keeps; the oldest decided go first.
const RecordLimit = 1000

// Decision errors.
var (
	ErrUnknown = errors.New("unknown action")
	ErrDecided = errors.New("action already decided")
)

// Release ends one held request. Whatever paused the request implements it:
// the agent's CDP Fetch interceptor today, an egress proxy hook later.
// Continue sends the request on unmodified; Fail fails it as blocked by the
// client. A Book calls exactly one of them, once, per held request.
type Release interface {
	Continue() error
	Fail() error
}

// Book is the hold state machine of safe-action mode, independent of how
// requests are paused: it keeps the records, gives each held request
// exactly one decision (an API call, the timeout, a closed page or a
// reset) and reports every change.
type Book struct {
	policy  *Policy
	now     func() time.Time
	report  func(contract.ActionReport)
	mu      sync.Mutex
	actions map[string]*entry
	order   []string
	pending int
	// sealed refuses every new hold (rejected as sealBy, with sealReason)
	// until Unseal or Lift. While a checkpoint seals the book, the records
	// of new holds are kept in back instead of reported: in a fork that has
	// not rebound yet they would go to the parent session. Unseal (the
	// checkpoint failed) reports them, Reset drops them.
	sealed     bool
	sealBy     string
	sealReason string
	back       []contract.ActionReport
	// releasing counts decisions whose Continue or Fail has not returned.
	releasing int
	// changed is closed and replaced whenever a record changes, for
	// long-polling readers.
	changed chan struct{}
}

type entry struct {
	rec     contract.Action
	owner   string
	release Release
	timer   *time.Timer
}

// NewBook returns an empty book for policy p. report receives every new or
// changed record, in order, and must not block.
func NewBook(p *Policy, now func() time.Time, report func(contract.ActionReport)) *Book {
	return &Book{policy: p, now: now, report: report, actions: map[string]*entry{}, changed: make(chan struct{})}
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "act_" + hex.EncodeToString(b)
}

// Hold records a request the policy did not allow, described by rec (its
// ID, status and times are set here). owner names what paused it, for
// Detach. A Block verdict, or a request past MaxPending, is failed at once;
// any other waits for Decide, the policy timeout, Detach or Reset. Hold
// returns the record as stored.
func (b *Book) Hold(rec contract.Action, verdict Verdict, owner string, r Release) contract.Action {
	now := b.now().UTC()
	rec.ID, rec.Status, rec.CreatedAt, rec.UpdatedAt = newID(), contract.ActionPending, now, now
	rec.Summary = Summary(rec)
	if b, ok := r.(interface{ Bind(id string) }); ok {
		// The releaser learns the action it ends before anything can
		// decide it.
		b.Bind(rec.ID)
	}
	e := &entry{rec: rec, owner: owner, release: r}
	b.mu.Lock()
	switch {
	case verdict == Block:
		e.rec.Status, e.rec.DecidedBy, e.rec.Outcome = contract.ActionBlocked, "policy", "refused"
		e.rec.DecidedAt = &now
	case b.sealed:
		e.rec.Status, e.rec.DecidedBy, e.rec.Outcome, e.rec.Reason = contract.ActionRejected, b.sealBy, "refused", b.sealReason
		e.rec.DecidedAt = &now
	case b.pending >= MaxPending:
		e.rec.Status, e.rec.DecidedBy, e.rec.Outcome, e.rec.Reason = contract.ActionRejected, "policy", "refused", "too many pending actions"
		e.rec.DecidedAt = &now
	default:
		// The timeout and what it does are the policy's when the request
		// is held: the record says so, and a later SetPolicy does not
		// change it.
		timeout, onTimeout := b.policy.Timeout, b.policy.OnTimeout
		exp := now.Add(timeout)
		e.rec.ExpiresAt, e.rec.OnTimeout = &exp, "reject"
		if onTimeout == Allow {
			e.rec.OnTimeout = "approve"
		}
		b.pending++
		id := e.rec.ID
		e.timer = time.AfterFunc(timeout, func() {
			d := contract.ActionDecision{Decision: "reject", By: "timeout", Reason: "no decision within " + timeout.String()}
			if onTimeout == Allow {
				d.Decision = "approve"
			}
			_, _ = b.Decide(id, d)
		})
	}
	// Nothing describes an action that was refused at once.
	e.rec.Describing = e.rec.Describing && e.rec.Status == contract.ActionPending
	b.store(e)
	out := e.rec
	hold := b.sealed && b.sealBy == SealCheckpoint
	if hold {
		if len(b.back) >= RecordLimit {
			b.back = b.back[1:]
		}
		b.back = append(b.back, contract.ActionReport{Action: out, RequestSalt: out.RequestSalt})
	}
	b.mu.Unlock()
	if out.Status != contract.ActionPending {
		_ = r.Fail()
	}
	if !hold {
		b.emit(out, nil)
	}
	return out
}

// store keeps e, dropping the oldest decided records past the limit. b.mu is held.
func (b *Book) store(e *entry) {
	b.actions[e.rec.ID] = e
	b.order = append(b.order, e.rec.ID)
	for i := 0; len(b.order) > RecordLimit && i < len(b.order); {
		if b.actions[b.order[i]].rec.Status == contract.ActionPending {
			i++
			continue
		}
		delete(b.actions, b.order[i])
		b.order = append(b.order[:i], b.order[i+1:]...)
	}
	b.notify()
}

// notify wakes long-polling readers. b.mu is held.
func (b *Book) notify() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// Describe adds what the page could tell about a held request. A decision
// may already have been made; the details are added either way.
func (b *Book) Describe(id, element, frameURL, pageURL string, shot []byte) {
	b.mu.Lock()
	e, ok := b.actions[id]
	if !ok {
		b.mu.Unlock()
		return
	}
	e.rec.Element, e.rec.FrameURL, e.rec.PageURL = element, URL(frameURL), URL(pageURL)
	e.rec.Summary = Summary(e.rec)
	e.rec.HasScreenshot, e.rec.Describing = shot != nil, false
	e.rec.UpdatedAt = b.now().UTC()
	rec := e.rec
	b.notify()
	b.mu.Unlock()
	b.emit(rec, shot)
}

// emit reports rec, with its request salt (each report carries it, since a
// newer report of an action may replace an older one still queued).
func (b *Book) emit(rec contract.Action, shot []byte) {
	b.report(contract.ActionReport{Action: rec, Screenshot: shot, RequestSalt: rec.RequestSalt})
}

// Complete adds the response to an approved, sent request. Only the first
// completion of an action counts.
func (b *Book) Complete(id string, c contract.ActionCompletion) bool {
	b.mu.Lock()
	e, ok := b.actions[id]
	if !ok || e.rec.Status != contract.ActionApproved || e.rec.Completion != nil {
		b.mu.Unlock()
		return false
	}
	c.At = c.At.UTC()
	e.rec.Completion = &c
	e.rec.UpdatedAt = b.now().UTC()
	rec := e.rec
	b.notify()
	b.mu.Unlock()
	b.emit(rec, nil)
	return true
}

// Decide makes the one decision a pending action gets. Only the call that
// moves it out of pending releases the request; every later call gets
// ErrDecided with the record as it stands.
func (b *Book) Decide(id string, d contract.ActionDecision) (contract.Action, error) {
	var approve bool
	switch d.Decision {
	case "approve":
		approve = true
	case "reject":
	default:
		return contract.Action{}, errors.New("decision must be approve or reject")
	}
	b.mu.Lock()
	e, ok := b.actions[id]
	if !ok {
		b.mu.Unlock()
		return contract.Action{}, ErrUnknown
	}
	if e.rec.Status != contract.ActionPending {
		rec := e.rec
		b.mu.Unlock()
		return rec, ErrDecided
	}
	now := b.now().UTC()
	e.rec.Status, e.rec.DecidedBy, e.rec.Reason, e.rec.DecidedAt, e.rec.UpdatedAt = contract.ActionRejected, clip(d.By, 64), clip(d.Reason, 500), &now, now
	if approve {
		e.rec.Status = contract.ActionApproved
	}
	b.pending--
	b.releasing++
	if e.timer != nil {
		e.timer.Stop()
	}
	b.mu.Unlock()
	var err error
	if approve {
		err = e.release.Continue()
	} else {
		err = e.release.Fail()
	}
	b.mu.Lock()
	switch {
	case err != nil:
		e.rec.Outcome = "gone"
	case approve:
		e.rec.Outcome = "sent"
	default:
		e.rec.Outcome = "refused"
	}
	e.rec.UpdatedAt = b.now().UTC()
	rec := e.rec
	b.notify()
	b.mu.Unlock()
	// The report is queued before the release stops counting, so a reader
	// that sees Releasing() == 0 also sees the report (a checkpoint waits
	// for both).
	b.emit(rec, nil)
	b.mu.Lock()
	b.releasing--
	b.mu.Unlock()
	return rec, nil
}

// Detach marks the pending actions of owner gone: whatever paused them
// dropped them (a closed page), so nothing is released.
func (b *Book) Detach(owner string) {
	var gone []contract.Action
	b.mu.Lock()
	now := b.now().UTC()
	for _, id := range b.order {
		e := b.actions[id]
		if e.owner != owner || e.rec.Status != contract.ActionPending {
			continue
		}
		e.rec.Status, e.rec.Outcome, e.rec.DecidedBy, e.rec.Reason = contract.ActionGone, "gone", "browser", "the page closed before a decision"
		e.rec.DecidedAt, e.rec.UpdatedAt = &now, now
		if e.timer != nil {
			e.timer.Stop()
		}
		b.pending--
		gone = append(gone, e.rec)
	}
	if len(gone) > 0 {
		b.notify()
	}
	b.mu.Unlock()
	for _, rec := range gone {
		b.emit(rec, nil)
	}
}

// Drop ends every pending action without releasing it, as gone (outcome
// failed, decided by by, for reason): whatever paused them can no longer
// release them, and nothing was sent (local mode closes the browser first).
func (b *Book) Drop(by, reason string) {
	var gone []contract.Action
	b.mu.Lock()
	now := b.now().UTC()
	for _, id := range b.order {
		e := b.actions[id]
		if e.rec.Status != contract.ActionPending {
			continue
		}
		e.rec.Status, e.rec.Outcome, e.rec.DecidedBy, e.rec.Reason = contract.ActionGone, "failed", clip(by, 64), clip(reason, 500)
		e.rec.DecidedAt, e.rec.UpdatedAt = &now, now
		if e.timer != nil {
			e.timer.Stop()
		}
		b.pending--
		gone = append(gone, e.rec)
	}
	if len(gone) > 0 {
		b.notify()
	}
	b.mu.Unlock()
	for _, rec := range gone {
		b.emit(rec, nil)
	}
}

// SetPolicy changes the policy new holds get their timeout from; held
// requests keep theirs.
func (b *Book) SetPolicy(p *Policy) {
	b.mu.Lock()
	b.policy = p
	b.mu.Unlock()
}

// Get returns one record.
func (b *Book) Get(id string) (contract.Action, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.actions[id]
	if !ok {
		return contract.Action{}, false
	}
	return e.rec, true
}

// RejectAll rejects every pending action.
func (b *Book) RejectAll(by, reason string) {
	b.mu.Lock()
	var ids []string
	for _, id := range b.order {
		if b.actions[id].rec.Status == contract.ActionPending {
			ids = append(ids, id)
		}
	}
	b.mu.Unlock()
	for _, id := range ids {
		_, _ = b.Decide(id, contract.ActionDecision{Decision: "reject", By: by, Reason: reason})
	}
}

// SealCheckpoint is the decider of a checkpoint's seal.
const SealCheckpoint = "checkpoint"

// Seal rejects every pending action as by and refuses new holds the same
// way until Unseal or Lift: nothing held now can be released later, by
// any copy of the book.
func (b *Book) Seal(by, reason string) {
	b.mu.Lock()
	b.sealed, b.sealBy, b.sealReason = true, clip(by, 64), clip(reason, 500)
	b.mu.Unlock()
	b.RejectAll(by, reason)
}

// SealIfIdle seals the book as Seal does, but only when no action is
// pending; otherwise it changes nothing and returns the pending records. A
// live checkpoint, whose source keeps running, uses it so the snapshot never
// rejects a request the source still waits on. The check and the seal are
// one step under the book's lock: a hold either is pending before it, and
// the seal is refused, or comes after it, and is refused by the seal.
func (b *Book) SealIfIdle(by, reason string) []contract.Action {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending > 0 {
		var held []contract.Action
		for _, id := range b.order {
			if r := b.actions[id].rec; r.Status == contract.ActionPending {
				held = append(held, r)
			}
		}
		return held
	}
	b.sealed, b.sealBy, b.sealReason = true, clip(by, 64), clip(reason, 500)
	return nil
}

// Unseal lifts a checkpoint's seal (the checkpoint failed) and reports the
// records it held back. It reports false, and changes nothing, when the
// book is sealed by anything else: a session end's seal stays.
func (b *Book) Unseal() bool {
	b.mu.Lock()
	if b.sealed && b.sealBy != SealCheckpoint {
		b.mu.Unlock()
		return false
	}
	b.mu.Unlock()
	b.Lift()
	return true
}

// Lift lifts any seal and reports the records held back under it.
func (b *Book) Lift() {
	b.mu.Lock()
	b.sealed = false
	back := b.back
	b.back = nil
	b.mu.Unlock()
	for _, r := range back {
		b.report(r)
	}
}

// Reset fails every pending request without a report, forgets all records,
// held back ones included, and keeps a seal: a fork lifts it once it is
// rebound.
func (b *Book) Reset() {
	b.mu.Lock()
	b.back = nil
	var held []*entry
	for _, id := range b.order {
		if e := b.actions[id]; e.rec.Status == contract.ActionPending {
			if e.timer != nil {
				e.timer.Stop()
			}
			held = append(held, e)
		}
	}
	b.actions, b.order, b.pending = map[string]*entry{}, nil, 0
	b.notify()
	b.mu.Unlock()
	for _, e := range held {
		_ = e.release.Fail()
	}
}

// List returns the records, oldest first, only those with status when it
// is not "".
func (b *Book) List(status string) []contract.Action {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]contract.Action, 0, len(b.order))
	for _, id := range b.order {
		if r := b.actions[id].rec; status == "" || r.Status == status {
			out = append(out, r)
		}
	}
	return out
}

// Releasing is how many decided requests are still being continued or
// failed.
func (b *Book) Releasing() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.releasing
}

// Pending is how many held requests await a decision.
func (b *Book) Pending() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pending
}

// Changed is closed at the next change to any record.
func (b *Book) Changed() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changed
}
