// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/search"
	"github.com/afterfault/openbase/internal/store"
)

// echo answers every query with one page named after the query.
type echo struct{}

func (echo) Search(_ context.Context, q string, page int) ([]search.Hit, error) {
	if page > 1 {
		return nil, nil
	}
	return []search.Hit{{URL: "https://example.com/" + strings.ReplaceAll(q, " ", "-"), Title: q, Snippet: q}}, nil
}

func TestSearchReportsSubQueries(t *testing.T) {
	long := "Who was the reigning king of England and Scotland in the year when Isaac Newton first published his famous Principia Mathematica?"
	for _, tc := range []struct {
		mode, query string
		want        []string
	}{
		{search.PlanAuto, long, append([]string{long}, search.Plan(long)...)},
		{search.PlanOff, long, nil},
		{search.PlanAuto, "Isaac Newton", nil},
	} {
		a := &API{}
		a.SetPlatform(Platform{Search: echo{}, SearchPlan: tc.mode})
		body, _ := json.Marshal(map[string]any{"query": tc.query, "numResults": 5})
		w := httptest.NewRecorder()
		if err := a.search(w, httptest.NewRequest("POST", "/v1/search", strings.NewReader(string(body))), store.Project{}); err != nil {
			t.Fatal(err)
		}
		var res struct {
			Query      string
			SubQueries []string
			Results    []struct{ URL string }
		}
		raw := w.Body.String()
		if err := json.Unmarshal([]byte(raw), &res); err != nil || w.Code != 200 || res.Query != tc.query || len(res.Results) == 0 {
			t.Fatalf("%s %q: %d %s", tc.mode, tc.query, w.Code, raw)
		}
		if tc.want == nil {
			// Searched as sent: the body is the same as without planning.
			if strings.Contains(raw, "subQueries") || len(res.Results) != 1 {
				t.Fatalf("%s %q: %s", tc.mode, tc.query, raw)
			}
			continue
		}
		if len(tc.want) < 3 || strings.Join(res.SubQueries, "|") != strings.Join(tc.want, "|") || len(res.Results) != len(tc.want) {
			t.Fatalf("%s: subQueries %q, want %q and one result per query: %s", tc.mode, res.SubQueries, tc.want, raw)
		}
	}
}
