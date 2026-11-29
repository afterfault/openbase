// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package operator

import (
	"context"
	"maps"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/afterfault/openbase/internal/operator/api/v1alpha1"
)

const profile = `{"defaultAction":"SCMP_ACT_ERRNO"}`

// Tests run as a release build so the default images resolve.
func init() { ImageTag = "v9.9.9" }

const (
	testImage        = DefaultImageRepository + ":v9.9.9"
	testBrowserImage = DefaultBrowserImageRepository + ":v9.9.9"
)

func scheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func sample() *v1alpha1.OpenBase {
	return &v1alpha1.OpenBase{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: "ob", Generation: 1},
		Spec: v1alpha1.OpenBaseSpec{
			PublicURL: "https://browsers.example.com",
			Database: v1alpha1.DatabaseSpec{SecretRef: corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "pg"}, Key: "url",
			}},
		},
	}
}

type harness struct {
	t   *testing.T
	c   client.Client
	r   *Reconciler
	key types.NamespacedName
}

func newHarness(t *testing.T, ob *v1alpha1.OpenBase, objs ...client.Object) *harness {
	t.Helper()
	s := scheme(t)
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.OpenBase{}).
		WithObjects(append([]client.Object{ob}, objs...)...).Build()
	return &harness{t: t, c: c, r: &Reconciler{Client: c, Scheme: s, SeccompProfile: []byte(profile)}, key: client.ObjectKeyFromObject(ob)}
}

func (h *harness) reconcile() error {
	h.t.Helper()
	_, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: h.key})
	return err
}

func (h *harness) get(name, ns string, obj client.Object) {
	h.t.Helper()
	if err := h.c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, obj); err != nil {
		h.t.Fatalf("get %T %s/%s: %v", obj, ns, name, err)
	}
}

func (h *harness) object() *v1alpha1.OpenBase {
	h.t.Helper()
	ob := &v1alpha1.OpenBase{}
	h.get(h.key.Name, h.key.Namespace, ob)
	return ob
}

func envOf(d *appsv1.Deployment) map[string]corev1.EnvVar {
	out := map[string]corev1.EnvVar{}
	for _, e := range d.Spec.Template.Spec.Containers[0].Env {
		out[e.Name] = e
	}
	return out
}

func condition(ob *v1alpha1.OpenBase, t string) *metav1.Condition {
	return apimeta.FindStatusCondition(ob.Status.Conditions, t)
}

