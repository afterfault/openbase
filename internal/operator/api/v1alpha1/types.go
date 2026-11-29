// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OpenBase is one OpenBase installation: a control plane Deployment in the
// resource's namespace and the session Pods it starts in Sessions.Namespace.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ob
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Sessions namespace",type=string,JSONPath=".status.sessionsNamespace"
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=".spec.publicURL"
type OpenBase struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OpenBaseSpec   `json:"spec"`
	Status OpenBaseStatus `json:"status,omitempty"`
}

// OpenBaseList lists OpenBase resources.
// +kubebuilder:object:root=true
type OpenBaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OpenBase `json:"items"`
}

// OpenBaseSpec is the desired installation. Empty fields take the defaults
// documented on each field (applied by the operator, see Defaults).
// +kubebuilder:validation:XValidation:rule="has(oldSelf.sessions) && has(oldSelf.sessions.namespace) ? (has(self.sessions) && has(self.sessions.namespace)) : !(has(self.sessions) && has(self.sessions.namespace))",message="spec.sessions.namespace cannot be added or removed after creation"
type OpenBaseSpec struct {
	// Image of the control plane. Default ghcr.io/afterfault/openbase:<operator
	// version>; required when the operator is a development build.
	// +optional
	Image string `json:"image,omitempty"`
	// +optional
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`
	// +optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`
	// PublicURL is the base URL clients use (OPENBASE_PUBLIC_URL).
	// +kubebuilder:validation:Pattern=`^https?://`
	PublicURL string `json:"publicURL"`
	// ConnectURL is the WebSocket base for connectUrl; default derived from PublicURL.
	// +optional
	ConnectURL string `json:"connectURL,omitempty"`
	// Database is the Postgres connection. The operator does not run Postgres.
	Database DatabaseSpec `json:"database"`
	// +optional
	Secrets SecretsSpec `json:"secrets,omitempty"`
	// +optional
	Browser BrowserSpec `json:"browser,omitempty"`
	// +optional
	Sessions SessionsSpec `json:"sessions,omitempty"`
	// +optional
	Service ServiceSpec `json:"service,omitempty"`
	// +optional
	Storage StorageSpec `json:"storage,omitempty"`
	// Resources of the control-plane container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
	// Env adds OPENBASE_* settings to the control plane (see docs/CONFIGURATION.md).
	// Entries override the operator's own values.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
	// Replicas of the control plane, sharing the database. Default 1.
	// Ignored when autoscaling is enabled. More than one needs spec.storage.size
	// (shared blobs); with a ReadWriteOnce volume the replicas run on one node.
	// +kubebuilder:validation:Minimum=1
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
	// ReplicaLease is how long a replica may miss heartbeats before the others
	// adopt its sessions (OPENBASE_REPLICA_LEASE, Go duration, 1s to 10m). Default 10s.
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ms|s|m))+$`
	// +optional
	ReplicaLease string `json:"replicaLease,omitempty"`
	// WarmPool keeps browsers started ahead of demand.
	// +optional
	WarmPool WarmPoolSpec `json:"warmPool,omitempty"`
	// Autoscaling scales the control plane with a HorizontalPodAutoscaler.
	// +optional
	Autoscaling AutoscalingSpec `json:"autoscaling,omitempty"`
}

// DatabaseSpec points at the Postgres URL (postgres://...) in a Secret.
type DatabaseSpec struct {
	SecretRef corev1.SecretKeySelector `json:"secretRef"`
}

// SecretsSpec selects the control plane's keys.
type SecretsSpec struct {
	// ExistingSecret holds secret-key and optionally admin-key and
	// bootstrap-api-key. Empty: the operator generates <name>-keys once.
	// +optional
	ExistingSecret string `json:"existingSecret,omitempty"`
	// GenerateAdminKey adds an admin-key to the generated Secret. Default true.
	// +optional
	GenerateAdminKey *bool `json:"generateAdminKey,omitempty"`
}

// BrowserSpec is the browser image every session Pod runs.
type BrowserSpec struct {
	// Image default ghcr.io/afterfault/openbase-browser:<operator version>.
	// +optional
	Image string `json:"image,omitempty"`
	// +optional
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`
	// Prepull pulls Image on every node ahead of the first session. Default true.
	// +optional
	Prepull *bool `json:"prepull,omitempty"`
}

