package nodes

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// deletes records every pod delete the fake API was asked, with its
// options, and holds a delete to its UID precondition as the API server
// does.
func (c *cluster) deletes() *[]metav1.DeleteOptions {
	var got []metav1.DeleteOptions
	names := []string{}
	c.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		da := a.(k8stesting.DeleteAction)
		opts := da.GetDeleteOptions()
		c.mu.Lock()
		got = append(got, opts)
		names = append(names, da.GetNamespace()+"/"+da.GetName())
		c.mu.Unlock()
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
		obj, err := c.Tracker().Get(gvr, da.GetNamespace(), da.GetName())
		if err != nil {
			return true, nil, apierrors.NewNotFound(gvr.GroupResource(), da.GetName())
		}
		if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != obj.(*corev1.Pod).UID {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), da.GetName(), errors.New("the UID in the precondition does not match"))
		}
		return true, nil, c.Tracker().Delete(gvr, da.GetNamespace(), da.GetName())
	})
	c.deleted = &names
	return &got
}

func ready(p *corev1.Pod) *corev1.Pod {
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return p
}

func pdb(ns, name string, match map[string]string, allowed, healthy, desired, expected int32) *policyv1.PodDisruptionBudget {
	one := intstr.FromInt32(1)
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 1},
		Spec:       policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: &metav1.LabelSelector{MatchLabels: match}},
		Status: policyv1.PodDisruptionBudgetStatus{
			ObservedGeneration: 1, DisruptionsAllowed: allowed,
			CurrentHealthy: healthy, DesiredHealthy: desired, ExpectedPods: expected,
		},
	}
}

// A pod picked by its namespace, name and UID is deleted past its budget,
// with a precondition on its UID and its own grace period; a held pod
// nobody picked is only evicted, and a pick that names another pod, or the
// same pod under another UID, deletes nothing.
func TestOnlyAPickedPodIsDeletedAndByItsUID(t *testing.T) {
	const on = "worker-1"
	rs := ctrl("ReplicaSet", "apps/v1", "istiod-6f7")
	istiod := pod("istio-system", "istiod-6f7-12345", on, rs)
	grace := int64(45)
	istiod.Spec.TerminationGracePeriodSeconds = &grace
	other := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), istiod, other)
	c.budget["istio-system/istiod-6f7-12345"] = true
	c.budget["default/web-6f7-12345"] = true
	opts := c.deletes()
	picks := []upgrade.PodPick{
		{Namespace: "istio-system", Name: "istiod-6f7-12345", UID: string(istiod.UID)},
		// The web pod's name under a UID that is not its own.
		{Namespace: "default", Name: "web-6f7-12345", UID: "0000aaaa-0000-4000-8000-000000000001"},
		// The web pod's UID under another name.
		{Namespace: "default", Name: "web-6f7-99999", UID: string(other.UID)},
	}
	err := newNodes(t, c).Drain(context.Background(), machine, 300*time.Millisecond, upgrade.DrainWait{Picks: func() []upgrade.PodPick { return picks }})
	if err == nil {
		t.Fatal("the drain ended although the web pod's budget held it")
	}
	if got := strings.Join(*c.deleted, " "); got != "istio-system/istiod-6f7-12345" {
		t.Fatalf("deleted %q, want only istio-system/istiod-6f7-12345", got)
	}
	o := (*opts)[0]
	if o.Preconditions == nil || o.Preconditions.UID == nil || *o.Preconditions.UID != istiod.UID {
		t.Errorf("the delete carried no precondition on the pod's UID: %+v", o.Preconditions)
	}
	if o.GracePeriodSeconds != nil {
		t.Errorf("the delete set a grace period of %d, not the pod's own", *o.GracePeriodSeconds)
	}
	if o.PropagationPolicy != nil {
		t.Errorf("the delete set a propagation policy: %v", *o.PropagationPolicy)
	}
	if _, err := c.CoreV1().Pods("default").Get(context.Background(), "web-6f7-12345", metav1.GetOptions{}); err != nil {
		t.Errorf("the web pod is gone: %v", err)
	}
	for _, e := range c.evictions() {
		if e == "istio-system/istiod-6f7-12345" {
			t.Error("the picked pod was evicted, not deleted")
		}
	}
}