func TestReconcileBuildsInstallation(t *testing.T) {
	h := newHarness(t, sample())
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	ob := h.object()
	if len(ob.Finalizers) != 1 || ob.Finalizers[0] != Finalizer {
		t.Fatalf("finalizers = %v", ob.Finalizers)
	}

	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	if len(dep.OwnerReferences) != 1 || dep.OwnerReferences[0].Name != "main" || !*dep.OwnerReferences[0].Controller {
		t.Fatalf("deployment owner = %+v", dep.OwnerReferences)
	}
	if *dep.Spec.Replicas != 1 || dep.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Fatalf("deployment must run one Recreate replica: %+v", dep.Spec.Strategy)
	}
	c := dep.Spec.Template.Spec.Containers[0]
	if c.Image != testImage || !*c.SecurityContext.ReadOnlyRootFilesystem || *c.SecurityContext.AllowPrivilegeEscalation {
		t.Fatalf("container = %+v", c)
	}
	env := envOf(dep)
	for k, want := range map[string]string{
		"OPENBASE_RUNTIME":               "kubernetes",
		"OPENBASE_PUBLIC_URL":            "https://browsers.example.com",
		"OPENBASE_INTERNAL_URL":          "http://main-internal.ob.svc:8081",
		"OPENBASE_K8S_NAMESPACE":         "ob-sessions",
		"OPENBASE_K8S_INSTALLATION":      "main.ob",
		"OPENBASE_K8S_CONTROL_NAMESPACE": "ob",
		"OPENBASE_K8S_SECCOMP":           DefaultSeccompProfile,
		"OPENBASE_K8S_NETWORK_POLICY":    "on",
		"OPENBASE_BROWSER_IMAGE":         testBrowserImage,
		"OPENBASE_SESSION_MEMORY":        "2g",
		"OPENBASE_MAX_SESSIONS":          "50",
		"OPENBASE_MAX_STARTING":          "10",
		"OPENBASE_K8S_CONTROL_SELECTOR":  "app.kubernetes.io/name=openbase,app.kubernetes.io/instance=main,app.kubernetes.io/component=control-plane",
	} {
		if env[k].Value != want {
			t.Errorf("%s = %q, want %q", k, env[k].Value, want)
		}
	}
	if ref := env["OPENBASE_DATABASE_URL"].ValueFrom.SecretKeyRef; ref.Name != "pg" || ref.Key != "url" {
		t.Errorf("database ref = %+v", ref)
	}
	if ref := env["OPENBASE_SECRET_KEY"].ValueFrom.SecretKeyRef; ref.Name != "main-keys" || ref.Key != "secret-key" {
		t.Errorf("secret key ref = %+v", ref)
	}
	// Pod template labels must satisfy the control selector the sessions
	// NetworkPolicy uses.
	for k, v := range selector(ob, "control-plane") {
		if dep.Spec.Template.Labels[k] != v {
			t.Errorf("pod label %s = %q", k, dep.Spec.Template.Labels[k])
		}
	}

	keys := &corev1.Secret{}
	h.get("main-keys", "ob", keys)
	if len(keys.Data["secret-key"]) != 64 || len(keys.Data["admin-key"]) != 64 {
		t.Fatalf("generated keys have lengths %d and %d", len(keys.Data["secret-key"]), len(keys.Data["admin-key"]))
	}

	ns := &corev1.Namespace{}
	h.get("ob-sessions", "", ns)
	if ns.Labels[LabelPodSecurity] != "restricted" || ns.Annotations[OwnerAnnotation] != "ob/main" || ns.Labels[LabelSessionsFor] != "main.ob" ||
		ns.Annotations[AnnotationBrowserImage] != testBrowserImage {
		t.Fatalf("sessions namespace = %+v", ns.ObjectMeta)
	}
	// The control plane gets the fixed ClusterRoles through bindings; the
	// operator never writes Role rules (and so never needs pod create).
	binding := &rbacv1.RoleBinding{}
	h.get("openbase-ob-main", "ob-sessions", binding)
	if binding.RoleRef.Kind != "ClusterRole" || binding.RoleRef.Name != SessionsClusterRole ||
		binding.Subjects[0].Name != "main" || binding.Subjects[0].Namespace != "ob" {
		t.Fatalf("binding = %+v %+v", binding.RoleRef, binding.Subjects)
	}
	crb := &rbacv1.ClusterRoleBinding{}
	h.get("openbase-ob-main", "", crb)
	if crb.RoleRef.Name != DiscoveryClusterRole || crb.Subjects[0].Name != "main" || crb.Annotations[OwnerAnnotation] != "ob/main" {
		t.Fatalf("discovery binding = %+v", crb)
	}
	if err := h.c.Get(context.Background(), types.NamespacedName{Name: "openbase-ob-main", Namespace: "ob-sessions"}, &rbacv1.Role{}); !apierrors.IsNotFound(err) {
		t.Fatalf("operator must not create Roles: %v", err)
	}
	sa := &corev1.ServiceAccount{}
	h.get("main", "ob", sa)

	cm := &corev1.ConfigMap{}
	h.get("main-seccomp", "ob", cm)
	if cm.Data["seccomp-chromium.json"] != profile {
		t.Fatalf("profile config map = %q", cm.Data)
	}
	ds := &appsv1.DaemonSet{}
	h.get("main-node-setup", "ob", ds)
	inits := ds.Spec.Template.Spec.InitContainers
	if len(inits) != 2 || inits[0].Command[len(inits[0].Command)-1] != "/host/openbase/seccomp-chromium.json" || inits[1].Image != testBrowserImage {
		t.Fatalf("node setup init containers = %+v", inits)
	}
	if hp := ds.Spec.Template.Spec.Volumes[0].HostPath; hp == nil || hp.Path != "/var/lib/kubelet/seccomp" {
		t.Fatalf("seccomp host path = %+v", ds.Spec.Template.Spec.Volumes[0])
	}

	public, internal := &corev1.Service{}, &corev1.Service{}
	h.get("main", "ob", public)
	h.get("main-internal", "ob", internal)
	if public.Spec.Ports[0].Port != 8080 || internal.Spec.Ports[0].Port != 8081 {
		t.Fatalf("service ports = %v / %v", public.Spec.Ports, internal.Spec.Ports)
	}
	np := &networkingv1.NetworkPolicy{}
	h.get("main-control-plane", "ob", np)
	from := np.Spec.Ingress[1].From[0]
	if from.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "ob-sessions" ||
		from.PodSelector.MatchLabels["openbase.io/installation"] != "main.ob" || np.Spec.Ingress[1].Ports[0].Port.IntVal != 8081 {
		t.Fatalf("control-plane policy = %+v", np.Spec.Ingress)
	}
	// Without spec.storage the blob volume is an emptyDir and no claim exists.
	if dep.Spec.Template.Spec.Volumes[0].EmptyDir == nil {
		t.Fatalf("data volume = %+v", dep.Spec.Template.Spec.Volumes[0])
	}

	ob = h.object()
	if c := condition(ob, ConditionReconciled); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("Reconciled = %+v", c)
	}
	if c := condition(ob, ConditionReady); c == nil || c.Status != metav1.ConditionFalse {
		t.Fatalf("Ready before the pod is ready = %+v", c)
	}
	if ob.Status.SessionsNamespace != "ob-sessions" || ob.Status.ObservedGeneration != 1 {
		t.Fatalf("status = %+v", ob.Status)
	}
	if c := condition(ob, ConditionSessionsNamespace); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("SessionsNamespace = %+v", c)
	}
	if *dep.Spec.Template.Spec.TerminationGracePeriodSeconds != 30 || dep.Spec.Template.Spec.Affinity != nil {
		t.Fatalf("single replica: grace %d, affinity %+v", *dep.Spec.Template.Spec.TerminationGracePeriodSeconds, dep.Spec.Template.Spec.Affinity)
	}
	env = envOf(dep)
	if f := env["OPENBASE_REPLICA_ID"].ValueFrom; f == nil || f.FieldRef == nil || f.FieldRef.FieldPath != "metadata.name" {
		t.Fatalf("OPENBASE_REPLICA_ID = %+v", env["OPENBASE_REPLICA_ID"])
	}
	if env["OPENBASE_REPLICA_LEASE"].Value != "10s" || env["OPENBASE_WARM_POOL_PARALLEL"].Value != "2" {
		t.Fatalf("lease/parallel = %q/%q", env["OPENBASE_REPLICA_LEASE"].Value, env["OPENBASE_WARM_POOL_PARALLEL"].Value)
	}
	if _, ok := env["OPENBASE_WARM_POOLS"]; ok {
		t.Fatal("no warm pools by default")
	}
	if _, ok := env["OPENBASE_WARM_POOL_SIZE"]; ok {
		t.Fatal("no warm pool size by default")
	}
	for _, name := range []string{"WarmPool", "Autoscaling"} {
		if condition(ob, name) != nil {
			t.Fatalf("retired condition %s present", name)
		}
	}
}