// SessionsSpec is the browser runtime configuration of session Pods.
type SessionsSpec struct {
	// Namespace of session Pods. Default "<namespace>-sessions"; created
	// with Pod Security "restricted" when missing. An existing namespace is
	// used only when the operator created it for this resource or an admin
	// labelled it openbase.afterfault.dev/sessions-for=<name>.<namespace>,
	// and it enforces Pod Security "restricted". Immutable.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.sessions.namespace is immutable"
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('kube-') && self != 'default'",message="spec.sessions.namespace cannot be default or a kube-* namespace"
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// Memory limit and request per session. Default 2g.
	// +optional
	Memory string `json:"memory,omitempty"`
	// CPUs limit per session. Default 2.
	// +optional
	CPUs string `json:"cpus,omitempty"`
	// CPURequest per session. Default 500m.
	// +optional
	CPURequest string `json:"cpuRequest,omitempty"`
	// Shm is the /dev/shm size. Default 1g.
	// +optional
	Shm string `json:"shm,omitempty"`
	// RuntimeClassName, e.g. gvisor. Default: the cluster default runtime.
	// +optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	// SeccompProfile is localhost/<path> or runtime/default.
	// Default localhost/openbase/seccomp-chromium.json.
	// +optional
	SeccompProfile string `json:"seccompProfile,omitempty"`
	// InstallSeccompProfile installs the bundled Chromium profile on every
	// node with a DaemonSet. Default true.
	// +optional
	InstallSeccompProfile *bool `json:"installSeccompProfile,omitempty"`
	// NetworkPolicy isolates session Pods. Default true.
	// +optional
	NetworkPolicy *bool `json:"networkPolicy,omitempty"`
	// EgressAllow are CIDRs sessions may reach despite the private-range deny.
	// +optional
	EgressAllow []string `json:"egressAllow,omitempty"`
	// EgressDeny are extra CIDRs or addresses sessions may never reach, on
	// top of private ranges, the API server and node addresses.
	// +optional
	EgressDeny []string `json:"egressDeny,omitempty"`
	// KubeletRoot is where node setup writes the seccomp profile. Default /var/lib/kubelet.
	// +optional
	KubeletRoot string `json:"kubeletRoot,omitempty"`
	// MaxSessions caps live (pending or running) sessions across the
	// installation (OPENBASE_MAX_SESSIONS): a create over it answers 429 at
	// once instead of waiting for a Pod the cluster cannot schedule. Set it
	// to what the session nodes hold. 0 is no cap. Default 50.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxSessions *int32 `json:"maxSessions,omitempty"`
	// MaxStarting caps sessions starting at once (OPENBASE_MAX_STARTING).
	// 0 is no cap. Default 10.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxStarting *int32 `json:"maxStarting,omitempty"`
}

// ServiceSpec is the public API Service.
type ServiceSpec struct {
	// +kubebuilder:validation:Enum=ClusterIP;NodePort;LoadBalancer
	// +optional
	Type corev1.ServiceType `json:"type,omitempty"`
	// +optional
	NodePort int32 `json:"nodePort,omitempty"`
	// SessionAffinity None (default) or ClientIP. Developer tunnels and MCP
	// sessions live in one replica's memory; ClientIP keeps a client on one
	// replica. CDP and live-view connections work through any replica.
	// +kubebuilder:validation:Enum=None;ClientIP
	// +optional
	SessionAffinity corev1.ServiceAffinity `json:"sessionAffinity,omitempty"`
}

