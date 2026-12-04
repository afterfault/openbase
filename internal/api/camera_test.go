// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func TestCameraParams(t *testing.T) {
	for body, want := range map[string]bool{
		`{}`:                                   false,
		`{"browserSettings":{"camera":false}}`: false,
		`{"browserSettings":{"camera":true}}`:  true,
		`{"browserSettings":{"camera":true,"audio":true}}`: true,
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		in, err := req.params(config.Config{}, store.Project{}, nil, nil)
		if err != nil || in.Camera != want {
			t.Errorf("%s: Camera = %v, %v; want %v", body, in.Camera, err, want)
		}
	}
}
