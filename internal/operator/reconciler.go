// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package operator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/operator/api/v1alpha1"
	"github.com/afterfault/openbase/internal/version"
)

// Condition types reported in status.conditions.
const (
	ConditionReady      = "Ready"
	ConditionReconciled = "Reconciled"
	// ConditionSessionsNamespace reports whether the sessions namespace was
	// accepted (see sessionsNamespace).
	ConditionSessionsNamespace = "SessionsNamespace"
)

// retiredConditions were reported by operators before warm pools and
// autoscaling existed (reason NotImplemented); they are removed from status.
var retiredConditions = []string{"WarmPool", "Autoscaling"}

// resync repairs drift in objects the operator cannot watch through owner
// references (the sessions namespace's Role and RoleBinding).
const resync = 5 * time.Minute

// refusedRetry re-checks a refused spec, so an admin's fix (a label on the
// namespace) is picked up without an edit to the OpenBase resource.
const refusedRetry = 30 * time.Second

// cleanupPoll re-checks deletion progress while the finalizer waits.
const cleanupPoll = 2 * time.Second

// refusal is a spec the operator will not act on until an admin changes it.
// It is reported as condition SessionsNamespace=False with its reason, not
// retried as an error.
type refusal struct{ reason, msg string }

func (e *refusal) Error() string { return e.msg }

func refuse(reason, format string, args ...any) error {
	return &refusal{reason: reason, msg: fmt.Sprintf(format, args...)}
}

// Reconciler turns OpenBase resources into installations.
type Reconciler struct {
	Client client.Client
	Scheme *runtime.Scheme
	// SeccompProfile is the Chromium profile node setup installs.
	SeccompProfile []byte
	// OperatorNamespace is never accepted as a sessions namespace.
	OperatorNamespace string
}

// SetupWithManager registers the controller.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.OpenBase{}).
		Owns(&appsv1.Deployment{}).
		Owns(&appsv1.DaemonSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Owns(&autoscalingv2.HorizontalPodAutoscaler{}).
		Complete(r)
}

// Reconcile converges one OpenBase resource.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ob := &v1alpha1.OpenBase{}
	if err := r.Client.Get(ctx, req.NamespacedName, ob); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ob.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, ob)
	}
	if controllerutil.AddFinalizer(ob, Finalizer) {
		if err := r.Client.Update(ctx, ob); err != nil {
			return ctrl.Result{}, err
		}
	}
	s := Defaults(ob)
	ready, err := r.apply(ctx, ob, s)
	statusErr := r.updateStatus(ctx, ob, s, ready, err)
	var refused *refusal
	if errors.As(err, &refused) {
		log.FromContext(ctx).Info("spec refused", "reason", refused.reason, "message", refused.msg)
		return ctrl.Result{RequeueAfter: refusedRetry}, statusErr
	}
	if err == nil {
		err = statusErr
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: resync}, nil
}

