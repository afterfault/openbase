// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Session statuses in the Browserbase API.
const (
	Pending   = "PENDING"
	Running   = "RUNNING"
	Completed = "COMPLETED"
	TimedOut  = "TIMED_OUT"
	Failed    = "ERROR"
)

// ErrCapacity means admission would exceed the project's concurrency.
var ErrCapacity = errors.New("project concurrency limit reached")

// ErrDeploymentCapacity refuses a create when the deployment already holds
// CreateParams.MaxSessions PENDING or RUNNING sessions.
var ErrDeploymentCapacity = errors.New("deployment session capacity reached")

// ErrStartCapacity is ErrDeploymentCapacity for a create refused because the
// deployment already has CreateParams.MaxStarting PENDING sessions.
var ErrStartCapacity = fmt.Errorf("%w: too many sessions starting", ErrDeploymentCapacity)

// ErrMemoryCapacity is ErrDeploymentCapacity for a create refused because
// the session host has no room for it above its memory floor
// (CreateParams.Memory).
var ErrMemoryCapacity = fmt.Errorf("%w: session host memory low", ErrDeploymentCapacity)

// StartQueued begins the start path of a session admitted past the start
// cap to be served from a warm pool (CreateParams.WarmFirst), which is
// StartQueued+":"+pool: it holds no start slot until TakeStartSlot gives it
// one for a cold start.
const StartQueued = "queued"

// startingSQL selects the sessions that hold a start slot: pending, and
// neither served from a warm pool (no browser starts for them) nor queued
// for one.
const startingSQL = "status='PENDING' AND start_path NOT IN ('warm','fork:warm') AND start_path NOT LIKE '" + StartQueued + "%'"

// unseenSQL counts the starts whose memory the session host's available
// memory does not show yet: sessions admitted and not running, and warm
// browsers starting. A running session is not one: the host's reading
// already has its browser, and counting it again at a whole working set
// refused creates on a host with most of its memory free. What a running
// session grows by later is what the floor is for.
const unseenSQL = `(SELECT count(*) FROM sessions WHERE status='PENDING')
	+(SELECT count(*) FROM warm_sandboxes WHERE state='starting')`

// slotless reports whether a session with start path path holds no start
// slot: served from a warm pool, or queued for one.
func slotless(path string) bool {
	return path == "warm" || path == "fork:warm" || strings.HasPrefix(path, StartQueued)
}

// MemoryGuard is the session host's memory as admission sees it. With a
// Floor, a start is admitted only while Available, less WorkingSet for it
// and for every start the host may not show yet (unseenSQL), stays at or
// above Floor.
type MemoryGuard struct {
	Available, Floor, WorkingSet int64
}

// Room is how many more starts the guard admits with unseen starts the
// host does not show yet; no limit without a Floor.
func (m MemoryGuard) Room(unseen int) int {
	switch {
	case m.Floor <= 0:
		return math.MaxInt
	case m.Available < m.Floor:
		return 0
	case m.WorkingSet <= 0:
		return math.MaxInt
	}
	return max(int((m.Available-m.Floor)/m.WorkingSet)-unseen, 0)
}

// Busy is a capacity refusal (ErrCapacity, ErrDeploymentCapacity or
// ErrStartCapacity) that the client may retry after RetryAfter. Limit is
// the cap that refused it and Starting the sessions starting at the time.
type Busy struct {
	Err             error
	RetryAfter      time.Duration
	Limit, Starting int
}

func (b *Busy) Error() string { return b.Err.Error() }
func (b *Busy) Unwrap() error { return b.Err }

// admitLock is the advisory lock key that serializes the deployment-wide
// capacity check, so concurrent creates in different projects cannot both
// take the last slot.
const admitLock = 0x6f62_6164_6d69 // "obadmi"

// ErrUnknownResourceMap rejects a session naming a map its project lacks.
var ErrUnknownResourceMap = errors.New("browserSettings.resourceMap.id names no resource map of this project")

