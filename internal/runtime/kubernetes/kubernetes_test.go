// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	pkgruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

const ns = "sessions"

func testConfig() config.Config {
	return config.Config{
		BrowserImage: "openbase/browser:test", Memory: 384 << 20, NanoCPUs: 2e9, Shm: 128 << 20,
		EgressAllow: []string{"10.20.0.0/16"},
		Kubernetes: config.Kubernetes{
			Namespace: ns, Installation: "inst-a", RuntimeClass: "gvisor", Seccomp: "localhost/openbase/seccomp-chromium.json",
			ControlNamespace: "openbase", ControlSelector: map[string]string{"app.kubernetes.io/name": "openbase"},
			CPURequest: "250m", ImagePullPolicy: "IfNotPresent", NetworkPolicy: true, InternalPort: "8081",
		},
	}
}

// cluster is what discovery finds: the API server endpoint (public, as on a
// managed cluster with a public endpoint) and one node with both addresses.
func cluster() []pkgruntime.Object {
	return []pkgruntime.Object{
		&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"}, AddressType: discoveryv1.AddressTypeIPv4,
			Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"203.0.113.10"}}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}, Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "172.18.0.3"}, {Type: corev1.NodeExternalIP, Address: "198.51.100.20"},
				{Type: corev1.NodeInternalIP, Address: "2600:1f14::3"}, {Type: corev1.NodeHostName, Address: "node-a"}},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		}},
	}
}

// newDriver returns a driver on a fake API server that assigns UIDs like a real one.
func newDriver(t *testing.T, cfg config.Config) (*Driver, *fake.Clientset) {
	t.Helper()
	c := fake.NewClientset(cluster()...)
	c.PrependReactor("create", "*", func(a k8stesting.Action) (bool, pkgruntime.Object, error) {
		if o, ok := a.(k8stesting.CreateAction).GetObject().(metav1.Object); ok && o.GetUID() == "" {
			o.SetUID(uuid.NewUUID())
		}
		return false, nil, nil
	})
	d, err := NewWithClient(cfg, c)
	if err != nil {
		t.Fatal(err)
	}
	d.poll = 5 * time.Millisecond
	return d, c
}

func launch(id string) runtime.Launch {
	return runtime.Launch{SessionID: id, Token: "agent-token-" + id, ControlURL: "http://openbase-internal.openbase.svc:8081",
		Config: contract.SessionConfig{Viewport: contract.Viewport{Width: 1280, Height: 720}}}
}

// kubelet applies a status change to a Pod once it exists, as the node would.
func kubelet(t *testing.T, c *fake.Clientset, name string, mutate func(*corev1.Pod)) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, err := c.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{})
		if err == nil {
			mutate(p)
			if _, err = c.CoreV1().Pods(ns).UpdateStatus(context.Background(), p, metav1.UpdateOptions{}); err != nil {
				t.Error(err)
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Error("pod was never created")
}

func runningStatus(p *corev1.Pod) {
	p.Status.Phase, p.Status.PodIP = corev1.PodRunning, "10.244.1.7"
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
}

func terminated(code int32, reason string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Status.Phase, p.Status.PodIP = corev1.PodFailed, "10.244.1.7"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason}}}}
	}
}

func TestNewRejectsInvalidSettings(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"namespace":     func(c *config.Config) { c.Kubernetes.Namespace = "Bad_NS" },
		"installation":  func(c *config.Config) { c.Kubernetes.Installation = "" },
		"runtime class": func(c *config.Config) { c.Kubernetes.RuntimeClass = "no spaces allowed" },
		"seccomp":       func(c *config.Config) { c.Kubernetes.Seccomp = "unconfined" },
		"seccomp path":  func(c *config.Config) { c.Kubernetes.Seccomp = "localhost/../../etc/passwd" },
		"cpu request":   func(c *config.Config) { c.Kubernetes.CPURequest = "lots" },
		"pull policy":   func(c *config.Config) { c.Kubernetes.ImagePullPolicy = "Sometimes" },
		"selector":      func(c *config.Config) { c.Kubernetes.ControlSelector = map[string]string{"bad key!": "x"} },
		"internal port": func(c *config.Config) { c.Kubernetes.InternalPort = "http" },
		"egress deny":   func(c *config.Config) { c.Kubernetes.EgressDeny = []string{"0.0.0.0/0"} },
	} {
		cfg := testConfig()
		mutate(&cfg)
		if _, err := NewWithClient(cfg, fake.NewClientset()); err == nil {
			t.Errorf("%s: invalid setting accepted", name)
		}
	}
}

