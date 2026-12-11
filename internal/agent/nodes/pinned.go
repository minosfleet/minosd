package nodes

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	volumehelpers "k8s.io/component-helpers/storage/volume"
	"k8s.io/klog/v2"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// The pods a drain cannot move. A pod is pinned to its node when a claim of
// it is bound to a PersistentVolume whose required node affinity fits that
// node and no other Node the pod could be placed on: the scheduler places
// the pod made again after an eviction only there, so it waits Pending
// while the node is cordoned, and a disruption budget that counts it may
// then hold the drain of its other pods there. Neither the volume's source,
// its provisioner nor one label key says it (local-path's key is a
// StorageClass parameter, a shared filesystem has no affinity, CSI drivers
// use their own keys): the affinity is matched against every Node's labels
// with the matcher the scheduler and the kubelet use for volumes
// (CheckNodeAffinity), and a Node with a NoSchedule or NoExecute taint the
// pod does not tolerate (a control plane in the volume's zone) is no place
// the pod could go; a cordon's own taint does not count (keepsOff). A generic ephemeral volume never pins: its claim goes
// with the pod, and the pod made again gets a new one. Read on the manage
// ClusterRole's list of PersistentVolumes, PersistentVolumeClaims, Nodes
// and Pods, whole objects into memory for the pass; only names leave.

// ErrVolumesForbidden is a listing of volumes, claims, nodes or pods the
// API refused for want of the right (a manage mode switched on by an
// earlier release: minosctl manage on again).
var ErrVolumesForbidden = errors.New("nodes: the Kubernetes API refused the listing of volumes, claims or pods: the agent's account lacks the right")

// ErrTooManyVolumes: the cluster had more volumes, or more claims or pods
// in the namespaces of pinned claims, than one reading takes.
var ErrTooManyVolumes = errors.New("nodes: too many volumes or pods to read at once")

// maxVolumes is the most PersistentVolumes, and separately the most claims
// and pods, ClusterPinned reads; past it the reading fails.
const maxVolumes = 20_000

// PinnedNode is a node with its pinned pods, by every InternalIP of the
// node, sorted.
type PinnedNode struct {
	Addresses []string
	Pins      []upgrade.Pin
}

// ClusterPinned reads the pinned pods of every node, those a drain would
// evict (as Holds reads them: not the agent's own, no DaemonSet or mirror
// pod, not finished, not being deleted), sorted by node name and, within a
// node, by namespace and name; every pod of a node, uncut.
func (n *Nodes) ClusterPinned(ctx context.Context) ([]PinnedNode, error) {
	rd, err := n.readPins(ctx, nil)
	if err != nil || rd == nil {
		return nil, err
	}
	byNode := map[string][]upgrade.Pin{}
	pods := 0
	for _, ns := range rd.namespaces() {
		next := ""
		for {
			list, err := n.cfg.Client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: holdPage, Continue: next})
			if err != nil {
				return nil, volumesError(ctx, err)
			}
			if pods += len(list.Items); pods > maxVolumes {
				return nil, ErrTooManyVolumes
			}
			for i := range list.Items {
				p := &list.Items[i]
				if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
					continue
				}
				if pin, ok := n.pinOf(p, rd.bound[ns], rd.byName); ok {
					byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], pin)
				}
			}
			if next = list.Continue; next == "" {
				break
			}
		}
	}
	if len(byNode) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(byNode))
	for name := range byNode {
		names = append(names, name)
	}
	sort.Strings(names)
	addrs := internalIPs(rd.nodes)
	out := make([]PinnedNode, 0, len(names))
	for _, name := range names {
		pins := byNode[name]
		sortPins(pins)
		out = append(out, PinnedNode{Addresses: addrs[name], Pins: pins})
	}
	return out, nil
}

// pinsOf are the pins of pods the caller holds (a drain's pods, which may
// be gone from the API since): each pod whose claim is bound to a volume
// its node alone could mount, read now, sorted by namespace and name.
func (n *Nodes) pinsOf(ctx context.Context, pods []*corev1.Pod) ([]upgrade.Pin, error) {
	if len(pods) == 0 {
		return nil, nil
	}
	only := map[string]bool{}
	for _, p := range pods {
		only[p.Namespace] = true
	}
	rd, err := n.readPins(ctx, only)
	if err != nil || rd == nil {
		return nil, err
	}
	var out []upgrade.Pin
	for _, p := range pods {
		if pin, ok := n.pinOf(p, rd.bound[p.Namespace], rd.byName); ok {
			out = append(out, pin)
		}
	}
	sortPins(out)
	return out, nil
}

