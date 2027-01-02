// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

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
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/afterfault/openbase/internal/telemetry"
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
	// WarmPrefix starts every pooled Pod name; LabelWarm names its pool until
	// a session claims it, and LabelWarmID is its pool row.
	WarmPrefix  = "openbase-warm-"
	LabelWarm   = "openbase.io/warm"
	LabelWarmID = "openbase.io/warm-id"
	// browserUser is the unprivileged user of images/browser.
	browserUser = 10001
	// Keys of the per-session Secret (named like its Pod) that holds the
	// agent token and the session configuration, which can carry upstream
	// proxy credentials. Pod readers (the view role, inventory agents) never
	// see them; the Secret is owned by the Pod and goes with it.
	secretToken  = "agent-token"
	secretConfig = "session-config"
	// nodeLostAfter is how long a node may report NotReady or Unknown
	// before its sessions are treated as lost, and how long session Pods
	// tolerate the not-ready and unreachable taints.
	nodeLostAfter = 30 * time.Second
	// notReadyGrace ignores short node condition flaps.
	notReadyGrace = 10 * time.Second
	// clientQPS and clientBurst bound this client's API requests. client-go
	// allows 5 a second by default, and one starting session polls its Pod
	// 4 times a second, so two starts at once waited on each other.
	clientQPS   = 50
	clientBurst = 100
)

