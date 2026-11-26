// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package operator

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/operator/api/v1alpha1"
)

func withStorage(ob *v1alpha1.OpenBase) *v1alpha1.OpenBase {
	size := resource.MustParse("5Gi")
	ob.Spec.Storage.Size = &size
	return ob
}

func (h *harness) absent(name string, obj client.Object) {
	h.t.Helper()
	if err := h.c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "ob"}, obj); !apierrors.IsNotFound(err) {
		h.t.Fatalf("%T %s must be absent: %v", obj, name, err)
	}
}

func (h *harness) update(mutate func(*v1alpha1.OpenBase)) {
	h.t.Helper()
	ob := h.object()
	mutate(ob)
	if err := h.c.Update(context.Background(), ob); err != nil {
		h.t.Fatal(err)
	}
	if err := h.reconcile(); err != nil {
		h.t.Fatal(err)
	}
}

func TestReconcileReplicas(t *testing.T) {
	ob := withStorage(sample())
	three := int32(3)
	ob.Spec.Replicas = &three
	h := newHarness(t, ob)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	if *dep.Spec.Replicas != 3 {
		t.Fatalf("replicas = %d", *dep.Spec.Replicas)
	}
	ru := dep.Spec.Strategy.RollingUpdate
	if dep.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType || ru == nil || ru.MaxUnavailable.IntValue() != 0 || ru.MaxSurge.IntValue() != 1 {
		t.Fatalf("strategy = %+v", dep.Spec.Strategy)
	}
	// ReadWriteOnce blobs: every replica on the node of the others.
	aff := dep.Spec.Template.Spec.Affinity
	if aff == nil || aff.PodAffinity == nil || len(aff.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Fatalf("affinity = %+v", aff)
	}
	term := aff.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
	if term.TopologyKey != corev1.LabelHostname || term.LabelSelector.MatchLabels["app.kubernetes.io/component"] != "control-plane" {
		t.Fatalf("affinity term = %+v", term)
	}
	pdb := &policyv1.PodDisruptionBudget{}
	h.get("main", "ob", pdb)
	if pdb.Spec.MinAvailable.IntValue() != 1 || pdb.Spec.Selector.MatchLabels["app.kubernetes.io/component"] != "control-plane" || len(pdb.OwnerReferences) != 1 {
		t.Fatalf("pdb = %+v", pdb)
	}
	h.absent("main", &autoscalingv2.HorizontalPodAutoscaler{})

	// Back to one replica: Recreate, no affinity, the budget removed.
	h.update(func(ob *v1alpha1.OpenBase) { ob.Spec.Replicas = nil })
	h.get("main", "ob", dep)
	if *dep.Spec.Replicas != 1 || dep.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || dep.Spec.Strategy.RollingUpdate != nil || dep.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("single replica deployment = %+v", dep.Spec)
	}
	h.absent("main", &policyv1.PodDisruptionBudget{})
}

func TestReconcileReplicasReadWriteMany(t *testing.T) {
	ob := withStorage(sample())
	two := int32(2)
	ob.Spec.Replicas = &two
	ob.Spec.Storage.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	h := newHarness(t, ob)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	if dep.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("ReadWriteMany needs no affinity: %+v", dep.Spec.Template.Spec.Affinity)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	h.get("main-data", "ob", pvc)
	if len(pvc.Spec.AccessModes) != 1 || pvc.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Fatalf("claim modes = %v", pvc.Spec.AccessModes)
	}
}

func TestReconcileAutoscaling(t *testing.T) {
	ob := withStorage(sample())
	ob.Spec.Autoscaling = v1alpha1.AutoscalingSpec{Enabled: true}
	h := newHarness(t, ob)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	hpa := &autoscalingv2.HorizontalPodAutoscaler{}
	h.get("main", "ob", hpa)
	m := hpa.Spec.Metrics
	if *hpa.Spec.MinReplicas != 2 || hpa.Spec.MaxReplicas != 5 || hpa.Spec.ScaleTargetRef.Name != "main" || hpa.Spec.ScaleTargetRef.Kind != "Deployment" ||
		len(m) != 1 || m[0].Resource.Name != corev1.ResourceCPU || *m[0].Resource.Target.AverageUtilization != 70 || len(hpa.OwnerReferences) != 1 {
		t.Fatalf("hpa = %+v", hpa.Spec)
	}
	h.get("main", "ob", &policyv1.PodDisruptionBudget{})

	// The autoscaler changes the count; the operator must keep it.
	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	if *dep.Spec.Replicas != 2 {
		t.Fatalf("initial replicas = %d, want minReplicas", *dep.Spec.Replicas)
	}
	four := int32(4)
	dep.Spec.Replicas = &four
	if err := h.c.Update(context.Background(), dep); err != nil {
		t.Fatal(err)
	}
	h.update(func(ob *v1alpha1.OpenBase) { ob.Spec.Autoscaling.MaxReplicas = new(int32(8)) })
	h.get("main", "ob", dep)
	if *dep.Spec.Replicas != 4 {
		t.Fatalf("replicas = %d, autoscaler's count overwritten", *dep.Spec.Replicas)
	}
	h.get("main", "ob", hpa)
	if hpa.Spec.MaxReplicas != 8 {
		t.Fatalf("maxReplicas = %d", hpa.Spec.MaxReplicas)
	}

	// Disabled: the autoscaler and the budget go, spec.replicas applies.
	h.update(func(ob *v1alpha1.OpenBase) { ob.Spec.Autoscaling.Enabled = false })
	h.absent("main", &autoscalingv2.HorizontalPodAutoscaler{})
	h.absent("main", &policyv1.PodDisruptionBudget{})
	h.get("main", "ob", dep)
	if *dep.Spec.Replicas != 1 {
		t.Fatalf("replicas after disabling = %d", *dep.Spec.Replicas)
	}
}

