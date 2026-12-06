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

func TestIdleTimeoutParams(t *testing.T) {
	params := func(runtime, body string) (store.CreateParams, error) {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		return req.params(config.Config{Runtime: runtime}, store.Project{}, nil, nil)
	}
	for _, tc := range []struct {
		body string
		want int
	}{{"{}", 0}, {`{"idleTimeoutSec":0}`, 0}, {`{"idleTimeoutSec":10}`, 10}, {`{"idleTimeoutSec":21600}`, 21600}} {
		in, err := params(config.RuntimeDocker, tc.body)
		if err != nil || in.IdleTimeoutSec != tc.want {
			t.Errorf("%s: %d %v", tc.body, in.IdleTimeoutSec, err)
		}
	}
	for _, bad := range []string{"9", "1", "-1", "21601", "2147483647"} {
		if _, err := params(config.RuntimeDocker, `{"idleTimeoutSec":`+bad+`}`); err == nil || !strings.Contains(err.Error(), "idleTimeoutSec") {
			t.Errorf("%s accepted: %v", bad, err)
		}
	}
	// Only Docker can freeze a sandbox: elsewhere the setting is refused, not
	// silently ignored (a client would be billed for time it meant to save).
	for _, rt := range []string{"kubernetes", "modal", ""} {
		if rt == config.RuntimeDocker {
			continue
		}
		if _, err := params(rt, `{"idleTimeoutSec":60}`); err == nil || !strings.Contains(err.Error(), "idleTimeoutSec") {
			t.Errorf("runtime %q accepted idleTimeoutSec: %v", rt, err)
		}
		if _, err := params(rt, `{"idleTimeoutSec":0}`); err != nil {
			t.Errorf("runtime %q refused idleTimeoutSec 0: %v", rt, err)
		}
	}
}
