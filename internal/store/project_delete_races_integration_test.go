// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// Races and gaps in project deletion: writes that start while a deletion
// begins, work that finishes after the purge, and interrupted purges.

func waitLocks(t *testing.T, conn *pgx.Conn, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock'").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d statements waiting on locks, want %d", waiting, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func connectPG(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// An admin key creation that starts while BeginProjectDeletion holds the
// project row must not leave a key that authenticates for the project.
func TestKeyCreatedDuringDeletion(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	id, err := s.CreateProject(ctx, "victim", 3)
	if err != nil {
		t.Fatal(err)
	}
	hold, watch := connectPG(t, dsn), connectPG(t, dsn)
	tx, err := hold.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Only a timing aid: BeginProjectDeletion locks the project row, then
	// waits on this uncommitted primary key until the rollback below.
	if _, err := tx.Exec(ctx, "INSERT INTO project_deletions(project_id,name,forced) VALUES($1,'timing',false)", id); err != nil {
		t.Fatal(err)
	}
	begun := make(chan error, 1)
	go func() { _, _, err := s.BeginProjectDeletion(ctx, id, false); begun <- err }()
	waitLocks(t, watch, 1)
	keyed := make(chan error, 1)
	go func() { _, err := s.CreateKey(ctx, id, "late", auth.Digest("late-key")); keyed <- err }()
	waitLocks(t, watch, 2)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-begun; err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := <-keyed; !store.ProjectDeleted(err) {
		t.Fatalf("a key creation racing the deletion: %v", err)
	}
	if p, err := s.Authenticate(ctx, auth.Digest("late-key")); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("a key created during the deletion of %s authenticates for %q: %v", id, p.ID, err)
	}
}

// An MP4 render that finishes after the purge is told its page is gone, so
// the renderer removes the blob.
func TestMP4FinishedAfterPurge(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	id, err := s.CreateProject(ctx, "victim", 3)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: id, Region: "us-west-2", RecordSession: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ready(ctx, sess.ID, "http://agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(ctx, sess.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.QueueReplay(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimReplay(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveReplay(ctx, sess.ID, []store.ReplayPage{{Index: 0, Playlist: "#EXTM3U", Segments: []string{"seg-blob"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestMP4(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	page, ok, err := s.NextMP4(ctx) // the renderer picks the page up
	if err != nil || !ok {
		t.Fatalf("next mp4: %v %v", ok, err)
	}
	if _, _, err := s.BeginProjectDeletion(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	blobs, err := s.PurgeProject(ctx, id)
	if err != nil || !slices.Equal(blobs, []string{"seg-blob"}) {
		t.Fatalf("purge: %v %v", blobs, err)
	}
	if err := s.FinishMP4(ctx, page.SessionID, page.Index, "mp4-blob"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("FinishMP4 after the purge: %v", err)
	}
	if err := s.FinishMP4(ctx, page.SessionID, page.Index, ""); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("a failed render after the purge: %v", err)
	}
}

// Once a deletion has started, nothing can be added to the project, and it
// is gone from listings, edits, key lists and token-authenticated lookups.
func TestDeletingProjectRefusesWritesAndIsHidden(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	id, err := s.CreateProject(ctx, "doomed", 3)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "kept", 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddKey(ctx, id, "k", auth.Digest("doomed-key")); err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: id, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	// A forced deletion whose session has not ended yet stays started.
	if _, _, err := s.BeginProjectDeletion(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := s.AddKey(ctx, id, "late", auth.Digest("late-cli-key")); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("AddKey: %v", err)
	}
	if _, err := s.Authenticate(ctx, auth.Digest("late-cli-key")); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("Authenticate: %v", err)
	}
	if _, err := s.CreateContext(ctx, id, nil, store.ContextOptions{}); !store.ProjectDeleted(err) {
		t.Fatalf("CreateContext: %v", err)
	}
	if _, err := s.CreateLabel(ctx, id, "late"); !store.ProjectDeleted(err) {
		t.Fatalf("CreateLabel: %v", err)
	}
	if _, err := s.CreateSecret(ctx, id, "LATE", []byte("x")); !store.ProjectDeleted(err) {
		t.Fatalf("CreateSecret: %v", err)
	}
	if _, err := s.AddBotAuthKey(ctx, botAuthKey(t, id), 0, 0, 10); !store.ProjectDeleted(err) {
		t.Fatalf("AddBotAuthKey: %v", err)
	}
	if _, err := s.SetBotAuthSettings(ctx, id, store.BotAuthSettings{SignatureAgent: "https://agent.test", Format: "cloudflare"}); !store.ProjectDeleted(err) {
		t.Fatalf("SetBotAuthSettings: %v", err)
	}
	list, err := s.AdminProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(list, func(p store.AdminProject) bool { return p.ID == id }) || !slices.ContainsFunc(list, func(p store.AdminProject) bool { return p.ID == other }) {
		t.Fatalf("AdminProjects: %+v", list)
	}
	name := "renamed"
	if _, err := s.UpdateProject(ctx, id, &name, nil, nil); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("UpdateProject: %v", err)
	}
	if _, err := s.UpdateProject(ctx, other, &name, nil, nil); err != nil {
		t.Fatalf("UpdateProject of another project: %v", err)
	}
	if _, err := s.Keys(ctx, id); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("Keys: %v", err)
	}
	if _, err := s.LookupUndeleted(ctx, sess.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("LookupUndeleted: %v", err)
	}
	if _, err := s.Lookup(ctx, sess.ID); err != nil {
		t.Fatalf("Lookup, which ending the session needs: %v", err)
	}
	// The other project still takes writes.
	if _, err := s.CreateContext(ctx, other, nil, store.ContextOptions{}); err != nil {
		t.Fatalf("CreateContext of another project: %v", err)
	}
}