func TestStartCreatesHardenedPod(t *testing.T) {
	d, c := newDriver(t, testConfig())
	go kubelet(t, c, PodPrefix+"s1", runningStatus)
	i, err := d.Start(t.Context(), launch("s1"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.CoreV1().Pods(ns).Get(t.Context(), PodPrefix+"s1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if i.ID != PodPrefix+"s1/"+string(p.UID) || !i.Running || i.SessionID != "s1" || i.AgentURL != "http://10.244.1.7:9223" {
		t.Fatalf("unexpected instance %+v", i)
	}
	s, ctr := p.Spec, p.Spec.Containers[0]
	switch {
	case s.RestartPolicy != corev1.RestartPolicyNever, *s.AutomountServiceAccountToken, *s.EnableServiceLinks, s.HostNetwork, s.HostPID, s.HostIPC:
		t.Fatal("pod-level isolation differs")
	case s.RuntimeClassName == nil || *s.RuntimeClassName != "gvisor":
		t.Fatal("runtime class not applied")
	case !*s.SecurityContext.RunAsNonRoot || *s.SecurityContext.RunAsUser != browserUser,
		s.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeLocalhost || *s.SecurityContext.SeccompProfile.LocalhostProfile != "openbase/seccomp-chromium.json":
		t.Fatal("pod security context differs")
	case *ctr.SecurityContext.AllowPrivilegeEscalation, *ctr.SecurityContext.Privileged, !*ctr.SecurityContext.ReadOnlyRootFilesystem,
		len(ctr.SecurityContext.Capabilities.Drop) != 1 || ctr.SecurityContext.Capabilities.Drop[0] != "ALL" || len(ctr.SecurityContext.Capabilities.Add) != 0:
		t.Fatal("container security context differs")
	case ctr.Resources.Limits.Memory().Value() != 384<<20 || ctr.Resources.Requests.Memory().Value() != 384<<20,
		ctr.Resources.Limits.Cpu().MilliValue() != 2000 || ctr.Resources.Requests.Cpu().MilliValue() != 250:
		t.Fatal("resources differ")
	case ctr.Image != "openbase/browser:test" || len(ctr.Ports) != 1 || ctr.Ports[0].ContainerPort != contract.AgentPort:
		t.Fatal("image or port differs")
	case p.Labels[LabelManaged] != "true" || p.Labels[LabelInstallation] != "inst-a" || p.Labels[LabelSession] != "s1":
		t.Fatal("labels differ")
	}
	mounts := map[string]bool{}
	for _, m := range ctr.VolumeMounts {
		mounts[m.MountPath] = true
	}
	for _, v := range s.Volumes {
		if v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory {
			t.Fatalf("volume %s is not memory-backed scratch", v.Name)
		}
		if v.Name == "shm" && v.EmptyDir.SizeLimit.Value() != 128<<20 {
			t.Fatal("shm size differs")
		}
	}
	if !mounts["/tmp"] || !mounts["/dev/shm"] || !mounts["/home/openbase"] {
		t.Fatal("scratch mounts missing")
	}
	env := map[string]corev1.EnvVar{}
	for _, e := range ctr.Env {
		env[e.Name] = e
	}
	// The token and configuration (proxy credentials) are Secret references,
	// never plain values that Pod readers can see.
	for name, key := range map[string]string{contract.EnvAgentToken: secretToken, contract.EnvSessionConfig: secretConfig} {
		e := env[name]
		if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil || e.ValueFrom.SecretKeyRef.Name != p.Name || e.ValueFrom.SecretKeyRef.Key != key {
			t.Fatalf("%s is not a reference to the session Secret: %+v", name, e)
		}
	}
	if env[contract.EnvControlURL].Value == "" || env[contract.EnvSessionID].Value != "s1" {
		t.Fatal("session contract not delivered")
	}
	sec, err := c.CoreV1().Secrets(ns).Get(t.Context(), p.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var sc contract.SessionConfig
	if string(sec.Data[secretToken]) != "agent-token-s1" || json.Unmarshal(sec.Data[secretConfig], &sc) != nil || sc.Viewport.Width != 1280 {
		t.Fatal("session Secret does not hold the contract")
	}
	if sec.Immutable == nil || !*sec.Immutable || sec.Labels[LabelInstallation] != "inst-a" ||
		len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != p.UID || sec.OwnerReferences[0].Kind != "Pod" {
		t.Fatalf("session Secret is not owned by its Pod: %+v", sec.ObjectMeta)
	}
	tol := map[string]int64{}
	for _, x := range s.Tolerations {
		if x.Effect == corev1.TaintEffectNoExecute && x.TolerationSeconds != nil {
			tol[x.Key] = *x.TolerationSeconds
		}
	}
	if tol[corev1.TaintNodeNotReady] != 30 || tol[corev1.TaintNodeUnreachable] != 30 {
		t.Fatalf("failed-node tolerations %v", tol)
	}
}

func TestStartRestoresDeletedNetworkPolicy(t *testing.T) {
	d, c := newDriver(t, testConfig())
	api := c.NetworkingV1().NetworkPolicies(ns)
	if err := d.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := api.Delete(t.Context(), d.PolicyName(), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	go kubelet(t, c, PodPrefix+"s1", runningStatus)
	if _, err := d.Start(t.Context(), launch("s1")); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Get(t.Context(), d.PolicyName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("policy not restored before the session started: %v", err)
	}
	// A policy that cannot be restored blocks the start: no Pod, no Secret.
	_ = api.Delete(t.Context(), d.PolicyName(), metav1.DeleteOptions{})
	c.PrependReactor("create", "networkpolicies", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(networkingv1.Resource("networkpolicies"), "", errors.New("rbac"))
	})
	if _, err := d.Start(t.Context(), launch("s2")); !apierrors.IsForbidden(err) {
		t.Fatalf("start without a policy: %v", err)
	}
	if _, err := c.CoreV1().Pods(ns).Get(t.Context(), PodPrefix+"s2", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("pod created without a network policy")
	}
}

// A session that takes a pooled Pod is as isolated as one that starts its own.
func TestClaimRestoresDeletedNetworkPolicy(t *testing.T) {
	d, c := newDriver(t, testConfig())
	api := c.NetworkingV1().NetworkPolicies(ns)
	go kubelet(t, c, WarmPrefix+"w1", runningStatus)
	warm, err := d.StartWarm(t.Context(), runtime.WarmLaunch{ID: "w1", Pool: "default", Token: "t", ControlURL: "http://control:8081"})
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Delete(t.Context(), d.PolicyName(), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	deny := true
	c.PrependReactor("create", "networkpolicies", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
		return deny, nil, apierrors.NewForbidden(networkingv1.Resource("networkpolicies"), "", errors.New("rbac"))
	})
	if _, err := d.Claim(t.Context(), warm.ID, "s1"); !apierrors.IsForbidden(err) {
		t.Fatalf("claim without a policy: %v", err)
	}
	deny = false
	if _, err := d.Claim(t.Context(), warm.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Get(t.Context(), d.PolicyName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("policy not restored before the session took the pooled browser: %v", err)
	}
}

func TestStartCapsCPURequestAtLimit(t *testing.T) {
	cfg := testConfig()
	cfg.NanoCPUs, cfg.Kubernetes.CPURequest = 1e8, "2"
	d, _ := newDriver(t, cfg)
	p, err := d.PodSpec(launch("s1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Spec.Containers[0].Resources.Requests.Cpu().MilliValue(); got != 100 {
		t.Fatalf("cpu request %dm exceeds the 100m limit", got)
	}
	if _, err := d.PodSpec(launch("UPPER_case")); err == nil {
		t.Fatal("session ID that cannot name a Pod was accepted")
	}
}

func TestStartReportsFailures(t *testing.T) {
	t.Run("image pull back-off fails fast with the pod ID", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		go kubelet(t, c, PodPrefix+"s2", func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull denied"}}}}
		})
		i, err := d.Start(t.Context(), launch("s2"))
		if !errors.Is(err, errStart) || !strings.Contains(err.Error(), "ImagePullBackOff") || !strings.HasPrefix(i.ID, PodPrefix+"s2/") {
			t.Fatalf("got %+v, %v", i, err)
		}
	})
	t.Run("a container that already exited is returned for inspection", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		go kubelet(t, c, PodPrefix+"s3", terminated(contract.AgentExitBrowserStart, "Error"))
		i, err := d.Start(t.Context(), launch("s3"))
		if err != nil || i.Running || i.ExitCode != contract.AgentExitBrowserStart {
			t.Fatalf("got %+v, %v", i, err)
		}
	})
	t.Run("unschedulable pods time out with the reason", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		// The deadline passes once the status with the reason is written and
		// Start reads the Pod again, not after a fixed time: a loaded host can
		// spend any fixed time before the status is even written. The minute
		// only bounds the test if that never happens.
		parent, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		ctx := newExpiringContext(parent)
		var written atomic.Bool
		c.PrependReactor("get", "pods", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
			if written.Load() {
				ctx.expire()
			}
			return false, nil, nil
		})
		go func() {
			kubelet(t, c, PodPrefix+"s4", func(p *corev1.Pod) {
				p.Status.Phase = corev1.PodPending
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
			})
			written.Store(true)
		}()
		i, err := d.Start(ctx, launch("s4"))
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Unschedulable") || i.ID == "" {
			t.Fatalf("got %+v, %v", i, err)
		}
	})
	t.Run("a pod deleted during start", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		go func() {
			kubelet(t, c, PodPrefix+"s5", func(*corev1.Pod) {})
			_ = c.CoreV1().Pods(ns).Delete(context.Background(), PodPrefix+"s5", metav1.DeleteOptions{})
		}()
		if _, err := d.Start(t.Context(), launch("s5")); !errors.Is(err, errStart) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("API rejection", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		c.PrependReactor("create", "pods", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
			return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("quota"))
		})
		if i, err := d.Start(t.Context(), launch("s6")); !apierrors.IsForbidden(err) || i.ID != "" {
			t.Fatalf("got %+v, %v", i, err)
		}
		if _, err := c.CoreV1().Secrets(ns).Get(t.Context(), PodPrefix+"s6", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("session secret left behind: %v", err)
		}
	})
	t.Run("a leftover secret from an earlier attempt is replaced", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		old := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: PodPrefix + "s7", Namespace: ns}, Data: map[string][]byte{secretToken: []byte("stale")}}
		if _, err := c.CoreV1().Secrets(ns).Create(t.Context(), old, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		go kubelet(t, c, PodPrefix+"s7", runningStatus)
		if _, err := d.Start(t.Context(), launch("s7")); err != nil {
			t.Fatal(err)
		}
		if s, _ := c.CoreV1().Secrets(ns).Get(t.Context(), PodPrefix+"s7", metav1.GetOptions{}); string(s.Data[secretToken]) != "agent-token-s7" {
			t.Fatal("stale secret kept")
		}
	})
}

