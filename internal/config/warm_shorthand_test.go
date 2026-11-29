// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import "testing"

func TestWarmPoolSizeShorthandScales(t *testing.T) {
	for _, tc := range []struct {
		size     string
		pools    int
		ratio    float64
		min, max int
	}{
		{size: "2", pools: 1, ratio: 0.25, min: 2, max: 8},
		{size: "1", pools: 1, ratio: 0.25, min: 1, max: 4},
		{size: "0", pools: 1, min: 0, max: 0},
	} {
		t.Setenv("OPENBASE_WARM_POOLS", "")
		t.Setenv("OPENBASE_WARM_POOL_SIZE", tc.size)
		var c Config
		if err := scaleSettings(&c); err != nil {
			t.Fatal(err)
		}
		if len(c.Warm.Pools) != tc.pools {
			t.Fatalf("size %s: %d pools", tc.size, len(c.Warm.Pools))
		}
		p := c.Warm.Pools[0]
		if p.Ratio != tc.ratio || p.Min != tc.min || p.Max != tc.max {
			t.Errorf("size %s: ratio %v min %d max %d, want %v %d %d", tc.size, p.Ratio, p.Min, p.Max, tc.ratio, tc.min, tc.max)
		}
	}
}
