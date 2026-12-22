package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// labelled is a node with labels: kubernetes.io/hostname is its name, as
// the kubelet sets it.
func labelled(name, ip string, extra map[string]string) *corev1.Node {
	n := node(name, ip, false)
	n.Labels = map[string]string{"kubernetes.io/hostname": name}
	for k, v := range extra {
		n.Labels[k] = v
	}
	return n
}

// volume is a bound PersistentVolume for ns/claim whose required node
// affinity is key In values; no values gives it no affinity.
func volume(name, ns, claim, key string, values ...string) *corev1.PersistentVolume {
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.PersistentVolumeSpec{ClaimRef: &corev1.ObjectReference{Namespace: ns, Name: claim}},
		Status:     corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
	if len(values) > 0 {
		pv.Spec.NodeAffinity = &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: key, Operator: corev1.NodeSelectorOpIn, Values: values}},
		}}}}
	}
	return pv
}

func claim(ns, name, pv string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: pv},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
}

func withClaim(p *corev1.Pod, claim string) *corev1.Pod {
	p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}})
	return p
}

func pinsText(t *testing.T, n *Nodes) string {
	t.Helper()
	got, err := n.ClusterPinned(context.Background())
	if err != nil {
		t.Fatalf("ClusterPinned: %v", err)
	}
	var b strings.Builder
	for _, pn := range got {
		fmt.Fprintf(&b, "%v:", pn.Addresses)
		for _, p := range pn.Pins {
			fmt.Fprintf(&b, " %s/%s(%s,%s %s)", p.Namespace, p.Name, p.Claim, p.ControllerKind, p.ControllerName)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func TestAPodIsPinnedOnlyWhenItsVolumeFitsItsNodeAlone(t *testing.T) {
	sts := ctrl("StatefulSet", "apps/v1", "nats")
	ds := ctrl("DaemonSet", "apps/v1", "logs")
	done := withClaim(pod("db", "job-1", "w1", ctrl("Job", "batch/v1", "job")), "job-data")
	done.Status.Phase = corev1.PodSucceeded
	going := withClaim(pod("db", "pg-going", "w1", sts), "pg-going")
	now := metav1.Now()
	going.DeletionTimestamp = &now
	eph := pod("db", "cache-0", "w2", sts)
	eph.Spec.Volumes = []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}}}
	cp := labelled("cp1", "10.0.1.21", map[string]string{"zone": "c"})
	cp.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
	tolerant := withClaim(pod("kv", "kv-1", "w3", ctrl("StatefulSet", "apps/v1", "kv")), "data-kv-1")
	tolerant.Spec.Tolerations = []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	byField := volume("pv-field", "kv", "data-kv-2", "")
	byField.Spec.NodeAffinity = &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
		MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"w1"}}},
	}}}}
	c := newCluster(t,
		labelled("w1", "10.0.1.11", map[string]string{"zone": "a", "local.io/node": "disk-1"}),
		labelled("w2", "10.0.1.12", map[string]string{"zone": "a", "local.io/node": "disk-2"}),
		labelled("w3", "10.0.1.13", map[string]string{"zone": "c"}),
		// local-path's default key: pinned to w1.
		volume("pv-nats-0", "nats", "js-nats-0", "kubernetes.io/hostname", "w1"),
		claim("nats", "js-nats-0", "pv-nats-0"),
		withClaim(pod("nats", "nats-0", "w1", sts), "js-nats-0"),
		// A key of its own (local-path's nodeAffinityKey, a CSI driver's).
		volume("pv-nats-1", "nats", "js-nats-1", "local.io/node", "disk-1"),
		claim("nats", "js-nats-1", "pv-nats-1"),
		withClaim(pod("nats", "nats-1", "w1", sts), "js-nats-1"),
		// A zone: two nodes fit it, the pod can move.
		volume("pv-zonal", "web", "zonal", "zone", "a"),
		claim("web", "zonal", "pv-zonal"),
		withClaim(pod("web", "web-0", "w1", ctrl("StatefulSet", "apps/v1", "web")), "zonal"),
		// The same on the other node the zone has, whichever is matched last.
		volume("pv-zonal-2", "web", "zonal-2", "zone", "a"),
		claim("web", "zonal-2", "pv-zonal-2"),
		withClaim(pod("web", "web-2", "w2", ctrl("StatefulSet", "apps/v1", "web")), "zonal-2"),
		// No affinity (a shared filesystem): it can move.
		volume("pv-shared", "web", "shared", ""),
		claim("web", "shared", "pv-shared"),
		withClaim(pod("web", "web-1", "w2", ctrl("StatefulSet", "apps/v1", "web")), "shared"),
		// The volume names a claim that is now bound to another volume.
		volume("pv-old", "db", "pg-0", "kubernetes.io/hostname", "w2"),
		volume("pv-new", "db", "pg-0-new", "kubernetes.io/hostname", "w3"),
		claim("db", "pg-0", "pv-other"),
		withClaim(pod("db", "pg-0", "w2", sts), "pg-0"),
		// Pinned to w2 but the pod runs on w3: not this node's pin.
		volume("pv-moved", "db", "pg-1", "kubernetes.io/hostname", "w2"),
		claim("db", "pg-1", "pv-moved"),
		withClaim(pod("db", "pg-1", "w3", sts), "pg-1"),
		// A DaemonSet's pod, a finished pod and one being deleted: no
		// drain evicts the first, the others are not waiting for anything.
		volume("pv-logs", "db", "logs", "kubernetes.io/hostname", "w1"),
		claim("db", "logs", "pv-logs"),
		withClaim(pod("db", "logs-x", "w1", ds), "logs"),
		volume("pv-job", "db", "job-data", "kubernetes.io/hostname", "w1"),
		claim("db", "job-data", "pv-job"),
		done,
		volume("pv-going", "db", "pg-going", "kubernetes.io/hostname", "w1"),
		claim("db", "pg-going", "pv-going"),
		going,
		// A generic ephemeral volume: its claim goes with the pod, and the
		// pod made again gets a new one, which may bind anywhere.
		volume("pv-eph", "db", "cache-0-scratch", "kubernetes.io/hostname", "w2"),
		claim("db", "cache-0-scratch", "pv-eph"),
		eph,
		// A zone whose other node is a control plane that keeps pods off:
		// the pod can go nowhere else. One that tolerates the taint can.
		cp,
		volume("pv-zone-c", "kv", "data-kv-0", "zone", "c"),
		claim("kv", "data-kv-0", "pv-zone-c"),
		withClaim(pod("kv", "kv-0", "w3", ctrl("StatefulSet", "apps/v1", "kv")), "data-kv-0"),
		volume("pv-zone-c-2", "kv", "data-kv-1", "zone", "c"),
		claim("kv", "data-kv-1", "pv-zone-c-2"),
		tolerant,
		// matchFields is no part of a volume's match (the scheduler and
		// the kubelet match labels only): it fits every node.
		byField,
		claim("kv", "data-kv-2", "pv-field"),
		withClaim(pod("kv", "kv-2", "w1", ctrl("StatefulSet", "apps/v1", "kv")), "data-kv-2"),
		// Two volumes name one claim: the claim's own volume decides.
		volume("pv-a", "kv", "data-kv-3", "kubernetes.io/hostname", "w2"),
		volume("pv-b", "kv", "data-kv-3", "kubernetes.io/hostname", "w1"),
		claim("kv", "data-kv-3", "pv-a"),
		withClaim(pod("kv", "kv-3", "w2", ctrl("StatefulSet", "apps/v1", "kv")), "data-kv-3"),
	)
	got := pinsText(t, newNodes(t, c))
	want := "[10.0.1.11]: nats/nats-0(js-nats-0,StatefulSet nats) nats/nats-1(js-nats-1,StatefulSet nats)\n" +
		"[10.0.1.12]: kv/kv-3(data-kv-3,StatefulSet kv)\n" +
		"[10.0.1.13]: kv/kv-0(data-kv-0,StatefulSet kv)\n"
	if got != want {
		t.Fatalf("pinned pods:\n%s\nwant:\n%s", got, want)
	}
}

