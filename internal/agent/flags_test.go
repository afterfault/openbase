package agent

import (
	"slices"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestFlagsEnableSoftwareWebGL(t *testing.T) {
	var cfg config.Agent
	cfg.Browser.Viewport.Width, cfg.Browser.Viewport.Height = 1280, 720
	args := flags(cfg, "/tmp/p", nil)
	if !slices.Contains(args, "--enable-unsafe-swiftshader") {
		t.Fatalf("software WebGL fallback missing: %v", args)
	}
	if args[len(args)-1] != "about:blank" {
		t.Fatalf("start page must stay last: %v", args)
	}
}
