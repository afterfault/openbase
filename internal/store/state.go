// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/afterfault/openbase/internal/contract"
)

// ErrContextInUse means another live session holds the context for persisting.
var ErrContextInUse = errors.New("context is in use by a persisting session")

// ErrContextNameExists means the project already has a context with that name.
var ErrContextNameExists = errors.New("a context with this name already exists")

// Context is a saved browser profile. BlobID is empty until a session saves it.
type Context struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	ProjectID string    `json:"projectId"`
	Name      *string   `json:"name,omitempty"`
	BlobID    string    `json:"-"`
	// Personal marks a context that holds a person's own logins; sessions
	// using it run in stealth by default (docs/stealth.md). Locale and
	// Timezone are that person's, for those sessions.
	Personal bool   `json:"personal,omitempty"`
	Locale   string `json:"locale,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// ContextOptions are what a new context records about its person.
type ContextOptions struct {
	Personal         bool
	Locale, Timezone string
}

const contextCols = "id,created_at,updated_at,project_id,name,coalesce(blob_id,''),personal,coalesce(locale,''),coalesce(timezone,'')"

func scanContext(row pgx.Row) (Context, error) {
	var c Context
	err := row.Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt, &c.ProjectID, &c.Name, &c.BlobID, &c.Personal, &c.Locale, &c.Timezone)
	return c, missing(err)
}

// CreateContext creates an empty context.
// Names are unique per project among contexts that are not deleted.
func (s *Store) CreateContext(ctx context.Context, project string, name *string, o ContextOptions) (Context, error) {
	c, err := scanContext(s.db.QueryRow(ctx, "INSERT INTO contexts(project_id,name,personal,locale,timezone) VALUES($1,$2,$3,nullif($4,''),nullif($5,'')) RETURNING "+contextCols,
		project, name, o.Personal, o.Locale, o.Timezone))
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return c, ErrContextNameExists
	}
	return c, err
}

// ConfirmContextSave lets a live session that asked to confirm its context
// save (browserSettings.context.confirmSave) save it when it ends cleanly.
func (s *Store) ConfirmContextSave(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET context_confirmed=true WHERE project_id=$1 AND id=$2
		AND status IN ('PENDING','RUNNING') AND context_persist AND context_confirm`, project, id)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	if _, err := s.Get(ctx, project, id); err != nil {
		return err
	}
	return contract.ErrNotRunning
}

// ContextSaveAllowed reports whether a persisting session may save its
// context: always, unless it asked to confirm the save and has not.
func (s *Store) ContextSaveAllowed(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, "SELECT NOT context_confirm OR context_confirmed FROM sessions WHERE id=$1", id).Scan(&ok)
	return ok, missing(err)
}

// Context returns a project-scoped context.
func (s *Store) Context(ctx context.Context, project, id string) (Context, error) {
	return scanContext(s.db.QueryRow(ctx, "SELECT "+contextCols+" FROM contexts WHERE project_id=$1 AND id=$2 AND NOT deleted", project, id))
}

// TouchContext records the deprecated SDK update call.
func (s *Store) TouchContext(ctx context.Context, project, id string) (Context, error) {
	return scanContext(s.db.QueryRow(ctx, "UPDATE contexts SET updated_at=now() WHERE project_id=$1 AND id=$2 AND NOT deleted RETURNING "+contextCols, project, id))
}

// leaseHeldOn is true while the writer lease of the context with id ref is
// held: its holder is a live session whose lease has not expired (a lock
// from a replica older than leases has none and counts as held), or a
// session that ended in the last five minutes and may still be saving.
// saveState releases that lock once the save is done.
func leaseHeldOn(ref string) string {
	return `EXISTS (SELECT FROM contexts c JOIN sessions s ON s.id=c.locked_by
	WHERE c.id=` + ref + ` AND ((s.status IN ('PENDING','RUNNING') AND coalesce(c.lease_expires_at,'infinity') > now())
		OR s.ended_at > now()-interval '5 minutes'))`
}

