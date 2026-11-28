// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/secret"
)

// TestOptionsSecretsNeverPrint: the API key and --env values in Options
// stay out of %v, %+v and JSON dumps.
func TestOptionsSecretsNeverPrint(t *testing.T) {
	o := Options{Base: "http://127.0.0.1:8080", Key: secret.New("bb_live_verifykey"), Env: map[string]secret.Secret{"PASS": secret.New("hunter2-verify")}}
	b, _ := json.Marshal(o.Env)
	for _, out := range []string{fmt.Sprintf("%v", o), fmt.Sprintf("%+v", o), fmt.Sprintf("%#v", o.Env), string(b)} {
		if strings.Contains(out, "bb_live_verifykey") || strings.Contains(out, "hunter2-verify") {
			t.Fatalf("secret printed: %s", out)
		}
	}
}
