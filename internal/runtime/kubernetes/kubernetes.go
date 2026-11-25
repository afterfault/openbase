// Package kubernetes runs each session as one hardened Pod through the
// Kubernetes API. It implements internal/runtime with the semantics the
// session lifecycle relies on from the Docker driver: Start returns once the
// browser container runs (or has already exited), Inspect reports the
// definitive exit state, and IDs are immutable (Pod name plus UID).
package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"
	clientset "k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// Labels on every session Pod. The installation label scopes List, Watch and
// the NetworkPolicy to this control plane, like the Docker network label.
const (
	LabelManaged      = "openbase.io/managed"
	LabelSession      = "openbase.io/session-id"
	LabelInstallation = "openbase.io/installation"
	// ContainerName is the browser container inside each session Pod.
	ContainerName = "browser"
	// PodPrefix starts every session Pod name.
	PodPrefix = "openbase-session-"
	// browserUser is the unprivileged user of images/browser.
	browserUser = 10001
)

// errStart wraps start failures that will not resolve by waiting.
var errStart = errors.New("session pod cannot start")

// Waiting reasons that mean the container will not start without operator action.
var fatalWaiting = map[string]bool{
	"ImagePullBackOff": true, "ErrImageNeverPull": true, "InvalidImageName": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true,
}

// Driver manages session Pods in one namespace.
type Driver struct {
	c          clientset.Interface
	cfg        config.Config
	k          config.Kubernetes
	seccomp    *corev1.SeccompProfile
	cpuRequest resource.Quantity
	selector   string
	poll       time.Duration
}

// New builds a client from the in-cluster service account, or from the
// configured kubeconfig when running outside the cluster.
func New(cfg config.Config) (*Driver, error) {
	var rc *rest.Config
	var err error
	if cfg.Kubernetes.Kubeconfig != "" {
		rc, err = clientcmd.BuildConfigFromFlags("", cfg.Kubernetes.Kubeconfig)
	} else {
		rc, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, fmt.Errorf("kubernetes client configuration: %w", err)
	}
	rc.UserAgent = "openbase"
	c, err := clientset.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	return NewWithClient(cfg, c)
}

// NewWithClient validates the settings against Kubernetes rules before any
// Pod is created. Tests pass a fake clientset.
func NewWithClient(cfg config.Config, c clientset.Interface) (*Driver, error) {
	k := cfg.Kubernetes
	d := &Driver{c: c, cfg: cfg, k: k, poll: 250 * time.Millisecond}
	if errs := validation.IsDNS1123Label(k.Namespace); len(errs) > 0 {
		return nil, fmt.Errorf("OPENBASE_K8S_NAMESPACE: %s", strings.Join(errs, "; "))
	}
	if errs := validation.IsValidLabelValue(k.Installation); len(errs) > 0 || k.Installation == "" {
		return nil, errors.New("OPENBASE_K8S_INSTALLATION must be a non-empty label value")
	}
	if k.RuntimeClass != "" {
		if errs := validation.IsDNS1123Subdomain(k.RuntimeClass); len(errs) > 0 {
			return nil, fmt.Errorf("OPENBASE_K8S_RUNTIME_CLASS: %s", strings.Join(errs, "; "))
		}
	}
	switch {
	case k.Seccomp == "runtime/default":
		d.seccomp = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	case strings.HasPrefix(k.Seccomp, "localhost/") && len(k.Seccomp) > len("localhost/") && !strings.Contains(k.Seccomp, ".."):
		path := strings.TrimPrefix(k.Seccomp, "localhost/")
		d.seccomp = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeLocalhost, LocalhostProfile: &path}
	default:
		return nil, errors.New("OPENBASE_K8S_SECCOMP must be localhost/<profile path> or runtime/default")
	}
	q, err := resource.ParseQuantity(k.CPURequest)
	if err != nil || q.Sign() <= 0 {
		return nil, errors.New("OPENBASE_K8S_CPU_REQUEST must be a positive CPU quantity such as 500m")
	}
	if limit := resource.NewMilliQuantity(cfg.NanoCPUs/1e6, resource.DecimalSI); q.Cmp(*limit) > 0 {
		q = *limit
	}
	d.cpuRequest = q
	switch corev1.PullPolicy(k.ImagePullPolicy) {
	case corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever:
	default:
		return nil, errors.New("OPENBASE_K8S_IMAGE_PULL_POLICY must be Always, IfNotPresent or Never")
	}
	for key, value := range k.ControlSelector {
		if len(validation.IsQualifiedName(key)) > 0 || len(validation.IsValidLabelValue(value)) > 0 {
			return nil, fmt.Errorf("OPENBASE_K8S_CONTROL_SELECTOR: invalid label %q", key)
		}
	}
	if k.InternalPort != "" {
		if p, err := strconv.Atoi(k.InternalPort); err != nil || p < 1 || p > 65535 {
			return nil, errors.New("internal listener port must be numeric for the NetworkPolicy")
		}
	}
	d.selector = labels.SelectorFromSet(d.ownLabels()).String()
	return d, nil
}

