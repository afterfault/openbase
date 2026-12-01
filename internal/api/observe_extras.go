// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/redact"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/wire"
)

// observeExtraRoutes mounts resource maps, wire timing ("explain slow"), the
// stats timeline and crash reports.
func (a *API) observeExtraRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"POST /v1/x/resource-maps":             a.createResourceMap,
		"GET /v1/x/resource-maps":              a.listResourceMaps,
		"GET /v1/x/resource-maps/{id}":         a.getResourceMap,
		"DELETE /v1/x/resource-maps/{id}":      a.deleteResourceMap,
		"GET /v1/x/resource-maps/{id}/archive": a.resourceMapArchive,
		"GET /v1/x/sessions/{id}/resource-map": a.sessionResourceMap,
		"GET /v1/x/sessions/{id}/explain-slow": a.explainSlow,
		"GET /v1/x/sessions/{id}/har":          a.sessionHAR,
		"GET /v1/x/sessions/{id}/stats":        a.sessionStats,
		"GET /v1/x/crash-reports":              a.listCrashReports,
		"GET /v1/x/crash-reports/{id}":         a.getCrashReport,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
}

// mapError turns map input problems into 400s.
func mapError(err error) error {
	var re resmap.Error
	if errors.As(err, &re) {
		return bad(err.Error())
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return problem{http.StatusRequestEntityTooLarge, "the upload is over OPENBASE_RESOURCE_MAP_MAX_BYTES"}
	}
	return err
}

// mapUploads bounds the resource map uploads the control plane builds at
// once (each may hold up to RESOURCE_MAP_MAX_BYTES of bodies), and
// mapProjects allows one at a time per project.
var (
	mapUploads  = make(chan struct{}, 3)
	mapProjects sync.Map
)

// createResourceMap stores a map built from a HAR, a JSON manifest, a
// directory (tar or tar.gz with manifest.json) or a session recorded with
// browserSettings.resourceMap.mode "record".
func (a *API) createResourceMap(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if _, busy := mapProjects.LoadOrStore(p.ID, true); busy {
		return problem{http.StatusTooManyRequests, "the project is already creating a resource map; try again when it is done"}
	}
	defer mapProjects.Delete(p.ID)
	select {
	case mapUploads <- struct{}{}:
		defer func() { <-mapUploads }()
	case <-r.Context().Done():
		return r.Context().Err()
	}
	limit := a.cfg.ResourceMapMaxBytes
	// HAR bodies may be base64 (4/3 larger) and come with JSON around them.
	r.Body = http.MaxBytesReader(w, r.Body, limit/3*4+(8<<20))
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	key, err := resmap.ProjectKey(a.cfg.SecretKey, p.ID)
	if err != nil {
		return err
	}
	opts := resmap.Options{Limit: limit, BodyKey: key, KeepCredentials: q.Get("keepCredentials") == "true"}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var (
		m       *resmap.Map
		skipped int
		source  string
	)
	switch ct {
	case "application/x-tar", "application/gzip", "application/x-gzip", "application/octet-stream":
		source = "directory"
		m, err = resmap.FromDirectory(r.Body, limit)
	case "", "application/json":
		var u *resmap.Upload
		if u, err = resmap.ParseUpload(r.Body, opts); err != nil {
			return mapError(err)
		}
		if name == "" {
			name = strings.TrimSpace(u.Name)
		}
		m, skipped, source = u.Map, u.Skipped, u.Source
		if u.SessionID != "" {
			opts.KeepCredentials = opts.KeepCredentials || u.KeepCredentials
			source = "session"
			m, skipped, err = a.capturedMap(r.Context(), p, u.SessionID, opts)
		}
	default:
		return problem{http.StatusUnsupportedMediaType, "send application/json (HAR, manifest or sessionId) or application/x-tar / application/gzip (a directory with manifest.json)"}
	}
	if err != nil {
		return mapError(err)
	}
	if len(m.Entries) == 0 {
		return bad("the resource map has no entries")
	}
	if utf8.RuneCountInString(name) > 200 || !utf8.ValidString(name) {
		return bad("name must be valid UTF-8 of at most 200 characters")
	}
	if err := a.mapQuota(r.Context(), p, m.Size()); err != nil {
		return err
	}
	blobID := uuid.NewString()
	// The archive streams into the blob store; it is never held whole.
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(m.WriteArchive(pw)) }()
	err = a.blobs.Put(keys.ForProject(r.Context(), p.ID), blobID, pr)
	_ = pr.CloseWithError(errors.New("archive upload ended"))
	if err != nil {
		return err
	}
	rec, err := a.db.AddResourceMap(r.Context(), store.ResourceMap{ProjectID: p.ID, Name: name, Source: source,
		Entries: len(m.Entries), Bytes: m.Size(), BlobID: blobID}, a.cfg.ResourceMapProjectMaxCount, a.cfg.ResourceMapProjectMaxBytes)
	if err != nil {
		_ = a.blobs.Remove(context.WithoutCancel(r.Context()), blobID)
		return mapQuotaError(err)
	}
	write(w, http.StatusCreated, map[string]any{"id": rec.ID, "createdAt": rec.CreatedAt, "name": rec.Name, "source": rec.Source,
		"entries": rec.Entries, "bytes": rec.Bytes, "skipped": skipped})
	return nil
}

