// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A session created without a viewport opens at 1280x800: at 1024 pixels
// many sites fold their search box and menus into a tablet layout.
func TestDefaultViewport(t *testing.T) {
	for body, want := range map[string]contract.Viewport{
		`{}`: {Width: 1280, Height: 800},
		`{"browserSettings":{"viewport":{"width":1500}}}`:              {Width: 1500, Height: 800},
		`{"browserSettings":{"viewport":{"width":1024,"height":768}}}`: {Width: 1024, Height: 768},
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		in, err := req.params(config.Config{}, store.Project{}, nil, nil)
		if err != nil || in.Viewport != want {
			t.Errorf("%s: viewport %+v (%v), want %+v", body, in.Viewport, err, want)
		}
	}
}