func (r *Reconciler) apply(ctx context.Context, ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec) (int32, error) {
	if s.Database.SecretRef.Name == "" {
		return 0, errors.New("spec.database.secretRef.name is required")
	}
	if s.Image == "" || s.Browser.Image == "" {
		return 0, fmt.Errorf("spec.image and spec.browser.image are required: operator %s is not a release build, so it has no default image tag", version.Version)
	}
	if err := validateScale(s); err != nil {
		return 0, err
	}
	if err := r.forbidden(ob, s.Sessions.Namespace); err != nil {
		return 0, err
	}
	if cur := ob.Status.SessionsNamespace; cur != "" && cur != s.Sessions.Namespace {
		return 0, refuse("NamespaceChanged", "spec.sessions.namespace changed from %q to %q; it is immutable, recreate the OpenBase to move sessions", cur, s.Sessions.Namespace)
	}
	n := nameSet(ob)
	// The namespace check comes first: a refused installation creates nothing.
	if err := r.sessionsNamespace(ctx, ob, s, n); err != nil {
		return 0, err
	}
	ob.Status.SessionsNamespace = s.Sessions.Namespace

	sa := &corev1.ServiceAccount{ObjectMeta: meta(ob, n.base, "control-plane")}
	if err := r.owned(ctx, ob, sa, func() { sa.Labels = labels(ob, "control-plane") }); err != nil {
		return 0, err
	}
	if s.Secrets.ExistingSecret == "" {
		if err := r.keys(ctx, ob, s, n); err != nil {
			return 0, err
		}
	}
	binding, discovery := SessionsRBAC(ob, s, n)
	if err := r.unowned(ctx, binding, func(cur client.Object) {
		b := cur.(*rbacv1.RoleBinding)
		b.RoleRef, b.Subjects = binding.RoleRef, binding.Subjects
	}); err != nil {
		return 0, err
	}
	if err := r.unowned(ctx, discovery, func(cur client.Object) {
		b := cur.(*rbacv1.ClusterRoleBinding)
		b.RoleRef, b.Subjects = discovery.RoleRef, discovery.Subjects
	}); err != nil {
		return 0, err
	}
	if cm, ds := NodeSetup(ob, s, n, r.SeccompProfile); ds != nil {
		if cm != nil {
			want := cm.Data
			if err := r.owned(ctx, ob, cm, func() { cm.Labels, cm.Data = labels(ob, "node-setup"), want }); err != nil {
				return 0, err
			}
		}
		spec := ds.Spec
		if err := r.owned(ctx, ob, ds, func() { ds.Labels = labels(ob, "node-setup"); keepSelector(&ds.Spec, spec) }); err != nil {
			return 0, err
		}
	} else if err := r.removeNodeSetup(ctx, ob, n); err != nil {
		return 0, err
	}
	if pvc := PVC(ob, s, n); pvc != nil {
		spec := pvc.Spec
		if err := r.owned(ctx, ob, pvc, func() {
			// A bound claim is immutable except for its size.
			if pvc.CreationTimestamp.IsZero() {
				pvc.Spec = spec
			} else {
				pvc.Spec.Resources.Requests = spec.Resources.Requests
			}
		}); err != nil {
			return 0, err
		}
		// Access modes are fixed once the claim exists: decide replica
		// placement on the claim's, not the spec's.
		if len(pvc.Spec.AccessModes) > 0 {
			s.Storage.AccessModes = pvc.Spec.AccessModes
		}
	}
	if err := r.scaling(ctx, ob, s, n); err != nil {
		return 0, err
	}
	public, internal := Services(ob, s, n)
	for _, svc := range []*corev1.Service{public, internal} {
		svc := svc
		want := svc.Spec
		if err := r.owned(ctx, ob, svc, func() {
			svc.Labels = labels(ob, "control-plane")
			svc.Spec.Type, svc.Spec.Selector, svc.Spec.Ports = want.Type, want.Selector, mergePorts(svc.Spec.Ports, want.Ports)
		}); err != nil {
			return 0, err
		}
	}
	np := ControlPlanePolicy(ob, s, n)
	npSpec := np.Spec
	if err := r.owned(ctx, ob, np, func() { np.Labels, np.Spec = labels(ob, "control-plane"), npSpec }); err != nil {
		return 0, err
	}
	dep := Deployment(ob, s, n)
	depSpec := dep.Spec
	if err := r.owned(ctx, ob, dep, func() {
		dep.Labels = labels(ob, "control-plane")
		sel, cur := dep.Spec.Selector, dep.Spec.Replicas
		dep.Spec = depSpec
		if sel != nil { // the selector is immutable
			dep.Spec.Selector = sel
		}
		if s.Autoscaling.Enabled && cur != nil {
			dep.Spec.Replicas = cur // the autoscaler owns the count
		}
	}); err != nil {
		return 0, err
	}
	return dep.Status.ReadyReplicas, nil
}

// validateScale checks the replica and warm pool settings the control plane
// would otherwise refuse at start (crash-looping), with the same parser.
func validateScale(s v1alpha1.OpenBaseSpec) error {
	lease, err := time.ParseDuration(s.ReplicaLease)
	if err != nil || lease < time.Second || lease > 10*time.Minute {
		return fmt.Errorf("spec.replicaLease %q must be a duration from 1s to 10m", s.ReplicaLease)
	}
	if multiReplica(s) && s.Storage.Size == nil {
		return errors.New("more than one control-plane replica needs spec.storage.size: replicas share the blob volume")
	}
	if a := s.Autoscaling; a.Enabled && *a.MinReplicas > *a.MaxReplicas {
		return fmt.Errorf("spec.autoscaling.minReplicas %d exceeds maxReplicas %d", *a.MinReplicas, *a.MaxReplicas)
	}
	if s.WarmPool.Size > 0 && len(s.WarmPool.Pools) > 0 {
		return errors.New("set spec.warmPool.size or spec.warmPool.pools, not both")
	}
	if _, err := config.ParsePools(WarmPoolsEnv(s.WarmPool.Pools), ""); err != nil {
		return fmt.Errorf("spec.warmPool.pools: %w", err)
	}
	return nil
}

