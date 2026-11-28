// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/functions"
	"github.com/afterfault/openbase/internal/store"
)

func (a *API) functionsOn() error {
	if a.platform.Functions == nil {
		return problem{501, "functions are not enabled on this server (see docs/functions.md)"}
	}
	return nil
}

func offsetPage(r *http.Request) (offset, limit int, err error) {
	if limit, err = queryLimit(r, 20, 100); err != nil {
		return 0, 0, err
	}
	if s := r.URL.Query().Get("offset"); s != "" {
		if offset, err = strconv.Atoi(s); err != nil || offset < 0 {
			return 0, 0, bad("offset must be a non-negative integer")
		}
	}
	return offset, limit, nil
}

func statusFilter(r *http.Request, allowed ...string) (string, error) {
	s := r.URL.Query().Get("status")
	if s == "" {
		return "", nil
	}
	for _, v := range allowed {
		if s == v {
			return s, nil
		}
	}
	return "", bad("status must be one of " + strings.Join(allowed, ", "))
}

// deployFunctions accepts the Browserbase CLI's multipart upload: a
// metadata part {"entrypoint"} and an archive part (a .tar.gz of the project).
func (a *API) deployFunctions(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.functionsOn(); err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.cfg.FunctionArchiveMaxBytes+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		return bad("expected multipart/form-data with metadata and archive parts")
	}
	var meta struct {
		Entrypoint string `json:"entrypoint"`
	}
	var archive []byte
	var sawMeta bool
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return bad("malformed multipart body or archive too large")
		}
		switch part.FormName() {
		case "metadata":
			raw, err := io.ReadAll(io.LimitReader(part, 64<<10))
			if err != nil {
				return bad("malformed metadata part")
			}
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if dec.Decode(&meta) != nil {
				return bad("metadata must be a JSON object with entrypoint")
			}
			sawMeta = true
		case "archive":
			archive, err = io.ReadAll(io.LimitReader(part, a.cfg.FunctionArchiveMaxBytes+1))
			if err != nil {
				return bad("malformed multipart body or archive too large")
			}
			if int64(len(archive)) > a.cfg.FunctionArchiveMaxBytes {
				return problem{413, "archive exceeds OPENBASE_FUNCTION_ARCHIVE_MAX_BYTES"}
			}
		default:
			return bad("unknown multipart part " + part.FormName())
		}
	}
	if !sawMeta || len(archive) == 0 {
		return bad("metadata and archive parts are required")
	}
	e := meta.Entrypoint
	if e == "" || len(e) > 512 || strings.HasPrefix(e, "/") || strings.Contains(e, "\\") || path.Clean(e) != e || strings.HasPrefix(e, "../") || e == ".." {
		return bad("entrypoint must be a relative path inside the archive, such as index.ts")
	}
	if len(archive) < 2 || archive[0] != 0x1f || archive[1] != 0x8b {
		return bad("archive must be a gzip-compressed tar")
	}
	b, err := a.platform.Functions.Deploy(r.Context(), p.ID, e, archive)
	if errors.Is(err, functions.ErrBusy) {
		return problem{429, err.Error()}
	}
	if err != nil {
		return err
	}
	write(w, 201, b)
	return nil
}

func (a *API) listFunctions(w http.ResponseWriter, r *http.Request, p store.Project) error {
	offset, limit, err := offsetPage(r)
	if err != nil {
		return err
	}
	list, total, err := a.db.Functions(r.Context(), p.ID, offset, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"data": list, "total": total})
	return nil
}

func (a *API) getFunction(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	f, err := a.db.GetFunction(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, f)
	return nil
}

func (a *API) listBuilds(w http.ResponseWriter, r *http.Request, p store.Project) error {
	offset, limit, err := offsetPage(r)
	if err != nil {
		return err
	}
	status, err := statusFilter(r, "QUEUED", "RUNNING", "COMPLETED", "FAILED")
	if err != nil {
		return err
	}
	list, total, err := a.db.Builds(r.Context(), p.ID, status, offset, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"data": list, "total": total})
	return nil
}

func (a *API) getBuild(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	b, err := a.db.GetBuild(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, b)
	return nil
}

func (a *API) writeLogs(w http.ResponseWriter, r *http.Request, owner string) error {
	logs, err := a.db.FunctionLogs(r.Context(), owner)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"logs": logs, "total": len(logs)})
	return nil
}