// pinReading is what decides whether a pod is pinned: the claims bound to
// a volume that fits at most one Node without a taint that keeps pods off,
// by namespace and claim name, each with the Nodes its volume fits; and the
// Nodes.
type pinReading struct {
	bound  map[string]map[string][]string
	byName map[string]*corev1.Node
	nodes  []corev1.Node
}

// namespaces are the namespaces with a bound claim, sorted.
func (rd *pinReading) namespaces() []string {
	out := make([]string, 0, len(rd.bound))
	for ns := range rd.bound {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// readPins reads the volumes, the Nodes and the claims of the namespaces
// of such volumes (of only, when it is not nil): nil when no volume could
// pin a pod there.
func (n *Nodes) readPins(ctx context.Context, only map[string]bool) (*pinReading, error) {
	// Volumes first: a cluster with no bound volume that has a required
	// node affinity is read with one listing.
	var vols []*corev1.PersistentVolume
	read, next := 0, ""
	for {
		list, err := n.cfg.Client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{Limit: holdPage, Continue: next})
		if err != nil {
			return nil, volumesError(ctx, err)
		}
		if read += len(list.Items); read > maxVolumes {
			return nil, ErrTooManyVolumes
		}
		for i := range list.Items {
			pv := &list.Items[i]
			ref := pv.Spec.ClaimRef
			if pv.Status.Phase != corev1.VolumeBound || ref == nil || ref.Namespace == "" || ref.Name == "" || pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
				continue
			}
			if only != nil && !only[ref.Namespace] {
				continue
			}
			vols = append(vols, slimVolume(pv))
		}
		if next = list.Continue; next == "" {
			break
		}
	}
	if len(vols) == 0 {
		return nil, nil
	}
	nodes, err := n.cfg.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, volumesError(ctx, err)
	}
	rd := &pinReading{bound: map[string]map[string][]string{}, byName: map[string]*corev1.Node{}, nodes: nodes.Items}
	for i := range nodes.Items {
		rd.byName[nodes.Items[i].Name] = &nodes.Items[i]
	}
	// volume name -> the Nodes its affinity fits, of the volumes that fit
	// at most one Node without a taint that keeps pods off: on any other
	// some pod could go, whatever it tolerates. refOf is the claim each
	// such volume names; claimed are those claims by namespace, the only
	// namespaces read further.
	fitsOf := map[string][]string{}
	refOf := map[string]*corev1.ObjectReference{}
	claimed := map[string]bool{}
	for _, pv := range vols {
		open := 0
		var fits []string
		for i := range nodes.Items {
			nd := &nodes.Items[i]
			if volumehelpers.CheckNodeAffinity(pv, nd.Labels) != nil {
				continue
			}
			fits = append(fits, nd.Name)
			if !keepsPodsOff(nd) {
				open++
			}
		}
		if len(fits) == 0 || open > 1 {
			continue
		}
		fitsOf[pv.Name], refOf[pv.Name] = fits, pv.Spec.ClaimRef
		claimed[pv.Spec.ClaimRef.Namespace] = true
	}
	nss := make([]string, 0, len(claimed))
	for ns := range claimed {
		nss = append(nss, ns)
	}
	sort.Strings(nss)
	claims := 0
	for _, ns := range nss {
		// A claim counts by the volume it is bound to, and only when that
		// volume names it back: a volume's claimRef can outlive its claim.
		bound := map[string][]string{}
		next := ""
		for {
			list, err := n.cfg.Client.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{Limit: holdPage, Continue: next})
			if err != nil {
				return nil, volumesError(ctx, err)
			}
			if claims += len(list.Items); claims > maxVolumes {
				return nil, ErrTooManyVolumes
			}
			for i := range list.Items {
				c := &list.Items[i]
				fits, ok := fitsOf[c.Spec.VolumeName]
				if !ok || c.Status.Phase != corev1.ClaimBound {
					continue
				}
				if ref := refOf[c.Spec.VolumeName]; ref.Namespace == ns && ref.Name == c.Name && (ref.UID == "" || ref.UID == c.UID) {
					bound[c.Name] = fits
				}
			}
			if next = list.Continue; next == "" {
				break
			}
		}
		if len(bound) > 0 {
			rd.bound[ns] = bound
		}
	}
	if len(rd.bound) == 0 {
		return nil, nil
	}
	return rd, nil
}