// leaseHeld is leaseHeldOn for context $1.
var leaseHeld = leaseHeldOn("$1")

// DeleteContext marks a context deleted and returns its blobs (the profile
// and any cookie checkpoint) for removal. A context whose writer lease is
// held cannot be deleted.
func (s *Store) DeleteContext(ctx context.Context, project, id string) ([]string, error) {
	var blob string
	var blobs []string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var holder string
		if err := tx.QueryRow(ctx, "SELECT coalesce(blob_id,''),coalesce(locked_by,'') FROM contexts WHERE project_id=$1 AND id=$2 AND NOT deleted FOR UPDATE", project, id).Scan(&blob, &holder); err != nil {
			return missing(err)
		}
		if holder != "" {
			var live bool
			if err := tx.QueryRow(ctx, "SELECT "+leaseHeld, id).Scan(&live); err != nil {
				return err
			}
			if live {
				return ErrContextInUse
			}
		}
		var journal string
		if err := tx.QueryRow(ctx, "SELECT coalesce(journal_blob_id,'') FROM contexts WHERE id=$1", id).Scan(&journal); err != nil {
			return err
		}
		if journal != "" {
			blobs = append(blobs, journal)
		}
		_, err := tx.Exec(ctx, "UPDATE contexts SET deleted=true,blob_id=NULL,journal_blob_id=NULL,journal_at=NULL,locked_by=NULL,lease_expires_at=NULL,updated_at=now() WHERE id=$1", id)
		return err
	})
	if blob != "" {
		blobs = append(blobs, blob)
	}
	return blobs, err
}

// DeleteContextRemoving deletes a context and its blobs (the profile and
// any cookie checkpoint) together: remove is called with the blobs while the
// context row is locked, and the context is marked deleted only once it
// succeeds. If remove fails nothing changes, so the delete can be retried
// and no saved profile is left without a row naming it. A context whose
// writer lease is held cannot be deleted.
func (s *Store) DeleteContextRemoving(ctx context.Context, project, id string, remove func(context.Context, []string) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var blob, journal, holder string
		if err := tx.QueryRow(ctx, "SELECT coalesce(blob_id,''),coalesce(journal_blob_id,''),coalesce(locked_by,'') FROM contexts WHERE project_id=$1 AND id=$2 AND NOT deleted FOR UPDATE",
			project, id).Scan(&blob, &journal, &holder); err != nil {
			return missing(err)
		}
		if holder != "" {
			var live bool
			if err := tx.QueryRow(ctx, "SELECT "+leaseHeld, id).Scan(&live); err != nil {
				return err
			}
			if live {
				return ErrContextInUse
			}
		}
		var blobs []string
		for _, b := range []string{journal, blob} {
			if b != "" {
				blobs = append(blobs, b)
			}
		}
		if len(blobs) > 0 {
			if err := remove(ctx, blobs); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE contexts SET deleted=true,blob_id=NULL,journal_blob_id=NULL,journal_at=NULL,locked_by=NULL,lease_expires_at=NULL,updated_at=now() WHERE id=$1", id)
		return err
	})
}

// ContextSummary is a context as openbase contexts list shows it.
type ContextSummary struct {
	Context
	// Saved is true once a session has stored a profile in the context.
	Saved bool `json:"saved"`
	// InUse is true while a live session holds the context for persisting.
	InUse bool `json:"inUse"`
}