func (a *API) buildLogs(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if _, err := a.db.GetBuild(r.Context(), p.ID, id); err != nil {
		return err
	}
	return a.writeLogs(w, r, id)
}

func (a *API) getInvocation(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	inv, err := a.db.GetInvocation(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, inv)
	return nil
}

func (a *API) invocationLogs(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if _, err := a.db.GetInvocation(r.Context(), p.ID, id); err != nil {
		return err
	}
	return a.writeLogs(w, r, id)
}

var invocationStatuses = []string{"PENDING", "RUNNING", "COMPLETED", "FAILED"}

func (a *API) invocations(w http.ResponseWriter, r *http.Request, p store.Project, version string) error {
	offset, limit, err := offsetPage(r)
	if err != nil {
		return err
	}
	status, err := statusFilter(r, invocationStatuses...)
	if err != nil {
		return err
	}
	list, total, err := a.db.Invocations(r.Context(), p.ID, version, status, offset, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"results": list, "total": total})
	return nil
}

func (a *API) versionInvocations(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if _, err := a.db.GetVersion(r.Context(), p.ID, id); err != nil {
		return err
	}
	return a.invocations(w, r, p, id)
}

// listProjectInvocations is the dashboard's history of every invocation.
func (a *API) listProjectInvocations(w http.ResponseWriter, r *http.Request, p store.Project) error {
	return a.invocations(w, r, p, "")
}

func (a *API) getVersion(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	v, err := a.db.GetVersion(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, v)
	return nil
}

func (a *API) listVersions(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	offset, limit, err := offsetPage(r)
	if err != nil {
		return err
	}
	if _, err := a.db.GetFunction(r.Context(), p.ID, id); err != nil {
		return err
	}
	list, total, err := a.db.Versions(r.Context(), p.ID, id, offset, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"results": list, "total": total})
	return nil
}

func (a *API) invokeFunction(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.functionsOn(); err != nil {
		return err
	}
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var v struct {
		Params              json.RawMessage `json:"params"`
		SessionCreateParams json.RawMessage `json:"sessionCreateParams"`
	}
	if _, err := strict(w, r, &v, true, "params", "sessionCreateParams"); err != nil {
		return err
	}
	if len(v.Params) == 0 || string(v.Params) == "null" {
		v.Params = json.RawMessage("{}")
	}
	if v.Params[0] != '{' {
		return bad("params must be a JSON object")
	}
	if string(v.SessionCreateParams) == "null" {
		v.SessionCreateParams = nil
	}
	if _, err := a.db.GetFunction(r.Context(), p.ID, id); err != nil {
		return err
	}
	inv, err := a.platform.Functions.Invoke(r.Context(), p, id, v.Params, v.SessionCreateParams)
	if errors.Is(err, functions.ErrNoVersion) {
		return problem{409, "function has no built version yet"}
	}
	if errors.Is(err, functions.ErrBusy) {
		return problem{429, err.Error()}
	}
	if err != nil {
		return err
	}
	write(w, 202, inv)
	return nil
}

func (a *API) attachSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var v struct {
		SecretID string `json:"secretId"`
	}
	if _, err := strict(w, r, &v, false, "secretId"); err != nil {
		return err
	}
	if err := validID(v.SecretID); err != nil {
		return bad("secretId must name a secret of this project")
	}
	if _, err := a.db.GetSecret(r.Context(), p.ID, v.SecretID); err != nil {
		return bad("secretId must name a secret of this project")
	}
	if err := a.db.AttachSecret(r.Context(), p.ID, id, v.SecretID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) functionSecrets(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	pg, err := secretPage(r)
	if err != nil {
		return err
	}
	if _, err := a.db.GetFunction(r.Context(), p.ID, id); err != nil {
		return err
	}
	list, next, err := a.db.FunctionSecrets(r.Context(), id, pg)
	if err != nil {
		return err
	}
	cursorPage(w, list, pg.Limit, next)
	return nil
}

func (a *API) detachSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id, sid := r.PathValue("id"), r.PathValue("secretId")
	if err := validID(id); err != nil {
		return err
	}
	if err := validID(sid); err != nil {
		return err
	}
	if err := a.db.DetachSecret(r.Context(), p.ID, id, sid); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
