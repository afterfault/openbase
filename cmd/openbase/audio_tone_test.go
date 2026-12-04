// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// toneHz measures a steady tone's frequency as the median spacing of its
// rising zero crossings, and counts the periods it measured. A browser
// short of CPU misses audio deadlines: the speaker then carries stretches of
// silence and phase jumps where audio was skipped. Each of those spoils one
// interval, which the median ignores, while a single DFT over the window
// smears its peak by several hertz.
func toneHz(pcm []int16, rate int) (hz float64, periods int) {
	var at []float64
	for i := 1; i < len(pcm); i++ {
		p, c := float64(pcm[i-1]), float64(pcm[i])
		if p < 0 && c >= 0 {
			at = append(at, float64(i-1)+(-p)/(c-p))
		}
	}
	if len(at) < 2 {
		return 0, 0
	}
	spans := make([]float64, len(at)-1)
	for i := range spans {
		spans[i] = at[i+1] - at[i]
	}
	slices.Sort(spans)
	n := len(spans)
	median := spans[n/2]
	if n%2 == 0 {
		median = (spans[n/2-1] + spans[n/2]) / 2
	}
	return float64(rate) / median, n
}

// level is the RMS of pcm.
func level(pcm []int16) float64 {
	total := 0.0
	for _, v := range pcm {
		total += float64(v) * float64(v)
	}
	return math.Sqrt(total / float64(max(len(pcm), 1)))
}

// starvedTone is a second of hz with the gaps and phase jumps a browser
// short of CPU leaves in its output.
func starvedTone(r *rand.Rand, hz float64, rate int) []int16 {
	out := make([]int16, 0, rate)
	phase := 0.0
	for len(out) < rate {
		switch x := r.Float64(); {
		case x < 0.05: // silence while the browser missed its deadline
			out = append(out, make([]int16, int(float64(rate)*(0.005+0.145*r.Float64())))...)
		case x < 0.10: // audio skipped or repeated
			phase += 2 * math.Pi * r.Float64()
		}
		for range rate / 100 { // 10 ms of tone
			out = append(out, int16(12000*math.Sin(phase)))
			phase += 2 * math.Pi * hz / float64(rate)
		}
	}
	return out[:rate]
}

// toneHz reads a tone through gaps and phase jumps, and still tells a tone
// at the wrong rate apart.
func TestToneHz(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // test signal, not a secret
	for i := range 200 {
		rate := []int{16000, 48000}[i%2]
		pcm := starvedTone(r, 440, rate)
		hz, periods := toneHz(pcm, rate)
		if math.Abs(hz-440) > 0.5 || periods < 100 {
			t.Fatalf("trial %d at %d Hz: %.2f Hz over %d periods, want 440", i, rate, hz, periods)
		}
	}
	// 440 Hz played at 44.1 kHz and read as 48 kHz.
	if hz, _ := toneHz(starvedTone(r, 440*48000.0/44100, 48000), 48000); math.Abs(hz-479) > 1 {
		t.Fatalf("a mis-rated tone reads %.2f Hz, want 479", hz)
	}
	if hz, n := toneHz(make([]int16, 16000), 16000); hz != 0 || n != 0 {
		t.Fatalf("silence reads %.2f Hz over %d periods", hz, n)
	}
}
