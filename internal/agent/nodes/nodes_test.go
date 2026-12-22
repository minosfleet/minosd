package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

const (
	agentNS  = "minosd-system"
	agentPod = "minosd-agent-5d4f8b7c9-x2x9z"
	// marker stands for anything the API server could say: no error of
	// the package may carry it.
	marker = "MARKER-api-server-text-must-never-appear"
)

var machine = upgrade.Machine{Address: "10.0.1.11", Hostname: "worker-1"}

// uidOf is the UID of the test Node of a name.
func uidOf(name string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("0000bbbb-0000-4000-8000-%012x", h.Sum64()&0xffffffffffff)
}

func node(name, ip string, unschedulable bool) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, ResourceVersion: "7", UID: types.UID(uidOf(name))},
		Spec:       corev1.NodeSpec{Unschedulable: unschedulable},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeHostName, Address: name},
				{Type: corev1.NodeInternalIP, Address: ip},
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func ctrl(kind, apiVersion, name string) []metav1.OwnerReference {
	yes := true
	return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, UID: types.UID("uid-" + name), Controller: &yes}}
}

// pod is a running pod on a node; owners empty makes a bare pod.
func pod(ns, name, onNode string, owners []metav1.OwnerReference) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + ns + "-" + name), OwnerReferences: owners},
		Spec:       corev1.PodSpec{NodeName: onNode},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// cluster is a fake API with an eviction that deletes the pod unless a
// rule says otherwise, and a record of the evictions asked.
type cluster struct {
	*fake.Clientset
	mu      sync.Mutex
	evicted []string
	// budget refuses the eviction of these pods (namespace/name) with 429.
	budget map[string]bool
	// lingers keeps an evicted pod, being deleted, for this many more
	// listings.
	lingers map[string]int
	// evictErr, when set, answers every eviction.
	evictErr error
	// deleted are the pods deletes asked for, once deletes() is set.
	deleted *[]string
}

