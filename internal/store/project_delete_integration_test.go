// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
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

// TestProjectPurgeCoversSchema fails when a table gains a foreign key to
// projects or to a table the project purge empties, unless the purge removes
// that table too, before its parent: without ON DELETE CASCADE such a table
// would make every project deletion fail, and with it its rows would go
// uncounted in the audit record. It also fails when a table with a foreign
// key to projects lacks the trigger that refuses writes during a deletion.
func TestProjectPurgeCoversSchema(t *testing.T) {
	_, dsn := storetest.Postgres(t)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	order := map[string]int{}
	tables := store.PurgeTables()
	for i, table := range tables {
		order[table] = i
	}
	order["projects"] = len(tables)
	rows, err := conn.Query(t.Context(), `SELECT c.conrelid::regclass::text,c.confrelid::regclass::text,c.confdeltype::text
		FROM pg_constraint c WHERE c.contype='f'`)
	if err != nil {
		t.Fatal(err)
	}
	type fk struct{ child, parent, action string }
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fk, error) {
		var k fk
		return k, r.Scan(&k.child, &k.parent, &k.action)
	})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, k := range keys {
		parent, purged := order[k.parent]
		if !purged {
			continue
		}
		checked++
		child, ok := order[k.child]
		if !ok || child > parent {
			t.Errorf("%s references %s but is not purged before it", k.child, k.parent)
		}
	}
	if checked < 30 {
		t.Fatalf("checked only %d foreign keys", checked)
	}
	rows, err = conn.Query(t.Context(), `SELECT DISTINCT conrelid::regclass::text FROM pg_constraint WHERE contype='f' AND confrelid='projects'::regclass
		EXCEPT SELECT tgrelid::regclass::text FROM pg_trigger WHERE tgname='refuse_deleting_project'`)
	if err != nil {
		t.Fatal(err)
	}
	unguarded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(unguarded) > 0 {
		t.Errorf("tables without the refuse_deleting_project trigger (add it in a migration): %v", unguarded)
	}
}