// A pick of a pod on another node deletes nothing there.
func TestAPickOfAPodOnAnotherNodeDeletesNothing(t *testing.T) {
	const on = "worker-1"
	there := pod("istio-system", "istiod-6f7-12345", "worker-2", ctrl("ReplicaSet", "apps/v1", "istiod-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), node("worker-2", "10.0.1.12", true), there)
	_ = c.deletes()
	picks := []upgrade.PodPick{{Namespace: there.Namespace, Name: there.Name, UID: string(there.UID)}}
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{Picks: func() []upgrade.PodPick { return picks }}); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(*c.deleted) != 0 {
		t.Errorf("deleted %v on another node", *c.deleted)
	}
}

// Without picks the drain deletes nothing, also a pod a budget holds.
func TestWithoutPicksNothingIsDeleted(t *testing.T) {
	const on = "worker-1"
	istiod := pod("istio-system", "istiod-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "istiod-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), istiod)
	c.budget["istio-system/istiod-6f7-12345"] = true
	_ = c.deletes()
	if err := newNodes(t, c).Drain(context.Background(), machine, 100*time.Millisecond, upgrade.DrainWait{}); err == nil {
		t.Fatal("the drain ended although a budget held it")
	}
	if len(*c.deleted) != 0 {
		t.Errorf("deleted %v without a pick", *c.deleted)
	}
}