func newCluster(t *testing.T, objs ...runtime.Object) *cluster {
	t.Helper()
	c := &cluster{Clientset: fake.NewClientset(objs...), budget: map[string]bool{}, lingers: map[string]int{}}
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		key := ev.Namespace + "/" + ev.Name
		c.mu.Lock()
		defer c.mu.Unlock()
		c.evicted = append(c.evicted, key)
		if c.evictErr != nil {
			return true, nil, c.evictErr
		}
		if c.budget[key] {
			return true, nil, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget. "+marker, 10)
		}
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
		obj, err := c.Tracker().Get(gvr, ev.Namespace, ev.Name)
		if err != nil {
			return true, nil, apierrors.NewNotFound(gvr.GroupResource(), ev.Name)
		}
		p := obj.(*corev1.Pod)
		if ev.DeleteOptions == nil || ev.DeleteOptions.Preconditions == nil || ev.DeleteOptions.Preconditions.UID == nil || *ev.DeleteOptions.Preconditions.UID != p.UID {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), ev.Name, errors.New("the UID in the precondition does not match"))
		}
		if n := c.lingers[key]; n > 0 {
			now := metav1.Now()
			p = p.DeepCopy()
			p.DeletionTimestamp = &now
			return true, nil, c.Tracker().Update(gvr, p, ev.Namespace)
		}
		return true, nil, c.Tracker().Delete(gvr, ev.Namespace, ev.Name)
	})
	// A patch of a node holds only with the node's resourceVersion in it,
	// as the API server's precondition does.
	c.PrependReactor("patch", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		pa := a.(k8stesting.PatchAction)
		var sent struct {
			Metadata struct {
				ResourceVersion string `json:"resourceVersion"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal(pa.GetPatch(), &sent)
		obj, err := c.Tracker().Get(schema.GroupVersionResource{Version: "v1", Resource: "nodes"}, "", pa.GetName())
		if err != nil {
			return false, nil, nil
		}
		if sent.Metadata.ResourceVersion == "" || sent.Metadata.ResourceVersion != obj.(*corev1.Node).ResourceVersion {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, pa.GetName(), errors.New("the object has been modified"))
		}
		return false, nil, nil
	})
	// A pod being deleted goes after its lingering listings.
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
		for key, n := range c.lingers {
			ns, name, _ := strings.Cut(key, "/")
			obj, err := c.Tracker().Get(gvr, ns, name)
			if err != nil || obj.(*corev1.Pod).DeletionTimestamp == nil {
				continue
			}
			if n <= 1 {
				_ = c.Tracker().Delete(gvr, ns, name)
				delete(c.lingers, key)
				continue
			}
			c.lingers[key] = n - 1
		}
		return false, nil, nil
	})
	return c
}

func (c *cluster) evictions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.evicted...)
}

// ownUID is the UID pod gives the agent's own pod.
const ownUID = "uid-" + agentNS + "-" + agentPod

// newNodes is the Nodes of the agent whose own pod is agentPod, which it
// puts on the control plane cp-1 unless the test put it somewhere.
func newNodes(t *testing.T, c *cluster) *Nodes {
	t.Helper()
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	if _, err := c.Tracker().Get(gvr, agentNS, agentPod); err != nil {
		if err := c.Tracker().Add(pod(agentNS, agentPod, "cp-1", ctrl("ReplicaSet", "apps/v1", "minosd-agent-5d4f8b7c9"))); err != nil {
			t.Fatal(err)
		}
	}
	n, err := New(Config{Client: c, Own: Pod{Namespace: agentNS, Name: agentPod, UID: ownUID}, Retry: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (c *cluster) node(t *testing.T, name string) *corev1.Node {
	t.Helper()
	n, err := c.CoreV1().Nodes().Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// patches are the patches sent to nodes.
func (c *cluster) patches() []string {
	var out []string
	for _, a := range c.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && a.GetResource().Resource == "nodes" {
			out = append(out, string(p.GetPatch()))
		}
	}
	return out
}

// The agent's own pod must be named: without it no drain could be sure to
// leave it.
func TestNewRefusesWithoutTheOwnPod(t *testing.T) {
	c := newCluster(t)
	for _, own := range []Pod{{}, {Namespace: agentNS}, {Name: agentPod}, {Namespace: agentNS, Name: agentPod}} {
		if _, err := New(Config{Client: c, Own: own}); !errors.Is(err, ErrOwnPodUnknown) {
			t.Errorf("own %+v: %v", own, err)
		}
	}
	if _, err := New(Config{Own: Pod{Namespace: agentNS, Name: agentPod, UID: ownUID}}); !errors.Is(err, ErrNoClient) {
		t.Errorf("no client: %v", err)
	}
}

// A machine's node is the one node with its address as an InternalIP:
// none, or two, is a refusal.
func TestTheNodeIsFoundByItsAddressOnly(t *testing.T) {
	ctx := context.Background()
	other := node("worker-1", "10.0.1.12", false) // the host name of the machine, another address
	n := newNodes(t, newCluster(t, other))
	if _, _, err := n.Cordon(ctx, machine); !errors.Is(err, ErrNoNode) {
		t.Errorf("no node with the address: %v", err)
	}
	two := newNodes(t, newCluster(t, node("a", "10.0.1.11", false), node("b", "10.0.1.11", false)))
	if _, err := two.Ready(ctx, machine); !errors.Is(err, ErrTwoNodes) {
		t.Errorf("two nodes with the address: %v", err)
	}
	if _, err := n.Ready(ctx, upgrade.Machine{Address: "worker-1"}); !errors.Is(err, ErrBadAddress) {
		t.Errorf("an address that is a name: %v", err)
	}
	// A host name address equal to the machine's address is not an
	// InternalIP.
	hn := node("x", "10.0.9.9", false)
	hn.Status.Addresses = append(hn.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeHostName, Address: "10.0.1.11"})
	if _, err := newNodes(t, newCluster(t, hn)).Ready(ctx, machine); !errors.Is(err, ErrNoNode) {
		t.Errorf("a host name address: %v", err)
	}
	dual := node("dual", "fd00::11", false)
	dual.Status.Addresses = append(dual.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.1.11"})
	if ok, err := newNodes(t, newCluster(t, dual)).Ready(ctx, machine); err != nil || !ok {
		t.Errorf("a dual-stack node by its second address: %v %v", ok, err)
	}
}

// Cordon sets spec.unschedulable by a patch that carries the read's
// resourceVersion, and nothing else: no annotation, no label.
func TestCordonSetsUnschedulableOnly(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false))
	already, uid, err := newNodes(t, c).Cordon(context.Background(), machine)
	if err != nil || already || uid != uidOf("worker-1") {
		t.Fatalf("cordon: %v %q %v", already, uid, err)
	}
	got := c.node(t, "worker-1")
	if !got.Spec.Unschedulable || len(got.Annotations) != 0 || len(got.Spec.Taints) != 0 {
		t.Errorf("the node after the cordon: unschedulable %v, annotations %v, taints %v", got.Spec.Unschedulable, got.Annotations, got.Spec.Taints)
	}
	p := c.patches()
	if len(p) != 1 {
		t.Fatalf("patches: %q", p)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(p[0]), &sent); err != nil {
		t.Fatal(err)
	}
	want := `{"metadata":{"resourceVersion":"7","uid":"` + uidOf("worker-1") + `"},"spec":{"unschedulable":true}}`
	if b, _ := json.Marshal(sent); string(b) != want {
		t.Errorf("the patch: %s, want %s", b, want)
	}
}

// A node cordoned before is said so and not touched: the engine then never
// uncordons it (upgrade's TestANodeCordonedBeforeStaysCordoned).
func TestANodeCordonedBeforeIsSaidSo(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", true))
	already, uid, err := newNodes(t, c).Cordon(context.Background(), machine)
	if err != nil || !already || uid != uidOf("worker-1") {
		t.Fatalf("cordon of a cordoned node: %v %q %v", already, uid, err)
	}
	if p := c.patches(); len(p) != 0 {
		t.Errorf("a cordoned node was patched: %q", p)
	}
}

// A node someone cordons between the read and the patch is read again
// (the patch's precondition fails) and is then said cordoned before.
func TestACordonRacedBySomeoneElseIsTheirs(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false))
	first := true
	c.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !first {
			t.Error("patched again after the node was found cordoned")
			return true, nil, nil
		}
		first = false
		// The tracker, not the client: a reactor runs under the client's
		// own lock.
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
		got, err := c.Tracker().Get(gvr, "", "worker-1")
		if err != nil {
			t.Fatal(err)
		}
		n := got.(*corev1.Node).DeepCopy()
		n.Spec.Unschedulable = true
		n.ResourceVersion = "8"
		if err := c.Tracker().Update(gvr, n, ""); err != nil {
			t.Fatal(err)
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, "worker-1", errors.New(marker))
	})
	already, _, err := newNodes(t, c).Cordon(context.Background(), machine)
	if err != nil || !already {
		t.Errorf("a cordon raced by another: already %v, %v", already, err)
	}
}

// A node that keeps changing is not cordoned blind.
func TestACordonThatKeepsConflictingEnds(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false))
	c.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, "worker-1", errors.New(marker))
	})
	if _, _, err := newNodes(t, c).Cordon(context.Background(), machine); !errors.Is(err, ErrChangedMeanwhile) || strings.Contains(err.Error(), marker) {
		t.Errorf("a cordon that always conflicts: %v", err)
	}
	if n := len(c.patches()); n != DefaultPatchTries {
		t.Errorf("%d patches, want %d", n, DefaultPatchTries)
	}
}

// Uncordon sets spec.unschedulable false, and leaves a schedulable node
// alone.
func TestUncordon(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", true))
	n := newNodes(t, c)
	if err := n.Uncordon(context.Background(), machine, uidOf("worker-1")); err != nil {
		t.Fatal(err)
	}
	if c.node(t, "worker-1").Spec.Unschedulable {
		t.Error("still cordoned")
	}
	if err := n.Uncordon(context.Background(), machine, uidOf("worker-1")); err != nil {
		t.Fatal(err)
	}
	if p := c.patches(); len(p) != 1 || !strings.Contains(p[0], `"unschedulable":false`) {
		t.Errorf("patches: %q", p)
	}
}

// Uncordon changes only the Node the run cordoned, by its UID: a Node of
// another UID at the machine's address (the Node was replaced, and someone
// cordoned the new one) keeps its cordon and is not patched; so is one
// whose UID is not of the form Kubernetes gives, and a call without a UID.
// Cordon does not cordon a Node it could not tell apart later.
func TestUncordonOnlyTheNodeCordoned(t *testing.T) {
	ctx := context.Background()
	c := newCluster(t, node("worker-1", "10.0.1.11", true))
	n := newNodes(t, c)
	if err := n.Uncordon(ctx, machine, uidOf("worker-1-before")); !errors.Is(err, upgrade.ErrNodeReplaced) {
		t.Errorf("another Node at the address: %v", err)
	}
	if err := n.Uncordon(ctx, machine, ""); !errors.Is(err, ErrNodeUID) {
		t.Errorf("no UID: %v", err)
	}
	if !c.node(t, "worker-1").Spec.Unschedulable || len(c.patches()) != 0 {
		t.Errorf("the replaced Node was changed: patches %q", c.patches())
	}
	odd := node("worker-1", "10.0.1.11", false)
	odd.UID = "not-a-uid"
	c = newCluster(t, odd)
	if _, _, err := newNodes(t, c).Cordon(ctx, machine); !errors.Is(err, ErrNodeUID) {
		t.Errorf("a Node whose UID is not one: %v", err)
	}
	if len(c.patches()) != 0 {
		t.Errorf("a Node whose UID is not one was patched: %q", c.patches())
	}
}

// TestUncordonAReplacedSchedulableNode: a Node registered again during the
// reboot, so another UID and schedulable, leaves nothing to give back: no
// error and no patch.
func TestUncordonAReplacedSchedulableNode(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false))
	if err := newNodes(t, c).Uncordon(context.Background(), machine, uidOf("worker-1-before")); err != nil {
		t.Errorf("a schedulable Node of another UID: %v", err)
	}
	if len(c.patches()) != 0 {
		t.Errorf("patched: %q", c.patches())
	}
}

func TestReady(t *testing.T) {
	ready := node("worker-1", "10.0.1.11", false)
	notReady := node("worker-2", "10.0.1.12", false)
	notReady.Status.Conditions[0].Status = corev1.ConditionFalse
	none := node("worker-3", "10.0.1.13", false)
	none.Status.Conditions = nil
	n := newNodes(t, newCluster(t, ready, notReady, none))
	for addr, want := range map[string]bool{"10.0.1.11": true, "10.0.1.12": false, "10.0.1.13": false} {
		if got, err := n.Ready(context.Background(), upgrade.Machine{Address: addr}); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", addr, got, err, want)
		}
	}
}

// A control plane is a Node with the role's label, whatever its value; a
// Node without it, an address no Node has as its InternalIP (an external
// address, a virtual IP) and an address two Nodes share are not.
func TestControlPlaneByTheNodesRole(t *testing.T) {
	// The label's name is written out: a constant changed to a label every
	// kubelet sets (kubernetes.io/os) must turn this test red.
	if ControlPlaneRole != "node-role.kubernetes.io/control-plane" {
		t.Fatalf("the control-plane label is %q", ControlPlaneRole)
	}
	cp := node("cp-1", "10.0.0.10", false)
	cp.Labels = map[string]string{ControlPlaneRole: ""}
	worker := node("worker-1", "10.0.1.11", false)
	worker.Labels = map[string]string{"node-role.kubernetes.io/worker": ""}
	worker.Status.Addresses = append(worker.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: "10.0.9.9"})
	twinA := node("twin-a", "10.0.2.2", false)
	twinA.Labels = map[string]string{ControlPlaneRole: ""}
	twinB := node("twin-b", "10.0.2.2", false)
	twinB.Labels = map[string]string{ControlPlaneRole: ""}
	c := newCluster(t, cp, worker, twinA, twinB)
	n := newNodes(t, c)
	// Roles, the apply engine's read, is the same read without the
	// agent's own pod.
	r, err := NewRoles(c)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := n.ControlPlane(context.Background(), upgrade.Machine{Address: "10.0.0.10"}); err != nil || !got {
		t.Errorf("the control plane: %v %v", got, err)
	}
	if got, err := r.ControlPlane(context.Background(), "10.0.0.10"); err != nil || !got {
		t.Errorf("roles, the control plane: %v %v", got, err)
	}
	for _, addr := range []string{"10.0.1.11", "10.0.9.9", "10.0.0.99", "10.0.2.2", "cp-1"} {
		if got, err := n.ControlPlane(context.Background(), upgrade.Machine{Address: addr}); got {
			t.Errorf("%s: a control plane (%v)", addr, err)
		}
		if got, err := r.ControlPlane(context.Background(), addr); got {
			t.Errorf("roles, %s: a control plane (%v)", addr, err)
		}
	}
	// A list the API refuses is an error, never a yes.
	c.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("refused")
	})
	if got, err := r.ControlPlane(context.Background(), "10.0.0.10"); got || err == nil {
		t.Errorf("roles, an unread list: %v %v", got, err)
	}
	if _, err := NewRoles(nil); !errors.Is(err, ErrNoClient) {
		t.Errorf("roles without a client: %v", err)
	}
}

// The drain evicts what kubectl drain --ignore-daemonsets
// --delete-emptydir-data evicts, and leaves the agent's own pod, known by
// its namespace and name, never by its labels.
func TestTheDrainLeavesTheOwnPodDaemonSetsAndMirrors(t *testing.T) {
	const on = "worker-1"
	rs := ctrl("ReplicaSet", "apps/v1", "web-6f7")
	own := pod(agentNS, agentPod, on, ctrl("ReplicaSet", "apps/v1", "minosd-agent-5d4f8b7c9"))
	own.Labels = map[string]string{"app.kubernetes.io/name": "minosd-agent"}
	// A pod with the agent's labels and another name is not the agent.
	lookalike := pod("default", "minosd-agent-5d4f8b7c9-aaaaa", on, rs)
	lookalike.Labels = own.Labels
	sameName := pod("default", agentPod, on, rs) // the agent's name in another namespace
	ds := pod("kube-system", "flannel-abcde", on, ctrl("DaemonSet", "apps/v1", "flannel"))
	mirror := pod("kube-system", "kube-apiserver-worker-1", on, ctrl("Node", "v1", on))
	mirror.Annotations = map[string]string{mirrorAnnotation: "abc"}
	web := pod("default", "web-6f7-12345", on, rs)
	scratch := pod("default", "cache-0", on, ctrl("StatefulSet", "apps/v1", "cache"))
	scratch.Spec.Volumes = []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	done := pod("default", "job-done", on, nil) // bare, finished
	done.Status.Phase = corev1.PodSucceeded
	elsewhere := pod("default", "web-6f7-99999", "worker-2", rs)
	c := newCluster(t, node(on, "10.0.1.11", true), own, lookalike, sameName, ds, mirror, web, scratch, done, elsewhere)
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatalf("drain: %v", err)
	}
	got := strings.Join(sortedCopy(c.evictions()), " ")
	want := "default/cache-0 default/job-done default/minosd-agent-5d4f8b7c9-aaaaa default/minosd-agent-5d4f8b7c9-x2x9z default/web-6f7-12345"
	if got != want {
		t.Errorf("evicted %s\nwant    %s", got, want)
	}
	for _, kept := range []*corev1.Pod{own, ds, mirror, elsewhere} {
		if _, err := c.CoreV1().Pods(kept.Namespace).Get(context.Background(), kept.Name, metav1.GetOptions{}); err != nil {
			t.Errorf("%s/%s is gone: %v", kept.Namespace, kept.Name, err)
		}
	}
	for _, a := range c.Actions() {
		if a.GetVerb() == "delete" {
			t.Errorf("the drain deleted something itself: %v", a)
		}
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// A disruption budget that refuses the eviction is asked again until the
// drain's time is out: then upgrade.ErrDrainTimeout, and the node stays
// cordoned.
func TestABudgetHoldsTheDrainUntilItsTime(t *testing.T) {
	const on = "worker-1"
	web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), web)
	c.budget["default/web-6f7-12345"] = true
	start := time.Now()
	err := newNodes(t, c).Drain(context.Background(), machine, 200*time.Millisecond, upgrade.DrainWait{})
	if !errors.Is(err, upgrade.ErrDrainTimeout) {
		t.Fatalf("a drain a budget holds: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the drain took %v, its bound was 200ms", d)
	}
	if n := len(c.evictions()); n < 2 {
		t.Errorf("the eviction was asked %d times, not again after the budget's refusal", n)
	}
	if !c.node(t, on).Spec.Unschedulable {
		t.Error("the node was uncordoned")
	}
}

// A call-off of the run ends the drain with the run's own end, not as a
// drain that ran out of time.
func TestACallOffIsNotATimeout(t *testing.T) {
	const on = "worker-1"
	web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), web)
	c.budget["default/web-6f7-12345"] = true
	ctx, cancel := context.WithCancel(context.Background())
	n := newNodes(t, c)
	n.cfg.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	if err := n.Drain(ctx, machine, time.Hour, upgrade.DrainWait{}); !errors.Is(err, context.Canceled) || errors.Is(err, upgrade.ErrDrainTimeout) {
		t.Errorf("a called-off drain: %v", err)
	}
}

// An evicted pod that takes its time to go is waited for; a pod already
// gone when its eviction is asked counts as gone.
func TestTheDrainWaitsForEvictedPodsAndTakesGoneOnes(t *testing.T) {
	const on = "worker-1"
	rs := ctrl("ReplicaSet", "apps/v1", "web-6f7")
	slow := pod("default", "slow", on, rs)
	gone := pod("default", "gone", on, rs)
	replaced := pod("default", "replaced", on, rs)
	c := newCluster(t, node(on, "10.0.1.11", true), slow, gone, replaced)
	c.lingers["default/slow"] = 3
	// "gone" is deleted by someone else after the listing; "replaced" is
	// made again under its name with another UID.
	listed := false
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if listed {
			return false, nil, nil
		}
		listed = true
		l, err := c.Tracker().List(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, "")
		if err != nil {
			t.Fatal(err)
		}
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
		if err := c.Tracker().Delete(gvr, "default", "gone"); err != nil {
			t.Fatal(err)
		}
		r := replaced.DeepCopy()
		r.UID = "a-new-uid"
		if err := c.Tracker().Update(gvr, r, "default"); err != nil {
			t.Fatal(err)
		}
		return true, l, nil
	})
	var sleeps int
	n := newNodes(t, c)
	n.cfg.Sleep = func(context.Context, time.Duration) error { sleeps++; return nil }
	if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if sleeps < 2 {
		t.Errorf("the drain waited %d rounds for a pod that lingered three listings", sleeps)
	}
	// The replacement under the old name is not a pod of the first
	// listing: asked for once, under the old UID, and never again.
	evs := c.evictions()
	if strings.Count(strings.Join(evs, " "), "default/slow") != 1 {
		t.Errorf("a pod being deleted was asked to go again: %v", evs)
	}
	if strings.Count(strings.Join(evs, " "), "default/replaced") != 1 {
		t.Errorf("the replacement was evicted: %v", evs)
	}
	if _, err := c.CoreV1().Pods("default").Get(context.Background(), "replaced", metav1.GetOptions{}); err != nil {
		t.Errorf("the replacement is gone: %v", err)
	}
}

// A pod no controller would make again refuses the drain before anything
// is evicted, as kubectl drain without --force does.
func TestABarePodRefusesTheDrain(t *testing.T) {
	const on = "worker-1"
	web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	bare := pod("default", "debug", on, nil)
	c := newCluster(t, node(on, "10.0.1.11", true), web, bare)
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); !errors.Is(err, ErrUnreplicated) {
		t.Fatalf("a drain with a bare pod: %v", err)
	}
	if e := c.evictions(); len(e) != 0 {
		t.Errorf("evicted before the refusal: %v", e)
	}
}

// A node that is not cordoned is not drained: new pods would land on it.
func TestAnUncordonedNodeIsNotDrained(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false), pod("default", "w", "worker-1", ctrl("ReplicaSet", "apps/v1", "w")))
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); !errors.Is(err, ErrNotCordoned) {
		t.Errorf("a drain of a schedulable node: %v", err)
	}
	if e := c.evictions(); len(e) != 0 {
		t.Errorf("evicted: %v", e)
	}
	if err := newNodes(t, c).Drain(context.Background(), machine, 0, upgrade.DrainWait{}); !errors.Is(err, ErrNoTimeout) {
		t.Errorf("a drain without a bound: %v", err)
	}
}

// No error carries what the API server said.
func TestNoErrorCarriesTheAPIText(t *testing.T) {
	const on = "worker-1"
	ctx := context.Background()
	web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), web)
	c.evictErr = apierrors.NewBadRequest(marker)
	err := newNodes(t, c).Drain(ctx, machine, time.Minute, upgrade.DrainWait{})
	if !errors.Is(err, ErrEvict) || strings.Contains(err.Error(), marker) {
		t.Errorf("a refused eviction: %v", err)
	}
	// A server in trouble is asked again, and the drain ends stalled.
	c.evictErr = apierrors.NewInternalError(errors.New(marker))
	err = newNodes(t, c).Drain(ctx, machine, 50*time.Millisecond, upgrade.DrainWait{})
	if !errors.Is(err, ErrDrainStalled) || strings.Contains(err.Error(), marker) {
		t.Errorf("an eviction the server failed: %v", err)
	}
	fail := newCluster(t, node(on, "10.0.1.11", true))
	fail.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, on, errors.New(marker))
	})
	n := newNodes(t, fail)
	_, _, e1 := n.Cordon(ctx, machine)
	e2 := n.Uncordon(ctx, machine, uidOf(on))
	_, e3 := n.Ready(ctx, machine)
	e4 := n.Drain(ctx, machine, time.Minute, upgrade.DrainWait{})
	for i, e := range []error{e1, e2, e3, e4} {
		if e == nil || strings.Contains(e.Error(), marker) {
			t.Errorf("call %d: %v", i+1, e)
		}
	}
}

// Roles reads a Node's taints by its address, each key with every effect
// it has; no Node at the address is an error.
func TestRolesReadsTheTaintsOfTheNodeAtAnAddress(t *testing.T) {
	cp := node("cp-1", "10.0.0.10", false)
	cp.Spec.Taints = []corev1.Taint{
		{Key: "a", Value: "v", Effect: corev1.TaintEffectNoSchedule},
		{Key: "a", Effect: corev1.TaintEffectNoExecute},
		{Key: "b", Value: "w", Effect: corev1.TaintEffectPreferNoSchedule},
	}
	other := node("worker-1", "10.0.1.11", false)
	other.Spec.Taints = []corev1.Taint{{Key: "c", Effect: corev1.TaintEffectNoSchedule}}
	r, err := NewRoles(newCluster(t, cp, other))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Taints(context.Background(), "10.0.0.10")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]Taint{"a": {{"v", "NoSchedule"}, {"", "NoExecute"}}, "b": {{"w", "PreferNoSchedule"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the taints are %v, want %v", got, want)
	}
	if _, err := r.Taints(context.Background(), "10.0.0.99"); err == nil {
		t.Error("an address of no Node gave taints")
	}
}