func (d *Driver) ownLabels() labels.Set {
	return labels.Set{LabelManaged: "true", LabelInstallation: d.k.Installation}
}

func (d *Driver) pods() corev1client.PodInterface { return d.c.CoreV1().Pods(d.k.Namespace) }

func jsonConfig(c contract.SessionConfig) (string, error) {
	b, err := json.Marshal(c)
	return string(b), err
}

// Ping checks that the API answers and this identity may list its own Pods.
func (d *Driver) Ping(ctx context.Context) error {
	_, err := d.pods().List(ctx, metav1.ListOptions{LabelSelector: d.selector, Limit: 1})
	return err
}

// Prepare installs the session NetworkPolicy when the driver manages it.
func (d *Driver) Prepare(ctx context.Context) error {
	if !d.k.NetworkPolicy {
		return nil
	}
	return d.EnsureNetworkPolicy(ctx)
}

// PodSpec is the hardened Pod for one launch. Exported for tests and docs.
func (d *Driver) PodSpec(l runtime.Launch) (*corev1.Pod, error) {
	b, err := jsonConfig(l.Config)
	if err != nil {
		return nil, err
	}
	name := PodPrefix + l.SessionID
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return nil, fmt.Errorf("session ID cannot name a Pod: %s", strings.Join(errs, "; "))
	}
	podLabels := d.ownLabels()
	podLabels[LabelSession] = l.SessionID
	memory := resource.NewQuantity(d.cfg.Memory, resource.BinarySI)
	cpu := resource.NewMilliQuantity(d.cfg.NanoCPUs/1e6, resource.DecimalSI)
	shm := resource.NewQuantity(d.cfg.Shm, resource.BinarySI)
	memoryDir := func(name string, limit *resource.Quantity) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: limit}}}
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: d.k.Namespace, Labels: podLabels},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  new(false),
			EnableServiceLinks:            new(false),
			TerminationGracePeriodSeconds: new(int64(2)),
			ServiceAccountName:            d.k.ServiceAccount,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: new(true), RunAsUser: new(int64(browserUser)), RunAsGroup: new(int64(browserUser)),
				SeccompProfile: d.seccomp,
			},
			Containers: []corev1.Container{{
				Name: ContainerName, Image: d.cfg.BrowserImage, ImagePullPolicy: corev1.PullPolicy(d.k.ImagePullPolicy),
				Env: []corev1.EnvVar{
					{Name: contract.EnvSessionID, Value: l.SessionID}, {Name: contract.EnvAgentToken, Value: l.Token},
					{Name: contract.EnvControlURL, Value: l.ControlURL}, {Name: contract.EnvSessionConfig, Value: b},
				},
				Ports: []corev1.ContainerPort{{Name: "agent", ContainerPort: contract.AgentPort, Protocol: corev1.ProtocolTCP}},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(false), Privileged: new(false), ReadOnlyRootFilesystem: new(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				Resources: corev1.ResourceRequirements{
					Limits:   corev1.ResourceList{corev1.ResourceMemory: *memory, corev1.ResourceCPU: *cpu},
					Requests: corev1.ResourceList{corev1.ResourceMemory: *memory, corev1.ResourceCPU: d.cpuRequest},
				},
				VolumeMounts:             []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}, {Name: "home", MountPath: "/home/openbase"}, {Name: "shm", MountPath: "/dev/shm"}},
				TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			}},
			Volumes: []corev1.Volume{memoryDir("tmp", nil), memoryDir("home", nil), memoryDir("shm", shm)},
		},
	}
	if d.k.RuntimeClass != "" {
		p.Spec.RuntimeClassName = new(d.k.RuntimeClass)
	}
	return p, nil
}