// Ranges session Pods may never reach, whatever the cluster: private,
// shared, loopback, link-local (cloud metadata), benchmarking, multicast and
// reserved space. OPENBASE_K8S_EGRESS_DENY, the API server endpoints and the
// node addresses are added to these.
var (
	denyIPv4 = []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4"}
	denyIPv6 = []string{"::/128", "::1/128", "64:ff9b:1::/48", "100::/64", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8"}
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
	c clientset.Interface
	// health serves Ping alone, so a readiness probe never queues behind
	// session work in c's rate limit.
	health     clientset.Interface
	cfg        config.Config
	k          config.Kubernetes
	seccomp    *corev1.SeccompProfile
	cpuRequest resource.Quantity
	selector   string
	poll       time.Duration
	// apiHost is the API server address this client dials (the kubernetes
	// Service IP in a cluster); sessions may never reach it.
	apiHost string
	now     func() time.Time

	mu sync.Mutex
	// deny holds the discovered cluster addresses (API server endpoints,
	// node InternalIP and ExternalIP) as host CIDRs.
	deny []string
	// notReady maps a failed node to the reason its sessions are lost.
	notReady map[string]string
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
	rc.UserAgent, rc.QPS, rc.Burst = "openbase", clientQPS, clientBurst
	c, err := clientset.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	health, err := clientset.NewForConfig(rc) // a rate limit of its own
	if err != nil {
		return nil, err
	}
	d, err := NewWithClient(cfg, c)
	if err != nil {
		return nil, err
	}
	d.health = health
	if u, err := url.Parse(rc.Host); err == nil && net.ParseIP(u.Hostname()) != nil {
		d.apiHost = u.Hostname()
	}
	return d, nil
}

// NewWithClient validates the settings against Kubernetes rules before any
// Pod is created. Tests pass a fake clientset.
func NewWithClient(cfg config.Config, c clientset.Interface) (*Driver, error) {
	k := cfg.Kubernetes
	d := &Driver{c: c, health: c, cfg: cfg, k: k, poll: 250 * time.Millisecond, now: time.Now}
	for _, cidr := range k.EgressDeny {
		if _, n, err := net.ParseCIDR(cidr); err != nil || strings.HasSuffix(n.String(), "/0") {
			return nil, fmt.Errorf("OPENBASE_K8S_EGRESS_DENY: %q must be a CIDR narrower than /0", cidr)
		}
	}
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
	if k.NetworkPolicy && k.ControlNamespace == k.Namespace && matchesSessions(k.ControlSelector, k.Installation) {
		return nil, errors.New("OPENBASE_K8S_CONTROL_SELECTOR also matches session Pods in their namespace, so the NetworkPolicy would let sessions reach each other: select the control plane by a label of its own")
	}
	if k.InternalPort != "" {
		if p, err := strconv.Atoi(k.InternalPort); err != nil || p < 1 || p > 65535 {
			return nil, errors.New("internal listener port must be numeric for the NetworkPolicy")
		}
	}
	d.selector = labels.SelectorFromSet(d.ownLabels()).String()
	return d, nil
}

// matchesSessions reports whether a control-plane selector can match a
// session or warm Pod of this installation: every label it names is one the
// driver sets on those Pods, with a value they can carry.
func matchesSessions(sel map[string]string, installation string) bool {
	for key, value := range sel {
		switch key {
		case LabelManaged:
			if value != "true" {
				return false
			}
		case LabelInstallation:
			if value != installation {
				return false
			}
		case LabelSession, LabelWarm, LabelWarmID:
		default:
			return false
		}
	}
	return true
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
	_, err := d.health.CoreV1().Pods(d.k.Namespace).List(ctx, metav1.ListOptions{LabelSelector: d.selector, Limit: 1})
	return err
}

// Prepare finds the cluster addresses sessions must not reach and installs
// the session NetworkPolicy when the driver manages it. Both fail closed:
// the control plane does not start without them.
func (d *Driver) Prepare(ctx context.Context) error {
	if err := d.discover(ctx); err != nil {
		return err
	}
	if !d.k.NetworkPolicy {
		return nil
	}
	return d.EnsureNetworkPolicy(ctx)
}

// Maintain runs on the lifecycle's periodic sweep. It refreshes the
// discovered cluster addresses and failed nodes, repairs the session
// NetworkPolicy (deleted or edited since the last sweep), and asks the
// lifecycle to inspect sessions whose node has failed, so they end
// session_lost now rather than after the taint eviction.
func (d *Driver) Maintain(ctx context.Context, notify func(runtime.Event)) error {
	errDiscover := d.discover(ctx)
	var errPolicy error
	if d.k.NetworkPolicy {
		if errPolicy = d.EnsureNetworkPolicy(ctx); errPolicy != nil {
			errPolicy = fmt.Errorf("session network policy: %w", errPolicy)
		}
	}
	d.mu.Lock()
	down := maps.Clone(d.notReady)
	d.mu.Unlock()
	var errList error
	if len(down) > 0 {
		r, err := d.pods().List(ctx, metav1.ListOptions{LabelSelector: d.selector})
		if err != nil {
			errList = err
		} else {
			for i := range r.Items {
				p := &r.Items[i]
				if _, failed := down[p.Spec.NodeName]; failed && d.owned(p) && p.Labels[LabelSession] != "" {
					notify(runtime.Event{SessionID: p.Labels[LabelSession]})
				}
			}
		}
	}
	return errors.Join(errDiscover, errPolicy, errList)
}

// discover refreshes the addresses of the API server and of every node, and
// which nodes have failed. On error the previous view is kept.
func (d *Driver) discover(ctx context.Context) error {
	var deny []string
	add := func(addr string) {
		if ip := net.ParseIP(addr); ip == nil {
			return
		} else if v4 := ip.To4(); v4 != nil {
			deny = append(deny, v4.String()+"/32")
		} else {
			deny = append(deny, ip.String()+"/128")
		}
	}
	if d.apiHost != "" {
		add(d.apiHost)
	}
	slice, err := d.c.DiscoveryV1().EndpointSlices(metav1.NamespaceDefault).Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("kubernetes API endpoints (EndpointSlice default/kubernetes): %w", err)
	}
	for _, ep := range slice.Endpoints {
		for _, a := range ep.Addresses {
			add(a)
		}
	}
	nodes, err := d.c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("node addresses: %w", err)
	}
	notReady := map[string]string{}
	now := d.now()
	for i := range nodes.Items {
		n := &nodes.Items[i]
		for _, a := range n.Status.Addresses {
			if a.Type == corev1.NodeInternalIP || a.Type == corev1.NodeExternalIP {
				add(a.Address)
			}
		}
		if why := nodeDown(n, now); why != "" {
			notReady[n.Name] = why
		}
	}
	d.mu.Lock()
	d.deny, d.notReady = compact(deny), notReady
	d.mu.Unlock()
	return nil
}