// Holds names the pods of this node only, with the one budget's counts,
// and a pod two budgets select as held always.
func TestHoldsNamesThisNodesPodsAndTheirBudgets(t *testing.T) {
	const on = "worker-1"
	lbl := func(p *corev1.Pod, k, v string) *corev1.Pod { p.Labels = map[string]string{k: v}; return p }
	istiod := ready(lbl(pod("istio-system", "istiod-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "istiod-6f7")), "app", "istiod"))
	istiod.Labels["pod-template-hash"] = "6f7"
	elsewhere := ready(lbl(pod("istio-system", "istiod-6f7-99999", "worker-2", ctrl("ReplicaSet", "apps/v1", "istiod-6f7")), "app", "istiod"))
	free := ready(lbl(pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7")), "app", "web"))
	twice := ready(lbl(pod("db", "pg-0", on, ctrl("StatefulSet", "apps/v1", "pg")), "app", "pg"))
	c := newCluster(t, node(on, "10.0.1.11", true), node("worker-2", "10.0.1.12", false), istiod, elsewhere, free, twice,
		pdb("istio-system", "istiod", map[string]string{"app": "istiod"}, 0, 1, 1, 1),
		// The same labels in another namespace select nothing here.
		pdb("default", "istiod", map[string]string{"app": "istiod"}, 0, 1, 1, 1),
		pdb("default", "web", map[string]string{"app": "web"}, 1, 2, 1, 2),
		pdb("db", "pg-a", map[string]string{"app": "pg"}, 1, 3, 2, 3),
		pdb("db", "pg-b", map[string]string{"app": "pg"}, 1, 3, 2, 3),
	)
	got, err := newNodes(t, c).Holds(context.Background(), machine)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("holds %+v, want db/pg-0 and istio-system/istiod-6f7-12345", got)
	}
	pg, is := got[0], got[1]
	if pg.Namespace+"/"+pg.Name != "db/pg-0" || !pg.Always || strings.Join(pg.Budgets, ",") != "pg-a,pg-b" {
		t.Errorf("the pod two budgets select: %+v", pg)
	}
	if is.Namespace+"/"+is.Name != "istio-system/istiod-6f7-12345" || is.UID != string(istiod.UID) {
		t.Errorf("the held pod: %+v", is)
	}
	if strings.Join(is.Budgets, ",") != "istiod" || is.Allowed != 0 || is.CurrentHealthy != 1 || is.DesiredHealthy != 1 || is.Expected != 1 || !is.Always {
		t.Errorf("the budget's counts: %+v", is)
	}
	if is.ControllerKind != "Deployment" || is.ControllerName != "istiod" {
		t.Errorf("the controller: %s %s", is.ControllerKind, is.ControllerName)
	}
}

// ClusterHolds names the held pods of every node, by the node's address,
// and reads only the namespaces where a budget may hold one.
func TestClusterHoldsNamesTheHeldPodsByNodeAddress(t *testing.T) {
	lbl := func(p *corev1.Pod, k, v string) *corev1.Pod { p.Labels = map[string]string{k: v}; return p }
	one := ready(lbl(pod("istio-system", "istiod-a", "worker-1", ctrl("StatefulSet", "apps/v1", "istiod")), "app", "istiod"))
	two := ready(lbl(pod("db", "pg-0", "worker-2", ctrl("StatefulSet", "apps/v1", "pg")), "app", "pg"))
	free := ready(lbl(pod("default", "web-1", "worker-1", nil), "app", "web"))
	c := newCluster(t, node("worker-1", "10.0.1.11", false), node("worker-2", "10.0.1.12", false), one, two, free,
		pdb("istio-system", "istiod", map[string]string{"app": "istiod"}, 0, 1, 1, 1),
		pdb("db", "pg-a", map[string]string{"app": "pg"}, 1, 3, 2, 3),
		pdb("db", "pg-b", map[string]string{"app": "pg"}, 1, 3, 2, 3),
		// Allows one: its namespace is not read.
		pdb("default", "web", map[string]string{"app": "web"}, 1, 2, 1, 2),
	)
	got, err := newNodes(t, c).ClusterHolds(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || strings.Join(got[0].Addresses, ",") != "10.0.1.11" || len(got[0].Holds) != 1 || strings.Join(got[1].Addresses, ",") != "10.0.1.12" || len(got[1].Holds) != 1 {
		t.Fatalf("holds %+v", got)
	}
	if h := got[0].Holds[0]; h.Namespace+"/"+h.Name != "istio-system/istiod-a" || h.UID != string(one.UID) || !h.Always {
		t.Errorf("worker-1: %+v", h)
	}
	if h := got[1].Holds[0]; h.Namespace+"/"+h.Name != "db/pg-0" || strings.Join(h.Budgets, ",") != "pg-a,pg-b" {
		t.Errorf("worker-2: %+v", h)
	}
	for _, a := range c.Actions() {
		if a.GetVerb() == "list" && a.GetResource().Resource == "pods" && a.GetNamespace() == "default" {
			t.Errorf("the pods of a namespace whose budgets all allow a disruption were listed")
		}
	}
}

// Without a budget that may hold, nothing but the budgets is read.
func TestClusterHoldsWithoutAHoldReadsOnlyTheBudgets(t *testing.T) {
	c := newCluster(t, node("worker-1", "10.0.1.11", false), pdb("default", "web", map[string]string{"app": "web"}, 1, 2, 1, 2))
	got, err := newNodes(t, c).ClusterHolds(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("holds %+v %v", got, err)
	}
	for _, a := range c.Actions() {
		if a.GetResource().Resource != "poddisruptionbudgets" {
			t.Errorf("read %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// A pod picked while the drain waits for it is deleted at the next round,
// and said once; the pick is read again each round.
func TestAPodPickedDuringTheDrainIsDeletedAtTheNextRound(t *testing.T) {
	const on = "worker-1"
	istiod := pod("istio-system", "istiod-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "istiod-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), istiod)
	c.budget["istio-system/istiod-6f7-12345"] = true
	_ = c.deletes()
	n := newNodes(t, c)
	rounds := 0
	n.cfg.Sleep = func(ctx context.Context, _ time.Duration) error { rounds++; return ctx.Err() }
	pick := upgrade.PodPick{Namespace: istiod.Namespace, Name: istiod.Name, UID: string(istiod.UID)}
	var deleted []upgrade.PodPick
	err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{
		Picks: func() []upgrade.PodPick {
			if rounds < 3 {
				return nil
			}
			return []upgrade.PodPick{pick}
		},
		Deleted: func(p upgrade.PodPick) { deleted = append(deleted, p) }})
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(*c.deleted) != 1 || len(deleted) != 1 || deleted[0] != pick || rounds != 4 {
		t.Errorf("deleted %v, said %v, after %d rounds", *c.deleted, deleted, rounds)
	}
}

// A deletion the API did not take is not said to have happened: it is asked
// again, and the pod holds the drain to its bound.
func TestADeletionOfAPickedPodNotTakenIsNotSaid(t *testing.T) {
	const on = "worker-1"
	istiod := pod("istio-system", "istiod-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "istiod-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), istiod)
	c.budget["istio-system/istiod-6f7-12345"] = true
	asked := 0
	c.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		asked++
		return true, nil, apierrors.NewServiceUnavailable("the API server is going down")
	})
	said := 0
	err := newNodes(t, c).Drain(context.Background(), machine, 200*time.Millisecond, upgrade.DrainWait{
		Picks: func() []upgrade.PodPick {
			return []upgrade.PodPick{{Namespace: istiod.Namespace, Name: istiod.Name, UID: string(istiod.UID)}}
		},
		Deleted: func(upgrade.PodPick) { said++ }})
	if err == nil || asked < 2 || said != 0 {
		t.Errorf("drain: %v; asked %d times, said deleted %d times", err, asked, said)
	}
}