// scaling applies or removes the PodDisruptionBudget and the autoscaler.
func (r *Reconciler) scaling(ctx context.Context, ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) error {
	if pdb := PDB(ob, s, n); pdb != nil {
		spec := pdb.Spec
		if err := r.owned(ctx, ob, pdb, func() { pdb.Labels, pdb.Spec = labels(ob, "control-plane"), spec }); err != nil {
			return err
		}
	} else if err := r.Client.Delete(ctx, &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: n.base, Namespace: ob.Namespace}}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete disruption budget: %w", err)
	}
	if hpa := HPA(ob, s, n); hpa != nil {
		spec := hpa.Spec
		if err := r.owned(ctx, ob, hpa, func() { hpa.Labels, hpa.Spec = labels(ob, "control-plane"), spec }); err != nil {
			return err
		}
	} else if err := r.Client.Delete(ctx, &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: n.base, Namespace: ob.Namespace}}); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete autoscaler: %w", err)
	}
	return nil
}

// keepSelector copies the desired DaemonSet spec but keeps an existing,
// immutable selector.
func keepSelector(cur *appsv1.DaemonSetSpec, want appsv1.DaemonSetSpec) {
	sel := cur.Selector
	*cur = want
	if sel != nil {
		cur.Selector = sel
	}
}

// mergePorts keeps allocated nodePorts the user did not pin.
func mergePorts(cur, want []corev1.ServicePort) []corev1.ServicePort {
	out := make([]corev1.ServicePort, len(want))
	copy(out, want)
	for i := range out {
		if out[i].NodePort != 0 {
			continue
		}
		for _, c := range cur {
			if c.Name == out[i].Name {
				out[i].NodePort = c.NodePort
			}
		}
	}
	return out
}

// owned creates or updates an object in the OpenBase namespace, owned by it.
func (r *Reconciler) owned(ctx context.Context, ob *v1alpha1.OpenBase, obj client.Object, mutate func()) error {
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		mutate()
		return controllerutil.SetControllerReference(ob, obj, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("%T %s: %w", obj, obj.GetName(), err)
	}
	return nil
}

// unowned creates or repairs an object in another namespace. Owner
// references cannot cross namespaces, so it carries the owner annotation
// and the finalizer deletes it.
func (r *Reconciler) unowned(ctx context.Context, want client.Object, mutate func(client.Object)) error {
	cur, ok := want.DeepCopyObject().(client.Object)
	if !ok {
		return fmt.Errorf("%T is not a client.Object", want)
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cur, func() error {
		if owner := cur.GetAnnotations()[OwnerAnnotation]; cur.GetResourceVersion() != "" && owner != want.GetAnnotations()[OwnerAnnotation] {
			return fmt.Errorf("%s/%s exists and belongs to %q", cur.GetNamespace(), cur.GetName(), owner)
		}
		cur.SetLabels(want.GetLabels())
		cur.SetAnnotations(want.GetAnnotations())
		mutate(cur)
		return nil
	})
	if err != nil {
		return fmt.Errorf("%T %s/%s: %w", want, want.GetNamespace(), want.GetName(), err)
	}
	return nil
}

// keys generates the control plane's Secret once and never rotates it.
func (r *Reconciler) keys(ctx context.Context, ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) error {
	sec := &corev1.Secret{ObjectMeta: meta(ob, n.keys, "control-plane")}
	var genErr error
	err := r.owned(ctx, ob, sec, func() {
		sec.Labels = labels(ob, "control-plane")
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		need := []string{"secret-key"}
		if enabled(s.Secrets.GenerateAdminKey) {
			need = append(need, "admin-key")
		}
		for _, k := range need {
			if len(sec.Data[k]) > 0 {
				continue
			}
			v, err := randomKey()
			if err != nil {
				genErr = err
				return
			}
			sec.Data[k] = []byte(v)
		}
	})
	if genErr != nil {
		return genErr
	}
	return err
}

func randomKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// forbidden refuses namespaces no installation may run sessions in: system
// namespaces, its own and the operator's.
func (r *Reconciler) forbidden(ob *v1alpha1.OpenBase, ns string) error {
	switch {
	case ns == ob.Namespace:
		return refuse("ForbiddenNamespace", "spec.sessions.namespace must differ from the OpenBase namespace")
	case ns == "default" || strings.HasPrefix(ns, "kube-"):
		return refuse("ForbiddenNamespace", "spec.sessions.namespace %q is a system namespace", ns)
	case ns == r.OperatorNamespace:
		return refuse("ForbiddenNamespace", "spec.sessions.namespace %q is the operator's namespace", ns)
	}
	return nil
}

// sessionsNamespace creates the namespace when missing. An existing one is
// used only when the operator created it for this resource (owner
// annotation) or an admin labelled it LabelSessionsFor=<installation>, and
// only when it enforces Pod Security "restricted": the operator restores
// that label on a namespace it owns and refuses one it does not.
func (r *Reconciler) sessionsNamespace(ctx context.Context, ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) error {
	want := SessionsNamespace(ob, s, n)
	ns := &corev1.Namespace{}
	err := r.Client.Get(ctx, client.ObjectKey{Name: want.Name}, ns)
	if apierrors.IsNotFound(err) {
		if err := r.Client.Create(ctx, want); err != nil {
			return fmt.Errorf("create sessions namespace: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("sessions namespace: %w", err)
	}
	if !ns.DeletionTimestamp.IsZero() {
		return fmt.Errorf("sessions namespace %s is terminating", ns.Name)
	}
	owned := ns.Annotations[OwnerAnnotation] == ownerRef(ob)
	if !owned && ns.Labels[LabelSessionsFor] != n.installation {
		return refuse("NamespaceNotOwned", "namespace %s exists and was not created for this OpenBase; an admin can hand it over with label %s=%s",
			ns.Name, LabelSessionsFor, n.installation)
	}
	if !owned && ns.Labels[LabelPodSecurity] != "restricted" {
		return refuse("PodSecurityNotRestricted", "namespace %s must enforce Pod Security restricted (label %s=restricted)", ns.Name, LabelPodSecurity)
	}
	before := ns.DeepCopy()
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	if ns.Annotations == nil {
		ns.Annotations = map[string]string{}
	}
	if owned {
		maps.Copy(ns.Labels, want.Labels)
	}
	maps.Copy(ns.Annotations, sessionsAnnotations(s))
	if maps.Equal(before.Labels, ns.Labels) && maps.Equal(before.Annotations, ns.Annotations) {
		return nil
	}
	if err := r.Client.Patch(ctx, ns, client.MergeFrom(before)); err != nil {
		return fmt.Errorf("sessions namespace %s: %w", ns.Name, err)
	}
	return nil
}

func (r *Reconciler) removeNodeSetup(ctx context.Context, ob *v1alpha1.OpenBase, n names) error {
	for _, obj := range []client.Object{
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: n.nodeSetup, Namespace: ob.Namespace}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: n.seccomp, Namespace: ob.Namespace}},
	} {
		if err := r.Client.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}

// finalize removes what owner references cannot, in an order that leaves
// nothing behind: first the control plane (so it starts no new sessions),
// then this installation's session Pods (their Secrets are owned by the
// Pods), then the sessions-namespace RoleBinding and NetworkPolicy, the
// ClusterRoleBinding, and the sessions namespace when the operator created
// it for this resource and nothing else runs there. It keeps the finalizer
// and polls while Pods are still terminating.
func (r *Reconciler) finalize(ctx context.Context, ob *v1alpha1.OpenBase) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(ob, Finalizer) {
		return ctrl.Result{}, nil
	}
	s := Defaults(ob)
	n := nameSet(ob)
	lg := log.FromContext(ctx).WithValues("sessionsNamespace", s.Sessions.Namespace)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: n.base, Namespace: ob.Namespace}}
	if err := r.Client.Delete(ctx, dep, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("delete control plane: %w", err)
	}
	if left, err := r.deletePods(ctx, ob.Namespace, selector(ob, "control-plane"), false); err != nil || left > 0 {
		lg.Info("waiting for the control plane to stop", "pods", left)
		return ctrl.Result{RequeueAfter: cleanupPoll}, err
	}
	if r.forbidden(ob, s.Sessions.Namespace) == nil {
		sel := map[string]string{"openbase.io/managed": "true", "openbase.io/installation": n.installation}
		if left, err := r.deletePods(ctx, s.Sessions.Namespace, sel, true); err != nil || left > 0 {
			lg.Info("waiting for session pods to stop", "pods", left)
			return ctrl.Result{RequeueAfter: cleanupPoll}, err
		}
		for _, obj := range []client.Object{
			&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: n.sessionsRole, Namespace: s.Sessions.Namespace}},
			&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "openbase-sessions-" + n.installation, Namespace: s.Sessions.Namespace}},
		} {
			if err := r.Client.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, fmt.Errorf("delete %s: %w", obj.GetName(), err)
			}
		}
		if err := r.removeSessionsNamespace(ctx, ob, s.Sessions.Namespace); err != nil {
			return ctrl.Result{}, err
		}
	}
	crb := &rbacv1.ClusterRoleBinding{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: n.sessionsRole}, crb); err == nil && crb.Annotations[OwnerAnnotation] == ownerRef(ob) {
		if err := r.Client.Delete(ctx, crb); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("delete %s: %w", crb.Name, err)
		}
	} else if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, err
	}
	lg.Info("installation cleaned up")
	controllerutil.RemoveFinalizer(ob, Finalizer)
	return ctrl.Result{}, r.Client.Update(ctx, ob)
}