// CreateParams contains validated admission settings.
type CreateParams struct {
	// ID, when set, is the new session's ID (a function invocation names its
	// session before starting it); otherwise one is generated.
	ID                                             string
	ProjectID, Region, ExtensionID, IdempotencyKey string
	PublicBase, ConnectBase                        string
	Timeout                                        int
	KeepAlive, RecordSession, LogSession           bool
	SoftwareWebGL                                  bool
	// BlockResources lists resource types Chromium blocks in this session.
	BlockResources []string
	// Audio gives the session a virtual speaker and microphone.
	Audio bool
	// Camera gives the session a camera the agent feeds.
	Camera bool
	// IdleTimeoutSec is the session's idle sleep (0: off).
	IdleTimeoutSec int
	// Observe holds the opt-in observability settings.
	Observe ObserveOptions
	// BotAuth signs the session's requests with Web Bot Auth; nil does not.
	BotAuth  *BotAuthOptions
	Viewport contract.Viewport
	Metadata json.RawMessage
	Labels   []string
	// State track: a context to restore (and save when ContextPersist) and CA
	// certificates to install.
	ContextID      string
	ContextPersist bool
	// CreatorKey and CreatorClient record who starts the session: the API
	// key's id and, for MCP clients, the client's label.
	CreatorKey, CreatorClient string
	// ContextConfirm saves the context only after ConfirmContextSave, so a
	// session that is abandoned, fails or times out leaves it unchanged.
	ContextConfirm bool
	// ContextLease is how long the writer lease lasts before the replica's
	// heartbeat must renew it (ContextLease when zero).
	ContextLease   time.Duration
	CACertificates []string
	// Egress is the sealed per-session proxy configuration, cleared at the end.
	Egress []byte
	// Owner is the replica that admits the session and runs its lifecycle.
	Owner string
	// FunctionBridge gives the session the socket a function container uses
	// to reach its browser and egress proxy.
	FunctionBridge bool
	// MaxSessions caps PENDING and RUNNING sessions across all projects and
	// MaxStarting the PENDING ones (0 or less: no cap). RetryAfter is what a
	// capacity refusal tells the client to wait.
	MaxSessions, MaxStarting int
	RetryAfter               time.Duration
	// StartReserve leaves that many of MaxStarting's slots to other creates:
	// a live fork waiting for a slot yields to creates that were refused.
	StartReserve int
	// Memory refuses the create with ErrMemoryCapacity when the session
	// host has no room for it (MemoryGuard).
	Memory MemoryGuard
	// WarmFirst admits the create past MaxStarting for warm pool WarmPool,
	// whose browsers start under WarmSpec, to serve, while that pool has
	// more ready browsers than sessions already queued for it; its row
	// starts as StartQueued+":"+WarmPool.
	WarmFirst          bool
	WarmPool, WarmSpec string
}

