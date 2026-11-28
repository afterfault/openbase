// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
	"github.com/jackc/pgx/v5"
)

func usageFixture(t *testing.T) (*store.Store, *pgx.Conn, store.Project) {
	t.Helper()
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 50); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	return s, conn, p
}

func sum(events []store.UsageEvent, kind string) (n int64, rows int) {
	for _, e := range events {
		if e.Kind == kind {
			n += e.Quantity
			rows++
		}
	}
	return n, rows
}

func at(t *testing.T, events []store.UsageEvent, kind string) time.Time {
	t.Helper()
	for _, e := range events {
		if e.Kind == kind {
			return e.At
		}
	}
	t.Fatalf("no %s event", kind)
	return time.Time{}
}

func ceilSeconds(d time.Duration) int64 { return int64(math.Ceil(d.Seconds())) }

// The ledger's active seconds equal, exactly, the sum over the session's
// active intervals (ready to pause, resume to end) of each interval rounded
// up to a whole second; heartbeats never overlap, never cover paused time,
// and the claim and the stop are written once each.
func TestUsageLedgerActiveSecondsExact(t *testing.T) {
	s, conn, p := usageFixture(t)
	ctx := t.Context()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Owner: "r1", IdleTimeoutSec: 30})
	if err != nil {
		t.Fatal(err)
	}
	if r.IdleTimeoutSec != 30 || r.PausedAt != nil {
		t.Fatalf("idle settings not stored: %d %v", r.IdleTimeoutSec, r.PausedAt)
	}
	if _, err := s.Ready(ctx, r.ID, "http://agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ready(ctx, r.ID, "http://agent"); err != nil { // adoption calls Ready again
		t.Fatal(err)
	}
	// 37.4 s of running time without waiting for it.
	if _, err := conn.Exec(ctx, "UPDATE sessions SET running_at=now()-interval '37.4 seconds' WHERE id=$1", r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE usage_events SET at=at WHERE false"); err != nil {
		t.Fatal(err) // a statement touching no row is allowed
	}
	// Racing heartbeats from one owner and a stale one.
	var wg sync.WaitGroup
	for i := range 12 {
		owner := "r1"
		if i%4 == 3 {
			owner = "stale"
		}
		wg.Go(func() {
			if err := s.MeterActive(ctx, r.ID, owner); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok, err := s.Pause(ctx, r.ID, "stale"); err != nil || ok {
		t.Fatalf("a replica that does not own the session paused it: %v %v", ok, err)
	}
	if ok, err := s.Pause(ctx, r.ID, "r1"); err != nil || !ok {
		t.Fatalf("pause: %v %v", ok, err)
	}
	if ok, err := s.Pause(ctx, r.ID, "r1"); err != nil || ok {
		t.Fatalf("second pause: %v %v", ok, err)
	}
	time.Sleep(1200 * time.Millisecond) // paused time is never metered
	if err := s.MeterActive(ctx, r.ID, "r1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Resume(ctx, r.ID, "r1"); err != nil || !ok {
		t.Fatalf("resume: %v %v", ok, err)
	}
	time.Sleep(1300 * time.Millisecond)
	if err := s.MeterActive(ctx, r.ID, "r1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	done, err := s.FinishOwned(ctx, r.ID, "r1", store.Completed, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(ctx, r.ID, store.Completed, "", ""); err == nil {
		t.Fatal("a second finish succeeded")
	}
	events, err := s.UsageEvents(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.Lookup(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	paused, resumed := at(t, events, store.UsagePaused), at(t, events, store.UsageResumed)
	want := ceilSeconds(paused.Sub(*fresh.RunningAt)) + ceilSeconds(done.EndedAt.Sub(resumed))
	got, _ := sum(events, store.UsageActive)
	if got != want {
		t.Fatalf("active seconds %d, want %d (events %+v)", got, want, events)
	}
	if want < 38+2 {
		t.Fatalf("fixture too short: %d", want)
	}
	var last time.Time
	for _, e := range events {
		switch e.Kind {
		case store.UsageActive:
			if e.PeriodStart.Before(last) {
				t.Fatalf("overlapping heartbeat %+v", e)
			}
			if e.PeriodStart.Before(resumed) && e.PeriodEnd.After(paused.Add(time.Second)) {
				t.Fatalf("heartbeat covers paused time: %+v", e)
			}
			last = *e.PeriodEnd
		case store.UsageClaimed, store.UsageStopped, store.UsagePaused, store.UsageResumed:
			if e.Quantity != 0 {
				t.Fatalf("%s carries a quantity", e.Kind)
			}
		}
	}
	for _, k := range []string{store.UsageClaimed, store.UsageStopped, store.UsagePaused, store.UsageResumed} {
		if _, n := sum(events, k); n != 1 {
			t.Fatalf("%d %s events", n, k)
		}
	}
	if !at(t, events, store.UsageStopped).Equal(*done.EndedAt) {
		t.Fatal("stop is not at ended_at")
	}
}

// Rows can be inserted but never changed or removed, by anyone.
func TestUsageLedgerAppendOnly(t *testing.T) {
	s, conn, p := usageFixture(t)
	ctx := t.Context()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Owner: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ready(ctx, r.ID, "http://agent"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"UPDATE usage_events SET quantity=quantity+1",
		"UPDATE usage_events SET kind='session_stopped'",
		"DELETE FROM usage_events",
		"TRUNCATE usage_events",
		"INSERT INTO usage_events(session_id,project_id,kind,quantity) VALUES('x','y','active_heartbeat_1s',5)",
		"INSERT INTO usage_events(session_id,project_id,kind,quantity) VALUES('x','y','proxy_bytes_upstream',-5)",
		"INSERT INTO usage_events(session_id,project_id,kind,quantity,period_start,period_end) VALUES('x','y','active_heartbeat_1s',5,now(),now()+interval '6 seconds')",
		"INSERT INTO usage_events(session_id,project_id,kind) VALUES('x','y','billing_adjustment')",
		"INSERT INTO usage_events(session_id,project_id,kind) SELECT session_id,project_id,kind FROM usage_events WHERE kind='session_claimed'",
	} {
		if _, err := conn.Exec(ctx, q); err == nil {
			t.Errorf("allowed: %s", q)
		}
	}
	events, err := s.UsageEvents(ctx, r.ID)
	if err != nil || len(events) != 1 || events[0].Kind != store.UsageClaimed {
		t.Fatalf("ledger changed: %+v %v", events, err)
	}
}

// Byte rows are what each report adds to the agent's running totals. A
// total that goes down (an agent that restarted) adds nothing and is not
// counted again when it climbs back.
func TestUsageLedgerProxyBytes(t *testing.T) {
	s, _, p := usageFixture(t)
	ctx := t.Context()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Owner: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, rep := range []struct {
		proxy   int64
		aborted int64
		diet    bool
	}{{100, 10, true}, {250, 5, true}, {200, 0, false}, {300, 30, true}, {300, 30, true}} {
		var diet []byte
		if rep.diet {
			diet = []byte(`{"mode":"agent","blocked":{"font":1},"abortedBytes":` + itoa(rep.aborted) + `}`)
		}
		if err := s.SetUsage(ctx, r.ID, rep.proxy, rep.proxy*2, diet); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetUsage(ctx, "no-such-session", 1, 1, nil); err != nil {
		t.Fatal(err)
	}
	events, err := s.UsageEvents(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	up, upRows := sum(events, store.UsageProxyUpstream)
	saved, savedRows := sum(events, store.UsageDietSaved)
	b, err := s.SessionBandwidth(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if up != 300 || upRows != 3 || up != b.ProxyBytes {
		t.Fatalf("upstream %d in %d rows, stored %d", up, upRows, b.ProxyBytes)
	}
	if saved != 30 || savedRows != 2 {
		t.Fatalf("saved %d in %d rows, want 30 in 2", saved, savedRows)
	}
	if got := string(b.Diet); got == "" || !contains(got, `"abortedBytes": 30`) && !contains(got, `"abortedBytes":30`) {
		t.Fatalf("diet stats %s", got)
	}
	if err := s.SetUsage(ctx, r.ID, 400, 800, []byte(`not json`)); err == nil {
		t.Fatal("invalid diet stats accepted")
	}
}

// A session that never became ready was never claimed and meters nothing.
func TestUsageLedgerNeverReady(t *testing.T) {
	s, _, p := usageFixture(t)
	ctx := t.Context()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Owner: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MeterActive(ctx, r.ID, "r1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Pause(ctx, r.ID, "r1"); err != nil || ok {
		t.Fatalf("paused a pending session: %v %v", ok, err)
	}
	if _, err := s.FinishOwned(ctx, r.ID, "r1", store.Failed, contract.FailureBrowserStart, "x"); err != nil {
		t.Fatal(err)
	}
	if events, err := s.UsageEvents(ctx, r.ID); err != nil || len(events) != 0 {
		t.Fatalf("events for a session never claimed: %+v %v", events, err)
	}
}

// Ending while paused meters nothing after the pause.
func TestUsageLedgerEndsPaused(t *testing.T) {
	s, conn, p := usageFixture(t)
	ctx := t.Context()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Owner: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ready(ctx, r.ID, "http://agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE sessions SET running_at=now()-interval '5.5 seconds' WHERE id=$1", r.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Pause(ctx, r.ID, "r1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := s.FinishOwned(ctx, r.ID, "r1", store.TimedOut, "", ""); err != nil {
		t.Fatal(err)
	}
	events, err := s.UsageEvents(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := sum(events, store.UsageActive); got != 6 {
		t.Fatalf("active %d, want 6", got)
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
