// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func TestBlockResourcesParams(t *testing.T) {
	params := func(body string) (store.CreateParams, error) {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		return req.params(config.Config{}, store.Project{}, nil, nil)
	}
	in, err := params(`{}`)
	if err != nil || in.BlockResources != nil {
		t.Fatalf("default must block nothing: %v %v", in.BlockResources, err)
	}
	in, err = params(`{"browserSettings":{"blockResources":["stylesheet","image","image","font","media"]}}`)
	if err != nil || !slices.Equal(in.BlockResources, []string{"image", "font", "media", "stylesheet"}) {
		t.Fatalf("all types: %v %v", in.BlockResources, err)
	}
	for _, bad := range []string{`["script"]`, `["image","document"]`, `["Image"]`, `[""]`} {
		if _, err := params(`{"browserSettings":{"blockResources":` + bad + `}}`); err == nil || !strings.Contains(err.Error(), "browserSettings.blockResources") {
			t.Errorf("%s accepted: %v", bad, err)
		}
	}
}