// nodeDown reports why sessions on a node are lost: its Ready condition has
// been False or Unknown for longer than notReadyGrace.
func nodeDown(n *corev1.Node, now time.Time) string {
	for _, c := range n.Status.Conditions {
		if c.Type != corev1.NodeReady || c.Status == corev1.ConditionTrue {
			continue
		}
		if now.Sub(c.LastTransitionTime.Time) < notReadyGrace {
			return ""
		}
		why := "node " + n.Name + " is not ready"
		if c.Reason != "" {
			why += ": " + c.Reason
		}
		return why
	}
	return ""
}

func compact(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return slices.Compact(s)
}

// SessionSecret holds the launch's agent token and configuration. It has the
// Pod's name; Start makes the Pod its owner.
func (d *Driver) SessionSecret(l runtime.Launch) (*corev1.Secret, error) {
	return d.secret(PodPrefix+l.SessionID, map[string]string{LabelSession: l.SessionID}, l.Token, l.Config)
}

func (d *Driver) secret(name string, extra map[string]string, token string, sc contract.SessionConfig) (*corev1.Secret, error) {
	b, err := jsonConfig(sc)
	if err != nil {
		return nil, err
	}
	l2 := d.ownLabels()
	maps.Copy(l2, extra)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: d.k.Namespace, Labels: l2},
		Immutable:  new(true),
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{secretToken: []byte(token), secretConfig: []byte(b)},
	}, nil
}

func secretEnv(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key,
	}}}
}

// PodSpec is the hardened Pod for one launch. Exported for tests and docs.
func (d *Driver) PodSpec(l runtime.Launch) (*corev1.Pod, error) {
	return d.podSpec(PodPrefix+l.SessionID, l.SessionID, map[string]string{LabelSession: l.SessionID}, l.ControlURL, l.RuntimeClass)
}

// WarmPodSpec is the Pod of one pooled sandbox: the same hardened Pod as a
// session's, labelled with its pool instead of a session.
func (d *Driver) WarmPodSpec(l runtime.WarmLaunch) (*corev1.Pod, error) {
	return d.podSpec(WarmPrefix+l.ID, runtime.WarmIdentity(l.ID), map[string]string{LabelWarm: l.Pool, LabelWarmID: l.ID}, l.ControlURL, l.RuntimeClass)
}

func (d *Driver) podSpec(name, identity string, extra map[string]string, control, runtimeClass string) (*corev1.Pod, error) {
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return nil, fmt.Errorf("session ID cannot name a Pod: %s", strings.Join(errs, "; "))
	}
	podLabels := d.ownLabels()
	maps.Copy(podLabels, extra)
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
					{Name: contract.EnvSessionID, Value: identity}, secretEnv(contract.EnvAgentToken, name, secretToken),
					{Name: contract.EnvControlURL, Value: control}, secretEnv(contract.EnvSessionConfig, name, secretConfig),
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
			// A session never survives its node: leave a failed node after
			// nodeLostAfter instead of the default five minutes.
			Tolerations: []corev1.Toleration{
				{Key: corev1.TaintNodeNotReady, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: new(int64(nodeLostAfter / time.Second))},
				{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: new(int64(nodeLostAfter / time.Second))},
			},
		},
	}
	if runtimeClass == "" {
		runtimeClass = d.k.RuntimeClass
	}
	if runtimeClass != "" {
		p.Spec.RuntimeClassName = new(runtimeClass)
	}
	return p, nil
}

// Start creates the Pod and waits until the browser container runs or exits.
// A partial start returns the immutable ID so the lifecycle owner can persist
// the failure before cleanup, as with Docker.
func (d *Driver) Start(ctx context.Context, l runtime.Launch) (_ runtime.Instance, err error) {
	ctx, done := telemetry.StartRuntime(ctx, "kubernetes")
	defer func() { done(err) }()
	p, err := d.PodSpec(l)
	if err != nil {
		return runtime.Instance{}, err
	}
	sec, err := d.SessionSecret(l)
	if err != nil {
		return runtime.Instance{}, err
	}
	return d.start(ctx, p, sec)
}

