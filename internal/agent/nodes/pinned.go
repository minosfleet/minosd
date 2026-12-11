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
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// The pods a drain cannot move. A pod is pinned to its node when a claim of
// it is bound to a PersistentVolume whose required node affinity fits that
// node and no other Node of the cluster: the scheduler places the pod made
// again after an eviction only there, so it waits Pending while the node is
// cordoned, and a disruption budget that counts it then holds the drain of
// its other pods there. Neither the volume's source, its provisioner nor
// one label key says it (local-path's key is a StorageClass parameter, a
// shared filesystem has no affinity, CSI drivers use their own keys): the
// affinity is matched against every Node with the scheduler's own matcher.
// Read on the manage ClusterRole's list of PersistentVolumes,
// PersistentVolumeClaims, Nodes and Pods; only names leave.

// ErrVolumesForbidden is a listing of volumes, claims, nodes or pods the
// API refused for want of the right (a manage mode switched on by an
// earlier release: minosctl manage on again).
var ErrVolumesForbidden = errors.New("nodes: the Kubernetes API refused the listing of volumes, claims or pods: the agent's account lacks the right")

// ErrTooManyVolumes: the cluster had more volumes, or more pods in the
// namespaces of pinned claims, than one reading takes.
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
	nodes, err := n.cfg.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, volumesError(ctx, err)
	}
	// volume name -> the node it is pinned to, of bound volumes only.
	pinnedTo := map[string]string{}
	// namespace -> claim name -> volume name, as the volumes' claimRef
	// says; checked against the claims below.
	claimed := map[string]map[string]string{}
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
			if pv.Status.Phase != corev1.VolumeBound || ref == nil || ref.Namespace == "" || ref.Name == "" {
				continue
			}
			node, ok := onlyNode(pv, nodes.Items)
			if !ok {
				continue
			}
			pinnedTo[pv.Name] = node
			if claimed[ref.Namespace] == nil {
				claimed[ref.Namespace] = map[string]string{}
			}
			claimed[ref.Namespace][ref.Name] = pv.Name
		}
		if next = list.Continue; next == "" {
			break
		}
	}
	if len(pinnedTo) == 0 {
		return nil, nil
	}
	nss := make([]string, 0, len(claimed))
	for ns := range claimed {
		nss = append(nss, ns)
	}
	sort.Strings(nss)
	byNode := map[string][]upgrade.Pin{}
	claims, pods := 0, 0
	for _, ns := range nss {
		// A claim counts only when it is bound to that very volume: a
		// volume's claimRef can outlive its claim.
		bound := map[string]string{}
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
				if v, ok := claimed[ns][c.Name]; ok && c.Spec.VolumeName == v && c.Status.Phase == corev1.ClaimBound {
					bound[c.Name] = pinnedTo[v]
				}
			}
			if next = list.Continue; next == "" {
				break
			}
		}
		if len(bound) == 0 {
			continue
		}
		next = ""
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
				if pin, ok := n.pinOf(p, bound); ok {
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
	addrs := internalIPs(nodes.Items)
	out := make([]PinnedNode, 0, len(names))
	for _, name := range names {
		pins := byNode[name]
		sort.Slice(pins, func(i, j int) bool {
			if pins[i].Namespace != pins[j].Namespace {
				return pins[i].Namespace < pins[j].Namespace
			}
			return pins[i].Name < pins[j].Name
		})
		out = append(out, PinnedNode{Addresses: addrs[name], Pins: pins})
	}
	return out, nil
}

// pinOf is the pod's pin when it is on a node, one a drain would evict and
// still running or waiting, and one of its claims (or of its generic
// ephemeral volumes, whose claim is named after the pod and the volume) is
// bound to a volume pinned to that very node.
func (n *Nodes) pinOf(p *corev1.Pod, bound map[string]string) (upgrade.Pin, bool) {
	if p.Spec.NodeName == "" || p.DeletionTimestamp != nil || n.kind(p) != evictable {
		return upgrade.Pin{}, false
	}
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return upgrade.Pin{}, false
	}
	for _, v := range p.Spec.Volumes {
		claim := ""
		switch {
		case v.PersistentVolumeClaim != nil:
			claim = v.PersistentVolumeClaim.ClaimName
		case v.Ephemeral != nil:
			claim = p.Name + "-" + v.Name
		default:
			continue
		}
		if node, ok := bound[claim]; ok && node == p.Spec.NodeName {
			pin := upgrade.Pin{Namespace: p.Namespace, Name: p.Name, UID: string(p.UID), Claim: claim}
			pin.ControllerKind, pin.ControllerName = controllerOf(p)
			return pin, true
		}
	}
	return upgrade.Pin{}, false
}

// onlyNode is the one Node the volume's required node affinity fits, when
// it fits exactly one; a selector the matcher cannot parse fits none, as
// the scheduler holds it.
func onlyNode(pv *corev1.PersistentVolume, nodes []corev1.Node) (string, bool) {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return "", false
	}
	sel := nodeaffinity.NewLazyErrorNodeSelector(pv.Spec.NodeAffinity.Required)
	found := ""
	for i := range nodes {
		ok, err := sel.Match(&nodes[i])
		if err != nil || !ok {
			continue
		}
		if found != "" {
			return "", false
		}
		found = nodes[i].Name
	}
	return found, found != ""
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
