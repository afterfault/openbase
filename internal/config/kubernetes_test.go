// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func baseEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"OPENBASE_DATABASE_URL": "postgres://x", "OPENBASE_SECRET_KEY": strings.Repeat("k", 32),
		"OPENBASE_INTERNAL_URL": "", "OPENBASE_INTERNAL_LISTEN_ADDR": "", "OPENBASE_RUNTIME": "",
	} {
		t.Setenv(k, v)
	}
}

func TestRuntimeDefaultsToDocker(t *testing.T) {
	baseEnv(t)
	c, err := Load()
	if err != nil || c.Runtime != RuntimeDocker || c.InternalListenAddr != "" {
		t.Fatalf("got %q %q, %v", c.Runtime, c.InternalListenAddr, err)
	}
}

func TestKubernetesSettings(t *testing.T) {
	baseEnv(t)
	t.Setenv("OPENBASE_RUNTIME", "kubernetes")
	t.Setenv("OPENBASE_K8S_CONTROL_NAMESPACE", "openbase")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPENBASE_INTERNAL_URL") {
		t.Fatalf("missing internal URL accepted: %v", err)
	}
	t.Setenv("OPENBASE_INTERNAL_URL", "http://openbase-internal.openbase.svc:8081")
	t.Setenv("OPENBASE_K8S_RUNTIME_CLASS", "gvisor")
	t.Setenv("OPENBASE_K8S_CONTROL_SELECTOR", "app=openbase, tier=control")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	k := c.Kubernetes
	if c.InternalListenAddr != "0.0.0.0:8081" || k.InternalPort != "8081" || k.Namespace != "openbase-sessions" || k.RuntimeClass != "gvisor" ||
		!k.NetworkPolicy || k.ControlSelector["tier"] != "control" || len(k.ControlSelector) != 2 || k.Seccomp != "localhost/openbase/seccomp-chromium.json" {
		t.Fatalf("unexpected settings %+v", k)
	}
	for name, env := range map[string][2]string{
		"runtime":         {"OPENBASE_RUNTIME", "podman"},
		"selector":        {"OPENBASE_K8S_CONTROL_SELECTOR", "app"},
		"empty selector":  {"OPENBASE_K8S_CONTROL_SELECTOR", " , "},
		"policy switch":   {"OPENBASE_K8S_NETWORK_POLICY", "maybe"},
		"internal listen": {"OPENBASE_INTERNAL_LISTEN_ADDR", "8081"},
		"egress deny":     {"OPENBASE_K8S_EGRESS_DENY", "203.0.113.0/24,not-a-cidr"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env[0], env[1])
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q accepted", env[0], env[1])
			}
		})
	}
	t.Run("policy needs the control namespace", func(t *testing.T) {
		t.Setenv("OPENBASE_K8S_CONTROL_NAMESPACE", "")
		if _, err := Load(); err == nil {
			t.Fatal("accepted")
		}
		t.Setenv("OPENBASE_K8S_NETWORK_POLICY", "off")
		if _, err := Load(); err != nil {
			t.Fatal(err)
		}
	})
}
func TestParseCIDRs(t *testing.T) {
	got, err := ParseCIDRs(" 203.0.113.7, 198.51.100.9/24 ,2001:db8::1, 2600:1f00::/40,")
	if err != nil {
		t.Fatal(err)
	}
	want := "203.0.113.7/32 198.51.100.0/24 2001:db8::1/128 2600:1f00::/40"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
	if got, err := ParseCIDRs(""); err != nil || len(got) != 0 {
		t.Fatalf("empty list: %v %v", got, err)
	}
	for _, bad := range []string{"10.0.0.0/33", "host.example", "::1/129"} {
		if _, err := ParseCIDRs(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