// Contexts lists a project's contexts, most recently updated first, optionally
// only those with the given name.
func (s *Store) Contexts(ctx context.Context, project string, name *string, limit int) ([]ContextSummary, error) {
	rows, err := s.db.Query(ctx, "SELECT "+contextCols+`,blob_id IS NOT NULL,
		`+leaseHeldOn("contexts.id")+`
		FROM contexts WHERE project_id=$1 AND NOT deleted AND ($2::text IS NULL OR name=$2)
		ORDER BY updated_at DESC,id LIMIT $3`, project, name, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []ContextSummary{}
	for rows.Next() {
		var c ContextSummary
		if err := rows.Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt, &c.ProjectID, &c.Name, &c.BlobID, &c.Personal, &c.Locale, &c.Timezone, &c.Saved, &c.InUse); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// ContextHolder returns the session that holds a project's context for
// persisting, which may have ended and still be saving it. No holder is
// contract.ErrNotFound.
func (s *Store) ContextHolder(ctx context.Context, project, id string) (Session, error) {
	var holder string
	if err := s.db.QueryRow(ctx, "SELECT coalesce(locked_by,'') FROM contexts WHERE id=$1 AND project_id=$2 AND NOT deleted", id, project).Scan(&holder); err != nil {
		return Session{}, missing(err)
	}
	return s.Get(ctx, project, holder)
}

// ContextBlob returns the saved profile of a context that is not deleted.
func (s *Store) ContextBlob(ctx context.Context, id string) (string, error) {
	var blob string
	err := s.db.QueryRow(ctx, "SELECT coalesce(blob_id,'') FROM contexts WHERE id=$1 AND NOT deleted", id).Scan(&blob)
	return blob, missing(err)
}

// SaveContext swaps in a newly written profile and returns the blobs it
// replaced: the previous profile and the cookie checkpoint, which the new
// profile supersedes. It succeeds only while the saving session still holds
// the context.
func (s *Store) SaveContext(ctx context.Context, id, session, blob string) ([]string, error) {
	var old, journal string
	// The row is locked before the replaced blobs are read, so a save that
	// waited on another write returns that write's blobs for removal.
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT coalesce(blob_id,''),coalesce(journal_blob_id,'') FROM contexts WHERE id=$1 AND locked_by=$2 AND NOT deleted FOR UPDATE",
			id, session).Scan(&old, &journal); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE contexts SET blob_id=$2,journal_blob_id=NULL,journal_at=NULL,updated_at=now() WHERE id=$1", id, blob)
		return err
	})
	if err != nil {
		return nil, missing(err)
	}
	return nonEmpty(old, journal), nil
}

// SaveCookies stores a cookie checkpoint for a context and returns the one it
// replaced. It succeeds only while session holds the context's writer lease
// and still runs, so a checkpoint that arrives after the session ended (and
// after its clean save) is refused.
func (s *Store) SaveCookies(ctx context.Context, id, session, blob string) (string, error) {
	var old string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT coalesce(c.journal_blob_id,'') FROM contexts c"+
			" WHERE c.id=$1 AND c.locked_by=$2 AND NOT c.deleted AND c.lease_expires_at > now()"+
			" AND EXISTS (SELECT FROM sessions s WHERE s.id=$2 AND s.status='RUNNING') FOR UPDATE OF c", id, session).Scan(&old); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE contexts SET journal_blob_id=$2,journal_at=now() WHERE id=$1", id, blob)
		return err
	})
	if err != nil {
		return "", missing(err)
	}
	return old, nil
}

// ContextJournal returns a context's cookie checkpoint, or "" when its
// profile is current.
func (s *Store) ContextJournal(ctx context.Context, id string) (string, error) {
	var blob string
	err := s.db.QueryRow(ctx, "SELECT coalesce(journal_blob_id,'') FROM contexts WHERE id=$1 AND NOT deleted", id).Scan(&blob)
	return blob, missing(err)
}

// RenewContextLeases extends the writer leases of the live sessions replica
// owns. It runs with every replica heartbeat.
func (s *Store) RenewContextLeases(ctx context.Context, replica string, lease time.Duration) error {
	_, err := s.db.Exec(ctx, `UPDATE contexts c SET lease_expires_at=now()+$2*interval '1 second'
		FROM sessions s WHERE s.id=c.locked_by AND s.owner=$1 AND s.status IN ('PENDING','RUNNING')`, replica, seconds(lease))
	return err
}