// StartWarm starts one pooled sandbox and waits until its agent has an address.
func (d *Driver) StartWarm(ctx context.Context, l runtime.WarmLaunch) (runtime.Instance, error) {
	p, err := d.WarmPodSpec(l)
	if err != nil {
		return runtime.Instance{}, err
	}
	sec, err := d.secret(p.Name, map[string]string{LabelWarm: l.Pool, LabelWarmID: l.ID}, l.Token, l.Config)
	if err != nil {
		return runtime.Instance{}, err
	}
	return d.start(ctx, p, sec)
}

// Claim relabels a pooled Pod as the session's. The patch tests the UID and
// the pool label, so a Pod is claimed at most once and never after being
// recreated under the same name.
func (d *Driver) Claim(ctx context.Context, id, sessionID string) (runtime.Instance, error) {
	name, uid, ok := parseID(id)
	if !ok {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if errs := validation.IsValidLabelValue(sessionID); len(errs) > 0 {
		return runtime.Instance{}, errors.New("session ID cannot label a Pod")
	}
	if err := d.isolated(ctx); err != nil {
		return runtime.Instance{}, err
	}
	esc := func(s string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(s) }
	patch, _ := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": string(uid)},
		{"op": "remove", "path": "/metadata/labels/" + esc(LabelWarm)},
		{"op": "remove", "path": "/metadata/labels/" + esc(LabelWarmID)},
		{"op": "add", "path": "/metadata/labels/" + esc(LabelSession), "value": sessionID},
	})
	p, err := d.pods().Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if err != nil {
		return runtime.Instance{}, err
	}
	if !d.owned(p) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	return instance(p), nil
}

func (d *Driver) start(ctx context.Context, p *corev1.Pod, sec *corev1.Secret) (runtime.Instance, error) {
	var err error
	if err := d.isolated(ctx); err != nil {
		return runtime.Instance{}, err
	}
	secrets := d.c.CoreV1().Secrets(d.k.Namespace)
	_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) { // left by an earlier attempt whose Pod never started
		if err = secrets.Delete(ctx, sec.Name, metav1.DeleteOptions{}); err == nil || apierrors.IsNotFound(err) {
			_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
		}
	}
	if err != nil {
		return runtime.Instance{}, fmt.Errorf("session secret: %w", err)
	}
	created, err := d.pods().Create(ctx, p, metav1.CreateOptions{})
	if err != nil {
		if delErr := secrets.Delete(context.WithoutCancel(ctx), sec.Name, metav1.DeleteOptions{}); delErr != nil && !apierrors.IsNotFound(delErr) {
			err = errors.Join(err, fmt.Errorf("remove session secret: %w", delErr))
		}
		return runtime.Instance{}, err
	}
	inst := instance(created)
	inst.Running, inst.AgentURL = true, ""
	// The Secret is garbage-collected with its Pod.
	owner, _ := json.Marshal(map[string]any{"metadata": map[string]any{"ownerReferences": []metav1.OwnerReference{{
		APIVersion: "v1", Kind: "Pod", Name: created.Name, UID: created.UID,
	}}}})
	if _, err := secrets.Patch(ctx, sec.Name, types.MergePatchType, owner, metav1.PatchOptions{}); err != nil {
		return inst, fmt.Errorf("session secret owner: %w", err)
	}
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
	if p.UID != uid || !d.owned(p) {
		return runtime.Instance{}, contract.ErrNotFound
	}
	i := instance(p)
	if p.DeletionTimestamp != nil && i.Lost == "" {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if i.Running && p.Spec.NodeName != "" {
		d.mu.Lock()
		why := d.notReady[p.Spec.NodeName]
		d.mu.Unlock()
		if why != "" {
			i.Running, i.ExitCode, i.Lost = false, -1, why
		}
	}
	return i, nil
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
		return d.removeSecret(ctx, name)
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
	if err != nil {
		return err
	}
	return d.removeSecret(ctx, name)
}