func TestProjectDeletion(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	key, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Bootstrap(ctx, auth.Digest(key), 2); err != nil {
		t.Fatal(err)
	}
	def, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginProjectDeletion(ctx, def.ID, true); !errors.Is(err, store.ErrDefaultProject) {
		t.Fatalf("default project: %v", err)
	}
	if _, _, err := s.BeginProjectDeletion(ctx, uuid.NewString(), true); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	id, err := s.CreateProject(ctx, "doomed", 3)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "kept", 3)
	if err != nil {
		t.Fatal(err)
	}
	doomedKey := auth.Digest("doomed-key")
	if err := s.AddKey(ctx, id, "k", doomedKey); err != nil {
		t.Fatal(err)
	}
	if err := s.AddKey(ctx, other, "k", auth.Digest("kept-key")); err != nil {
		t.Fatal(err)
	}
	seed := func(project string) (string, []string) {
		t.Helper()
		sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", LogSession: true, RecordSession: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Ready(ctx, sess.ID, "http://agent"); err != nil {
			t.Fatal(err)
		}
		blobs := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
		if _, err := s.AddObserveChunk(ctx, sess.ID, "recording", blobs[0], 10, 0, 1<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutDownload(ctx, sess.ID, store.Download{Filename: "a.txt", MimeType: "text/plain", Size: 1, Checksum: "x", BlobID: blobs[1]}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddResourceMap(ctx, store.ResourceMap{ProjectID: project, Source: "har", Entries: 1, Bytes: 1, BlobID: blobs[2]}, 10, 1<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateArtifact(ctx, store.Artifact{ID: blobs[3], ProjectID: project, SessionID: sess.ID, Kind: "screenshot", Name: "a.png", ContentType: "image/png", Size: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UploadExtension(ctx, blobs[4], project, "a.zip", func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateContext(ctx, project, nil, store.ContextOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddCrashReport(ctx, project, sess.ID, store.CrashReport{SessionID: sess.ID}, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddBotAuthKey(ctx, botAuthKey(t, project), 0, 0, 10); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetBotAuthSettings(ctx, project, store.BotAuthSettings{SignatureAgent: "https://agent.test", Format: "cloudflare"}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if _, _, err := s.PutSafeAction(ctx, sess.ID, contract.Action{ID: "act_0123456789ab", Status: contract.ActionPending, Method: "POST", URL: "https://shop.test/checkout", CreatedAt: now, UpdatedAt: now}, []byte{0xFF, 0xD8}, 10); err != nil {
			t.Fatal(err)
		}
		return sess.ID, blobs
	}
	live, want := seed(id)
	keptSession, _ := seed(other)

	// Unforced with a live session: refused, nothing changes.
	if _, _, err := s.BeginProjectDeletion(ctx, id, false); !errors.Is(err, store.ErrProjectBusy) {
		t.Fatalf("unforced: %v", err)
	}
	if _, err := s.Authenticate(ctx, doomedKey); err != nil {
		t.Fatalf("a refused deletion revoked the key: %v", err)
	}
	d, ids, err := s.BeginProjectDeletion(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{live}) || !d.Forced || d.LiveSessions != 1 || d.Name != "doomed" {
		t.Fatalf("begin: %+v %v", d, ids)
	}
	if _, err := s.Authenticate(ctx, doomedKey); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("key survived: %v", err)
	}
	if _, _, err := s.Admit(ctx, store.CreateParams{ProjectID: id, Region: "us-west-2"}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("admitted into a deleted project: %v", err)
	}
	if _, err := s.ProjectByID(ctx, id); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("project still resolvable: %v", err)
	}
	if _, err := s.CreateKey(ctx, id, "late", auth.Digest("late")); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("key added to a deleted project: %v", err)
	}
	if _, err := s.PurgeProject(ctx, id); !errors.Is(err, store.ErrProjectBusy) {
		t.Fatalf("purged with a live session: %v", err)
	}
	// A retry without force resumes the forced deletion.
	if _, ids, err = s.BeginProjectDeletion(ctx, id, false); err != nil || len(ids) != 1 {
		t.Fatalf("resume: %v %v", ids, err)
	}
	if _, err := s.Finish(ctx, live, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	blobs, err := s.PurgeProject(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range want {
		if !slices.Contains(blobs, b) {
			t.Errorf("blob %s not returned", b)
		}
	}
	again, err := s.PurgeProject(ctx, id)
	if err != nil || !slices.Equal(again, blobs) {
		t.Fatalf("repeated purge: %v %v", again, err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	// Nothing in any table still names the project or its session, except
	// the deletion's own audit row and the metering ledger: usage_events is
	// append-only (its triggers refuse DELETE) and holds only IDs, kinds,
	// times and counts, so it keeps what was metered for the project.
	var metered int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM usage_events WHERE project_id=$1", id).Scan(&metered); err != nil || metered == 0 {
		t.Fatalf("usage_events rows for the deleted project: %d %v", metered, err)
	}
	rows, err := conn.Query(ctx, `SELECT table_name,column_name FROM information_schema.columns
		WHERE table_schema='public' AND column_name IN ('project_id','session_id') AND table_name NOT IN ('project_deletions','usage_events')`)
	if err != nil {
		t.Fatal(err)
	}
	type col struct{ table, column string }
	cols, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (col, error) {
		var c col
		return c, r.Scan(&c.table, &c.column)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		var left int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{c.table}.Sanitize()+" WHERE "+pgx.Identifier{c.column}.Sanitize()+" = ANY($1)",
			[]string{id, live}).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Errorf("%s.%s still has %d rows", c.table, c.column, left)
		}
	}
	var projects int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM projects WHERE id=$1", id).Scan(&projects); err != nil || projects != 0 {
		t.Fatalf("project row: %d %v", projects, err)
	}
	// The other project is untouched.
	if _, err := s.Get(ctx, other, keptSession); err != nil {
		t.Fatalf("other project's session: %v", err)
	}
	if _, err := s.Authenticate(ctx, auth.Digest("kept-key")); err != nil {
		t.Fatalf("other project's key: %v", err)
	}
	if acts, err := s.SafeActions(ctx, keptSession, ""); err != nil || len(acts) != 1 {
		t.Fatalf("other project's safe actions: %v %v", acts, err)
	}
	d, err = s.FinishProjectDeletion(ctx, id)
	if err != nil || d.FinishedAt == nil || d.PurgedAt == nil || d.RemovedRows == 0 {
		t.Fatalf("finish: %+v %v", d, err)
	}
	if blobs, err = s.PurgeProject(ctx, id); err != nil || len(blobs) != 0 {
		t.Fatalf("purge after finish: %v %v", blobs, err)
	}
	if d, ids, err = s.BeginProjectDeletion(ctx, id, false); err != nil || d.FinishedAt == nil || len(ids) != 0 {
		t.Fatalf("repeat after finish: %+v %v %v", d, ids, err)
	}
}