func TestReconcileRepairsDriftAndKeepsKeys(t *testing.T) {
	h := newHarness(t, sample())
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	keys := &corev1.Secret{}
	h.get("main-keys", "ob", keys)
	first := string(keys.Data["secret-key"])

	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	dep.Spec.Template.Spec.Containers[0].Image = "evil:latest"
	if err := h.c.Update(ctx, dep); err != nil {
		t.Fatal(err)
	}
	dep.Status.ReadyReplicas = 1 // as the Deployment controller would report
	if err := h.c.Status().Update(ctx, dep); err != nil {
		t.Fatal(err)
	}
	binding := &rbacv1.RoleBinding{}
	h.get("openbase-ob-main", "ob-sessions", binding)
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: "ServiceAccount", Name: "intruder", Namespace: "ob"})
	if err := h.c.Update(ctx, binding); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{}
	h.get("ob-sessions", "", ns)
	ns.Labels[LabelPodSecurity] = "privileged"
	if err := h.c.Update(ctx, ns); err != nil {
		t.Fatal(err)
	}

	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.get("main", "ob", dep)
	if dep.Spec.Template.Spec.Containers[0].Image != testImage {
		t.Fatalf("image drift not repaired: %s", dep.Spec.Template.Spec.Containers[0].Image)
	}
	h.get("openbase-ob-main", "ob-sessions", binding)
	if len(binding.Subjects) != 1 {
		t.Fatalf("binding drift not repaired: %+v", binding.Subjects)
	}
	h.get("ob-sessions", "", ns)
	if ns.Labels[LabelPodSecurity] != "restricted" {
		t.Fatal("Pod Security label on the owned namespace not restored")
	}
	h.get("main-keys", "ob", keys)
	if string(keys.Data["secret-key"]) != first {
		t.Fatal("secret-key was regenerated")
	}
	if c := condition(h.object(), ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready with a ready replica = %+v", c)
	}
}