// removeSecret deletes a session Secret now rather than waiting for garbage
// collection, and also when its owner reference was never set.
func (d *Driver) removeSecret(ctx context.Context, name string) error {
	secrets := d.c.CoreV1().Secrets(d.k.Namespace)
	s, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.Labels[LabelManaged] != "true" || s.Labels[LabelInstallation] != d.k.Installation {
		return nil
	}
	err = secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &s.UID}})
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
	v4, v6 := d.DenyList()
	internal, _ := strconv.Atoi(d.k.InternalPort)
	if internal == 0 {
		internal = 8081
	}
	egress := []networkingv1.NetworkPolicyEgressRule{
		{To: []networkingv1.NetworkPolicyPeer{control}, Ports: []networkingv1.NetworkPolicyPort{port(tcp, internal)}},
		{To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}}},
			Ports: []networkingv1.NetworkPolicyPort{port(udp, 53), port(tcp, 53)}},
		{To: []networkingv1.NetworkPolicyPeer{
			{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: v4}},
			{IPBlock: &networkingv1.IPBlock{CIDR: "::/0", Except: v6}},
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

// DenyList is the IPv4 and IPv6 address space sessions may never reach:
// the fixed private ranges, OPENBASE_K8S_EGRESS_DENY and the discovered
// API server and node addresses.
func (d *Driver) DenyList() (v4, v6 []string) {
	d.mu.Lock()
	extra := append(slices.Clone(d.k.EgressDeny), d.deny...)
	d.mu.Unlock()
	v4, v6 = slices.Clone(denyIPv4), slices.Clone(denyIPv6)
	for _, c := range extra {
		if strings.Contains(c, ":") {
			v6 = append(v6, c)
		} else {
			v4 = append(v4, c)
		}
	}
	return compact(v4), compact(v6)
}

// isolated runs before every session, in a new Pod or a pooled one: the
// policy may have been deleted since the last sweep.
func (d *Driver) isolated(ctx context.Context) error {
	if !d.k.NetworkPolicy {
		return nil
	}
	if err := d.policyPresent(ctx); err != nil {
		return fmt.Errorf("session network policy: %w", err)
	}
	return nil
}

// policyPresent recreates the session NetworkPolicy if it is missing. Drift
// in an existing policy is repaired by the next Maintain.
func (d *Driver) policyPresent(ctx context.Context) error {
	api := d.c.NetworkingV1().NetworkPolicies(d.k.Namespace)
	_, err := api.Get(ctx, d.PolicyName(), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	_, err = api.Create(ctx, d.NetworkPolicy(), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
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
	return name, types.UID(uid), ok && (strings.HasPrefix(name, PodPrefix) || strings.HasPrefix(name, WarmPrefix)) && uid != ""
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
	if i.SessionID == "" {
		i.Pool, i.WarmID = p.Labels[LabelWarm], p.Labels[LabelWarmID]
	}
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
	if why := disrupted(p); why != "" {
		i.Running, i.Lost = false, why
		if i.ExitCode == 0 {
			i.ExitCode = -1
		}
	} else if t := terminatedUnknown(p); t != "" {
		// The node restarted (or lost the container): nothing in the
		// browser failed, the sandbox is simply gone.
		i.Running, i.Lost = false, t
	}
	return i
}

// terminatedUnknown reports a browser container whose end the kubelet could
// not observe: after a node restart it is "Unknown" with exit code 255, and
// "ContainerStatusUnknown" when the container vanished.
func terminatedUnknown(p *corev1.Pod) string {
	s := browserStatus(p)
	if s == nil || s.State.Terminated == nil {
		return ""
	}
	switch s.State.Terminated.Reason {
	case "Unknown", "ContainerStatusUnknown":
		return "session pod's container was lost (" + s.State.Terminated.Reason + "), e.g. its node restarted"
	}
	return ""
}

// disrupted reports why Kubernetes took the Pod away: a kubelet eviction
// under node pressure (phase Failed, reason Evicted), or a DisruptionTarget
// condition (Eviction API, preemption, taint eviction).
func disrupted(p *corev1.Pod) string {
	if p.Status.Phase == corev1.PodFailed && p.Status.Reason == "Evicted" {
		return strings.TrimSpace("session pod was evicted: " + p.Status.Message)
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue {
			why := "session pod was evicted (" + c.Reason + ")"
			if c.Message != "" {
				why += ": " + c.Message
			}
			return why
		}
	}
	return ""
}
