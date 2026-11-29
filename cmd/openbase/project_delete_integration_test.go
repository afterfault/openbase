// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/keys"
)

// TestProjectDeletion drives DELETE /v1/x/admin/projects/{id} against a real
// browser session: refusal while it runs, forced deletion that ends it and
// removes its sandbox, rows, blobs and keys, idempotent repeats and the audit
// record.
func TestProjectDeletion(t *testing.T) {
	admin := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	t.Setenv("OPENBASE_ADMIN_KEY", admin)
	f := newStack(t)
	blobs := os.Getenv("OPENBASE_BLOB_DIR")
	asAdmin := map[string]string{"Authorization": "Bearer " + admin}
	del := func(path, key string) result {
		h := asAdmin
		if key != "" {
			h = map[string]string{"Authorization": "Bearer " + key}
		}
		return f.call(t.Context(), "DELETE", path, "", nil, h)
	}
	project := "/v1/x/admin/projects/" + f.otherProject

	_, body, content := extension(t)
	var ext struct{ ID string }
	f.call(t.Context(), "POST", "/v1/extensions", f.otherKey, bytes.NewReader(body), map[string]string{"Content-Type": content}).expect(t, 200, &ext)
	// The stored extension is sealed under the project's own data key, and a
	// copy of it (a backup, say) stays sealed.
	sealedCopy, err := os.ReadFile(filepath.Join(blobs, ext.ID)) // #nosec G304 -- the test's blob directory and a server UUID
	if err != nil {
		t.Fatalf("extension blob: %v", err)
	}
	if !bytes.HasPrefix(sealedCopy, []byte("OBK1")) || bytes.Contains(sealedCopy, []byte("manifest")) {
		t.Fatalf("the extension is not sealed under its project's key: %q", sealedCopy[:min(16, len(sealedCopy))])
	}
	projectKeys := keys.New(f.secret, f.db, keys.Options{})
	if _, _, err := projectKeys.Open(t.Context(), ext.ID, bytes.NewReader(sealedCopy)); err != nil {
		t.Fatalf("the sealed copy does not open before deletion: %v", err)
	}
	var cx struct{ ID string }
	f.json(t.Context(), "POST", "/v1/contexts", f.otherKey, "{}").expect(t, 201, &cx)
	b := f.create(t, f.otherKey, `{"keepAlive":true,"browserSettings":{"extensionId":"`+ext.ID+`"}}`)
	kept := f.create(t, f.key, `{"keepAlive":true}`)

	// Wrong credentials, bad input, unknown and default projects.
	del(project, f.otherKey).expect(t, 401, nil)
	del(project+"?force=maybe", "").expect(t, 400, nil)
	del("/v1/x/admin/projects/"+uuid.NewString(), "").expect(t, 404, nil)
	del("/v1/x/admin/projects/"+f.project, "").expect(t, 400, nil)

	// A running session refuses an unforced deletion and nothing changes.
	del(project, "").expect(t, 409, nil)
	f.json(t.Context(), "GET", "/v1/sessions/"+b.ID, f.otherKey, "").expect(t, 200, nil)

	del(project+"?force=true", "").expect(t, 204, nil)
	f.json(t.Context(), "GET", "/v1/sessions/"+b.ID, f.otherKey, "").expect(t, 401, nil)
	if _, err := os.Stat(filepath.Join(blobs, ext.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("extension blob survived: %v", err)
	}
	// Crypto-shred: the project's data keys are gone, so the copy made
	// before deletion can no longer be opened by anyone.
	if _, _, err := projectKeys.Open(t.Context(), ext.ID, bytes.NewReader(sealedCopy)); !errors.Is(err, keys.ErrDestroyed) {
		t.Fatalf("the sealed copy after deletion: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		out, err := exec.CommandContext(t.Context(), "docker", "ps", "-aq", "--filter", "label=openbase.session_id="+b.ID).Output() // #nosec G204 -- the session ID is the server's UUID.
		if err != nil {
			t.Fatal(err)
		}
		if len(bytes.TrimSpace(out)) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the deleted project's sandbox is still there")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var list []struct{ ID string }
	f.call(t.Context(), "GET", "/v1/x/admin/projects", "", nil, asAdmin).expect(t, 200, &list)
	for _, p := range list {
		if p.ID == f.otherProject {
			t.Fatal("the deleted project is still listed")
		}
	}
	// The other project and its session are untouched.
	var k struct{ Status string }
	f.json(t.Context(), "GET", "/v1/sessions/"+kept.ID, f.key, "").expect(t, 200, &k)
	if k.Status != "RUNNING" {
		t.Fatalf("other project's session: %s", k.Status)
	}
	f.release(t, f.key, kept.ID)

	// Repeats succeed; the audit record stays.
	del(project, "").expect(t, 204, nil)
	del(project+"?force=true", "").expect(t, 204, nil)
	conn, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var audit struct {
		name   string
		forced bool
		live   int
		done   bool
	}
	if err := conn.QueryRow(t.Context(), "SELECT name,forced,live_sessions,finished_at IS NOT NULL FROM project_deletions WHERE project_id=$1", f.otherProject).
		Scan(&audit.name, &audit.forced, &audit.live, &audit.done); err != nil {
		t.Fatal(err)
	}
	if audit.name != "second" || !audit.forced || audit.live != 1 || !audit.done {
		t.Fatalf("audit record: %+v", audit)
	}
	var left int
	if err := conn.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM sessions WHERE project_id=$1)+(SELECT count(*) FROM contexts WHERE project_id=$1)+(SELECT count(*) FROM extensions WHERE project_id=$1)+(SELECT count(*) FROM project_keys WHERE project_id=$1)", f.otherProject).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left: %d %v", left, err)
	}
}