func TestReconcileAppliesSpec(t *testing.T) {
	ob := sample()
	size := resource.MustParse("5Gi")
	ob.Spec.Image = "registry.local/openbase:v1"
	ob.Spec.Secrets.ExistingSecret = "my-keys"
	ob.Spec.Storage.Size = &size
	ob.Spec.Service = v1alpha1.ServiceSpec{Type: corev1.ServiceTypeNodePort, NodePort: 30080}
	ob.Spec.Sessions = v1alpha1.SessionsSpec{
		Namespace: "browsers", RuntimeClassName: "gvisor", SeccompProfile: "runtime/default",
		NetworkPolicy: new(bool), EgressAllow: []string{"10.20.0.0/16"}, EgressDeny: []string{"203.0.113.0/24", "2001:db8::1"},
	}
	ob.Spec.Browser.Prepull = new(bool)
	ob.Spec.Env = []corev1.EnvVar{{Name: "OPENBASE_SESSION_MEMORY", Value: "4g"}, {Name: "OPENBASE_LOG_LEVEL", Value: "debug"}}
	ob.Spec.WarmPool.Size = 3
	ob.Spec.ReplicaLease = "30s"
	// A status left by an operator from before warm pools existed.
	ob.Status.Conditions = []metav1.Condition{{Type: "WarmPool", Status: metav1.ConditionFalse, Reason: "NotImplemented", LastTransitionTime: metav1.Now()}}
	h := newHarness(t, ob)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	dep := &appsv1.Deployment{}
	h.get("main", "ob", dep)
	env := envOf(dep)
	for k, want := range map[string]string{
		"OPENBASE_K8S_RUNTIME_CLASS":  "gvisor",
		"OPENBASE_K8S_SECCOMP":        "runtime/default",
		"OPENBASE_K8S_NETWORK_POLICY": "off",
		"OPENBASE_K8S_NAMESPACE":      "browsers",
		"OPENBASE_EGRESS_ALLOW":       "10.20.0.0/16",
		"OPENBASE_K8S_EGRESS_DENY":    "203.0.113.0/24,2001:db8::1",
		"OPENBASE_SESSION_MEMORY":     "4g",
		"OPENBASE_LOG_LEVEL":          "debug",
		"OPENBASE_WARM_POOL_SIZE":     "3",
		"OPENBASE_REPLICA_LEASE":      "30s",
	} {
		if env[k].Value != want {
			t.Errorf("%s = %q, want %q", k, env[k].Value, want)
		}
	}
	if dep.Spec.Template.Spec.Containers[0].Image != "registry.local/openbase:v1" {
		t.Fatal("image not applied")
	}
	if env["OPENBASE_SECRET_KEY"].ValueFrom.SecretKeyRef.Name != "my-keys" {
		t.Fatal("existing secret not used")
	}
	if err := h.c.Get(context.Background(), types.NamespacedName{Name: "main-keys", Namespace: "ob"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("keys secret must not be generated with existingSecret: %v", err)
	}
	if v := dep.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim; v == nil || v.ClaimName != "main-data" {
		t.Fatalf("data volume = %+v", dep.Spec.Template.Spec.Volumes[0])
	}
	pvc := &corev1.PersistentVolumeClaim{}
	h.get("main-data", "ob", pvc)
	if q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; q.Cmp(size) != 0 {
		t.Fatalf("claim size = %s", q.String())
	}
	svc := &corev1.Service{}
	h.get("main", "ob", svc)
	if svc.Spec.Type != corev1.ServiceTypeNodePort || svc.Spec.Ports[0].NodePort != 30080 {
		t.Fatalf("service = %+v", svc.Spec)
	}
	// runtime/default needs no node profile and prepull is off: no node setup.
	if err := h.c.Get(context.Background(), types.NamespacedName{Name: "main-node-setup", Namespace: "ob"}, &appsv1.DaemonSet{}); !apierrors.IsNotFound(err) {
		t.Fatalf("node setup must be absent: %v", err)
	}
	if c := condition(h.object(), "WarmPool"); c != nil {
		t.Fatalf("retired WarmPool condition kept: %+v", c)
	}
}

func TestReconcileRemovesNodeSetupWhenDisabled(t *testing.T) {
	h := newHarness(t, sample())
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	ob := h.object()
	off := false
	ob.Spec.Browser.Prepull = &off
	ob.Spec.Sessions.InstallSeccompProfile = &off
	if err := h.c.Update(context.Background(), ob); err != nil {
		t.Fatal(err)
	}
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	for name, obj := range map[string]client.Object{"main-node-setup": &appsv1.DaemonSet{}, "main-seccomp": &corev1.ConfigMap{}} {
		if err := h.c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "ob"}, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("%s still exists: %v", name, err)
		}
	}
}