// deletePods returns how many matching Pods still exist, Terminating ones
// included. With sessions set it deletes them first (each keeps its own
// short grace period); control-plane Pods go with their Deployment.
func (r *Reconciler) deletePods(ctx context.Context, ns string, sel map[string]string, sessions bool) (int, error) {
	pods := &corev1.PodList{}
	if err := r.Client.List(ctx, pods, client.InNamespace(ns), client.MatchingLabels(sel)); err != nil {
		return 0, fmt.Errorf("list pods in %s: %w", ns, err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if !p.DeletionTimestamp.IsZero() || !sessions {
			continue
		}
		if err := r.Client.Delete(ctx, p, client.Preconditions{UID: &p.UID}); client.IgnoreNotFound(err) != nil && !apierrors.IsConflict(err) {
			return 0, fmt.Errorf("delete session pod %s: %w", p.Name, err)
		}
	}
	return len(pods.Items), nil
}

// removeSessionsNamespace deletes the namespace if the operator created it
// for this resource and no other Pods run there.
func (r *Reconciler) removeSessionsNamespace(ctx context.Context, ob *v1alpha1.OpenBase, name string) error {
	ns := &corev1.Namespace{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: name}, ns); err != nil {
		return client.IgnoreNotFound(err)
	}
	if ns.Annotations[OwnerAnnotation] != ownerRef(ob) {
		return nil
	}
	pods := &corev1.PodList{}
	if err := r.Client.List(ctx, pods, client.InNamespace(name), client.Limit(1)); err != nil {
		return err
	}
	if len(pods.Items) > 0 {
		log.FromContext(ctx).Info("keeping sessions namespace: other pods run there", "namespace", name)
		return nil
	}
	if err := r.Client.Delete(ctx, ns); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete sessions namespace: %w", err)
	}
	return nil
}

func (r *Reconciler) updateStatus(ctx context.Context, ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, ready int32, applyErr error) error {
	gen := ob.Generation
	set := func(t string, ok bool, reason, msg string) {
		st := metav1.ConditionFalse
		if ok {
			st = metav1.ConditionTrue
		}
		apimeta.SetStatusCondition(&ob.Status.Conditions, metav1.Condition{Type: t, Status: st, Reason: reason, Message: msg, ObservedGeneration: gen})
	}
	var refused *refusal
	switch {
	case errors.As(applyErr, &refused):
		set(ConditionSessionsNamespace, false, refused.reason, refused.msg)
	case ob.Status.SessionsNamespace == s.Sessions.Namespace:
		set(ConditionSessionsNamespace, true, "Accepted", "sessions run in namespace "+s.Sessions.Namespace)
	}
	if applyErr != nil {
		set(ConditionReconciled, false, "ApplyFailed", applyErr.Error())
	} else {
		set(ConditionReconciled, true, "Applied", "all objects are up to date")
	}
	if ready > 0 {
		set(ConditionReady, true, "ControlPlaneReady", "the control plane is serving")
	} else {
		set(ConditionReady, false, "ControlPlaneNotReady", "waiting for the control plane Pod to become ready")
	}
	for _, t := range retiredConditions {
		apimeta.RemoveStatusCondition(&ob.Status.Conditions, t)
	}
	ob.Status.ObservedGeneration = gen
	ob.Status.ReadyReplicas = ready
	return r.Client.Status().Update(ctx, ob)
}
