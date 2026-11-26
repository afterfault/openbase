// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command openbase-operator reconciles OpenBase resources
// (openbase.afterfault.dev/v1alpha1) into running installations.
package main

import (
	"fmt"
	"os"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/operator"
	"github.com/afterfault/openbase/internal/operator/api/v1alpha1"
	"github.com/afterfault/openbase/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "openbase-operator:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(version.Version)
		return nil
	}
	cfg, err := config.LoadOperator()
	if err != nil {
		return err
	}
	ctrl.SetLogger(zap.New(zap.UseDevMode(false)))
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	// The cache holds only objects the operator labelled
	// (app.kubernetes.io/managed-by=openbase-operator): never every Secret
	// or ConfigMap in the cluster.
	managed := cache.ByObject{Label: labels.SelectorFromSet(labels.Set{"app.kubernetes.io/managed-by": operator.ManagedBy})}
	opts := ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: cfg.MetricsAddr},
		HealthProbeBindAddress: cfg.ProbeAddr,
		LeaderElection:         cfg.LeaderElect,
		LeaderElectionID:       "openbase-operator.openbase.afterfault.dev",
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: managed, &corev1.ConfigMap{}: managed, &corev1.ServiceAccount{}: managed,
			&corev1.Service{}: managed, &corev1.PersistentVolumeClaim{}: managed, &appsv1.Deployment{}: managed,
			&appsv1.DaemonSet{}: managed, &networkingv1.NetworkPolicy{}: managed,
			&policyv1.PodDisruptionBudget{}: managed, &autoscalingv2.HorizontalPodAutoscaler{}: managed,
		}},
		Client: client.Options{Cache: &client.CacheOptions{
			// Objects in other namespaces or cluster-scoped (sessions RBAC,
			// the sessions namespace, session Pods) are read directly.
			DisableFor: []client.Object{&corev1.Namespace{}, &corev1.Pod{}, &rbacv1.RoleBinding{}, &rbacv1.ClusterRoleBinding{}},
		}},
	}
	if cfg.WatchNamespace != "" {
		opts.Cache.DefaultNamespaces = map[string]cache.Config{cfg.WatchNamespace: {}}
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), opts)
	if err != nil {
		return fmt.Errorf("start manager: %w", err)
	}
	r := &operator.Reconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), SeccompProfile: cfg.SeccompProfile, OperatorNamespace: cfg.Namespace}
	if err := r.SetupWithManager(mgr); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