// mapQuota refuses a map that would take the project over its quotas before
// the archive is written (AddResourceMap checks again, atomically).
func (a *API) mapQuota(ctx context.Context, p store.Project, size int64) error {
	count, total, err := a.db.ResourceMapUsage(ctx, p.ID)
	if err != nil {
		return err
	}
	return mapQuotaError(store.CheckMapQuota(count, total, size, a.cfg.ResourceMapProjectMaxCount, a.cfg.ResourceMapProjectMaxBytes))
}

func mapQuotaError(err error) error {
	switch {
	case errors.Is(err, store.ErrMapCount):
		return problem{http.StatusTooManyRequests, "the project has OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT resource maps; delete one first"}
	case errors.Is(err, store.ErrMapBytes):
		return problem{http.StatusRequestEntityTooLarge, "the project's resource maps would exceed OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES; delete one first"}
	}
	return err
}

// capturedMap builds a map from a session's recorded responses.
func (a *API) capturedMap(ctx context.Context, p store.Project, id string, opts resmap.Options) (*resmap.Map, int, error) {
	record, err := a.db.Get(ctx, p.ID, id)
	if err != nil {
		return nil, 0, err
	}
	if record.Observe.ResourceMapMode != resmap.ModeRecord {
		return nil, 0, bad("the session was not created with browserSettings.resourceMap.mode \"record\"")
	}
	opts.KeepCredentials = opts.KeepCredentials || record.Observe.KeepCredentials
	return resmap.FromCaptured(func(add func(resmap.Captured) error) error {
		return a.eachLine(ctx, record.ID, "mapcapture", func(line []byte) error {
			var c resmap.Captured
			if json.Unmarshal(line, &c) != nil {
				return nil
			}
			return add(c)
		})
	}, opts)
}

func listLimit(r *http.Request, fallback, most int) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > most {
		return 0, bad("limit must be 1 to " + strconv.Itoa(most))
	}
	return n, nil
}

func (a *API) listResourceMaps(w http.ResponseWriter, r *http.Request, p store.Project) error {
	n, err := listLimit(r, 100, 1000)
	if err != nil {
		return err
	}
	maps, err := a.db.ResourceMaps(r.Context(), p.ID, n)
	if err != nil {
		return err
	}
	if maps == nil {
		maps = []store.ResourceMap{}
	}
	write(w, 200, maps)
	return nil
}

func (a *API) getResourceMap(w http.ResponseWriter, r *http.Request, p store.Project) error {
	m, err := a.db.ResourceMap(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, m)
	return nil
}