// Start creates the Pod and waits until the browser container runs or exits.
// A partial start returns the immutable ID so the lifecycle owner can persist
// the failure before cleanup, as with Docker.
func (d *Driver) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	p, err := d.PodSpec(l)
	if err != nil {
		return runtime.Instance{}, err
	}
	created, err := d.pods().Create(ctx, p, metav1.CreateOptions{})
	if err != nil {
		return runtime.Instance{}, err
	}
	inst := runtime.Instance{ID: podID(created), SessionID: l.SessionID}
	waiting := "not scheduled"
	for {
		cur, err := d.pods().Get(ctx, created.Name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err) || err == nil && (cur.UID != created.UID || cur.DeletionTimestamp != nil):
			return inst, fmt.Errorf("%w: pod was deleted while starting", errStart)
		case err == nil:
			state := instance(cur)
			if !state.Running || running(cur) && state.AgentURL != "" {
				return state, nil
			}
			if reason, message := waitingReason(cur); reason != "" {
				if fatalWaiting[reason] {
					return inst, fmt.Errorf("%w: %s: %s", errStart, reason, message)
				}
				waiting = reason
			}
		case ctx.Err() == nil:
			waiting = "API error: " + err.Error()
		}
		select {
		case <-ctx.Done():
			return inst, fmt.Errorf("session pod still %s: %w", waiting, ctx.Err())
		case <-time.After(d.poll):
		}
	}
}

// Inspect reports the agent address and definitive exit state. A Pod that is
// being deleted, or that another installation owns, is not found.
func (d *Driver) Inspect(ctx context.Context, id string) (runtime.Instance, error) {
	name, uid, ok := parseID(id)
	if !ok {
		return runtime.Instance{}, contract.ErrNotFound
	}
	p, err := d.pods().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if err != nil {
		return runtime.Instance{}, err
	}
	if p.UID != uid || !d.owned(p) || p.DeletionTimestamp != nil {
		return runtime.Instance{}, contract.ErrNotFound
	}
	return instance(p), nil
}

// List includes exited Pods so a missed watch event is recoverable.
func (d *Driver) List(ctx context.Context) ([]runtime.Instance, error) {
	r, err := d.pods().List(ctx, metav1.ListOptions{LabelSelector: d.selector})
	if err != nil {
		return nil, err
	}
	list := make([]runtime.Instance, 0, len(r.Items))
	for i := range r.Items {
		p := &r.Items[i]
		if d.owned(p) && p.DeletionTimestamp == nil {
			list = append(list, instance(p))
		}
	}
	return list, nil
}

// Remove deletes an owned Pod. The UID precondition guarantees a Pod that was
// recreated under the same name is never touched.
func (d *Driver) Remove(ctx context.Context, id string) error {
	name, uid, ok := parseID(id)
	if !ok {
		return nil
	}
	p, err := d.pods().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.UID != uid || !d.owned(p) {
		return nil
	}
	err = d.pods().Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: new(int64(2)), Preconditions: &metav1.Preconditions{UID: &uid}})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// Watch delivers Pod changes. Reconnects and the periodic inventory sweep are
// owned by the lifecycle service, as with Docker events.
func (d *Driver) Watch(ctx context.Context, notify func(runtime.Event)) error {
	w, err := d.pods().Watch(ctx, metav1.ListOptions{LabelSelector: d.selector})
	if err != nil {
		return err
	}
	defer w.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e, ok := <-w.ResultChan():
			if !ok {
				return errors.New("kubernetes watch closed")
			}
			if e.Type == watch.Error {
				return apierrors.FromObject(e.Object)
			}
			p, ok := e.Object.(*corev1.Pod)
			if !ok || !d.owned(p) {
				continue
			}
			if id := p.Labels[LabelSession]; id != "" {
				notify(runtime.Event{SessionID: id, OOM: instance(p).OOMKilled})
			}
		}
	}
}

// PolicyName is the session NetworkPolicy of this installation.
func (d *Driver) PolicyName() string { return "openbase-sessions-" + d.k.Installation }