// Session includes the public response and private state needed to recover it.
type Session struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"projectId"`
	CreatedAt  time.Time       `json:"createdAt"`
	StartedAt  time.Time       `json:"startedAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	EndedAt    *time.Time      `json:"endedAt,omitempty"`
	Status     string          `json:"status"`
	ProxyBytes int64           `json:"proxyBytes"`
	KeepAlive  bool            `json:"keepAlive"`
	Region     string          `json:"region"`
	Metadata   json.RawMessage `json:"userMetadata,omitempty"`

	PublicBase, ConnectBase string                 `json:"-"`
	RunningAt               *time.Time             `json:"-"`
	AgentURL                string                 `json:"-"`
	ExtensionID             string                 `json:"-"`
	Viewport                contract.Viewport      `json:"-"`
	FailureReason           contract.FailureReason `json:"-"`
	FailureDetail           string                 `json:"-"`
	ContextID               string                 `json:"-"`
	ContextPersist          bool                   `json:"-"`
	CACertificates          []string               `json:"-"`
	Egress                  []byte                 `json:"-"`
	RecordSession           bool                   `json:"-"`
	// Owner is the control-plane replica running the lifecycle; StartPath
	// says how the sandbox was obtained (cold, warm or cold:<reason>).
	Owner            string          `json:"-"`
	ReleaseRequested bool            `json:"-"`
	StartPath        string          `json:"-"`
	FunctionBridge   bool            `json:"-"`
	SoftwareWebGL    bool            `json:"-"`
	BlockResources   []string        `json:"-"`
	Audio            bool            `json:"-"`
	Camera           bool            `json:"-"`
	Observe          ObserveOptions  `json:"-"`
	BotAuth          *BotAuthOptions `json:"-"`
	// CrashReportID is the session's newest crash report, "" without one.
	CrashReportID string `json:"-"`
	// IdleTimeoutSec pauses the sandbox after that many seconds with no CDP
	// traffic (0: never); PausedAt is when it was paused, nil while running.
	IdleTimeoutSec int        `json:"-"`
	PausedAt       *time.Time `json:"-"`
	// ActivityTimeoutSec, when set, ends the session that many seconds
	// after its last tool call instead of at a fixed time (see
	// ExtendSession).
	ActivityTimeoutSec int `json:"-"`
	// LinkEpoch signs the session's live-view and recording links; revoking
	// them increments it.
	LinkEpoch int64 `json:"-"`
	// CreatorKey is the id of the API key that started the session ("" for
	// sessions the control plane starts itself, or from before creators
	// were kept); CreatorClient is the MCP client's label, "" over REST.
	CreatorKey    string `json:"-"`
	CreatorClient string `json:"-"`
}

// Live reports whether a final transition is still possible.
func (s Session) Live() bool { return s.Status == Pending || s.Status == Running }

// Original restores the exact successful create snapshot, including after release.
func (s Session) Original() Session {
	s.Status = Running
	s.UpdatedAt = *s.RunningAt
	s.EndedAt = nil
	return s
}

const sessionCols = `id,project_id,created_at,updated_at,expires_at,ended_at,status,
	keep_alive,region,metadata,running_at,agent_url,coalesce(extension_id,''),viewport_width,viewport_height,failure_reason,failure_detail,public_base,connect_base,
	coalesce(context_id,''),context_persist,ca_certificates,egress,record_session,proxy_bytes,coalesce(owner,''),release_requested,start_path,function_bridge,software_webgl,block_resources,
	observe_options,coalesce(crash_report_id,''),bot_auth,idle_timeout_sec,paused_at,activity_timeout_sec,` + linkEpoch + `,creator_key,creator_client,audio,camera`

// linkEpoch is the epoch a session's links are signed for: its own plus its
// project's. Both only grow, so revoking either changes it.
const linkEpoch = `link_epoch+coalesce((SELECT p.link_epoch FROM projects p WHERE p.id=sessions.project_id),0)`

func session(row pgx.Row) (Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.ProjectID, &s.CreatedAt, &s.UpdatedAt, &s.ExpiresAt, &s.EndedAt, &s.Status, &s.KeepAlive, &s.Region, &s.Metadata, &s.RunningAt, &s.AgentURL, &s.ExtensionID, &s.Viewport.Width, &s.Viewport.Height, &s.FailureReason, &s.FailureDetail, &s.PublicBase, &s.ConnectBase, &s.ContextID, &s.ContextPersist, &s.CACertificates, &s.Egress, &s.RecordSession, &s.ProxyBytes, &s.Owner, &s.ReleaseRequested, &s.StartPath, &s.FunctionBridge, &s.SoftwareWebGL, &s.BlockResources, &s.Observe, &s.CrashReportID, &s.BotAuth, &s.IdleTimeoutSec, &s.PausedAt, &s.ActivityTimeoutSec, &s.LinkEpoch, &s.CreatorKey, &s.CreatorClient, &s.Audio, &s.Camera)
	s.StartedAt = s.CreatedAt
	return s, missing(err)
}

const retryQuery = "SELECT " + sessionCols + ` FROM sessions WHERE project_id=$1 AND idempotency_key=$2
    AND created_at>clock_timestamp()-interval '24 hours' ORDER BY created_at DESC LIMIT 1`