// deleteResourceMap removes a map. Running sessions keep the copy they
// loaded; sessions that have not loaded it yet fail to start.
func (a *API) deleteResourceMap(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if uuid.Validate(r.PathValue("id")) != nil {
		return contract.ErrNotFound
	}
	blobID, err := a.db.DeleteResourceMap(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	_ = a.blobs.Remove(context.WithoutCancel(r.Context()), blobID)
	write(w, 200, map[string]any{"id": r.PathValue("id"), "deleted": true})
	return nil
}

func (a *API) resourceMapArchive(w http.ResponseWriter, r *http.Request, p store.Project) error {
	m, err := a.db.ResourceMap(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.sendArchive(w, r, m)
}

func (a *API) sendArchive(w http.ResponseWriter, r *http.Request, m store.ResourceMap) error {
	f, err := a.blobs.Open(keys.ForProject(r.Context(), m.ProjectID), m.BlobID)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="resource-map-`+m.ID+`.tar.gz"`)
	_, _ = io.Copy(w, f)
	return nil
}

// serveResourceMap gives a live session's agent the map it was created with.
func (a *API) serveResourceMap(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() || record.Observe.ResourceMapID == "" {
		fail(w, contract.ErrNotFound)
		return
	}
	m, err := a.db.ResourceMap(r.Context(), record.ProjectID, record.Observe.ResourceMapID)
	if err == nil {
		err = a.sendArchive(w, r, m)
	}
	if err != nil {
		fail(w, err)
	}
}

// mapEvent is one request in a session's resource-map report.
type mapEvent struct {
	At           time.Time `json:"at"`
	Outcome      string    `json:"outcome"`
	Method       string    `json:"method"`
	URL          string    `json:"url"`
	Status       int       `json:"status,omitempty"`
	ResourceType string    `json:"resourceType,omitempty"`
}

// parseMapEvent reads one line of the agent's mapevents stream, whose "at"
// is Unix milliseconds.
func parseMapEvent(line []byte) (mapEvent, bool) {
	var v struct {
		At           int64  `json:"at"`
		Outcome      string `json:"outcome"`
		Method       string `json:"method"`
		URL          string `json:"url"`
		Status       int    `json:"status"`
		ResourceType string `json:"resourceType"`
	}
	if json.Unmarshal(line, &v) != nil || v.Outcome == "" {
		return mapEvent{}, false
	}
	// The agent masks secrets already; this covers lines from older agents.
	return mapEvent{At: time.UnixMilli(v.At).UTC(), Outcome: v.Outcome, Method: v.Method, URL: redact.URL(v.URL), Status: v.Status, ResourceType: v.ResourceType}, true
}

// sessionResourceMap reports how a session used its map: what was served,
// what went to the network and every unmapped request.
func (a *API) sessionResourceMap(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if record.Observe.ResourceMapMode == "" {
		return bad("the session has no resource map (browserSettings.resourceMap)")
	}
	out := map[string]any{"mode": record.Observe.ResourceMapMode}
	if record.Observe.ResourceMapID != "" {
		out["resourceMapId"] = record.Observe.ResourceMapID
	}
	served, passed, missed, blocked, captured := 0, 0, 0, 0, 0
	misses := []mapEvent{}
	err = a.eachLine(r.Context(), record.ID, "mapevents", func(line []byte) error {
		e, ok := parseMapEvent(line)
		if !ok {
			return nil
		}
		switch e.Outcome {
		case "served":
			served++
		case "passthrough":
			passed++
			if len(misses) < 5000 {
				misses = append(misses, e)
			}
		case "miss", "socket":
			missed++
			if len(misses) < 5000 {
				misses = append(misses, e)
			}
		case "blocked":
			blocked++
			if len(misses) < 5000 {
				misses = append(misses, e)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if record.Observe.ResourceMapMode == resmap.ModeRecord {
		err = a.eachLine(r.Context(), record.ID, "mapcapture", func([]byte) error {
			captured++
			return nil
		})
		if err != nil {
			return err
		}
		out["captured"] = captured
	} else {
		out["served"], out["passedThrough"], out["failed"], out["blocked"] = served, passed, missed, blocked
		out["unmapped"] = misses
	}
	dropped, err := a.db.ObserveDropped(r.Context(), record.ID)
	if err != nil {
		return err
	}
	out["dropped"] = dropped
	write(w, 200, out)
	return nil
}

// netLine is a network stream line, read for wire timing and the HAR.
type netLine struct {
	wire.Request
	MimeType string `json:"mimeType"`
	Protocol string `json:"protocol"`
}

func (a *API) networkLines(ctx context.Context, session string) ([]netLine, error) {
	var out []netLine
	err := a.eachLine(ctx, session, "network", func(line []byte) error {
		var n netLine
		if len(out) < 200000 && json.Unmarshal(line, &n) == nil && n.URL != "" {
			out = append(out, n)
		}
		return nil
	})
	return out, err
}

// journal returns the session's CDP commands with the agent's own time for
// each, where wire timing measured it.
func (a *API) journal(ctx context.Context, session string) ([]wire.Command, error) {
	jc, err := a.db.JournalCommands(ctx, session)
	if err != nil {
		return nil, err
	}
	cmds := make([]wire.Command, 0, len(jc))
	for _, c := range jc {
		if c.RequestAt.IsZero() || c.ResponseAt.IsZero() {
			continue
		}
		cmds = append(cmds, wire.Command{Method: c.Method, At: c.RequestAt.UTC(),
			GatewayMS: float64(c.ResponseAt.Sub(c.RequestAt).Microseconds()) / 1000})
	}
	var timings []wire.AgentTiming
	err = a.eachLine(ctx, session, "cdptiming", func(line []byte) error {
		var t wire.AgentTiming
		if json.Unmarshal(line, &t) == nil && t.Method != "" {
			timings = append(timings, t)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	wire.Pair(cmds, timings)
	return cmds, nil
}

func (a *API) samples(ctx context.Context, session string) ([]wire.Sample, error) {
	var out []wire.Sample
	err := a.eachLine(ctx, session, "stats", func(line []byte) error {
		var s wire.Sample
		if json.Unmarshal(line, &s) == nil && s.Event == "" {
			out = append(out, s)
		}
		return nil
	})
	return out, err
}

func timeParam(v string) (time.Time, bool, error) {
	if v == "" {
		return time.Time{}, false, nil
	}
	if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.UnixMilli(ms).UTC(), true, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return t, false, bad("from and to are RFC 3339 times or Unix milliseconds")
	}
	return t.UTC(), true, nil
}

// explainSlow splits where a session's (or one step's) time went: network by
// phase and host, main-thread work, the browser answering CDP and the
// gateway's own overhead, and flags stalls, bursts, long TTFB and slow DNS.
// A step is one CDP command from the gateway journal: step=N (1-based) or
// step=slowest.
func (a *API) explainSlow(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rep, err := a.ExplainSlow(r.Context(), p, r.PathValue("id"), r.URL.Query())
	if err != nil {
		return err
	}
	write(w, 200, rep)
	return nil
}

// ExplainSlow builds the explain-slow report of one session (MCP uses it).
// q takes step (N or slowest), from and to.
func (a *API) ExplainSlow(ctx context.Context, p store.Project, id string, q url.Values) (wire.Report, error) {
	var none wire.Report
	record, err := a.db.Get(ctx, p.ID, id)
	if err != nil {
		return none, err
	}
	from, to := record.CreatedAt.UTC(), time.Now().UTC()
	if record.EndedAt != nil {
		to = record.EndedAt.UTC()
	}
	if t, ok, err := timeParam(q.Get("from")); err != nil {
		return none, err
	} else if ok {
		from = t
	}
	if t, ok, err := timeParam(q.Get("to")); err != nil {
		return none, err
	} else if ok {
		to = t
	}
	cmds, err := a.journal(ctx, record.ID)
	if err != nil {
		return none, err
	}
	var step *wire.Command
	if s := q.Get("step"); s != "" {
		if len(cmds) == 0 {
			return none, bad("steps come from the gateway's CDP journal: create the session with browserSettings.logSession")
		}
		i := 0
		if s == "slowest" {
			for j := range cmds {
				if cmds[j].GatewayMS > cmds[i].GatewayMS {
					i = j
				}
			}
		} else if n, err := strconv.Atoi(s); err != nil || n < 1 || n > len(cmds) {
			return none, bad("step must be slowest or 1 to " + strconv.Itoa(len(cmds)))
		} else {
			i = n - 1
		}
		c := cmds[i]
		step = &c
		from, to = c.At, c.At.Add(time.Duration(c.GatewayMS*float64(time.Millisecond)))
	}
	if to.Before(from) {
		return none, bad("to is before from")
	}
	lines, err := a.networkLines(ctx, record.ID)
	if err != nil {
		return none, err
	}
	reqs := make([]wire.Request, len(lines))
	for i, l := range lines {
		reqs[i] = l.Request
	}
	samples, err := a.samples(ctx, record.ID)
	if err != nil {
		return none, err
	}
	rep := wire.Explain(reqs, cmds, samples, from, to, wire.DefaultThresholds)
	rep.Step = step
	return rep, nil
}

// sessionHAR exports the network log as HAR 1.2, with per-phase timings when
// the session had wire timing. Headers and bodies are not part of the log.
func (a *API) sessionHAR(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	lines, err := a.networkLines(r.Context(), record.ID)
	if err != nil {
		return err
	}
	entries := make([]map[string]any, 0, len(lines))
	for _, l := range lines {
		proto := l.Protocol
		if proto == "" {
			proto = "unknown"
		}
		timings := map[string]any{"blocked": -1, "dns": -1, "connect": -1, "ssl": -1, "send": 0, "wait": l.Duration, "receive": 0}
		if t := l.Timing; t != nil {
			timings = map[string]any{"blocked": t.Blocked, "dns": t.DNS, "connect": t.Connect + t.TLS, "ssl": t.TLS,
				"send": t.Send, "wait": t.Wait, "receive": t.Receive}
		}
		e := map[string]any{
			"startedDateTime": time.UnixMicro(int64(l.Started * 1000)).UTC().Format(time.RFC3339Nano),
			"time":            l.Duration,
			"request": map[string]any{"method": l.Method, "url": redact.URL(l.URL), "httpVersion": proto, "cookies": []any{}, "headers": []any{},
				"queryString": []any{}, "headersSize": -1, "bodySize": -1},
			"response": map[string]any{"status": l.Status, "statusText": "", "httpVersion": proto, "cookies": []any{}, "headers": []any{},
				"content": map[string]any{"size": -1, "mimeType": l.MimeType}, "redirectURL": "", "headersSize": -1, "bodySize": l.Bytes},
			"cache":         map[string]any{},
			"timings":       timings,
			"_resourceType": l.ResourceType,
		}
		if l.Failed != "" {
			e["_error"] = l.Failed
		}
		if l.FromCache {
			e["_fromCache"] = true
		}
		entries = append(entries, e)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="session-`+record.ID+`.har"`)
	write(w, 200, map[string]any{"log": map[string]any{"version": "1.2",
		"creator": map[string]any{"name": "OpenBase", "version": "1"}, "pages": []any{}, "entries": entries}})
	return nil
}

// sessionStats returns the stats timeline (browser RSS, JS heap, CPU, open
// targets and agent events on one monotonic clock with a wall-clock anchor)
// and the gateway's CDP commands on the same wall clock.
func (a *API) sessionStats(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	samples := []json.RawMessage{}
	err = a.eachLine(r.Context(), record.ID, "stats", func(line []byte) error {
		if len(samples) < 100000 && json.Valid(line) {
			samples = append(samples, json.RawMessage(append([]byte(nil), line...)))
		}
		return nil
	})
	if err != nil {
		return err
	}
	cmds, err := a.journal(r.Context(), record.ID)
	if err != nil {
		return err
	}
	if len(cmds) > 20000 {
		cmds = cmds[len(cmds)-20000:]
	}
	gateway := make([]map[string]any, 0, len(cmds))
	for _, c := range cmds {
		gateway = append(gateway, map[string]any{"wall": c.At.UnixMilli(), "method": c.Method, "gatewayMs": c.GatewayMS})
	}
	dropped, err := a.db.ObserveDropped(r.Context(), record.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"enabled": record.Observe.Stats || record.Observe.WireTiming, "samples": samples,
		"gateway": gateway, "dropped": dropped})
	return nil
}