func TestReconcileWarmPools(t *testing.T) {
	ob := sample()
	ob.Spec.Sessions.RuntimeClassName = "kata"
	ob.Spec.WarmPool = v1alpha1.WarmPoolSpec{Parallel: 4, Pools: []v1alpha1.WarmPool{
		{Name: "fast", Size: new(int32(2)), Max: new(int32(6)), Headless: true, Viewport: "1280x720", RuntimeClass: "gvisor", Ratio: "0.25"},
		{Name: "slow", MaxAge: "10m", RuntimeClass: "kata"},
	}}
	h := newHarness(t, ob)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	env := envOf(dep)
	want := "fast:size=2,max=6,headless=true,viewport=1280x720,runtimeClass=gvisor,ratio=0.25;slow:runtimeClass=kata,maxAge=10m"
	if env["OPENBASE_WARM_POOLS"].Value != want || env["OPENBASE_WARM_POOL_PARALLEL"].Value != "4" {
		t.Fatalf("pools = %q, parallel = %q", env["OPENBASE_WARM_POOLS"].Value, env["OPENBASE_WARM_POOL_PARALLEL"].Value)
	}
	if _, ok := env["OPENBASE_WARM_POOL_SIZE"]; ok {
		t.Fatal("size set with pools")
	}
	// The control plane parses what the operator renders.
	pools, err := config.ParsePools(want, "")
	if err != nil || len(pools) != 2 || pools[0].RuntimeClass != "gvisor" || pools[0].Max != 6 {
		t.Fatalf("ParsePools = %+v, %v", pools, err)
	}
	ns := &corev1.Namespace{}
	h.get("ob-sessions", "", ns)
	if got := ns.Annotations[AnnotationRuntimeClass]; got != "kata,gvisor" {
		t.Fatalf("runtime class annotation = %q", got)
	}
}

func TestRuntimeClassesWithoutBase(t *testing.T) {
	s := v1alpha1.OpenBaseSpec{WarmPool: v1alpha1.WarmPoolSpec{Pools: []v1alpha1.WarmPool{{Name: "a", RuntimeClass: "gvisor"}}}}
	if got := runtimeClasses(s); got != "" {
		t.Fatalf("no installation class keeps the namespace unrestricted, got %q", got)
	}
}

func TestReconcileRejectsInvalidScale(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*v1alpha1.OpenBase)
		want   string
	}{
		"replicas without storage":    {func(ob *v1alpha1.OpenBase) { ob.Spec.Replicas = new(int32(2)) }, "needs spec.storage.size"},
		"autoscaling without storage": {func(ob *v1alpha1.OpenBase) { ob.Spec.Autoscaling.Enabled = true }, "needs spec.storage.size"},
		"min above max": {func(ob *v1alpha1.OpenBase) {
			withStorage(ob)
			ob.Spec.Autoscaling = v1alpha1.AutoscalingSpec{Enabled: true, MinReplicas: new(int32(6)), MaxReplicas: new(int32(3))}
		}, "exceeds maxReplicas"},
		"short lease": {func(ob *v1alpha1.OpenBase) { ob.Spec.ReplicaLease = "500ms" }, "replicaLease"},
		"size and pools": {func(ob *v1alpha1.OpenBase) {
			ob.Spec.WarmPool = v1alpha1.WarmPoolSpec{Size: 2, Pools: []v1alpha1.WarmPool{{Name: "a"}}}
		}, "not both"},
		"bad pool": {func(ob *v1alpha1.OpenBase) {
			ob.Spec.WarmPool.Pools = []v1alpha1.WarmPool{{Name: "a", Ratio: "11"}}
		}, "spec.warmPool.pools"},
		"duplicate pool": {func(ob *v1alpha1.OpenBase) {
			ob.Spec.WarmPool.Pools = []v1alpha1.WarmPool{{Name: "a"}, {Name: "a"}}
		}, "spec.warmPool.pools"},
	} {
		t.Run(name, func(t *testing.T) {
			ob := sample()
			tc.mutate(ob)
			h := newHarness(t, ob)
			if err := h.reconcile(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			h.absent("main", &policyv1.PodDisruptionBudget{})
		})
	}
}