// NetworkPolicy isolates sessions from each other and from the cluster:
// ingress only from the control plane to the agent port; egress only to the
// control plane's internal port, cluster DNS, the public internet and the
// operator's OPENBASE_EGRESS_ALLOW ranges.
func (d *Driver) NetworkPolicy() *networkingv1.NetworkPolicy {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p corev1.Protocol, n int) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(int32(n)) // #nosec G115 -- ports are validated to 1..65535.
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: &v}
	}
	control := networkingv1.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": d.k.ControlNamespace}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: d.k.ControlSelector},
	}
	internal, _ := strconv.Atoi(d.k.InternalPort)
	if internal == 0 {
		internal = 8081
	}
	egress := []networkingv1.NetworkPolicyEgressRule{
		{To: []networkingv1.NetworkPolicyPeer{control}, Ports: []networkingv1.NetworkPolicyPort{port(tcp, internal)}},
		{To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}}},
			Ports: []networkingv1.NetworkPolicyPort{port(udp, 53), port(tcp, 53)}},
		{To: []networkingv1.NetworkPolicyPeer{
			{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: []string{"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4"}}},
			{IPBlock: &networkingv1.IPBlock{CIDR: "::/0", Except: []string{"::1/128", "fc00::/7", "fe80::/10", "ff00::/8"}}},
		}},
	}
	if len(d.cfg.EgressAllow) > 0 {
		var allowed []networkingv1.NetworkPolicyPeer
		for _, cidr := range d.cfg.EgressAllow {
			allowed = append(allowed, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: cidr}})
		}
		egress = append(egress, networkingv1.NetworkPolicyEgressRule{To: allowed})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: d.PolicyName(), Namespace: d.k.Namespace, Labels: d.ownLabels()},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: d.ownLabels()},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{control}, Ports: []networkingv1.NetworkPolicyPort{port(tcp, contract.AgentPort)}}},
			Egress:      egress,
		},
	}
}

// EnsureNetworkPolicy creates the session NetworkPolicy or repairs drift.
func (d *Driver) EnsureNetworkPolicy(ctx context.Context) error {
	want := d.NetworkPolicy()
	api := d.c.NetworkingV1().NetworkPolicies(d.k.Namespace)
	cur, err := api.Get(ctx, want.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(cur.Spec, want.Spec) && equality.Semantic.DeepEqual(cur.Labels, want.Labels) {
		return nil
	}
	cur.Spec, cur.Labels = want.Spec, want.Labels
	_, err = api.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

func (d *Driver) owned(p *corev1.Pod) bool {
	return p.Namespace == d.k.Namespace && p.Labels[LabelManaged] == "true" && p.Labels[LabelInstallation] == d.k.Installation
}

func podID(p *corev1.Pod) string { return p.Name + "/" + string(p.UID) }

func parseID(id string) (string, types.UID, bool) {
	name, uid, ok := strings.Cut(id, "/")
	return name, types.UID(uid), ok && strings.HasPrefix(name, PodPrefix) && uid != ""
}

func browserStatus(p *corev1.Pod) *corev1.ContainerStatus {
	for i := range p.Status.ContainerStatuses {
		if p.Status.ContainerStatuses[i].Name == ContainerName {
			return &p.Status.ContainerStatuses[i]
		}
	}
	return nil
}

func running(p *corev1.Pod) bool {
	s := browserStatus(p)
	return s != nil && s.State.Running != nil
}

func waitingReason(p *corev1.Pod) (string, string) {
	if s := browserStatus(p); s != nil && s.State.Waiting != nil {
		return s.State.Waiting.Reason, s.State.Waiting.Message
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return c.Reason, c.Message
		}
	}
	return "", ""
}

// instance maps a Pod to the runtime's view. A Pod that is still pending is
// reported as running: it has not exited, and the lifecycle's start deadline
// bounds how long it may take to become healthy.
func instance(p *corev1.Pod) runtime.Instance {
	i := runtime.Instance{ID: podID(p), SessionID: p.Labels[LabelSession], Running: true}
	if p.Status.PodIP != "" {
		i.AgentURL = "http://" + net.JoinHostPort(p.Status.PodIP, strconv.Itoa(contract.AgentPort))
	}
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		i.Running, i.ExitCode = false, -1
	}
	if s := browserStatus(p); s != nil {
		if t := s.State.Terminated; t != nil {
			i.Running, i.ExitCode, i.OOMKilled = false, int(t.ExitCode), t.Reason == "OOMKilled"
		}
	}
	return i
}