func nonEmpty(ids ...string) []string {
	out := ids[:0]
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// UnlockContexts releases the contexts a session held for persisting.
func (s *Store) UnlockContexts(ctx context.Context, session string) error {
	_, err := s.db.Exec(ctx, "UPDATE contexts SET locked_by=NULL,lease_expires_at=NULL WHERE locked_by=$1", session)
	return err
}

// UnlockStale releases locks held by sessions that already ended, for example
// after a control-plane restart reconciled them as lost, and leases that
// expired because no replica renewed them. A session saves its context after
// it is marked ended (within two minutes), so a lock stays with a session
// that ended in the last five minutes; releasing it then would fail that save.
func (s *Store) UnlockStale(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `UPDATE contexts c SET locked_by=NULL,lease_expires_at=NULL WHERE locked_by IS NOT NULL
		AND (c.lease_expires_at < now()-interval '5 minutes' OR NOT EXISTS (SELECT FROM sessions s WHERE s.id=c.locked_by
			AND (s.status IN ('PENDING','RUNNING') OR s.ended_at > now()-interval '5 minutes')))`)
	return err
}

// Download is a file a session's browser saved.
type Download struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	Filename  string    `json:"filename"`
	MimeType  string    `json:"mimeType"`
	Size      int64     `json:"size"`
	Checksum  string    `json:"checksum"`
	CreatedAt time.Time `json:"createdAt"`
	BlobID    string    `json:"-"`
}

const downloadCols = "id,session_id,filename,mime_type,size,checksum,created_at,blob_id"

func scanDownload(row pgx.Row) (Download, error) {
	var d Download
	err := row.Scan(&d.ID, &d.SessionID, &d.Filename, &d.MimeType, &d.Size, &d.Checksum, &d.CreatedAt, &d.BlobID)
	return d, missing(err)
}

// PutDownload records a captured file. A repeated push of the same name
// replaces the earlier copy; the replaced blob is returned for removal.
func (s *Store) PutDownload(ctx context.Context, session string, d Download) (string, error) {
	var old string
	err := s.db.QueryRow(ctx, `WITH prev AS (SELECT blob_id FROM downloads WHERE session_id=$1 AND filename=$2)
		INSERT INTO downloads(project_id,session_id,filename,mime_type,size,checksum,blob_id)
		SELECT project_id,id,$2,$3,$4,$5,$6 FROM sessions WHERE id=$1
		ON CONFLICT (session_id,filename) DO UPDATE SET mime_type=excluded.mime_type,size=excluded.size,
			checksum=excluded.checksum,blob_id=excluded.blob_id,created_at=now()
		RETURNING coalesce((SELECT blob_id FROM prev),'')`, session, d.Filename, d.MimeType, d.Size, d.Checksum, d.BlobID).Scan(&old)
	return old, missing(err)
}

// DownloadUsage returns how many downloads a session has stored and their
// total size, leaving out except (a push of that name replaces its copy).
func (s *Store) DownloadUsage(ctx context.Context, session, except string) (int, int64, error) {
	var n int
	var size int64
	err := s.db.QueryRow(ctx, "SELECT count(*),coalesce(sum(size),0)::bigint FROM downloads WHERE session_id=$1 AND filename<>$2", session, except).Scan(&n, &size)
	return n, size, err
}

// DownloadFilter narrows GET /v1/downloads. Zero values mean no filter.
type DownloadFilter struct {
	SessionID, Filename, MimeType string
	MinSize, MaxSize              *float64
	CreatedAfter, CreatedBefore   *time.Time
	Limit, Offset                 int
}