// expiringContext is a context whose deadline passes when the test calls
// expire, or when its parent ends.
type expiringContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newExpiringContext(parent context.Context) *expiringContext {
	c := &expiringContext{Context: parent, done: make(chan struct{})}
	go func() {
		select {
		case <-parent.Done():
			c.expire()
		case <-c.done:
		}
	}()
	return c
}

func (c *expiringContext) expire() { c.once.Do(func() { close(c.done) }) }

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func addPod(t *testing.T, c *fake.Clientset, name, installation string, mutate func(*corev1.Pod)) string {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: uuid.NewUUID(),
		Labels: map[string]string{LabelManaged: "true", LabelInstallation: installation, LabelSession: strings.TrimPrefix(name, PodPrefix)}}}
	if mutate != nil {
		mutate(p)
	}
	if _, err := c.CoreV1().Pods(ns).Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return name + "/" + string(p.UID)
}

func TestInspectMapsPodState(t *testing.T) {
	d, c := newDriver(t, testConfig())
	ctx := t.Context()
	oom := addPod(t, c, PodPrefix+"oom", "inst-a", terminated(137, "OOMKilled"))
	pending := addPod(t, c, PodPrefix+"pending", "inst-a", func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending })
	evicted := addPod(t, c, PodPrefix+"evicted", "inst-a", func(p *corev1.Pod) {
		p.Status.Phase, p.Status.Reason, p.Status.Message = corev1.PodFailed, "Evicted", "The node was low on resource: memory."
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}}}}
	})
	apiEvicted := addPod(t, c, PodPrefix+"api-evicted", "inst-a", func(p *corev1.Pod) {
		runningStatus(p)
		p.DeletionTimestamp, p.Finalizers = &metav1.Time{Time: time.Now()}, []string{"test/keep"}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "EvictionByEvictionAPI", Message: "Eviction API: evicting"}}
	})
	onLostNode := addPod(t, c, PodPrefix+"lost-node", "inst-a", func(p *corev1.Pod) { runningStatus(p); p.Spec.NodeName = "node-a" })
	foreign := addPod(t, c, PodPrefix+"foreign", "inst-b", runningStatus)
	deleting := addPod(t, c, PodPrefix+"deleting", "inst-a", func(p *corev1.Pod) {
		runningStatus(p)
		p.DeletionTimestamp, p.Finalizers = &metav1.Time{Time: time.Now()}, []string{"test/keep"}
	})
	if i, err := d.Inspect(ctx, oom); err != nil || i.Running || !i.OOMKilled || i.ExitCode != 137 {
		t.Fatalf("OOM: %+v, %v", i, err)
	}
	if i, err := d.Inspect(ctx, pending); err != nil || !i.Running || i.AgentURL != "" {
		t.Fatalf("pending: %+v, %v", i, err)
	}
	if i, err := d.Inspect(ctx, evicted); err != nil || i.Running || i.Lost != "session pod was evicted: The node was low on resource: memory." {
		t.Fatalf("evicted: %+v, %v", i, err)
	}
	if i, err := d.Inspect(ctx, apiEvicted); err != nil || i.Running || !strings.Contains(i.Lost, "EvictionByEvictionAPI") {
		t.Fatalf("evicted through the API: %+v, %v", i, err)
	}
	if i, err := d.Inspect(ctx, onLostNode); err != nil || !i.Running || i.Lost != "" {
		t.Fatalf("healthy node: %+v, %v", i, err)
	}
	// The node stops reporting: after the grace period its sessions are lost.
	node, _ := c.CoreV1().Nodes().Get(ctx, "node-a", metav1.GetOptions{})
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, Reason: "NodeStatusUnknown",
		LastTransitionTime: metav1.Time{Time: time.Now().Add(-time.Minute)}}}
	if _, err := c.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	var notified []string
	if err := d.Maintain(ctx, func(e runtime.Event) { notified = append(notified, e.SessionID) }); err != nil {
		t.Fatal(err)
	}
	if len(notified) != 1 || notified[0] != "lost-node" {
		t.Fatalf("sessions on the failed node not woken: %v", notified)
	}
	if i, err := d.Inspect(ctx, onLostNode); err != nil || i.Running || i.Lost != "node node-a is not ready: NodeStatusUnknown" {
		t.Fatalf("failed node: %+v, %v", i, err)
	}
	name, _, _ := strings.Cut(oom, "/")
	for _, id := range []string{foreign, deleting, name + "/" + string(uuid.NewUUID()), "not-ours/uid", "malformed", PodPrefix + "gone/uid"} {
		if _, err := d.Inspect(ctx, id); !errors.Is(err, contract.ErrNotFound) {
			t.Errorf("%s: got %v, want ErrNotFound", id, err)
		}
	}
	list, err := d.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, i := range list {
		ids[i.ID] = true
	}
	if len(list) != 4 || !ids[oom] || !ids[pending] || !ids[evicted] || !ids[onLostNode] {
		t.Fatalf("list returned %+v", list)
	}
}

