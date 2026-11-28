// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestEgressParamsDiet(t *testing.T) {
	for _, diet := range []string{"agent", "strict"} {
		e, err := egressParams(config.Config{}, nil, nil, false, nil, diet)
		if err != nil || e == nil || e.Diet != diet {
			t.Fatalf("%s: %+v %v", diet, e, err)
		}
	}
	for _, diet := range []string{"", "off"} {
		if e, err := egressParams(config.Config{}, nil, nil, false, nil, diet); e != nil || err != nil {
			t.Fatalf("%q should need no egress block: %+v %v", diet, e, err)
		}
	}
	if _, err := egressParams(config.Config{}, nil, nil, false, nil, "lite"); err == nil {
		t.Fatal("unknown diet accepted")
	}
	if _, err := egressParams(config.Config{EgressDisabled: true}, nil, nil, false, nil, "agent"); err == nil {
		t.Fatal("diet accepted with the egress proxy disabled")
	}
}
