// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import "testing"

func TestFramesDefault(t *testing.T) {
	for _, c := range []struct {
		env         string
		local, rest bool
	}{{"", true, false}, {"1", true, true}, {"on", true, true}, {"0", false, false}, {"off", false, false}, {"maybe", true, false}} {
		t.Setenv(oopifEnv, c.env)
		b := &Browser{}
		WithFrames(b)
		if b.oopif != c.local || oopifFromEnv(false) != c.rest {
			t.Errorf("%s=%q: local %v, elsewhere %v", oopifEnv, c.env, b.oopif, oopifFromEnv(false))
		}
	}
}
