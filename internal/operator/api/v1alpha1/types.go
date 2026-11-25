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
	// WarmPool is reserved for pre-started browsers. Not implemented yet.
	// +optional
	WarmPool WarmPoolSpec `json:"warmPool,omitempty"`
	// Autoscaling is reserved for demand-driven session capacity. Not implemented yet.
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
}

// ServiceSpec is the public API Service.
type ServiceSpec struct {
	// +kubebuilder:validation:Enum=ClusterIP;NodePort;LoadBalancer
	// +optional
	Type corev1.ServiceType `json:"type,omitempty"`
	// +optional
	NodePort int32 `json:"nodePort,omitempty"`
}

// StorageSpec is the blob volume (extensions, contexts, recordings).
type StorageSpec struct {
	// Size of a PersistentVolumeClaim. Empty: an emptyDir (blobs are lost on restart).
	// +optional
	Size *resource.Quantity `json:"size,omitempty"`
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`
}

// WarmPoolSpec reserves the warm-pool API (Phase 2b). The operator reports
// condition WarmPool=False reason NotImplemented when Size is set.
type WarmPoolSpec struct {
	// Size is the number of started, unclaimed browsers to keep per installation.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Size int32 `json:"size,omitempty"`
	// MaxAge recycles an idle warm browser after this long (Go duration).
	// +optional
	MaxAge string `json:"maxAge,omitempty"`
}

// AutoscalingSpec reserves the autoscaling API (Phase 2b). The operator
// reports condition Autoscaling=False reason NotImplemented when Enabled.
type AutoscalingSpec struct {
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// MinSessions and MaxSessions bound running plus warm sessions.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinSessions int32 `json:"minSessions,omitempty"`
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxSessions int32 `json:"maxSessions,omitempty"`
	// TargetUtilization is the busy share of sessions to aim for, in percent.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	TargetUtilization int32 `json:"targetUtilization,omitempty"`
}

// OpenBaseStatus is the observed state.
type OpenBaseStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Conditions: Ready, Reconciled, SessionsNamespace, WarmPool, Autoscaling.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	SessionsNamespace string `json:"sessionsNamespace,omitempty"`
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
}
