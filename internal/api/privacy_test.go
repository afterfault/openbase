// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

// TestSessionPrivacy checks a new session's privacy setting: the stricter of
// the project's and the session's, strict turning the recording off, and
// the resource-map record mode refused where it would store signed-in or
// forbidden content.
func TestSessionPrivacy(t *testing.T) {
	for _, c := range []struct {
		project, body, want, err string
		record                   bool
	}{
		{"", `{}`, "standard", "", true},
		{"standard", `{"browserSettings":{"privacy":"standard"}}`, "standard", "", true},
		{"standard", `{"browserSettings":{"privacy":"strict"}}`, "strict", "", false},
		{"strict", `{"browserSettings":{"privacy":"standard"}}`, "strict", "", false},
		{"strict", `{"recordSession":true}`, "strict", "", false},
		// A project value this release does not know reads as strict.
		{"paranoid", `{}`, "strict", "", false},
		{"", `{"browserSettings":{"privacy":"none"}}`, "", "browserSettings.privacy must be standard or strict", false},
		{"", `{"browserSettings":{"privacy":"strict","resourceMap":{"mode":"record"}}}`, "", "the strict privacy setting does not allow", false},
		{"strict", `{"browserSettings":{"resourceMap":{"mode":"record"}}}`, "", "the strict privacy setting does not allow", false},
		{"", `{"browserSettings":{"context":{"id":"c1"},"resourceMap":{"mode":"record"}}}`, "", "cannot run on a saved context", false},
		{"", `{"browserSettings":{"context":{"id":"c1"},"resourceMap":{"id":"m1","mode":"strict"}}}`, "standard", "", true},
		{"", `{"browserSettings":{"resourceMap":{"mode":"record"}}}`, "standard", "", true},
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(c.body), &req); err != nil {
			t.Fatal(err)
		}
		in, err := req.params(config.Config{}, store.Project{Privacy: c.project}, nil, nil)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("project %q, %s: error %v, want %q", c.project, c.body, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("project %q, %s: %v", c.project, c.body, err)
			continue
		}
		if in.Observe.Privacy != c.want || in.RecordSession != c.record {
			t.Errorf("project %q, %s: privacy %q recording %v, want %q %v", c.project, c.body, in.Observe.Privacy, in.RecordSession, c.want, c.record)
		}
	}
}