// sortPins sorts pins by namespace and name.
func sortPins(pins []upgrade.Pin) {
	sort.Slice(pins, func(i, j int) bool {
		if pins[i].Namespace != pins[j].Namespace {
			return pins[i].Namespace < pins[j].Namespace
		}
		return pins[i].Name < pins[j].Name
	})
}

// slimVolume keeps of a volume what the reading needs: its name, its claim
// reference and its node affinity.
func slimVolume(pv *corev1.PersistentVolume) *corev1.PersistentVolume {
	out := &corev1.PersistentVolume{}
	out.Name = pv.Name
	out.Spec.ClaimRef, out.Spec.NodeAffinity = pv.Spec.ClaimRef, pv.Spec.NodeAffinity
	return out
}

// keepsPodsOff says that a Node has a taint that keeps pods off unless they
// tolerate it: NoSchedule or NoExecute. The taint a cordon brings
// (node.kubernetes.io/unschedulable) does not count: a cordon ends, an
// upgrade's own the soonest, and a pod whose volume fits nodes cordoned in
// turn can go back to any of them.
func keepsPodsOff(nd *corev1.Node) bool {
	for i := range nd.Spec.Taints {
		if keepsOff(&nd.Spec.Taints[i]) {
			return true
		}
	}
	return false
}

// keepsOff is a taint that keeps a pod off unless it tolerates it, a
// cordon's aside.
func keepsOff(t *corev1.Taint) bool {
	return (t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute) && t.Key != corev1.TaintNodeUnschedulable
}

// pinOf is the pod's pin when it is on a node, one a drain would evict,
// and one of its claims is bound to a volume that fits its node and no
// other Node whose taints the pod tolerates. Only claims the pod names: a
// generic ephemeral volume's claim goes with it. Whether the pod still
// runs is the caller's: a drain asks it of pods it evicted.
func (n *Nodes) pinOf(p *corev1.Pod, bound map[string][]string, byName map[string]*corev1.Node) (upgrade.Pin, bool) {
	if p.Spec.NodeName == "" || n.kind(p) != evictable {
		return upgrade.Pin{}, false
	}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		claim := v.PersistentVolumeClaim.ClaimName
		fits, ok := bound[claim]
		if !ok || !slices.Contains(fits, p.Spec.NodeName) || !onlyThere(p, fits, byName) {
			continue
		}
		pin := upgrade.Pin{Namespace: p.Namespace, Name: p.Name, UID: string(p.UID), Claim: claim}
		pin.ControllerKind, pin.ControllerName = controllerOf(p)
		return pin, true
	}
	return upgrade.Pin{}, false
}

// onlyThere says that every Node of fits but the pod's own keeps the pod
// off with a NoSchedule or NoExecute taint it does not tolerate, a cordon's
// aside (keepsOff).
func onlyThere(p *corev1.Pod, fits []string, byName map[string]*corev1.Node) bool {
	for _, name := range fits {
		if name == p.Spec.NodeName {
			continue
		}
		nd := byName[name]
		if nd == nil {
			continue
		}
		if _, untolerated := corev1helpers.FindMatchingUntoleratedTaint(klog.Background(), nd.Spec.Taints, p.Spec.Tolerations, keepsOff, false); !untolerated {
			return false
		}
	}
	return true
}

// internalIPs are the InternalIP addresses of each node, by name, sorted
// and unique.
func internalIPs(nodes []corev1.Node) map[string][]string {
	out := map[string][]string{}
	for i := range nodes {
		var a []string
		for _, addr := range nodes[i].Status.Addresses {
			if addr.Type != corev1.NodeInternalIP {
				continue
			}
			if got, err := netip.ParseAddr(addr.Address); err == nil && got.Zone() == "" {
				a = append(a, got.Unmap().String())
			}
		}
		sort.Strings(a)
		out[nodes[i].Name] = slices.Compact(a)
	}
	return out
}

// volumesError classes a listing the API refused.
func volumesError(ctx context.Context, err error) error {
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		return ErrVolumesForbidden
	}
	return readError(ctx, err)
}
