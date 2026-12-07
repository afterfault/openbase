// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/store"
)

// Routes are the HTTP routes Handler serves, for registering on a mux.
var Routes = []string{"POST /v1/x/runs/{id}/compile", "/v1/x/compiled", "/v1/x/compiled/", "/v1/x/compiled-runs/"}

// Handler serves compile's HTTP API (docs/compile.md).
func (s *Service) Handler(auth func(*http.Request) (store.Project, error)) http.Handler {
	mux := http.NewServeMux()
	h := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, p store.Project) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := auth(r)
			if err != nil {
				fail(w, err)
				return
			}
			v, err := fn(w, r, p)
			if err != nil {
				fail(w, err)
				return
			}
			if v != nil {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			}
		})
	}
	h("POST /v1/x/runs/{id}/compile", func(w http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		var in struct {
			Name string `json:"name"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c, err := s.Compile(r.Context(), p, r.PathValue("id"), in.Name)
		if err != nil {
			return nil, err
		}
		w.WriteHeader(http.StatusCreated)
		return c, nil
	})
	h("GET /v1/x/compiled", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		fs, err := s.DB.CompiledFns(r.Context(), p.ID)
		if fs == nil {
			fs = []store.CompiledFunction{}
		}
		return map[string]any{"functions": fs}, err
	})
	h("GET /v1/x/compiled/{id}", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		return s.Get(r.Context(), p, r.PathValue("id"), 0)
	})
	h("DELETE /v1/x/compiled/{id}", func(w http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		f, err := s.DB.CompiledFn(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if err := s.DB.DeleteCompiled(r.Context(), p.ID, f.ID); err != nil {
			return nil, err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil, nil
	})
	h("GET /v1/x/compiled/{id}/versions", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		f, err := s.DB.CompiledFn(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		vs, err := s.DB.CompiledVersions(r.Context(), p.ID, f.ID)
		return map[string]any{"versions": vs}, err
	})
	version := func(r *http.Request) (int, error) {
		v, err := strconv.Atoi(r.PathValue("v"))
		if err != nil || v < 1 {
			return 0, fmt.Errorf("%w: version must be a number from 1", ErrBad)
		}
		return v, nil
	}
	h("GET /v1/x/compiled/{id}/versions/{v}", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		v, err := version(r)
		if err != nil {
			return nil, err
		}
		return s.Get(r.Context(), p, r.PathValue("id"), v)
	})
	h("GET /v1/x/compiled/{id}/versions/{v}/playwright", func(w http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		v, err := version(r)
		if err != nil {
			return nil, err
		}
		c, err := s.Get(r.Context(), p, r.PathValue("id"), v)
		if err != nil {
			return nil, err
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, Playwright(c.Manifest))
		return nil, nil
	})
	h("POST /v1/x/compiled/{id}/versions/{v}/promote", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		v, err := version(r)
		if err != nil {
			return nil, err
		}
		return s.Promote(r.Context(), p, r.PathValue("id"), v)
	})
	h("POST /v1/x/compiled/{id}/run", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		var o RunOptions
		if err := decode(r, &o); err != nil {
			return nil, err
		}
		return s.Run(r.Context(), p, r.PathValue("id"), o)
	})
	h("GET /v1/x/compiled/{id}/runs", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		f, err := s.DB.CompiledFn(r.Context(), p.ID, r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		runs, err := s.DB.CompiledRuns(r.Context(), p.ID, f.ID)
		if runs == nil {
			runs = []store.CompiledRun{}
		}
		return map[string]any{"runs": runs}, err
	})
	h("GET /v1/x/compiled-runs/{id}", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		wait := 0
		if q := r.URL.Query().Get("waitMs"); q != "" {
			wait, _ = strconv.Atoi(q)
		}
		return s.Wait(r.Context(), p, r.PathValue("id"), min(time.Duration(max(wait, 0))*time.Millisecond, 5*time.Minute))
	})
	h("POST /v1/x/compiled-runs/{id}/repair", func(_ http.ResponseWriter, r *http.Request, p store.Project) (any, error) {
		var in struct {
			Fix
			WaitMs int `json:"waitMs"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		wait := time.Duration(in.WaitMs) * time.Millisecond
		if wait <= 0 {
			wait = time.Minute
		}
		return s.Answer(r.Context(), p, r.PathValue("id"), in.Fix, min(wait, 5*time.Minute))
	})
	return mux
}

func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrBad, err)
	}
	return nil
}

func fail(w http.ResponseWriter, err error) {
	code, msg := api.Problem(err)
	switch {
	case errors.Is(err, ErrBad), errors.Is(err, ErrInputs):
		code, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrCompiledExists), errors.Is(err, store.ErrNotPaused), errors.Is(err, store.ErrNotCandidate), errors.Is(err, store.ErrCompiledMoved):
		code, msg = http.StatusConflict, err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"statusCode": code, "error": http.StatusText(code), "message": msg})
}
