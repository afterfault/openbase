// Package operator reconciles OpenBase resources into a running installation:
// the control plane Deployment and Services, its keys, RBAC in the sessions
// namespace, node setup (seccomp profile and browser pre-pull) and the
// control plane's NetworkPolicy. Session Pods and their NetworkPolicy are
// created by the control plane itself (internal/runtime/kubernetes).
package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/afterfault/openbase/internal/operator/api/v1alpha1"
	"github.com/afterfault/openbase/internal/version"
)

// Defaults applied to empty spec fields. The images take the operator's own
// release tag, never a moving one; see ImageTag.
const (
	DefaultImageRepository        = "ghcr.io/afterfault/openbase"
	DefaultBrowserImageRepository = "ghcr.io/afterfault/openbase-browser"
	DefaultSeccompProfile         = "localhost/openbase/seccomp-chromium.json"
	nodeSetupImage                = "busybox:1.37"
	pauseImage                    = "registry.k8s.io/pause:3.10"
	// ManagedBy is the app.kubernetes.io/managed-by value on every object
	// the operator creates; its cache sees only those.
	ManagedBy = "openbase-operator"
	// OwnerAnnotation marks cluster-scoped and cross-namespace objects with
	// the OpenBase resource that owns them ("<namespace>/<name>").
	OwnerAnnotation = "openbase.afterfault.dev/owner"
	// Finalizer removes cross-namespace objects and session Pods on delete.
	Finalizer = "openbase.afterfault.dev/cleanup"
	// LabelSessionsFor on a namespace lets one installation
	// ("<name>.<namespace>") use it for sessions. The operator sets it on
	// namespaces it creates; an admin sets it to hand over an existing one.
	LabelSessionsFor = "openbase.afterfault.dev/sessions-for"
	// AnnotationBrowserImage and AnnotationRuntimeClass on the sessions
	// namespace feed the session admission policy
	// (deploy/operator/admission-policy.yaml).
	AnnotationBrowserImage = "openbase.afterfault.dev/browser-image"
	AnnotationRuntimeClass = "openbase.afterfault.dev/runtime-class"
	// SessionsClusterRole and DiscoveryClusterRole are fixed ClusterRoles in
	// deploy/operator/operator.yaml. The operator binds them (it holds
	// "bind" on exactly these two) instead of holding their rights itself.
	SessionsClusterRole  = "openbase-session-manager"
	DiscoveryClusterRole = "openbase-control-plane-discovery"
	// LabelPodSecurity is the Pod Security admission level label.
	LabelPodSecurity = "pod-security.kubernetes.io/enforce"
)

// ImageTag is the tag of the default images: the operator's release
// version, or empty for a development build, which then requires
// spec.image and spec.browser.image.
var ImageTag = releaseTag(version.Version)

var releaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+(-rc\.\d+)?$`)

func releaseTag(v string) string {
	if releaseVersion.MatchString(v) {
		return v
	}
	return ""
}

// Defaults returns spec with every documented default filled in.
func Defaults(ob *v1alpha1.OpenBase) v1alpha1.OpenBaseSpec {
	s := *ob.Spec.DeepCopy()
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	if ImageTag != "" {
		def(&s.Image, DefaultImageRepository+":"+ImageTag)
		def(&s.Browser.Image, DefaultBrowserImageRepository+":"+ImageTag)
	}
	def((*string)(&s.ImagePullPolicy), string(corev1.PullIfNotPresent))
	def((*string)(&s.Browser.ImagePullPolicy), string(corev1.PullIfNotPresent))
	def(&s.Sessions.Namespace, ob.Namespace+"-sessions")
	def(&s.Sessions.Memory, "2g")
	def(&s.Sessions.CPUs, "2")
	def(&s.Sessions.CPURequest, "500m")
	def(&s.Sessions.Shm, "1g")
	def(&s.Sessions.SeccompProfile, DefaultSeccompProfile)
	def(&s.Sessions.KubeletRoot, "/var/lib/kubelet")
	def((*string)(&s.Service.Type), string(corev1.ServiceTypeClusterIP))
	if s.Database.SecretRef.Key == "" {
		s.Database.SecretRef.Key = "database-url"
	}
	return s
}

func enabled(p *bool) bool { return p == nil || *p }

// names derives every object name from the OpenBase resource.
type names struct {
	base, keys, internal, seccomp, nodeSetup, sessionsRole, installation string
}

func nameSet(ob *v1alpha1.OpenBase) names {
	// The installation label and the sessions Role are shared namespace-wide,
	// so they carry the OpenBase namespace too.
	inst := ob.Name + "." + ob.Namespace
	if len(inst) > 63 {
		sum := sha256.Sum256([]byte(inst))
		inst = strings.TrimRight(inst[:52], ".-") + "-" + hex.EncodeToString(sum[:])[:10]
	}
	return names{
		base:         ob.Name,
		keys:         ob.Name + "-keys",
		internal:     ob.Name + "-internal",
		seccomp:      ob.Name + "-seccomp",
		nodeSetup:    ob.Name + "-node-setup",
		sessionsRole: "openbase-" + ob.Namespace + "-" + ob.Name,
		installation: inst,
	}
}

func labels(ob *v1alpha1.OpenBase, component string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "openbase",
		"app.kubernetes.io/instance":   ob.Name,
		"app.kubernetes.io/component":  component,
		"app.kubernetes.io/managed-by": ManagedBy,
	}
}

func selector(ob *v1alpha1.OpenBase, component string) map[string]string {
	l := labels(ob, component)
	delete(l, "app.kubernetes.io/managed-by")
	return l
}

func meta(ob *v1alpha1.OpenBase, name, component string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: ob.Namespace, Labels: labels(ob, component)}
}

func ownerRef(ob *v1alpha1.OpenBase) string { return ob.Namespace + "/" + ob.Name }

func secretEnv(name, secret, key string, optional bool) corev1.EnvVar {
	ref := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key}
	if optional {
		ref.Optional = &optional
	}
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref}}
}

func controlEnv(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) []corev1.EnvVar {
	keys := s.Secrets.ExistingSecret
	if keys == "" {
		keys = n.keys
	}
	policy := "on"
	if !enabled(s.Sessions.NetworkPolicy) {
		policy = "off"
	}
	sel := selector(ob, "control-plane")
	env := []corev1.EnvVar{
		{Name: "OPENBASE_RUNTIME", Value: "kubernetes"},
		{Name: "OPENBASE_LISTEN_ADDR", Value: "0.0.0.0:8080"},
		{Name: "OPENBASE_INTERNAL_LISTEN_ADDR", Value: "0.0.0.0:8081"},
		{Name: "OPENBASE_INTERNAL_URL", Value: fmt.Sprintf("http://%s.%s.svc:8081", n.internal, ob.Namespace)},
		{Name: "OPENBASE_PUBLIC_URL", Value: s.PublicURL},
		secretEnv("OPENBASE_DATABASE_URL", s.Database.SecretRef.Name, s.Database.SecretRef.Key, false),
		secretEnv("OPENBASE_SECRET_KEY", keys, "secret-key", false),
		secretEnv("OPENBASE_ADMIN_KEY", keys, "admin-key", true),
		secretEnv("OPENBASE_BOOTSTRAP_API_KEY", keys, "bootstrap-api-key", true),
		{Name: "OPENBASE_BROWSER_IMAGE", Value: s.Browser.Image},
		{Name: "OPENBASE_BLOB_DIR", Value: "/var/lib/openbase/blobs"},
		{Name: "OPENBASE_SESSION_MEMORY", Value: s.Sessions.Memory},
		{Name: "OPENBASE_SESSION_CPUS", Value: s.Sessions.CPUs},
		{Name: "OPENBASE_SESSION_SHM", Value: s.Sessions.Shm},
		{Name: "OPENBASE_EGRESS_ALLOW", Value: strings.Join(s.Sessions.EgressAllow, ",")},
		{Name: "OPENBASE_K8S_EGRESS_DENY", Value: strings.Join(s.Sessions.EgressDeny, ",")},
		{Name: "OPENBASE_K8S_NAMESPACE", Value: s.Sessions.Namespace},
		{Name: "OPENBASE_K8S_INSTALLATION", Value: n.installation},
		{Name: "OPENBASE_K8S_RUNTIME_CLASS", Value: s.Sessions.RuntimeClassName},
		{Name: "OPENBASE_K8S_SECCOMP", Value: s.Sessions.SeccompProfile},
		{Name: "OPENBASE_K8S_CPU_REQUEST", Value: s.Sessions.CPURequest},
		{Name: "OPENBASE_K8S_IMAGE_PULL_POLICY", Value: string(s.Browser.ImagePullPolicy)},
		{Name: "OPENBASE_K8S_NETWORK_POLICY", Value: policy},
		{Name: "OPENBASE_K8S_CONTROL_NAMESPACE", Value: ob.Namespace},
		{Name: "OPENBASE_K8S_CONTROL_SELECTOR", Value: fmt.Sprintf("app.kubernetes.io/name=%s,app.kubernetes.io/instance=%s,app.kubernetes.io/component=%s",
			sel["app.kubernetes.io/name"], sel["app.kubernetes.io/instance"], sel["app.kubernetes.io/component"])},
	}
	if s.ConnectURL != "" {
		env = append(env, corev1.EnvVar{Name: "OPENBASE_CONNECT_URL", Value: s.ConnectURL})
	}
	// User entries replace the operator's value for the same name.
	for _, e := range s.Env {
		replaced := false
		for i := range env {
			if env[i].Name == e.Name {
				env[i], replaced = e, true
			}
		}
		if !replaced {
			env = append(env, e)
		}
	}
	return env
}

func ptr[T any](v T) *T { return &v }

// Deployment is the single control-plane replica.
func Deployment(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) *appsv1.Deployment {
	data := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
	if s.Storage.Size != nil {
		data = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: n.base + "-data"}}
	}
	return &appsv1.Deployment{
		ObjectMeta: meta(ob, n.base, "control-plane"),
		Spec: appsv1.DeploymentSpec{
			// One control plane owns every live session's in-memory state.
			Replicas: ptr(int32(1)),
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: selector(ob, "control-plane")},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels(ob, "control-plane")},
				Spec: corev1.PodSpec{
					ServiceAccountName: n.base,
					ImagePullSecrets:   s.ImagePullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   ptr(true),
						RunAsUser:      ptr(int64(65532)),
						RunAsGroup:     ptr(int64(65532)),
						FSGroup:        ptr(int64(65532)),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					TerminationGracePeriodSeconds: ptr(int64(10)),
					Containers: []corev1.Container{{
						Name:            "openbase",
						Image:           s.Image,
						ImagePullPolicy: s.ImagePullPolicy,
						Args:            []string{"serve"},
						Ports: []corev1.ContainerPort{
							{Name: "http", ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
							{Name: "internal", ContainerPort: 8081, Protocol: corev1.ProtocolTCP},
						},
						Env:       controlEnv(ob, s, n),
						Resources: s.Resources,
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/readyz", Port: intstr.FromString("http")}},
							PeriodSeconds: 5,
						},
						LivenessProbe: &corev1.Probe{
							ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("http")}},
							InitialDelaySeconds: 30,
							PeriodSeconds:       10,
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptr(false),
							ReadOnlyRootFilesystem:   ptr(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "data", MountPath: "/var/lib/openbase"},
							{Name: "tmp", MountPath: "/tmp"},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "data", VolumeSource: data},
						{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
					},
				},
			},
		},
	}
}

// PVC is the blob volume when spec.storage.size is set.
func PVC(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) *corev1.PersistentVolumeClaim {
	if s.Storage.Size == nil {
		return nil
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: meta(ob, n.base+"-data", "control-plane"),
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: s.Storage.StorageClassName,
			Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: *s.Storage.Size}},
		},
	}
}

// Services returns the public API Service and the internal one sessions call.
func Services(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) (*corev1.Service, *corev1.Service) {
	public := &corev1.Service{
		ObjectMeta: meta(ob, n.base, "control-plane"),
		Spec: corev1.ServiceSpec{
			Type:     s.Service.Type,
			Selector: selector(ob, "control-plane"),
			Ports:    []corev1.ServicePort{{Name: "http", Port: 8080, TargetPort: intstr.FromString("http"), Protocol: corev1.ProtocolTCP}},
		},
	}
	if s.Service.Type == corev1.ServiceTypeNodePort && s.Service.NodePort != 0 {
		public.Spec.Ports[0].NodePort = s.Service.NodePort
	}
	internal := &corev1.Service{
		ObjectMeta: meta(ob, n.internal, "control-plane"),
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: selector(ob, "control-plane"),
			Ports:    []corev1.ServicePort{{Name: "internal", Port: 8081, TargetPort: intstr.FromString("internal"), Protocol: corev1.ProtocolTCP}},
		},
	}
	return public, internal
}

// SessionsNamespace is the namespace the operator creates when missing:
// Pod Security "restricted", owned by and labelled for this installation.
func SessionsNamespace(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) *corev1.Namespace {
	l := labels(ob, "sessions")
	l[LabelPodSecurity] = "restricted"
	l["pod-security.kubernetes.io/warn"] = "restricted"
	l[LabelSessionsFor] = n.installation
	a := sessionsAnnotations(s)
	a[OwnerAnnotation] = ownerRef(ob)
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.Sessions.Namespace, Labels: l, Annotations: a}}
}

// sessionsAnnotations are what the session admission policy checks.
func sessionsAnnotations(s v1alpha1.OpenBaseSpec) map[string]string {
	return map[string]string{AnnotationBrowserImage: s.Browser.Image, AnnotationRuntimeClass: s.Sessions.RuntimeClassName}
}

// SessionsRBAC grants the control plane its only rights: session Pods,
// their Secrets and NetworkPolicy in the sessions namespace (a RoleBinding to
// SessionsClusterRole), and reading node and API server addresses for the
// egress deny list (a ClusterRoleBinding to DiscoveryClusterRole).
func SessionsRBAC(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) (*rbacv1.RoleBinding, *rbacv1.ClusterRoleBinding) {
	om := metav1.ObjectMeta{
		Name: n.sessionsRole, Namespace: s.Sessions.Namespace, Labels: labels(ob, "control-plane"),
		Annotations: map[string]string{OwnerAnnotation: ownerRef(ob)},
	}
	subjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: n.base, Namespace: ob.Namespace}}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: om,
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: SessionsClusterRole},
		Subjects:   subjects,
	}
	cluster := om.DeepCopy()
	cluster.Namespace = ""
	discovery := &rbacv1.ClusterRoleBinding{
		ObjectMeta: *cluster,
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: DiscoveryClusterRole},
		Subjects:   subjects,
	}
	return binding, discovery
}

// ControlPlanePolicy admits the public API from anywhere and the internal
// listener only from this installation's session Pods.
func ControlPlanePolicy(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names) *networkingv1.NetworkPolicy {
	tcp := corev1.ProtocolTCP
	return &networkingv1.NetworkPolicy{
		ObjectMeta: meta(ob, n.base+"-control-plane", "control-plane"),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: selector(ob, "control-plane")},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr(intstr.FromInt32(8080))}}},
				{
					From: []networkingv1.NetworkPolicyPeer{{
						NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": s.Sessions.Namespace}},
						PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"openbase.io/managed": "true", "openbase.io/installation": n.installation}},
					}},
					Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr(intstr.FromInt32(8081))}},
				},
			},
		},
	}
}

// NodeSetup installs the seccomp profile on every node and pre-pulls the
// browser image. It returns nil objects when neither is wanted.
func NodeSetup(ob *v1alpha1.OpenBase, s v1alpha1.OpenBaseSpec, n names, profile []byte) (*corev1.ConfigMap, *appsv1.DaemonSet) {
	install := enabled(s.Sessions.InstallSeccompProfile) && strings.HasPrefix(s.Sessions.SeccompProfile, "localhost/")
	prepull := enabled(s.Browser.Prepull)
	if !install && !prepull {
		return nil, nil
	}
	sum := sha256.Sum256(profile)
	ds := &appsv1.DaemonSet{
		ObjectMeta: meta(ob, n.nodeSetup, "node-setup"),
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: selector(ob, "node-setup")},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      labels(ob, "node-setup"),
					Annotations: map[string]string{"openbase.afterfault.dev/profile-sha256": hex.EncodeToString(sum[:8])},
				},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: ptr(false),
					ImagePullSecrets:             s.ImagePullSecrets,
					Containers: []corev1.Container{{
						Name:  "idle",
						Image: pauseImage,
						SecurityContext: &corev1.SecurityContext{
							RunAsNonRoot: ptr(true), RunAsUser: ptr(int64(65535)),
							AllowPrivilegeEscalation: ptr(false), ReadOnlyRootFilesystem: ptr(true),
							Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
	pod := &ds.Spec.Template.Spec
	var cm *corev1.ConfigMap
	if install {
		cm = &corev1.ConfigMap{ObjectMeta: meta(ob, n.seccomp, "node-setup"), Data: map[string]string{"seccomp-chromium.json": string(profile)}}
		target := "/host/" + strings.TrimPrefix(s.Sessions.SeccompProfile, "localhost/")
		pod.InitContainers = append(pod.InitContainers, corev1.Container{
			Name:    "seccomp",
			Image:   nodeSetupImage,
			Command: []string{"sh", "-ec", `mkdir -p "$(dirname "$0")"; cp /profile/seccomp-chromium.json "$0.tmp"; chmod 0644 "$0.tmp"; mv "$0.tmp" "$0"`, target},
			SecurityContext: &corev1.SecurityContext{
				RunAsUser: ptr(int64(0)), AllowPrivilegeEscalation: ptr(false), ReadOnlyRootFilesystem: ptr(true),
				Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"CHOWN", "DAC_OVERRIDE", "FOWNER"}},
			},
			VolumeMounts: []corev1.VolumeMount{{Name: "seccomp-root", MountPath: "/host"}, {Name: "profile", MountPath: "/profile", ReadOnly: true}},
		})
		pod.Volumes = append(pod.Volumes,
			corev1.Volume{Name: "seccomp-root", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{
				Path: strings.TrimRight(s.Sessions.KubeletRoot, "/") + "/seccomp", Type: ptr(corev1.HostPathDirectoryOrCreate),
			}}},
			corev1.Volume{Name: "profile", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: n.seccomp},
			}}},
		)
	}
	if prepull {
		pod.InitContainers = append(pod.InitContainers, corev1.Container{
			Name:            "prepull-browser",
			Image:           s.Browser.Image,
			ImagePullPolicy: s.Browser.ImagePullPolicy,
			Command:         []string{"/bin/true"},
			SecurityContext: &corev1.SecurityContext{
				RunAsNonRoot: ptr(true), RunAsUser: ptr(int64(10001)),
				AllowPrivilegeEscalation: ptr(false), ReadOnlyRootFilesystem: ptr(true),
				Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
		})
	}
	return cm, ds
}
