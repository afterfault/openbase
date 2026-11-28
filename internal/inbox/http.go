// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Public serves the inbox REST API under /v1/x/inboxes:
//
//	POST /v1/x/inboxes                        {"ttlSeconds"?} -> 201 Inbox
//	GET  /v1/x/inboxes/{idOrAddress}          -> Inbox
//	GET  /v1/x/inboxes/{idOrAddress}/messages ?wait=&since=&subject=&limit= -> {"messages":[...]}
func (s *Service) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/x/inboxes", s.handleCreate)
	mux.HandleFunc("GET /v1/x/inboxes/{inbox}", s.handleGet)
	mux.HandleFunc("GET /v1/x/inboxes/{inbox}/messages", s.handleMessages)
	notAllowed := func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
	mux.HandleFunc("/v1/x/inboxes", notAllowed)
	mux.HandleFunc("/v1/x/inboxes/{inbox}", notAllowed)
	mux.HandleFunc("/v1/x/inboxes/{inbox}/messages", notAllowed)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "resource not found")
	})
	return mux
}

func (s *Service) project(r *http.Request) (string, error) {
	if s.auth == nil {
		return "", contract.ErrUnauthorized
	}
	return s.auth(r)
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	project, err := s.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var body struct {
		TTLSeconds *int64 `json:"ttlSeconds"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		s.fail(w, r, fmt.Errorf("%w: request body must be a JSON object with optional ttlSeconds", ErrInvalid))
		return
	}
	var ttl time.Duration
	if body.TTLSeconds != nil {
		if *body.TTLSeconds <= 0 || *body.TTLSeconds > int64(maxTTL/time.Second) {
			s.fail(w, r, fmt.Errorf("%w: ttlSeconds must be between 60 and 604800", ErrInvalid))
			return
		}
		ttl = time.Duration(*body.TTLSeconds) * time.Second
	}
	inbox, err := s.Create(r.Context(), project, ttl)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, inbox)
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) {
	project, err := s.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	inbox, err := s.db.ProjectInbox(r.Context(), project, r.PathValue("inbox"))
	if err != nil {
		s.fail(w, r, fmt.Errorf("find inbox: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, inbox)
}

func (s *Service) handleMessages(w http.ResponseWriter, r *http.Request) {
	project, err := s.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q, err := parseQuery(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.Messages(r.Context(), project, r.PathValue("inbox"), q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]store.InboxMessage{"messages": list})
}

func parseQuery(r *http.Request) (Query, error) {
	v := r.URL.Query()
	q := Query{SubjectContains: v.Get("subject")}
	if s := v.Get("wait"); s != "" {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || f < 0 || f > maxWait.Seconds() {
			return q, fmt.Errorf("%w: wait must be a number of seconds from 0 to 120", ErrInvalid)
		}
		q.Wait = time.Duration(f * float64(time.Second))
	}
	if s := v.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, fmt.Errorf("%w: since must be an RFC 3339 timestamp", ErrInvalid)
		}
		q.Since = t
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return q, fmt.Errorf("%w: limit must be between 1 and 100", ErrInvalid)
		}
		q.Limit = n
	}
	return q, nil
}

// fail maps an error to the Browserbase error envelope.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, contract.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized")
	case errors.Is(err, contract.ErrNotFound):
		writeError(w, http.StatusNotFound, "inbox not found")
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case r.Context().Err() != nil:
		// The client went away; nobody reads a response.
	default:
		s.log.Error("inbox request failed", "method", r.Method, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]any{"statusCode": code, "error": http.StatusText(code), "message": message})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