func TestRemoveHonoursIdentity(t *testing.T) {
	d, c := newDriver(t, testConfig())
	ctx := t.Context()
	mine := addPod(t, c, PodPrefix+"mine", "inst-a", runningStatus)
	foreign := addPod(t, c, PodPrefix+"foreign", "inst-b", runningStatus)
	var deletes []metav1.DeleteOptions
	var mu sync.Mutex
	c.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, pkgruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		deletes = append(deletes, a.(k8stesting.DeleteActionImpl).DeleteOptions)
		return false, nil, nil
	})
	if err := d.Remove(ctx, mine); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Inspect(ctx, mine); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("pod still present after Remove")
	}
	if err := d.Remove(ctx, mine); err != nil {
		t.Fatal("second Remove is not idempotent")
	}
	// A pod recreated under the same name has a new UID and must survive.
	recreated := addPod(t, c, PodPrefix+"mine", "inst-a", runningStatus)
	if err := d.Remove(ctx, mine); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Inspect(ctx, recreated); err != nil {
		t.Fatal("Remove deleted a recreated pod")
	}
	if _, err := c.CoreV1().Pods(ns).Get(ctx, PodPrefix+"foreign", metav1.GetOptions{}); err != nil {
		t.Fatal("Remove deleted another installation's pod")
	}
	if len(deletes) != 1 || deletes[0].Preconditions == nil || deletes[0].Preconditions.UID == nil || *deletes[0].GracePeriodSeconds != 2 {
		t.Fatalf("delete calls %+v", deletes)
	}
	t.Run("the session secret goes with the pod", func(t *testing.T) {
		d, c := newDriver(t, testConfig())
		go kubelet(t, c, PodPrefix+"s1", runningStatus)
		i, err := d.Start(t.Context(), launch("s1"))
		if err != nil {
			t.Fatal(err)
		}
		foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: PodPrefix + "s9", Namespace: ns}}
		if _, err := c.CoreV1().Secrets(ns).Create(t.Context(), foreign, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := d.Remove(t.Context(), i.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CoreV1().Secrets(ns).Get(t.Context(), PodPrefix+"s1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("session secret kept: %v", err)
		}
		if err := d.Remove(t.Context(), PodPrefix+"s9/"+string(uuid.NewUUID())); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CoreV1().Secrets(ns).Get(t.Context(), PodPrefix+"s9", metav1.GetOptions{}); err != nil {
			t.Fatal("Remove deleted a secret this installation does not own")
		}
	})
}

