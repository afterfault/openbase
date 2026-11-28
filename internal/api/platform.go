// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func (a *API) platformRoutes() map[string]endpoint {
	return map[string]endpoint{
		"POST /v1/labels": a.createLabel, "GET /v1/labels": a.listLabels,
		"PATCH /v1/labels/{labelId}": a.renameLabel, "DELETE /v1/labels/{labelId}": a.deleteLabel,
		"PUT /v1/sessions/{id}/labels": a.setLabels, "GET /v1/projects/{id}/usage": a.usage,
	}
}

func labelName(name string) error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return bad("label name must be 1 to 100 characters")
	}
	return nil
}

func (a *API) createLabel(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct{ Name *string }
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Name == nil {
		return bad("name is required")
	}
	if err := labelName(*v.Name); err != nil {
		return err
	}
	l, err := a.db.CreateLabel(r.Context(), p.ID, *v.Name)
	if err != nil {
		return err
	}
	write(w, 201, l)
	return nil
}
func (a *API) renameLabel(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct{ Name *string }
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Name == nil {
		return bad("name is required")
	}
	if err := labelName(*v.Name); err != nil {
		return err
	}
	l, err := a.db.RenameLabel(r.Context(), p.ID, r.PathValue("labelId"), *v.Name)
	if err != nil {
		return err
	}
	write(w, 200, l)
	return nil
}
func (a *API) deleteLabel(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteLabel(r.Context(), p.ID, r.PathValue("labelId")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
func (a *API) listLabels(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	limit := 20
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			return bad("limit must be between 1 and 1000")
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" {
		ok, err := a.db.LabelExists(r.Context(), p.ID, cursor)
		if err != nil {
			return err
		}
		if !ok {
			return bad("invalid cursor")
		}
	}
	list, next, err := a.db.Labels(r.Context(), p.ID, cursor, limit)
	if err != nil {
		return err
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	write(w, 200, map[string]any{"data": list, "limit": limit, "nextCursor": nextCursor})
	return nil
}
func (a *API) setLabels(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct{ Labels *[]string }
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Labels == nil {
		return bad("labels is required")
	}
	if len(*v.Labels) > 1000 {
		return bad("labels accepts at most 1000 items")
	}
	names, err := uniqueLabels(*v.Labels)
	if err != nil {
		return err
	}
	list, err := a.db.SetSessionLabels(r.Context(), p.ID, r.PathValue("id"), names)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"labels": list})
	return nil
}

func uniqueLabels(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, name := range in {
		if err := labelName(name); err != nil {
			return nil, err
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func (a *API) usage(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if r.PathValue("id") != p.ID {
		return contract.ErrNotFound
	}
	u, err := a.db.ProjectUsage(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, u)
	return nil
}

// parseMetadataQuery reads the session list's q parameter, Browserbase's
// user_metadata query syntax: one or more clauses joined by AND, each
// user_metadata['key']['nested']:value where value is a quoted string or a
// JSON number, true, false or null.
func parseMetadataQuery(q string) ([]store.MetadataMatch, error) {
	invalid := bad("invalid q: expected user_metadata['key']:'value' clauses joined by AND")
	var out []store.MetadataMatch
	s := strings.TrimSpace(q)
	for {
		rest, ok := strings.CutPrefix(s, "user_metadata")
		if !ok {
			return nil, invalid
		}
		var m store.MetadataMatch
		for strings.HasPrefix(rest, "[") {
			key, after, ok := quoted(rest[1:])
			if !ok || !strings.HasPrefix(after, "]") || key == "" {
				return nil, invalid
			}
			m.Path = append(m.Path, key)
			rest = after[1:]
		}
		if len(m.Path) == 0 || len(m.Path) > 10 {
			return nil, invalid
		}
		rest = strings.TrimLeft(rest, " ")
		if !strings.HasPrefix(rest, ":") {
			return nil, invalid
		}
		rest = strings.TrimLeft(rest[1:], " ")
		if value, after, ok := quoted(rest); ok {
			m.Value, _ = json.Marshal(value)
			rest = after
		} else {
			end := strings.IndexAny(rest, " ")
			if end < 0 {
				end = len(rest)
			}
			literal := rest[:end]
			var probe any
			if literal == "" || json.Unmarshal([]byte(literal), &probe) != nil {
				return nil, invalid
			}
			if _, isMap := probe.(map[string]any); isMap {
				return nil, invalid
			}
			if _, isList := probe.([]any); isList {
				return nil, invalid
			}
			m.Value = json.RawMessage(literal)
			rest = rest[end:]
		}
		out = append(out, m)
		rest = strings.TrimSpace(rest)
		if rest == "" {
			if len(out) > 20 {
				return nil, invalid
			}
			return out, nil
		}
		next, ok := cutFold(rest, "AND ")
		if !ok {
			return nil, invalid
		}
		s = strings.TrimSpace(next)
	}
}

// quoted reads a single- or double-quoted string with backslash escapes.
func quoted(s string) (string, string, bool) {
	if s == "" || (s[0] != '\'' && s[0] != '"') {
		return "", s, false
	}
	quote := s[0]
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == quote:
			return b.String(), s[i+1:], true
		default:
			b.WriteByte(c)
		}
	}
	return "", s, false
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}
