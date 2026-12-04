// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"slices"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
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
	cfg.Browser.DisableSoftwareWebGL = true
	if args := flags(cfg, "/tmp/p", nil); slices.Contains(args, "--enable-unsafe-swiftshader") {
		t.Fatalf("browserSettings.softwareWebGL false still enables SwiftShader: %v", args)
	}
}

func TestFlagsWebMCP(t *testing.T) {
	var cfg config.Agent
	cfg.Browser.Viewport.Width, cfg.Browser.Viewport.Height = 1280, 720
	if slices.Contains(flags(cfg, "/tmp/p", nil), webmcpFlag) {
		t.Fatal("WebMCP is on by default")
	}
	cfg.Browser.WebMCP = true
	if args := flags(cfg, "/tmp/p", nil); !slices.Contains(args, webmcpFlag) || args[len(args)-1] != "about:blank" {
		t.Fatalf("WebMCP session: %v", args)
	}
	cfg.Browser.Stealth = &contract.Stealth{}
	if slices.Contains(flags(cfg, "/tmp/p", nil), webmcpFlag) {
		t.Fatal("a stealth session runs with WebMCP on every page")
	}
}

func TestFlagsKeepTheSandbox(t *testing.T) {
	var cfg config.Agent
	cfg.Browser.Viewport.Width, cfg.Browser.Viewport.Height = 1280, 720
	for _, headless := range []bool{false, true} {
		cfg.Browser.Headless = headless
		for _, a := range flags(cfg, "/tmp/p", []string{"/x"}) {
			if a == "--no-sandbox" || a == "--disable-gpu-sandbox" || a == "--disable-setuid-sandbox" {
				t.Fatalf("flags weaken the sandbox: %s", a)
			}
		}
	}
}