func TestReconcileRejectsInvalidSpecs(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*v1alpha1.OpenBase)
		objs   []client.Object
		want   string
	}{
		"no database": {mutate: func(ob *v1alpha1.OpenBase) { ob.Spec.Database.SecretRef.Name = "" }, want: "database.secretRef.name"},
		"foreign binding": {
			mutate: func(*v1alpha1.OpenBase) {},
			objs: []client.Object{&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{
				Name: "openbase-ob-main", Namespace: "ob-sessions", Annotations: map[string]string{OwnerAnnotation: "other/x"},
			}}},
			want: "belongs to",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ob := sample()
			tc.mutate(ob)
			h := newHarness(t, ob, tc.objs...)
			err := h.reconcile()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			c := condition(h.object(), ConditionReconciled)
			if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "ApplyFailed" || !strings.Contains(c.Message, tc.want) {
				t.Fatalf("Reconciled = %+v", c)
			}
		})
	}
}

func TestDevelopmentBuildNeedsExplicitImages(t *testing.T) {
	ImageTag = ""
	defer func() { ImageTag = "v9.9.9" }()
	h := newHarness(t, sample())
	if err := h.reconcile(); err == nil || !strings.Contains(err.Error(), "spec.image and spec.browser.image are required") {
		t.Fatalf("error = %v", err)
	}
	ob := sample()
	ob.Spec.Image, ob.Spec.Browser.Image = "registry.local/openbase:dev", "registry.local/browser:dev"
	if err := newHarness(t, ob).reconcile(); err != nil {
		t.Fatal(err)
	}
	if releaseTag("v1.2.3") != "v1.2.3" || releaseTag("v1.2.3-rc.1") != "v1.2.3-rc.1" ||
		releaseTag("v1.2.3-4-gdeadbee") != "" || releaseTag("dev") != "" || releaseTag("latest") != "" {
		t.Fatal("releaseTag accepts a non-release version")
	}
}

