package observe

import (
	"context"
	"errors"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// The pods a drain cannot move, before any drain.
//
// The manage agent reads them once a pass (Collector.Pinned, set only in
// the manage build, on the rights of the manage mode's ClusterRole) so that
// the hub can say before an upgrade which machines a drain would leave
// pods waiting on: a pod whose claim is bound to a volume whose required
// node affinity fits only its node. Of a pod only names leave: its
// namespace, name and UID, the claim's name, and its controller by kind
// and name. The observe build has no reader: nothing of this is read there.

// KindPinnedPod is one pod a drain cannot move, of the machine its node
// is, named by the pod's UID.
const KindPinnedPod = "kube/pinned-pod"

// KindPinnedPodsRead is the cluster's mark that the pass read the volumes,
// so that no pinned pod sent says that none is.
const KindPinnedPodsRead = "kube/pinned-pods-read"

// PinnedPod is one pod a drain cannot move, as the reader found it.
type PinnedPod struct {
	Namespace, Pod, UID, Claim     string
	ControllerKind, ControllerName string
}

// PinnedNode is a node with its pinned pods, by every address the node has.
type PinnedNode struct {
	Addresses []string
	Pods      []PinnedPod
}

// PinnedPods reads the pinned pods of the whole cluster, by node.
type PinnedPods func(ctx context.Context) ([]PinnedNode, error)

// ErrPinnedDenied is the reader's word that the agent's account may not
// list what the pinned pods are read from.
var ErrPinnedDenied = errors.New("observe: the agent's account may not read volumes and claims")

type skipPinned struct{}

// SkipPinnedPods marks a pass whose pinned pods would not be sent: the
// collector then does not read them.
func SkipPinnedPods(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipPinned{}, true)
}

// PinnedPodsSkipped says whether SkipPinnedPods marked the pass.
func PinnedPodsSkipped(ctx context.Context) bool {
	v, _ := ctx.Value(skipPinned{}).(bool)
	return v
}

// pinnedFormed says whether a pinned pod's names may be sent.
func pinnedFormed(p PinnedPod) bool {
	if !reLabel.MatchString(p.Namespace) || !reSubdomain.MatchString(p.Pod) || !reUID.MatchString(p.UID) || !reSubdomain.MatchString(p.Claim) {
		return false
	}
	if p.ControllerKind != "" || p.ControllerName != "" {
		return reKubeKind.MatchString(p.ControllerKind) && reSubdomain.MatchString(p.ControllerName)
	}
	return true
}

// pinnedPods reads the pinned pods once a pass, for the machines the pass
// named, as drainHolds reads the holds: a reading that failed is a problem
// of the cluster as a whole, and so is a node the pass names no machine of
// (or names by an address another node also has) and a pod that cannot be
// sent; what is sent is never taken for all there is.
func (b *builder) pinnedPods(ctx context.Context, read PinnedPods, timeout time.Duration, named map[string]bool) {
	pctx, cancel := context.WithTimeout(ctx, timeout)
	nodes, err := read(pctx)
	cancel()
	switch {
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || errors.Is(err, ErrPinnedDenied):
		b.limit("", KindPinnedPod, ProblemDenied)
		return
	case err != nil:
		b.limit("", KindPinnedPod, ProblemRead)
		return
	}
	b.add(Object{Kind: KindPinnedPodsRead})
	partial := false
	by := map[string][]PinnedPod{}
	twice := map[string]bool{}
	for _, n := range nodes {
		addr := ""
		for _, a := range n.Addresses {
			if named[a] {
				addr = a
				break
			}
		}
		switch {
		case addr == "":
			partial = true
		case by[addr] != nil:
			twice[addr], partial = true, true
		default:
			by[addr] = n.Pods
		}
	}
	addrs := make([]string, 0, len(by))
	for a := range by {
		if !twice[a] {
			addrs = append(addrs, a)
		}
	}
	sort.Strings(addrs)
	if len(addrs) > maxHeldMachines {
		addrs = addrs[:maxHeldMachines]
		b.limit("", KindPinnedPod, ProblemTooMany)
	}
	for _, a := range addrs {
		seen := map[string]bool{}
		sent := 0
		for _, p := range by[a] {
			if seen[p.UID] {
				continue
			}
			if !pinnedFormed(p) {
				partial = true
				continue
			}
			if sent == maxHoldsPerMachine {
				b.limit(a, KindPinnedPod, ProblemTooMany)
				break
			}
			seen[p.UID] = true
			sent++
			b.add(pinnedObject(a, p))
		}
	}
	if partial {
		b.limit("", KindPinnedPod, ProblemRead)
	}
}

// pinnedObject is a pinned pod as an object, its fields sorted by path.
func pinnedObject(addr string, p PinnedPod) Object {
	o := Object{Machine: addr, Kind: KindPinnedPod, Name: Value{Kind: KindClear, Clear: p.UID}}
	clear := func(path, s string) Field { return Field{Path: path, Value: Value{Kind: KindClear, Clear: s}} }
	o.Fields = append(o.Fields, clear("claim", p.Claim))
	if p.ControllerKind != "" {
		o.Fields = append(o.Fields, clear("controllerKind", p.ControllerKind), clear("controllerName", p.ControllerName))
	}
	o.Fields = append(o.Fields, clear("namespace", p.Namespace), clear("pod", p.Pod))
	sort.Slice(o.Fields, func(i, j int) bool { return o.Fields[i].Path < o.Fields[j].Path })
	return o
}

// WithoutPinnedPods is the snapshot without the pinned pods: what a hub that
// does not take them is sent.
func WithoutPinnedPods(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen}
	for _, o := range s.Objects {
		if o.Kind != KindPinnedPod && o.Kind != KindPinnedPodsRead {
			out.Objects = append(out.Objects, o)
		}
	}
	for _, p := range s.Problems {
		if p.What != KindPinnedPod {
			out.Problems = append(out.Problems, p)
		}
	}
	return out
}