func (a *API) listCrashReports(w http.ResponseWriter, r *http.Request, p store.Project) error {
	n, err := listLimit(r, 50, 500)
	if err != nil {
		return err
	}
	session := r.URL.Query().Get("sessionId")
	if session != "" && uuid.Validate(session) != nil {
		return bad("sessionId must be a session id")
	}
	reports, err := a.db.CrashReports(r.Context(), p.ID, session, n)
	if err != nil {
		return err
	}
	if reports == nil {
		reports = []store.CrashReport{}
	}
	write(w, 200, reports)
	return nil
}

func (a *API) getCrashReport(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if uuid.Validate(r.PathValue("id")) != nil {
		return contract.ErrNotFound
	}
	c, err := a.db.CrashReport(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, c)
	return nil
}

// clip keeps at most n bytes of s, on a rune boundary, and drops anything
// that is not printable ASCII-safe text.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// sanitizeCrash keeps only what a crash report may hold.
func sanitizeCrash(c *contract.CrashContext) error {
	switch c.Kind {
	case "renderer", "browser":
	default:
		return bad("kind must be renderer or browser")
	}
	c.TargetType, c.Status, c.Signal, c.BrowserVersion = clip(c.TargetType, 32), clip(c.Status, 32), clip(c.Signal, 32), clip(c.BrowserVersion, 128)
	methods := make([]string, 0, min(len(c.LastMethods), 50))
	for _, m := range c.LastMethods[max(0, len(c.LastMethods)-50):] {
		if contract.CDPMethodName.MatchString(m) {
			methods = append(methods, m)
		}
	}
	c.LastMethods = methods
	c.MemoryBytes, c.MemoryPeakBytes, c.MemoryLimitBytes, c.UptimeMS = max(c.MemoryBytes, 0), max(c.MemoryPeakBytes, 0), max(c.MemoryLimitBytes, 0), max(c.UptimeMS, 0)
	if c.At.IsZero() || c.At.After(time.Now().Add(time.Minute)) {
		c.At = time.Now().UTC()
	}
	return nil
}

// maxCrashesPerSession bounds what one sandbox can file.
const maxCrashesPerSession = 20

// receiveCrash stores a crash report from a session's agent.
func (a *API) receiveCrash(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() && (record.EndedAt == nil || time.Since(*record.EndedAt) > time.Minute) {
		fail(w, contract.ErrNotRunning)
		return
	}
	var c contract.CrashContext
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		fail(w, bad("expected a crash report"))
		return
	}
	if err := sanitizeCrash(&c); err != nil {
		fail(w, err)
		return
	}
	prior, err := a.db.CrashReports(r.Context(), record.ProjectID, id, maxCrashesPerSession)
	if err != nil {
		fail(w, err)
		return
	}
	if len(prior) >= maxCrashesPerSession {
		fail(w, problem{http.StatusTooManyRequests, "the session filed its crash report limit"})
		return
	}
	added, err := a.db.AddCrashReport(r.Context(), record.ProjectID, id, store.CrashReport{CrashContext: c, Image: a.cfg.BrowserImage}, a.cfg.CrashReportsKeep)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, http.StatusCreated, map[string]string{"id": added.ID})
}
