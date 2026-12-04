// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func TestAudioParams(t *testing.T) {
	for body, want := range map[string]bool{
		`{}`:                                  false,
		`{"browserSettings":{}}`:              false,
		`{"browserSettings":{"audio":false}}`: false,
		`{"browserSettings":{"audio":true}}`:  true,
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		in, err := req.params(config.Config{}, store.Project{}, nil, nil)
		if err != nil || in.Audio != want {
			t.Errorf("%s: Audio = %v, %v; want %v", body, in.Audio, err, want)
		}
	}
	var req createRequest
	if err := json.Unmarshal([]byte(`{"browserSettings":{"audio":"yes"}}`), &req); err == nil {
		t.Error("a non-boolean audio was accepted")
	}
}