func retryDigest(key string) string {
	if key == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

// Retry returns the admitted request associated with a per-project idempotency key.
func (s *Store) Retry(ctx context.Context, project, key string) (Session, error) {
	return session(s.db.QueryRow(ctx, retryQuery, project, retryDigest(key)))
}

// admitLockWait is how long one admission attempt waits for the project row
// or the deployment admission lock. Every create of a project takes its row
// in turn, so on a busy host a create queued behind others would learn that
// the server is full only after all of them had their turn. An attempt that
// waits this long checks the committed sessions without a lock instead.
const admitLockWait = 100 * time.Millisecond

// admitBegin starts an admission with admitLockWait as its lock timeout, in
// the same round trip as BEGIN; admitWait starts one that waits its turn.
var (
	admitBegin = pgx.TxOptions{BeginQuery: fmt.Sprintf("BEGIN; SET LOCAL lock_timeout = %d", admitLockWait.Milliseconds())}
	admitWait  = pgx.TxOptions{BeginQuery: "BEGIN; SET LOCAL lock_timeout = 0"}
)

// Admit serializes retries and capacity checks on the project row. Both a
// PENDING sandbox and a healthy one consume one slot. A create the
// committed sessions already refuse is refused before it waits for the
// locks, and so is one that waits longer than admitLockWait for them while
// the limits have filled; with room, it then waits for its turn.
func (s *Store) Admit(ctx context.Context, p CreateParams) (Session, bool, error) {
	if err := s.refuseFull(ctx, p); err != nil {
		return Session{}, false, err
	}
	record, fresh, err := s.admit(ctx, p, admitBegin)
	if !lockTimedOut(err) {
		return record, fresh, err
	}
	if err := s.refuseFull(ctx, p); err != nil {
		return Session{}, false, err
	}
	return s.admit(ctx, p, admitWait)
}

func lockTimedOut(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "55P03"
}

// refuseFull is the refusal the committed sessions decide for a create,
// read without a lock, or nil when the create must take its turn: its
// project and the deployment have room, or it retries a create that was
// admitted (its turn replays it). A refusal holds for the moment it was
// read, like one from the locked path: a session ending later frees a slot
// for the create's retry after Retry-After.
func (s *Store) refuseFull(ctx context.Context, p CreateParams) error {
	var (
		limit, count, starting, live int
		deleting, admitted           bool
	)
	err := s.db.QueryRow(ctx, `WITH live AS (SELECT count(*) FILTER (WHERE `+startingSQL+`) AS starting, count(*) AS n FROM sessions WHERE status IN ('PENDING','RUNNING'))
		SELECT p.concurrency,(SELECT count(*) FROM sessions WHERE project_id=p.id AND status IN ('PENDING','RUNNING')),live.starting,live.n,
			EXISTS (SELECT FROM project_deletions WHERE project_id=p.id),
			EXISTS (SELECT FROM sessions WHERE project_id=p.id AND idempotency_key=$2 AND created_at>clock_timestamp()-interval '24 hours')
		FROM projects p, live WHERE p.id=$1`, p.ProjectID, retryDigest(p.IdempotencyKey)).Scan(&limit, &count, &starting, &live, &deleting, &admitted)
	switch {
	case err != nil:
		return missing(err)
	case deleting:
		return contract.ErrNotFound
	case admitted:
		return nil
	}
	if err := projectBusy(p, limit, count); err != nil {
		return err
	}
	return deploymentBusy(p, starting, live)
}

// projectBusy refuses a create when the project's live sessions fill its
// concurrency.
func projectBusy(p CreateParams, limit, live int) error {
	if live >= limit {
		return &Busy{Err: ErrCapacity, RetryAfter: p.RetryAfter, Limit: limit}
	}
	return nil
}

// deploymentBusy refuses a create when the deployment's live or starting
// sessions fill its caps (less the start slots it leaves to others).
func deploymentBusy(p CreateParams, starting, live int) error {
	if p.MaxSessions > 0 && live >= p.MaxSessions {
		return &Busy{Err: ErrDeploymentCapacity, RetryAfter: p.RetryAfter, Limit: p.MaxSessions, Starting: starting}
	}
	if p.MaxStarting > 0 && starting >= p.MaxStarting-max(p.StartReserve, 0) && !p.WarmFirst {
		return &Busy{Err: ErrStartCapacity, RetryAfter: p.RetryAfter, Limit: p.MaxStarting, Starting: starting}
	}
	return nil
}

// admit is one admission attempt; begun with admitBegin, it fails with a
// lock timeout (55P03) when it waited admitLockWait for a lock.
func (s *Store) admit(ctx context.Context, p CreateParams, begin pgx.TxOptions) (record Session, fresh bool, err error) {
	err = pgx.BeginTxFunc(ctx, s.db, begin, func(tx pgx.Tx) error {
		var limit, timeout int
		if err := tx.QueryRow(ctx, "SELECT concurrency,default_timeout FROM projects WHERE id=$1 FOR UPDATE", p.ProjectID).Scan(&limit, &timeout); err != nil {
			return missing(err)
		}
		// A separate statement, so it sees a deletion that committed while
		// this one waited for the project lock.
		var deleting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM project_deletions WHERE project_id=$1)", p.ProjectID).Scan(&deleting); err != nil {
			return err
		}
		if deleting {
			return contract.ErrNotFound
		}
		if p.IdempotencyKey != "" {
			prior, e := session(tx.QueryRow(ctx, retryQuery, p.ProjectID, retryDigest(p.IdempotencyKey)))
			if e == nil {
				record = prior
				return nil
			}
			if !errors.Is(e, contract.ErrNotFound) {
				return e
			}
		}
		if p.ExtensionID != "" {
			var id string
			if err := tx.QueryRow(ctx, "SELECT id FROM extensions WHERE id=$1 AND project_id=$2 AND published AND NOT deleted FOR SHARE", p.ExtensionID, p.ProjectID).Scan(&id); err != nil {
				return missing(err)
			}
		}
		if err := admitState(ctx, tx, p); err != nil {
			return err
		}
		if id := p.Observe.ResourceMapID; id != "" {
			var found string
			if err := tx.QueryRow(ctx, "SELECT id FROM resource_maps WHERE id=$1 AND project_id=$2 FOR SHARE", id, p.ProjectID).Scan(&found); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrUnknownResourceMap
				}
				return err
			}
		}
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE project_id=$1 AND status IN ('PENDING','RUNNING')", p.ProjectID).Scan(&count); err != nil {
			return err
		}
		if err := projectBusy(p, limit, count); err != nil {
			return err
		}
		if p.MaxSessions > 0 || p.MaxStarting > 0 || p.Memory.Floor > 0 {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(admitLock)); err != nil {
				return err
			}
			var starts, unseen int
			if err := tx.QueryRow(ctx, "SELECT count(*) FILTER (WHERE "+startingSQL+"), count(*), ("+unseenSQL+") FROM sessions WHERE status IN ('PENDING','RUNNING')").Scan(&starts, &count, &unseen); err != nil {
				return err
			}
			if err := deploymentBusy(p, starts, count); err != nil {
				return err
			}
			if p.WarmFirst {
				if p.MaxStarting <= 0 || starts < p.MaxStarting {
					p.WarmFirst = false // a slot came free: a create like any other
				} else if err := warmRoom(ctx, tx, p, starts); err != nil {
					return err
				}
			}
			// Last, so a create the caps refuse hears which cap.
			if p.Memory.Room(unseen) < 1 {
				return &Busy{Err: ErrMemoryCapacity, RetryAfter: p.RetryAfter, Starting: starts}
			}
		}
		if p.Timeout != 0 {
			timeout = p.Timeout
		}
		if p.Labels == nil {
			p.Labels = []string{}
		}
		if p.CACertificates == nil {
			p.CACertificates = []string{}
		}
		if p.BlockResources == nil {
			p.BlockResources = []string{}
		}
		var e error
		record, e = session(tx.QueryRow(ctx, `INSERT INTO sessions(id,project_id,expires_at,region,keep_alive,metadata,labels,extension_id,
			viewport_width,viewport_height,record_session,log_session,idempotency_key,public_base,connect_base,context_id,context_persist,ca_certificates,egress,function_bridge,owner,software_webgl,block_resources,observe_options,bot_auth,idle_timeout_sec,creator_key,creator_client,audio,camera,start_path)
			VALUES(coalesce(nullif($20,''),gen_random_uuid()::text),$1,now()+$2::integer*interval '1 second',$3,$4,$5,$6,nullif($7,''),$8,$9,$10,$11,nullif($12,''),$13,$14,nullif($15,''),$16,$17,$18,$19,nullif($21,''),$22,$23,$24,$25,$26,$27,$28,$29,$30,$31) RETURNING `+sessionCols,
			p.ProjectID, timeout, p.Region, p.KeepAlive, p.Metadata, p.Labels, p.ExtensionID, p.Viewport.Width, p.Viewport.Height, p.RecordSession, p.LogSession, retryDigest(p.IdempotencyKey), p.PublicBase, p.ConnectBase,
			p.ContextID, p.ContextPersist, p.CACertificates, p.Egress, p.FunctionBridge, p.ID, p.Owner, p.SoftwareWebGL, p.BlockResources, p.Observe, p.BotAuth, p.IdleTimeoutSec, p.CreatorKey, p.CreatorClient, p.Audio, p.Camera, startPath(p)))
		fresh = e == nil
		if e == nil && p.ContextPersist {
			_, e = tx.Exec(ctx, "UPDATE contexts SET locked_by=$2,lease_expires_at=now()+$3*interval '1 second' WHERE id=$1", p.ContextID, record.ID, seconds(cmp.Or(p.ContextLease, ContextLease)))
		}
		if e == nil && p.ContextPersist && p.ContextConfirm {
			_, e = tx.Exec(ctx, "UPDATE sessions SET context_confirm=true WHERE id=$1", record.ID)
		}
		if e == nil && len(p.Labels) > 0 {
			e = assignLabels(ctx, tx, p.ProjectID, record.ID, p.Labels)
		}
		return e
	})
	return record, fresh, err
}