func TestNoPinnedVolumeReadsNoClaimOrPod(t *testing.T) {
	c := newCluster(t, labelled("w1", "10.0.1.11", nil), labelled("w2", "10.0.1.12", nil),
		volume("pv-zonal", "web", "zonal", "kubernetes.io/hostname", "w1", "w2"),
		claim("web", "zonal", "pv-zonal"))
	got := pinsText(t, newNodes(t, c))
	if got != "" {
		t.Fatalf("pinned pods: %q", got)
	}
	for _, a := range c.Actions() {
		if a.GetVerb() == "list" && (a.GetResource().Resource == "persistentvolumeclaims" || a.GetResource().Resource == "pods") {
			t.Fatalf("read %s with no pinned volume", a.GetResource().Resource)
		}
	}
}

func TestPinnedPodsWithoutTheRightAreSaidSo(t *testing.T) {
	for _, res := range []string{"persistentvolumes", "persistentvolumeclaims", "nodes", "pods"} {
		t.Run(res, func(t *testing.T) {
			c := newCluster(t, labelled("w1", "10.0.1.11", nil),
				volume("pv-0", "db", "pg-0", "kubernetes.io/hostname", "w1"), claim("db", "pg-0", "pv-0"),
				withClaim(pod("db", "pg-0", "w1", ctrl("StatefulSet", "apps/v1", "pg")), "pg-0"))
			c.PrependReactor("list", res, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: res}, "", errors.New(marker))
			})
			_, err := newNodes(t, c).ClusterPinned(context.Background())
			if !errors.Is(err, ErrVolumesForbidden) || strings.Contains(err.Error(), marker) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// A drain a budget holds names, besides the held pods, the pods it
// evicted whose volume only its node can mount: made again, they wait for
// the node. Not a pod it evicted whose volume another node could mount,
// nor the held pod itself, nor a pinned pod of another node.
func TestAHeldDrainNamesTheEvictedPodsWaitingForItsNode(t *testing.T) {
	const on = "w1"
	sts := ctrl("StatefulSet", "apps/v1", "kv")
	w1 := labelled(on, "10.0.1.11", map[string]string{"zone": "a"})
	w1.Spec.Unschedulable = true
	held := withClaim(pod("kv", "kv-1", on, sts), "data-kv-1")
	held.Labels = map[string]string{"app": "kv"}
	doneJob := withClaim(pod("kv", "backup-1", on, ctrl("Job", "batch/v1", "backup")), "data-job")
	doneJob.Status.Phase = corev1.PodSucceeded
	cordonedW4 := labelled("w4", "10.0.1.14", map[string]string{"rack": "r1"})
	cordonedW4.Spec.Unschedulable = true
	cordonedW4.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}}
	w1.Labels["rack"] = "r1"
	ready(held)
	c := newCluster(t, w1,
		pdb("kv", "kv", map[string]string{"app": "kv"}, 0, 2, 2, 3),
		labelled("w2", "10.0.1.12", map[string]string{"zone": "a"}),
		volume("pv-kv-0", "kv", "data-kv-0", "kubernetes.io/hostname", on),
		claim("kv", "data-kv-0", "pv-kv-0"),
		withClaim(pod("kv", "kv-0", on, sts), "data-kv-0"),
		volume("pv-kv-1", "kv", "data-kv-1", "kubernetes.io/hostname", on),
		claim("kv", "data-kv-1", "pv-kv-1"),
		held,
		// zone a: w1 and w2 could both mount it.
		volume("pv-zonal", "kv", "data-zonal", "zone", "a"),
		claim("kv", "data-zonal", "pv-zonal"),
		withClaim(pod("kv", "kv-zonal", on, sts), "data-zonal"),
		pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7")),
		// A finished Job pod on a w1-only volume: nothing makes it again.
		volume("pv-job", "kv", "data-job", "kubernetes.io/hostname", on),
		claim("kv", "data-job", "pv-job"),
		doneJob,
		// rack r1: w1 and w4, which a cordon of the same run keeps off for now.
		cordonedW4,
		volume("pv-rack", "kv", "data-rack", "rack", "r1"),
		claim("kv", "data-rack", "pv-rack"),
		withClaim(pod("kv", "kv-rack", on, sts), "data-rack"),
		volume("pv-kv-9", "kv", "data-kv-9", "kubernetes.io/hostname", "w2"),
		claim("kv", "data-kv-9", "pv-kv-9"),
		withClaim(pod("kv", "kv-9", "w2", sts), "data-kv-9"),
	)
	c.budget["kv/kv-1"] = true
	err := newNodes(t, c).Drain(context.Background(), machine, 300*time.Millisecond, upgrade.DrainWait{})
	var h *upgrade.DrainHeld
	if !errors.As(err, &h) {
		t.Fatalf("a drain a budget holds: %v", err)
	}
	if len(h.Holds) != 1 || h.Holds[0].Name != "kv-1" {
		t.Errorf("holds %+v, want kv/kv-1", h.Holds)
	}
	var got []string
	for _, p := range h.Waiting {
		got = append(got, fmt.Sprintf("%s/%s(%s,%s %s)", p.Namespace, p.Name, p.Claim, p.ControllerKind, p.ControllerName))
	}
	if s := strings.Join(got, " "); s != "kv/kv-0(data-kv-0,StatefulSet kv)" {
		t.Errorf("waiting %q, want only kv/kv-0", s)
	}
}

