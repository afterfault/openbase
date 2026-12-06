// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// The inputs a compiled function runs with are typed values too: a step
// keeps only their lengths, whatever their names.
func TestRedactRunFunctionParams(t *testing.T) {
	in := json.RawMessage(`{"function":"login","params":{"securityAnswer":"rex the dog","yourPin":"4321","cardCvc":123,"password":"hunter22","nested":{"note":"my diagnosis"},"list":["alice@example.com"]}}`)
	out := string(redact(in, nil))
	for _, v := range []string{"rex the dog", "4321", "123", "hunter22", "my diagnosis", "alice@example.com"} {
		if strings.Contains(out, v) {
			t.Errorf("the step keeps %q: %s", v, out)
		}
	}
	if !strings.Contains(out, `"function":"login"`) {
		t.Errorf("the function's name was dropped: %s", out)
	}
}