func rowCount(t *testing.T, conn *pgx.Conn, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(t.Context(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// allRows counts every row of every table but the deletion records.
func allRows(t *testing.T, conn *pgx.Conn) int64 {
	t.Helper()
	rows, err := conn.Query(t.Context(), "SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_type='BASE TABLE' AND table_name<>'project_deletions'")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, table := range tables {
		n += rowCount(t, conn, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize())
	}
	return n
}

// A purge interrupted part way keeps what it removed and the blobs those
// rows named; a repeat call finishes it. A chunk an agent uploads between
// batches goes with the rest instead of failing the purge. The audit count
// is every row that left the database, cascaded ones included.
func TestPurgeResumesAfterInterruption(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	conn := connectPG(t, dsn)
	id, err := s.CreateProject(ctx, "big", 10)
	if err != nil {
		t.Fatal(err)
	}
	var want, sessions []string
	for range 2 {
		sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: id, Region: "us-west-2", LogSession: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Ready(ctx, sess.ID, "http://agent"); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			b := uuid.NewString()
			if _, err := s.AddObserveChunk(ctx, sess.ID, "recording", b, 10, 0, 1<<20); err != nil {
				t.Fatal(err)
			}
			want = append(want, b)
		}
		if _, err := s.Finish(ctx, sess.ID, store.Completed, "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "INSERT INTO cdp_logs(session_id,seq,entry) SELECT $1,g,'{}'::jsonb FROM generate_series(1,25) g", sess.ID); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, sess.ID)
	}
	// Rows that go by ON DELETE CASCADE in the schema.
	if _, err := s.CreateSecret(ctx, id, "KEY", []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWebhook(ctx, id, "https://example.com/hook", []string{"session.ended"}, []byte("sealed"), 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginProjectDeletion(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	before := allRows(t, conn)
	logs := rowCount(t, conn, "SELECT count(*) FROM cdp_logs WHERE session_id=ANY($1)", sessions)

	interrupted, cancel := context.WithCancel(ctx)
	batches := 0
	late := uuid.NewString()
	restore := store.SetPurgeBatch(4, func() {
		batches++
		if batches == 1 {
			// An agent's last chunk arrives after the chunks were purged.
			if _, err := conn.Exec(ctx, "INSERT INTO observe_chunks(session_id,kind,blob_id,size) VALUES($1,'recording',$2,1)", sessions[0], late); err != nil {
				t.Error(err)
			}
		}
		if batches == 5 {
			cancel()
		}
	})
	defer restore()
	if _, err := s.PurgeProject(interrupted, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted purge: %v", err)
	}
	var kept []string
	var purged bool
	if err := conn.QueryRow(ctx, "SELECT blobs,purged_at IS NOT NULL FROM project_deletions WHERE project_id=$1", id).Scan(&kept, &purged); err != nil {
		t.Fatal(err)
	}
	if purged || len(kept) < len(want) {
		t.Fatalf("after the interruption: purged %v, blobs kept %v", purged, kept)
	}
	if left := rowCount(t, conn, "SELECT count(*) FROM cdp_logs WHERE session_id=ANY($1)", sessions); left >= logs {
		t.Fatalf("the interrupted purge kept none of its work: %d of %d log rows left", left, logs)
	}
	blobs, err := s.PurgeProject(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range append(want, late) {
		if !slices.Contains(blobs, b) {
			t.Errorf("blob %s not returned: %v", b, blobs)
		}
	}
	if batches < 6 {
		t.Fatalf("only %d batches", batches)
	}
	d, err := s.FinishProjectDeletion(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// before counted the late chunk's absence; it arrived and left too.
	if gone := before + 1 - allRows(t, conn); d.RemovedRows != gone {
		t.Fatalf("removed_rows %d, but %d rows left the database", d.RemovedRows, gone)
	}
}

// Ending a project's function work fails it and drops its leases, so the
// job sweep removes its containers.
func TestEndProjectFunctionWork(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	id, err := s.CreateProject(ctx, "fn", 3)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "kept", 3)
	if err != nil {
		t.Fatal(err)
	}
	lease := store.Lease{Owner: "replica-a", Duration: time.Minute}
	b, err := s.CreateBuild(ctx, id, "index.ts", "archive", lease)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.CreateBuild(ctx, other, "index.ts", "archive2", lease)
	if err != nil {
		t.Fatal(err)
	}
	if live, err := s.JobLeased(ctx, "build-"+b.ID, "replica-a"); err != nil || !live {
		t.Fatalf("leased before: %v %v", live, err)
	}
	n, err := s.EndProjectFunctionWork(ctx, id)
	if err != nil || n != 1 {
		t.Fatalf("ended %d: %v", n, err)
	}
	if live, err := s.JobLeased(ctx, "build-"+b.ID, "replica-a"); err != nil || live {
		t.Fatalf("leased after: %v %v", live, err)
	}
	if live, err := s.JobLeased(ctx, "build-"+kept.ID, "replica-a"); err != nil || !live {
		t.Fatalf("another project's build: %v %v", live, err)
	}
	// Renewing the replica's leases does not bring it back.
	if err := s.RenewFunctionLeases(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if live, err := s.JobLeased(ctx, "build-"+b.ID, "replica-a"); err != nil || live {
		t.Fatalf("leased after renewal: %v %v", live, err)
	}
}