// Sessions namespaces the operator must not use are refused with a
// condition (and retried), never touched.
func TestSessionsNamespaceRefusals(t *testing.T) {
	psa := map[string]string{LabelPodSecurity: "restricted"}
	optIn := func(extra map[string]string) map[string]string {
		l := map[string]string{LabelSessionsFor: "main.ob", "team": "a"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	for name, tc := range map[string]struct {
		namespace string
		existing  *corev1.Namespace
		status    string
		reason    string
	}{
		"own namespace":       {namespace: "ob", reason: "ForbiddenNamespace"},
		"kube-system":         {namespace: "kube-system", reason: "ForbiddenNamespace"},
		"kube-node-lease":     {namespace: "kube-node-lease", reason: "ForbiddenNamespace"},
		"default":             {namespace: "default", reason: "ForbiddenNamespace"},
		"operator namespace":  {namespace: "openbase-system", reason: "ForbiddenNamespace"},
		"unlabelled existing": {existing: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ob-sessions", Labels: psa}}, reason: "NamespaceNotOwned"},
		"other installation's": {existing: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ob-sessions", Labels: map[string]string{LabelSessionsFor: "other.ob", LabelPodSecurity: "restricted"},
			Annotations: map[string]string{OwnerAnnotation: "ob/other"}}}, reason: "NamespaceNotOwned"},
		"opt-in without PSA": {existing: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ob-sessions", Labels: optIn(nil)}}, reason: "PodSecurityNotRestricted"},
		"opt-in baseline": {existing: &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ob-sessions",
			Labels: optIn(map[string]string{LabelPodSecurity: "baseline"})}}, reason: "PodSecurityNotRestricted"},
		"namespace changed": {status: "old-sessions", reason: "NamespaceChanged"},
	} {
		t.Run(name, func(t *testing.T) {
			ob := sample()
			ob.Spec.Sessions.Namespace = tc.namespace
			ob.Status.SessionsNamespace = tc.status
			var objs []client.Object
			if tc.existing != nil {
				objs = append(objs, tc.existing)
			}
			h := newHarness(t, ob, objs...)
			h.r.OperatorNamespace = "openbase-system"
			res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: h.key})
			if err != nil || res.RequeueAfter != refusedRetry {
				t.Fatalf("refusal must requeue without an error: %+v, %v", res, err)
			}
			got := h.object()
			if c := condition(got, ConditionSessionsNamespace); c == nil || c.Status != metav1.ConditionFalse || c.Reason != tc.reason {
				t.Fatalf("SessionsNamespace = %+v", c)
			}
			if c := condition(got, ConditionReconciled); c == nil || c.Status != metav1.ConditionFalse {
				t.Fatalf("Reconciled = %+v", c)
			}
			for _, obj := range []client.Object{&appsv1.Deployment{}, &corev1.ServiceAccount{}} {
				if err := h.c.Get(context.Background(), types.NamespacedName{Name: "main", Namespace: "ob"}, obj); !apierrors.IsNotFound(err) {
					t.Fatalf("%T created for a refused namespace: %v", obj, err)
				}
			}
			if tc.existing != nil {
				ns := &corev1.Namespace{}
				h.get(tc.existing.Name, "", ns)
				if !maps.Equal(ns.Labels, tc.existing.Labels) || !maps.Equal(ns.Annotations, tc.existing.Annotations) {
					t.Fatalf("refused namespace was modified: %+v", ns.ObjectMeta)
				}
			}
		})
	}
}

func TestReconcileUsesHandedOverNamespace(t *testing.T) {
	existing := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ob-sessions", Labels: map[string]string{
		"team": "a", LabelSessionsFor: "main.ob", LabelPodSecurity: "restricted",
	}}}
	h := newHarness(t, sample(), existing)
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{}
	h.get("ob-sessions", "", ns)
	if !maps.Equal(ns.Labels, existing.Labels) || ns.Annotations[OwnerAnnotation] != "" || ns.Annotations[AnnotationBrowserImage] != testBrowserImage {
		t.Fatalf("handed-over namespace: %+v", ns.ObjectMeta)
	}
	if c := condition(h.object(), ConditionSessionsNamespace); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("SessionsNamespace = %+v", c)
	}
	// Deleting the OpenBase leaves a namespace it did not create.
	if err := h.c.Delete(context.Background(), h.object()); err != nil {
		t.Fatal(err)
	}
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.get("ob-sessions", "", ns)
}

func sessionPod(name, installation string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ob-sessions", Labels: map[string]string{
		"openbase.io/managed": "true", "openbase.io/installation": installation,
	}}}
}