// StorageSpec is the blob volume (extensions, contexts, recordings).
type StorageSpec struct {
	// Size of a PersistentVolumeClaim. Empty: an emptyDir (blobs are lost on restart).
	// +optional
	Size *resource.Quantity `json:"size,omitempty"`
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`
	// AccessModes of the claim. Default [ReadWriteOnce]. ReadWriteMany lets
	// control-plane replicas run on different nodes. Fixed once the claim exists.
	// +optional
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
}

// WarmPoolSpec configures warm pools (OPENBASE_WARM_POOLS). Set Size or
// Pools, not both.
// +kubebuilder:validation:XValidation:rule="!(has(self.size) && self.size > 0 && has(self.pools) && size(self.pools) > 0)",message="set warmPool.size or warmPool.pools, not both"
type WarmPoolSpec struct {
	// Size is a shorthand for one pool named "default" with this many ready
	// browsers (OPENBASE_WARM_POOL_SIZE). 0 is off.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=500
	// +optional
	Size int32 `json:"size,omitempty"`
	// Pools in match order: a session takes a browser from the first pool
	// whose settings match its own, else starts cold.
	// +kubebuilder:validation:MaxItems=32
	// +listType=map
	// +listMapKey=name
	// +optional
	Pools []WarmPool `json:"pools,omitempty"`
	// Parallel bounds concurrent browser starts per pool
	// (OPENBASE_WARM_POOL_PARALLEL). Default 2.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=64
	// +optional
	Parallel int32 `json:"parallel,omitempty"`
}

// WarmPool is one pool of pre-started browsers. Unset fields take the
// control plane's defaults (docs/configuration.md, OPENBASE_WARM_POOLS).
type WarmPool struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9-]{1,32}$`
	Name string `json:"name"`
	// Size is the number of ready browsers kept when idle. Default 1.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=500
	// +optional
	Size *int32 `json:"size,omitempty"`
	// Min and Max bound the scaler. Default Min = Size; Max = Size, or
	// max(4*Size, 4) with a Ratio.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=500
	// +optional
	Min *int32 `json:"min,omitempty"`
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=500
	// +optional
	Max *int32 `json:"max,omitempty"`
	// Headless and Viewport must match a session's own for it to use the pool.
	// +optional
	Headless bool `json:"headless,omitempty"`
	// Viewport is WIDTHxHEIGHT. Default 1280x800.
	// +kubebuilder:validation:Pattern=`^[0-9]{3,4}x[0-9]{3,4}$`
	// +optional
	Viewport string `json:"viewport,omitempty"`
	// RuntimeClass of the pool's Pods. Default spec.sessions.runtimeClassName.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	// +optional
	RuntimeClass string `json:"runtimeClass,omitempty"`
	// MaxAge retires an unclaimed browser after this long (Go duration, at
	// least 1m). Default 30m.
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$`
	// +optional
	MaxAge string `json:"maxAge,omitempty"`
	// Ratio keeps at least Ratio x live sessions ready, and at least the
	// claims of the last minute (decimal, 0 to 10).
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?$`
	// +optional
	Ratio string `json:"ratio,omitempty"`
	// Region limits the pool to an installation in this region (OPENBASE_REGION).
	// +optional
	Region string `json:"region,omitempty"`
}

// AutoscalingSpec scales the control plane with an autoscaling/v2
// HorizontalPodAutoscaler on CPU. Browser capacity (nodes for session Pods)
// belongs to the cluster autoscaler.
// +kubebuilder:validation:XValidation:rule="!has(self.minReplicas) || !has(self.maxReplicas) || self.minReplicas <= self.maxReplicas",message="autoscaling.minReplicas must not exceed maxReplicas"
type AutoscalingSpec struct {
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// MinReplicas default 2.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`
	// MaxReplicas default 5.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxReplicas *int32 `json:"maxReplicas,omitempty"`
	// TargetCPUUtilizationPercentage default 70; needs spec.resources.requests.cpu.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	TargetCPUUtilizationPercentage *int32 `json:"targetCPUUtilizationPercentage,omitempty"`
}

// OpenBaseStatus is the observed state.
type OpenBaseStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Conditions: Ready, Reconciled, SessionsNamespace.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	SessionsNamespace string `json:"sessionsNamespace,omitempty"`
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
}
