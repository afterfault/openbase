// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func rawConn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func exec(t *testing.T, c *pgx.Conn, q string, args ...any) {
	t.Helper()
	if _, err := c.Exec(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, c *pgx.Conn, q string, args ...any) int {
	t.Helper()
	var n int
	if err := c.QueryRow(t.Context(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Leases let several replicas share one database: a replica fails only
// work whose owner stopped renewing it.
func TestFunctionLeases(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	c := rawConn(t, dsn)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "fn", 4)
	if err != nil {
		t.Fatal(err)
	}
	a := store.Lease{Owner: "replica-a", Duration: time.Minute}
	b := store.Lease{Owner: "replica-b", Duration: time.Minute}
	ba, err := s.CreateBuild(ctx, p, "index.ts", "archive-a", a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := s.CreateBuild(ctx, p, "index.ts", "archive-b", b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartBuild(ctx, ba.ID, b.Owner); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("replica b started replica a's build: %v", err)
	}
	if _, err := s.StartBuild(ctx, ba.ID, a.Owner); err != nil {
		t.Fatal(err)
	}
	if builds, invs, err := s.FailAbandoned(ctx); err != nil || len(builds)+len(invs) != 0 {
		t.Fatalf("live work failed: %v %v %v", builds, invs, err)
	}
	for job, want := range map[string]bool{"build-" + ba.ID: true, "invoke-" + ba.ID: false, "build-x": false, "junk": false} {
		if live, err := s.JobLeased(ctx, job, a.Owner); err != nil || live != want {
			t.Errorf("JobLeased(%s) = %v %v, want %v", job, live, err, want)
		}
	}
	if live, _ := s.JobLeased(ctx, "build-"+ba.ID, b.Owner); live {
		t.Error("a container labelled with the wrong owner counts as live")
	}

	// Handing back is owner-checked; once handed back the work is reaped.
	if err := s.HandBack(ctx, ba.ID, b.Owner); err != nil {
		t.Fatal(err)
	}
	if builds, _, _ := s.FailAbandoned(ctx); len(builds) != 0 {
		t.Fatal("another replica handed back replica a's build")
	}
	if err := s.HandBack(ctx, ba.ID, a.Owner); err != nil {
		t.Fatal(err)
	}
	builds, _, err := s.FailAbandoned(ctx)
	if err != nil || len(builds) != 1 || builds[0].ID != ba.ID || builds[0].Status != store.FnFailed || builds[0].ArchiveBlob != "archive-a" {
		t.Fatalf("reaped %+v %v", builds, err)
	}

	// A lapsed lease that its owner renews in time is not reaped.
	exec(t, c, "UPDATE function_builds SET lease_until=now()+interval '50 milliseconds' WHERE id=$1", bb.ID)
	if err := s.RenewFunctionLeases(ctx, b); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if builds, _, _ := s.FailAbandoned(ctx); len(builds) != 0 {
		t.Fatal("a renewed lease was reaped")
	}
	exec(t, c, "UPDATE function_builds SET lease_until=now()-interval '1 second' WHERE id=$1", bb.ID)
	if builds, _, _ := s.FailAbandoned(ctx); len(builds) != 1 || builds[0].ID != bb.ID {
		t.Fatalf("a lapsed lease was not reaped: %+v", builds)
	}
}

// Expired records go with their logs; a build that produced versions keeps
// its row but loses its logs; unreferenced blobs are collected.
func TestFunctionRetention(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	c := rawConn(t, dsn)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "fn", 4)
	l := store.Lease{Owner: "r", Duration: time.Minute}
	b, _ := s.CreateBuild(ctx, p, "index.ts", "archive-1", l)
	if _, err := s.StartBuild(ctx, b.ID, l.Owner); err != nil {
		t.Fatal(err)
	}
	done, err := s.CompleteBuild(ctx, b.ID, []store.Manifest{{Name: "f", SessionCreateParams: json.RawMessage("{}"), BundleBlob: "bundle-1"}})
	if err != nil || len(done.BuiltFunctions) != 1 {
		t.Fatalf("complete: %+v %v", done, err)
	}
	v := done.BuiltFunctions[0].CreatedVersion
	failed, _ := s.CreateBuild(ctx, p, "index.ts", "archive-2", l)
	if _, err := s.FailBuild(ctx, failed.ID, store.Cause{Code: "BUILD_FAILED", Message: "x"}); err != nil {
		t.Fatal(err)
	}
	old, err := s.CreateInvocation(ctx, v, "11111111-1111-4111-8111-111111111111", "us-west-2", json.RawMessage("{}"), time.Now().Add(-time.Hour), l)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := s.CreateInvocation(ctx, v, "22222222-2222-4222-8222-222222222222", "us-west-2", json.RawMessage("{}"), time.Now().Add(time.Hour), l)
	live, _ := s.CreateInvocation(ctx, v, "33333333-3333-4333-8333-333333333333", "us-west-2", json.RawMessage("{}"), time.Now().Add(-time.Hour), l)
	for _, id := range []string{old.ID, fresh.ID} {
		if _, err := s.FinishInvocation(ctx, id, json.RawMessage("1"), nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []string{b.ID, failed.ID, old.ID, fresh.ID} {
		if err := s.AppendFunctionLogs(ctx, owner, []string{"one", "two"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, c, "SELECT count(*) FROM function_logs WHERE build_id IS NULL AND invocation_id IS NULL"); n != 0 {
		t.Fatalf("%d log lines without an owner", n)
	}
	exec(t, c, "UPDATE function_builds SET expires_at=now()-interval '1 second'")
	if _, err := s.ExpireFunctionRecords(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, c, "SELECT count(*) FROM function_invocations WHERE id IN ($1,$2,$3)", old.ID, fresh.ID, live.ID); n != 2 {
		t.Fatalf("%d invocations left, want the unexpired and the unfinished one", n)
	}
	if n := count(t, c, "SELECT count(*) FROM function_invocations WHERE id=$1", old.ID); n != 0 {
		t.Fatal("expired invocation kept")
	}
	if n := count(t, c, "SELECT count(*) FROM function_builds WHERE id=$1", b.ID); n != 1 {
		t.Fatal("a build its versions reference was deleted")
	}
	if n := count(t, c, "SELECT count(*) FROM function_builds WHERE id=$1", failed.ID); n != 0 {
		t.Fatal("expired failed build kept")
	}
	for owner, want := range map[string]int{b.ID: 0, failed.ID: 0, old.ID: 0, fresh.ID: 2} {
		if logs, err := s.FunctionLogs(ctx, owner); err != nil || len(logs) != want {
			t.Errorf("logs of %s: %d %v, want %d", owner, len(logs), err, want)
		}
	}

	pending, _ := s.CreateBuild(ctx, p, "index.ts", "archive-live", l)
	for _, id := range []string{"bundle-1", "orphan", "archive-live", "young"} {
		if err := s.TrackFunctionBlob(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, c, "UPDATE function_blobs SET created_at=now()-interval '2 hours' WHERE id<>'young'")
	var removed []string
	if err := s.CollectFunctionBlobs(ctx, func(_ context.Context, id string) error { removed = append(removed, id); return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"orphan"}) {
		t.Fatalf("removed %v, want only the unreferenced old blob (pending build %s)", removed, pending.ID)
	}
	if n := count(t, c, "SELECT count(*) FROM function_blobs WHERE id='orphan'"); n != 0 {
		t.Fatal("a removed blob is still tracked")
	}
}

func claimed(t *testing.T, s *store.Store, c store.Claim) []store.Due {
	t.Helper()
	got, err := s.ClaimDeliveries(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func byHook(list []store.Due) map[string][]store.Due {
	out := map[string][]store.Due{}
	for _, d := range list {
		out[d.WebhookID] = append(out[d.WebhookID], d)
	}
	return out
}

func TestWebhookClaimsLimitsAndDisable(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	c := rawConn(t, dsn)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "wh", 4)
	var hooks []store.Webhook
	for i := range 2 {
		h, err := s.CreateWebhook(ctx, p, fmt.Sprintf("https://e%d.example/h", i), []string{"session.created"}, []byte("sealed"), 2)
		if err != nil {
			t.Fatal(err)
		}
		hooks = append(hooks, h)
	}
	if _, err := s.CreateWebhook(ctx, p, "https://e3.example/h", []string{"session.created"}, []byte("sealed"), 2); !errors.Is(err, store.ErrWebhookLimit) {
		t.Fatalf("third endpoint: %v, want ErrWebhookLimit", err)
	}
	h1, h2 := hooks[0].ID, hooks[1].ID
	for i := range 5 {
		if _, err := s.Enqueue(ctx, p, "session.created", fmt.Sprintf("evt_%d", i), []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	limits := store.Claim{N: 100, Lease: time.Minute, PerEndpoint: 2, PerProject: 3, MaxAttempts: 3}

	// In-flight limits: 2 per endpoint, 3 per project, counting live claims.
	first := claimed(t, s, limits)
	if len(first) != 3 || len(byHook(first)[h1]) > 2 || len(byHook(first)[h2]) > 2 {
		t.Fatalf("claimed %d (%d/%d)", len(first), len(byHook(first)[h1]), len(byHook(first)[h2]))
	}
	for _, d := range first {
		if d.Attempts != 1 || d.ClaimToken == "" {
			t.Fatalf("claim %+v", d.Delivery)
		}
	}
	if again := claimed(t, s, limits); len(again) != 0 {
		t.Fatalf("claimed %d past the project limit", len(again))
	}

	// An outcome needs the claim's token; a release gives the attempt back.
	stale := first[0]
	stale.ClaimToken = "not-the-token"
	if err := s.RecordAttempt(ctx, stale, store.Attempt{OK: true}, 2); !errors.Is(err, store.ErrStaleClaim) {
		t.Fatalf("stale record: %v", err)
	}
	for _, d := range first {
		if err := s.ReleaseClaim(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	limits.PerProject = 100
	second := byHook(claimed(t, s, limits))
	if len(second[h1]) != 2 || len(second[h2]) != 2 {
		t.Fatalf("after release claimed %d/%d", len(second[h1]), len(second[h2]))
	}
	for _, d := range append(second[h1], second[h2]...) {
		if d.Attempts != 1 {
			t.Fatalf("a released attempt was counted: %d", d.Attempts)
		}
	}

	// Failed attempts that will be retried are not failed deliveries; only a
	// delivery's last failed attempt counts toward disabling.
	retry := time.Now().Add(time.Hour)
	status := 500
	if err := s.RecordAttempt(ctx, second[h1][0], store.Attempt{Status: &status, Error: "HTTP 500", Retry: &retry}, 2); err != nil {
		t.Fatal(err)
	}
	if w, _ := s.GetWebhook(ctx, p, h1); w.ConsecutiveFailures != 0 {
		t.Fatalf("a retried attempt counted as a failed delivery: %d", w.ConsecutiveFailures)
	}
	if err := s.RecordAttempt(ctx, second[h1][1], store.Attempt{Status: &status, Error: "HTTP 500"}, 2); err != nil {
		t.Fatal(err)
	}
	for _, d := range second[h2] {
		if err := s.RecordAttempt(ctx, d, store.Attempt{OK: true, Status: new(int)}, 2); err != nil {
			t.Fatal(err)
		}
	}
	third := byHook(claimed(t, s, limits))
	if len(third[h1]) != 2 {
		t.Fatalf("claimed %d for h1", len(third[h1]))
	}
	if err := s.RecordAttempt(ctx, third[h1][0], store.Attempt{Error: "timeout"}, 2); err != nil {
		t.Fatal(err)
	}
	w, _ := s.GetWebhook(ctx, p, h1)
	if w.Enabled || w.ConsecutiveFailures != 2 {
		t.Fatalf("after 2 failed deliveries: enabled %v failures %d", w.Enabled, w.ConsecutiveFailures)
	}
	// Disabling paused the endpoint's pending deliveries, the in-flight one too.
	if err := s.RecordAttempt(ctx, third[h1][1], store.Attempt{OK: true}, 2); !errors.Is(err, store.ErrStaleClaim) {
		t.Fatalf("record after disable: %v", err)
	}
	if n := count(t, c, "SELECT count(*) FROM webhook_deliveries WHERE webhook_id=$1 AND status='paused'", h1); n != 3 {
		t.Fatalf("%d paused, want 3", n)
	}
	for _, d := range claimed(t, s, limits) {
		if d.WebhookID == h1 {
			t.Fatal("a disabled endpoint's delivery was claimed")
		}
	}

	// Re-enabling resumes the paused deliveries, staggered.
	if _, err := s.UpdateWebhook(ctx, p, h1, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	rows, err := c.Query(ctx, "SELECT next_attempt_at FROM webhook_deliveries WHERE webhook_id=$1 AND status='pending' ORDER BY next_attempt_at", h1)
	if err != nil {
		t.Fatal(err)
	}
	times, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(times) != 3 {
		t.Fatalf("resumed %d: %v", len(times), err)
	}
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < 400*time.Millisecond || gap > 600*time.Millisecond {
			t.Fatalf("resumed deliveries %v apart", gap)
		}
	}
	if time.Until(times[0]) > time.Second {
		t.Fatal("the first resumed delivery is not due now")
	}

	// A delivery whose last allowed attempt's sender died is failed, not retried.
	exec(t, c, "UPDATE webhook_deliveries SET attempts=3,claim_token='dead',next_attempt_at=now()-interval '1 second' WHERE id=$1", third[h1][1].ID)
	for _, d := range claimed(t, s, limits) {
		if d.ID == third[h1][1].ID {
			t.Fatal("an exhausted delivery was claimed again")
		}
	}
	if n := count(t, c, "SELECT count(*) FROM webhook_deliveries WHERE id=$1 AND status='failed'", third[h1][1].ID); n != 1 {
		t.Fatal("an exhausted, abandoned delivery was not failed")
	}

	// Retention removes old finished deliveries only.
	exec(t, c, "UPDATE webhook_deliveries SET updated_at=now()-interval '40 days' WHERE status IN ('delivered','failed')")
	finished := count(t, c, "SELECT count(*) FROM webhook_deliveries WHERE status IN ('delivered','failed')")
	if n, err := s.ExpireDeliveries(ctx, 30*24*time.Hour); err != nil || int(n) != finished || finished == 0 {
		t.Fatalf("expired %d of %d: %v", n, finished, err)
	}
	if n := count(t, c, "SELECT count(*) FROM webhook_deliveries"); n == 0 {
		t.Fatal("retention removed pending deliveries")
	}
}