func TestWatchNotifiesPodChanges(t *testing.T) {
	d, c := newDriver(t, testConfig())
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan runtime.Event, 10)
	done := make(chan error, 1)
	fw := watch.NewFake()
	c.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fw, nil))
	go func() { done <- d.Watch(ctx, func(e runtime.Event) { events <- e }) }()
	pod := func(name, inst string, mutate func(*corev1.Pod)) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: PodPrefix + name, Namespace: ns, UID: types.UID(name),
			Labels: map[string]string{LabelManaged: "true", LabelInstallation: inst, LabelSession: name}}}
		mutate(p)
		return p
	}
	fw.Modify(pod("other", "inst-b", runningStatus))
	fw.Modify(pod("a", "inst-a", terminated(137, "OOMKilled")))
	fw.Delete(pod("b", "inst-a", runningStatus))
	for _, want := range []runtime.Event{{SessionID: "a", OOM: true}, {SessionID: "b"}} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("event not delivered")
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch returned %v", err)
	}
	t.Run("server error ends the watch", func(t *testing.T) {
		fw := watch.NewFake()
		c.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fw, nil))
		go fw.Error(&metav1.Status{Status: metav1.StatusFailure, Code: 410, Reason: metav1.StatusReasonExpired, Message: "too old"})
		if err := d.Watch(t.Context(), func(runtime.Event) {}); !apierrors.IsResourceExpired(err) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("closed stream is an error the lifecycle retries", func(t *testing.T) {
		fw := watch.NewFake()
		c.PrependWatchReactor("pods", k8stesting.DefaultWatchReactor(fw, nil))
		go fw.Stop()
		if err := d.Watch(t.Context(), func(runtime.Event) {}); err == nil {
			t.Fatal("closed watch returned nil")
		}
	})
}