// Downloads returns one page of a session's downloads and the total match count.
func (s *Store) Downloads(ctx context.Context, project string, f DownloadFilter) ([]Download, int, error) {
	where := `project_id=$1 AND session_id=$2 AND ($3='' OR filename=$3) AND ($4='' OR mime_type=$4)
		AND ($5::float8 IS NULL OR size>=$5) AND ($6::float8 IS NULL OR size<=$6)
		AND ($7::timestamptz IS NULL OR created_at>$7) AND ($8::timestamptz IS NULL OR created_at<$8)`
	args := []any{project, f.SessionID, f.Filename, f.MimeType, f.MinSize, f.MaxSize, f.CreatedAfter, f.CreatedBefore}
	var total int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM downloads WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(ctx, "SELECT "+downloadCols+" FROM downloads WHERE "+where+" ORDER BY created_at DESC,id LIMIT $9 OFFSET $10", append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	list, err := collectDownloads(rows)
	return list, total, err
}

func collectDownloads(rows pgx.Rows) ([]Download, error) {
	defer rows.Close()
	list := []Download{}
	for rows.Next() {
		d, err := scanDownload(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// SessionDownloads returns every download of a project-scoped session.
func (s *Store) SessionDownloads(ctx context.Context, project, session string) ([]Download, error) {
	rows, err := s.db.Query(ctx, "SELECT "+downloadCols+" FROM downloads WHERE project_id=$1 AND session_id=$2 ORDER BY created_at,id", project, session)
	if err != nil {
		return nil, err
	}
	return collectDownloads(rows)
}

// Download returns one project-scoped download.
func (s *Store) Download(ctx context.Context, project, id string) (Download, error) {
	return scanDownload(s.db.QueryRow(ctx, "SELECT "+downloadCols+" FROM downloads WHERE project_id=$1 AND id=$2", project, id))
}

// DeleteDownload removes a download and returns its blob.
func (s *Store) DeleteDownload(ctx context.Context, project, id string) (string, error) {
	var blob string
	err := s.db.QueryRow(ctx, "DELETE FROM downloads WHERE project_id=$1 AND id=$2 RETURNING blob_id", project, id).Scan(&blob)
	return blob, missing(err)
}

// Certificate is a CA certificate a project installs into chosen sessions.
type Certificate struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	ProjectID string    `json:"projectId"`
}

const certificateCols = "id,created_at,updated_at,project_id"

func scanCertificate(row pgx.Row) (Certificate, error) {
	var c Certificate
	err := row.Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt, &c.ProjectID)
	return c, missing(err)
}

// CreateCertificate stores a validated PEM certificate.
func (s *Store) CreateCertificate(ctx context.Context, project, pem string) (Certificate, error) {
	return scanCertificate(s.db.QueryRow(ctx, "INSERT INTO certificates(project_id,pem) VALUES($1,$2) RETURNING "+certificateCols, project, pem))
}

// Certificate returns one project-scoped certificate.
func (s *Store) Certificate(ctx context.Context, project, id string) (Certificate, error) {
	return scanCertificate(s.db.QueryRow(ctx, "SELECT "+certificateCols+" FROM certificates WHERE project_id=$1 AND id=$2 AND NOT deleted", project, id))
}

// Certificates lists a project's certificates, newest first.
func (s *Store) Certificates(ctx context.Context, project string) ([]Certificate, error) {
	rows, err := s.db.Query(ctx, "SELECT "+certificateCols+" FROM certificates WHERE project_id=$1 AND NOT deleted ORDER BY created_at DESC,id", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Certificate{}
	for rows.Next() {
		c, err := scanCertificate(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// DeleteCertificate removes a certificate from future sessions.
func (s *Store) DeleteCertificate(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "UPDATE certificates SET deleted=true,updated_at=now() WHERE project_id=$1 AND id=$2 AND NOT deleted", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// CertificatePEMs returns the PEM text of the given certificate IDs, in order.
func (s *Store) CertificatePEMs(ctx context.Context, ids []string) ([]string, error) {
	pems := make([]string, 0, len(ids))
	for _, id := range ids {
		var pem string
		if err := s.db.QueryRow(ctx, "SELECT pem FROM certificates WHERE id=$1", id).Scan(&pem); err != nil {
			return nil, missing(err)
		}
		pems = append(pems, pem)
	}
	return pems, nil
}
