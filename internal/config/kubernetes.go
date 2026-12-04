// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// Runtime drivers selectable with OPENBASE_RUNTIME.
const (
	RuntimeDocker     = "docker"
	RuntimeKubernetes = "kubernetes"
)

// Kubernetes configures the Kubernetes runtime driver (OPENBASE_K8S_*).
type Kubernetes struct {
	// Namespace holds the session Pods; the control plane needs pod and
	// NetworkPolicy permissions there and nowhere else.
	Namespace string
	// Kubeconfig is a kubeconfig path for running outside a cluster. Empty
	// means the in-cluster service account.
	Kubeconfig string
	// Installation labels every Pod this control plane owns, so several
	// installations can share one sessions namespace.
	Installation string
	// RuntimeClass is the RuntimeClass of session Pods, e.g. "gvisor".
	RuntimeClass string
	// Seccomp is "localhost/<path under the kubelet seccomp root>" or
	// "runtime/default".
	Seccomp string
	// ControlNamespace and ControlSelector identify the control-plane Pods:
	// the only peers allowed to reach a session's agent port.
	ControlNamespace string
	ControlSelector  map[string]string
	// CPURequest is the scheduler request of each session; the limit is
	// OPENBASE_SESSION_CPUS. Memory requests equal the memory limit.
	CPURequest      string
	ImagePullPolicy string
	ServiceAccount  string
	// NetworkPolicy makes the driver create and keep the session
	// NetworkPolicy in Namespace. Turn it off only when the policy is managed
	// elsewhere.
	NetworkPolicy bool
	// InternalPort is the control plane's internal listener port, which the
	// NetworkPolicy lets sessions reach.
	InternalPort string
	// EgressDeny (OPENBASE_K8S_EGRESS_DENY) are extra CIDRs, or bare
	// addresses, that session Pods may never reach, on top of the private
	// ranges: public Pod, Service or node ranges of the cluster. The driver
	// adds the API server endpoints and every node address it finds.
	EgressDeny []string
}

// ParseCIDRs reads a comma-separated list of CIDRs or bare IP addresses
// (a host route: /32 or /128) into canonical CIDR strings.
func ParseCIDRs(s string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		if ip := net.ParseIP(part); ip != nil {
			if ip.To4() != nil {
				out = append(out, ip.To4().String()+"/32")
			} else {
				out = append(out, ip.String()+"/128")
			}
			continue
		}
		_, n, err := net.ParseCIDR(part)
		if err != nil {
			return nil, fmt.Errorf("%q is not a CIDR or IP address", part)
		}
		out = append(out, n.String())
	}
	return out, nil
}

// DefaultControlSelector matches the control-plane Pods of the Helm chart and operator.
const DefaultControlSelector = "app.kubernetes.io/name=openbase,app.kubernetes.io/component=control-plane"

// ParseSelector reads "k=v,k2=v2" label sets.
func ParseSelector(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || strings.ContainsAny(k+v, "=!() ") {
			return nil, fmt.Errorf("label selector entry %q must be key=value", part)
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil, errors.New("label selector is empty")
	}
	return out, nil
}

func runtimeSettings(c *Config) error {
	c.Runtime = setting("RUNTIME", RuntimeDocker)
	switch c.Runtime {
	case RuntimeDocker:
		return nil
	case RuntimeKubernetes:
	case RuntimeModal:
		return modalSettings(c)
	case RuntimeFirecracker:
		return firecrackerSettings(c)
	default:
		return errors.New("OPENBASE_RUNTIME must be docker, kubernetes, modal or firecracker")
	}
	k := Kubernetes{
		Namespace: setting("K8S_NAMESPACE", "openbase-sessions"), Kubeconfig: setting("K8S_KUBECONFIG", ""),
		Installation: setting("K8S_INSTALLATION", "openbase"), RuntimeClass: setting("K8S_RUNTIME_CLASS", ""),
		Seccomp:          setting("K8S_SECCOMP", "localhost/openbase/seccomp-chromium.json"),
		ControlNamespace: setting("K8S_CONTROL_NAMESPACE", ""), CPURequest: setting("K8S_CPU_REQUEST", "500m"),
		ImagePullPolicy: setting("K8S_IMAGE_PULL_POLICY", "IfNotPresent"), ServiceAccount: setting("K8S_SERVICE_ACCOUNT", ""),
	}
	var err error
	if k.ControlSelector, err = ParseSelector(setting("K8S_CONTROL_SELECTOR", DefaultControlSelector)); err != nil {
		return fmt.Errorf("OPENBASE_K8S_CONTROL_SELECTOR: %w", err)
	}
	switch setting("K8S_NETWORK_POLICY", "on") {
	case "on":
		k.NetworkPolicy = true
	case "off":
	default:
		return errors.New("OPENBASE_K8S_NETWORK_POLICY must be on or off")
	}
	if k.EgressDeny, err = ParseCIDRs(setting("K8S_EGRESS_DENY", "")); err != nil {
		return fmt.Errorf("OPENBASE_K8S_EGRESS_DENY: %w", err)
	}
	if k.NetworkPolicy && k.ControlNamespace == "" {
		return errors.New("OPENBASE_K8S_CONTROL_NAMESPACE is required for the session NetworkPolicy")
	}
	// Kubernetes has no Docker IPAM gateway to derive addresses from: the
	// internal listener binds every interface (the NetworkPolicy and the
	// per-session agent token guard it) and sessions reach it through a Service.
	if c.InternalListenAddr == "" {
		c.InternalListenAddr = "0.0.0.0:8081"
	}
	if c.InternalURL == "" {
		return errors.New("OPENBASE_INTERNAL_URL is required with the kubernetes runtime (the control plane's internal Service URL)")
	}
	if _, k.InternalPort, err = net.SplitHostPort(c.InternalListenAddr); err != nil {
		return fmt.Errorf("OPENBASE_INTERNAL_LISTEN_ADDR: %w", err)
	}
	c.Kubernetes = k
	return nil
}