// Without the right to read volumes a held drain still names its held
// pods, and none waiting.
func TestAHeldDrainWithoutTheVolumesRightStillNamesItsHolds(t *testing.T) {
	const on = "w1"
	w1 := labelled(on, "10.0.1.11", nil)
	w1.Spec.Unschedulable = true
	sts := ctrl("StatefulSet", "apps/v1", "kv")
	kv1 := ready(pod("kv", "kv-1", on, sts))
	kv1.Labels = map[string]string{"app": "kv"}
	c := newCluster(t, w1,
		pdb("kv", "kv", map[string]string{"app": "kv"}, 0, 2, 2, 3),
		withClaim(pod("kv", "kv-0", on, sts), "data-kv-0"),
		kv1,
	)
	c.budget["kv/kv-1"] = true
	c.PrependReactor("list", "persistentvolumes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumes"}, "", errors.New("no"))
	})
	err := newNodes(t, c).Drain(context.Background(), machine, 300*time.Millisecond, upgrade.DrainWait{})
	var h *upgrade.DrainHeld
	if !errors.As(err, &h) {
		t.Fatalf("a drain a budget holds: %v", err)
	}
	if len(h.Holds) != 1 || len(h.Waiting) != 0 {
		t.Errorf("holds %+v waiting %+v", h.Holds, h.Waiting)
	}
}
