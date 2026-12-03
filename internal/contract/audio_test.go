// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "testing"

func TestParseAudioRate(t *testing.T) {
	for in, want := range map[string]int{"": 48000, "48000": 48000, "24000": 24000, "16000": 16000, "8000": 8000} {
		if got, err := ParseAudioRate(in); err != nil || got != want {
			t.Errorf("ParseAudioRate(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"44100", "0", "-16000", "16k", "16000.0", " 16000"} {
		if _, err := ParseAudioRate(bad); err == nil {
			t.Errorf("ParseAudioRate(%q) accepted", bad)
		}
	}
}

// A pooled browser has no audio server, so an audio session starts cold.
func TestWarmBypassAudio(t *testing.T) {
	launch := SessionConfig{Viewport: Viewport{Width: 1280, Height: 720}}
	cfg := launch
	cfg.Audio = true
	if got := WarmBypass(launch, cfg); got != "audio" {
		t.Fatalf("WarmBypass = %q, want audio", got)
	}
}