func TestNetworkPolicyIsolatesSessions(t *testing.T) {
	d, c := newDriver(t, testConfig())
	ctx := t.Context()
	if err := d.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	api := c.NetworkingV1().NetworkPolicies(ns)
	p, err := api.Get(ctx, "openbase-sessions-inst-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := p.Spec
	if s.PodSelector.MatchLabels[LabelInstallation] != "inst-a" || len(s.PolicyTypes) != 2 {
		t.Fatal("policy does not select this installation's sessions for both directions")
	}
	if len(s.Ingress) != 1 || len(s.Ingress[0].From) != 1 || s.Ingress[0].From[0].PodSelector == nil || s.Ingress[0].From[0].IPBlock != nil ||
		s.Ingress[0].Ports[0].Port.IntValue() != contract.AgentPort || s.Ingress[0].From[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "openbase" {
		t.Fatal("ingress is not limited to the control plane on the agent port")
	}
	var internal, dns, public, allow bool
	for _, r := range s.Egress {
		for _, to := range r.To {
			switch {
			case to.PodSelector != nil && r.Ports[0].Port.IntValue() == 8081:
				internal = true
			case to.NamespaceSelector != nil && to.PodSelector == nil && r.Ports[0].Port.IntValue() == 53:
				dns = true
			case to.IPBlock != nil && to.IPBlock.CIDR == "0.0.0.0/0":
				public = strings.Contains(strings.Join(to.IPBlock.Except, ","), "10.0.0.0/8") && strings.Contains(strings.Join(to.IPBlock.Except, ","), "169.254.0.0/16")
			case to.IPBlock != nil && to.IPBlock.CIDR == "10.20.0.0/16":
				allow = true
			}
		}
	}
	if !internal || !dns || !public || !allow {
		t.Fatalf("egress rules incomplete: internal=%v dns=%v public=%v allow=%v", internal, dns, public, allow)
	}
	// Drift is repaired on the next start.
	p.Spec.Ingress = append(p.Spec.Ingress, networkingv1.NetworkPolicyIngressRule{})
	if _, err = api.Update(ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = d.EnsureNetworkPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ = api.Get(ctx, p.Name, metav1.GetOptions{}); len(p.Spec.Ingress) != 1 {
		t.Fatal("policy drift was not repaired")
	}
	// The periodic sweep restores a deleted policy.
	if err = api.Delete(ctx, p.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = d.Maintain(ctx, func(runtime.Event) {}); err != nil {
		t.Fatal(err)
	}
	if _, err = api.Get(ctx, p.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("sweep did not restore the policy: %v", err)
	}
	cfg := testConfig()
	cfg.Kubernetes.NetworkPolicy = false
	d2, c2 := newDriver(t, cfg)
	if err := d2.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if l, _ := c2.NetworkingV1().NetworkPolicies(ns).List(ctx, metav1.ListOptions{}); len(l.Items) != 0 {
		t.Fatal("policy created although disabled")
	}
}

func TestPingUsesScopedList(t *testing.T) {
	d, c := newDriver(t, testConfig())
	if err := d.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("rbac"))
	})
	if err := d.Ping(t.Context()); !apierrors.IsForbidden(err) {
		t.Fatalf("got %v", err)
	}
}
func TestEgressDenyCoversTheCluster(t *testing.T) {
	cfg := testConfig()
	cfg.Kubernetes.EgressDeny = []string{"203.0.113.128/25", "2600:1f14:abcd::/48"}
	d, c := newDriver(t, cfg)
	d.apiHost = "10.96.0.1"
	if err := d.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := c.NetworkingV1().NetworkPolicies(ns).Get(t.Context(), d.PolicyName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	except := map[string][]string{}
	for _, r := range p.Spec.Egress {
		for _, to := range r.To {
			if to.IPBlock != nil {
				except[to.IPBlock.CIDR] = to.IPBlock.Except
			}
		}
	}
	has := func(cidr, want string) bool { return slices.Contains(except[cidr], want) }
	for _, want := range []string{"10.0.0.0/8", "169.254.0.0/16", "203.0.113.10/32", "198.51.100.20/32", "172.18.0.3/32", "10.96.0.1/32", "203.0.113.128/25"} {
		if !has("0.0.0.0/0", want) {
			t.Errorf("IPv4 egress does not deny %s: %v", want, except["0.0.0.0/0"])
		}
	}
	for _, want := range []string{"fc00::/7", "fe80::/10", "2600:1f14::3/128", "2600:1f14:abcd::/48"} {
		if !has("::/0", want) {
			t.Errorf("IPv6 egress does not deny %s: %v", want, except["::/0"])
		}
	}
	// The API server rejects IPv4-mapped IPv6 blocks and excepts that are
	// not strict subsets of the rule's CIDR (the fake clientset does not).
	for cidr, list := range except {
		outer := netip.MustParsePrefix(cidr)
		for _, e := range list {
			p, err := netip.ParsePrefix(e)
			if err != nil || p.Addr().Is4In6() || p.Bits() <= outer.Bits() || !outer.Contains(p.Addr()) {
				t.Errorf("except %s of %s would be rejected by the API server", e, cidr)
			}
		}
	}
	if !slices.IsSorted(except["0.0.0.0/0"]) || len(slices.Compact(slices.Clone(except["0.0.0.0/0"]))) != len(except["0.0.0.0/0"]) {
		t.Error("except list is not canonical, so drift checks would flap")
	}
	// A node that joins later is denied after the next sweep.
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-b"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeExternalIP, Address: "198.51.100.21"}}}}
	if _, err := c.CoreV1().Nodes().Create(t.Context(), n, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Maintain(t.Context(), func(runtime.Event) {}); err != nil {
		t.Fatal(err)
	}
	p, _ = c.NetworkingV1().NetworkPolicies(ns).Get(t.Context(), d.PolicyName(), metav1.GetOptions{})
	if !slices.Contains(p.Spec.Egress[2].To[0].IPBlock.Except, "198.51.100.21/32") {
		t.Fatal("new node address not denied after the sweep")
	}
}

func TestDiscoveryFailsClosed(t *testing.T) {
	d, c := newDriver(t, testConfig())
	c.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("nodes"), "", errors.New("rbac"))
	})
	if err := d.Prepare(t.Context()); !apierrors.IsForbidden(err) {
		t.Fatalf("Prepare without node access: %v", err)
	}
	if _, err := c.NetworkingV1().NetworkPolicies(ns).Get(t.Context(), d.PolicyName(), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("policy installed without the cluster addresses")
	}
	// On the sweep a failed refresh keeps the last good view.
	d2, c2 := newDriver(t, testConfig())
	if err := d2.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	c2.PrependReactor("get", "endpointslices", func(k8stesting.Action) (bool, pkgruntime.Object, error) {
		return true, nil, errors.New("api down")
	})
	if err := d2.Maintain(t.Context(), func(runtime.Event) {}); err == nil {
		t.Fatal("refresh error not reported")
	}
	if v4, _ := d2.DenyList(); !slices.Contains(v4, "198.51.100.20/32") {
		t.Fatal("previous node addresses dropped after a failed refresh")
	}
}