// startPath is a new session's start path until its sandbox starts.
func startPath(p CreateParams) string {
	if p.WarmFirst {
		return StartQueued + ":" + p.WarmPool
	}
	return ""
}

// warmRoom refuses a warm-first create with ErrStartCapacity unless its
// pool has more ready browsers than sessions already queued for it. Run
// under the admission lock, so a burst cannot queue more creates than the
// pool can serve.
func warmRoom(ctx context.Context, tx pgx.Tx, p CreateParams, starts int) error {
	var ready, queued int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM warm_sandboxes WHERE pool=$1 AND spec=$2 AND state='ready'),
		(SELECT count(*) FROM sessions WHERE status='PENDING' AND start_path=$3)`, p.WarmPool, p.WarmSpec, startPath(p)).Scan(&ready, &queued); err != nil {
		return err
	}
	if ready <= queued {
		return &Busy{Err: ErrStartCapacity, RetryAfter: p.RetryAfter, Limit: p.MaxStarting, Starting: starts}
	}
	return nil
}

// UnseenStarts counts the starts whose memory the session host may not
// show yet (MemoryGuard).
func (s *Store) UnseenStarts(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, "SELECT "+unseenSQL).Scan(&n)
	return n, err
}

// TakeStartSlot gives a session a start slot for a cold start: one served
// from a warm pool or queued for one (slotless) takes a slot when fewer
// than maxStarting sessions hold one (no cap at 0 or less) and holds it from
// then on; any other pending session holds one already. It reports whether
// the session may start; ok is true only once the slot is committed.
func (s *Store) TakeStartSlot(ctx context.Context, id string, maxStarting int) (bool, error) {
	var path string
	if err := s.db.QueryRow(ctx, "SELECT start_path FROM sessions WHERE id=$1", id).Scan(&path); err != nil {
		return false, missing(err)
	}
	if !slotless(path) {
		return true, nil
	}
	ok := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(admitLock)); err != nil {
			return err
		}
		if maxStarting > 0 {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE "+startingSQL).Scan(&n); err != nil {
				return err
			}
			if n >= maxStarting {
				return nil
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE sessions SET start_path='' WHERE id=$1 AND start_path=$2", id, path)
		ok = err == nil && tag.RowsAffected() == 1
		return err
	})
	return ok && err == nil, err
}

// Get returns a project-scoped session.
func (s *Store) Get(ctx context.Context, project, id string) (Session, error) {
	return session(s.db.QueryRow(ctx, "SELECT "+sessionCols+" FROM sessions WHERE project_id=$1 AND id=$2", project, id))
}

// Lookup resolves an already authenticated internal session identifier.
func (s *Store) Lookup(ctx context.Context, id string) (Session, error) {
	return session(s.db.QueryRow(ctx, "SELECT "+sessionCols+" FROM sessions WHERE id=$1", id))
}

// LookupUndeleted is Lookup, except that a session of a project whose
// deletion has started is contract.ErrNotFound: links and uploads that carry
// their own token, not an API key, stop working when the deletion starts.
func (s *Store) LookupUndeleted(ctx context.Context, id string) (Session, error) {
	return session(s.db.QueryRow(ctx, "SELECT "+sessionCols+" FROM sessions WHERE id=$1 AND NOT EXISTS (SELECT FROM project_deletions d WHERE d.project_id=sessions.project_id)", id))
}

func (s *Store) querySessions(ctx context.Context, where string, args ...any) ([]Session, error) {
	rows, err := s.db.Query(ctx, "SELECT "+sessionCols+" FROM sessions WHERE "+where+" ORDER BY created_at DESC,id DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Session{}
	for rows.Next() {
		record, err := session(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, record)
	}
	return list, rows.Err()
}

// List returns sessions in newest-first order.
func (s *Store) List(ctx context.Context, project, status string) ([]Session, error) {
	return s.querySessions(ctx, "project_id=$1 AND ($2='' OR status=$2)", project, status)
}

// Live returns the recovery set.
func (s *Store) Live(ctx context.Context) ([]Session, error) {
	return s.querySessions(ctx, "status IN ('PENDING','RUNNING')")
}

// Ready records the first healthy observation; the timestamp survives retries and restarts.
// It also records the session's claim in the usage ledger, once.
func (s *Store) Ready(ctx context.Context, id, agentURL string) (Session, error) {
	var r Session
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var e error
		r, e = session(tx.QueryRow(ctx, `UPDATE sessions SET status='RUNNING',running_at=coalesce(running_at,now()),
		updated_at=CASE WHEN status='PENDING' THEN now() ELSE updated_at END,agent_url=$2
		WHERE id=$1 AND status IN ('PENDING','RUNNING') RETURNING `+sessionCols, id, agentURL))
		if e != nil {
			return e
		}
		return meterClaim(ctx, tx, id)
	})
	return r, err
}

// Finish makes terminal state immutable at the database boundary.
// The usage ledger gets the session's last active seconds and its stop in
// the same transaction.
func (s *Store) Finish(ctx context.Context, id, status string, reason contract.FailureReason, detail string) (Session, error) {
	return s.finishMetered(ctx, `UPDATE sessions SET status=$2,ended_at=now(),updated_at=now(),failure_reason=$3,failure_detail=$4,egress=NULL
		WHERE id=$1 AND status NOT IN ('COMPLETED','TIMED_OUT','ERROR') RETURNING `+sessionCols, id, status, reason, detail)
}

func (s *Store) finishMetered(ctx context.Context, query string, args ...any) (Session, error) {
	var r Session
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var e error
		if r, e = session(tx.QueryRow(ctx, query, args...)); e != nil {
			return e
		}
		return meterStop(ctx, tx, r)
	})
	return r, err
}

// ContextLease is the default context writer lease.
const ContextLease = time.Minute
