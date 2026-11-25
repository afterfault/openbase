package contract

import "testing"

func TestWarmBypassSoftwareWebGL(t *testing.T) {
	pooled := SessionConfig{Viewport: Viewport{Width: 1024, Height: 768}}
	for _, tc := range []struct {
		name          string
		launch, claim bool // DisableSoftwareWebGL of the pooled browser and of the session
		want          string
	}{
		{"both on", false, false, ""},
		{"both off", true, true, ""},
		{"session off, pool on", false, true, "software_webgl"},
		{"session on, pool off", true, false, "software_webgl"},
	} {
		launch, cfg := pooled, pooled
		launch.DisableSoftwareWebGL, cfg.DisableSoftwareWebGL = tc.launch, tc.claim
		if got := WarmBypass(launch, cfg); got != tc.want {
			t.Errorf("%s: WarmBypass = %q, want %q", tc.name, got, tc.want)
		}
	}
}
