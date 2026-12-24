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

// OPENBASE_WARM_POOL_SIZE=0 is no pool at all, not a pool of size 0 that
// browsers left from an earlier size could still be claimed from.
func TestWarmPoolSizeZeroIsNoPool(t *testing.T) {
	for _, size := range []string{"0", "00"} {
		t.Setenv("OPENBASE_WARM_POOLS", "")
		t.Setenv("OPENBASE_WARM_POOL_SIZE", size)
		var c Config
		if err := scaleSettings(&c); err != nil {
			t.Fatalf("size %q: %v", size, err)
		}
		if len(c.Warm.Pools) != 0 {
			t.Errorf("size %q: %d pool(s) %+v, want none", size, len(c.Warm.Pools), c.Warm.Pools)
		}
	}
	// A pool spelled out with size 0 that grows with load stays a pool.
	t.Setenv("OPENBASE_WARM_POOL_SIZE", "")
	t.Setenv("OPENBASE_WARM_POOLS", "burst:size=0,max=4,ratio=0.5")
	var c Config
	if err := scaleSettings(&c); err != nil || len(c.Warm.Pools) != 1 {
		t.Fatalf("explicit size-0 pool: %v %+v", err, c.Warm.Pools)
	}
	// Hostile values are refused, not read as 0.
	for _, size := range []string{"-0x", "0;x:size=9", "-1", "1e3"} {
		t.Setenv("OPENBASE_WARM_POOLS", "")
		t.Setenv("OPENBASE_WARM_POOL_SIZE", size)
		var c Config
		if err := scaleSettings(&c); err == nil {
			t.Errorf("size %q accepted: %+v", size, c.Warm.Pools)
		}
	}
}
