// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package operator

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The internal (agent -> control plane) listener must never be published:
// its Service stays ClusterIP whatever the public Service is, no container
// port is bound on the host, and the policy admits port 8081 only from this
// installation's session Pods.
func TestInternalListenerIsNeverPublished(t *testing.T) {
	for _, typ := range []corev1.ServiceType{corev1.ServiceTypeClusterIP, corev1.ServiceTypeNodePort, corev1.ServiceTypeLoadBalancer} {
		ob := sample()
		ob.Spec.Service.Type = typ
		s, n := Defaults(ob), nameSet(ob)
		public, internal := Services(ob, s, n)
		if public.Spec.Type != typ {
			t.Errorf("public Service type %s, want %s", public.Spec.Type, typ)
		}
		if internal.Spec.Type != corev1.ServiceTypeClusterIP || len(internal.Spec.Ports) != 1 || internal.Spec.Ports[0].Port != 8081 {
			t.Errorf("public type %s: internal Service %+v, want ClusterIP on 8081 only", typ, internal.Spec)
		}
		for _, p := range public.Spec.Ports {
			if p.Port == 8081 || p.TargetPort.String() == "internal" {
				t.Errorf("public Service exposes the internal listener: %+v", p)
			}
		}
		for _, c := range Deployment(ob, s, n).Spec.Template.Spec.Containers {
			for _, p := range c.Ports {
				if p.HostPort != 0 {
					t.Errorf("container %s binds host port %d", c.Name, p.HostPort)
				}
			}
		}
		np := ControlPlanePolicy(ob, s, n)
		for _, rule := range np.Spec.Ingress {
			for _, p := range rule.Ports {
				if p.Port.IntValue() == 8081 && (len(rule.From) != 1 || rule.From[0].PodSelector == nil ||
					rule.From[0].PodSelector.MatchLabels["openbase.io/installation"] != n.installation ||
					rule.From[0].NamespaceSelector == nil) {
					t.Errorf("port 8081 admitted beyond this installation's session Pods: %+v", rule.From)
				}
			}
		}
	}
	for _, e := range Deployment(sample(), Defaults(sample()), nameSet(sample())).Spec.Template.Spec.Containers[0].Env {
		if e.Name == "OPENBASE_INTERNAL_URL" && !strings.HasSuffix(e.Value, ".svc:8081") {
			t.Errorf("internal URL %q is not the in-cluster Service", e.Value)
		}
	}
}