func TestNodeDownGrace(t *testing.T) {
	now := time.Now()
	n := func(s corev1.ConditionStatus, ago time.Duration) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: s, Reason: "KubeletNotReady", LastTransitionTime: metav1.Time{Time: now.Add(-ago)}}}}}
	}
	if nodeDown(n(corev1.ConditionTrue, time.Hour), now) != "" || nodeDown(n(corev1.ConditionFalse, 2*time.Second), now) != "" {
		t.Fatal("ready node or a short flap treated as failed")
	}
	if got := nodeDown(n(corev1.ConditionFalse, time.Minute), now); got != "node n is not ready: KubeletNotReady" {
		t.Fatalf("got %q", got)
	}
	if nodeDown(&corev1.Node{}, now) != "" {
		t.Fatal("node without conditions treated as failed")
	}
}

// A control-plane selector that also matches session Pods in the same
// namespace would let the NetworkPolicy admit one session to another's agent.
func TestControlSelectorMustNotMatchSessions(t *testing.T) {
	for name, sel := range map[string]map[string]string{
		"empty":        {},
		"managed":      {LabelManaged: "true"},
		"installation": {LabelInstallation: "inst-a", LabelManaged: "true"},
		"one session":  {LabelSession: "s1"},
		"warm pool":    {LabelWarm: "default"},
	} {
		cfg := testConfig()
		cfg.Kubernetes.ControlNamespace, cfg.Kubernetes.ControlSelector = ns, sel
		if _, err := NewWithClient(cfg, fake.NewClientset()); err == nil {
			t.Errorf("%s: a selector that matches session Pods was accepted", name)
		}
	}
	for name, sel := range map[string]map[string]string{
		"own label":          {"app.kubernetes.io/name": "openbase"},
		"other installation": {LabelInstallation: "inst-b"},
	} {
		cfg := testConfig()
		cfg.Kubernetes.ControlNamespace, cfg.Kubernetes.ControlSelector = ns, sel
		if _, err := NewWithClient(cfg, fake.NewClientset()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another namespace is told apart by the namespace selector.
	cfg := testConfig()
	cfg.Kubernetes.ControlSelector = map[string]string{LabelManaged: "true"}
	if _, err := NewWithClient(cfg, fake.NewClientset()); err != nil {
		t.Errorf("other namespace: %v", err)
	}
}