func TestDeleteCleansUpSessionsNamespace(t *testing.T) {
	for name, tc := range map[string]struct {
		other  bool
		wantNS bool
	}{
		"empty namespace is removed":            {other: false, wantNS: false},
		"namespace with other sessions is kept": {other: true, wantNS: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, sample())
			if err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			objs := []client.Object{sessionPod("mine", "main.ob")}
			if tc.other {
				objs = append(objs, sessionPod("theirs", "other.ns"))
			}
			for _, o := range objs {
				if err := h.c.Create(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.c.Delete(ctx, h.object()); err != nil {
				t.Fatal(err)
			}
			// The first pass deletes the session pods and waits; the next
			// finds them gone and finishes.
			for range 2 {
				if err := h.reconcile(); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.c.Get(ctx, h.key, &v1alpha1.OpenBase{}); !apierrors.IsNotFound(err) {
				t.Fatalf("finalizer not removed: %v", err)
			}
			if err := h.c.Get(ctx, types.NamespacedName{Name: "mine", Namespace: "ob-sessions"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
				t.Fatalf("own session pod survived: %v", err)
			}
			for key, obj := range map[types.NamespacedName]client.Object{
				{Name: "openbase-ob-main", Namespace: "ob-sessions"}: &rbacv1.RoleBinding{},
				{Name: "openbase-ob-main"}:                           &rbacv1.ClusterRoleBinding{},
				{Name: "main", Namespace: "ob"}:                      &appsv1.Deployment{},
			} {
				if err := h.c.Get(ctx, key, obj); !apierrors.IsNotFound(err) {
					t.Fatalf("%T survived: %v", obj, err)
				}
			}
			err := h.c.Get(ctx, types.NamespacedName{Name: "ob-sessions"}, &corev1.Namespace{})
			if tc.wantNS != (err == nil) {
				t.Fatalf("namespace present = %v, want %v", err == nil, tc.wantNS)
			}
			if tc.other {
				if err := h.c.Get(ctx, types.NamespacedName{Name: "theirs", Namespace: "ob-sessions"}, &corev1.Pod{}); err != nil {
					t.Fatalf("another installation's pod was deleted: %v", err)
				}
			}
		})
	}
}

func TestInstallationLabelFitsLongNames(t *testing.T) {
	ob := sample()
	ob.Name = strings.Repeat("a", 40)
	ob.Namespace = strings.Repeat("b", 40)
	n := nameSet(ob)
	if len(n.installation) > 63 || !strings.HasPrefix(n.installation, strings.Repeat("a", 40)+".") {
		t.Fatalf("installation = %q (%d)", n.installation, len(n.installation))
	}
	other := sample()
	other.Name, other.Namespace = ob.Name, strings.Repeat("b", 39)+"c"
	if nameSet(other).installation == n.installation {
		t.Fatal("distinct installations share a label")
	}
}

// A session Pod that takes time to stop keeps the finalizer (and the
// namespace) until it is gone.
func TestDeleteWaitsForTerminatingSessions(t *testing.T) {
	h := newHarness(t, sample())
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	slow := sessionPod("slow", "main.ob")
	slow.Finalizers = []string{"test/slow-shutdown"}
	if err := h.c.Create(ctx, slow); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Delete(ctx, h.object()); err != nil {
		t.Fatal(err)
	}
	res, err := h.r.Reconcile(ctx, ctrl.Request{NamespacedName: h.key})
	if err != nil || res.RequeueAfter != cleanupPoll {
		t.Fatalf("finalize with a terminating pod: %+v, %v", res, err)
	}
	p := &corev1.Pod{}
	h.get("slow", "ob-sessions", p)
	if p.DeletionTimestamp.IsZero() {
		t.Fatal("session pod not deleted")
	}
	if len(h.object().Finalizers) != 1 {
		t.Fatal("finalizer removed while a session pod is still running")
	}
	h.get("ob-sessions", "", &corev1.Namespace{})
	p.Finalizers = nil
	if err := h.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if err := h.c.Get(ctx, h.key, &v1alpha1.OpenBase{}); !apierrors.IsNotFound(err) {
		t.Fatalf("finalizer not removed after the pods stopped: %v", err)
	}
	if err := h.c.Get(ctx, types.NamespacedName{Name: "ob-sessions"}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
		t.Fatalf("sessions namespace kept: %v", err)
	}
}
