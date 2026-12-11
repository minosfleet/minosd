package apiserver

import (
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The pods a drain could not move, as the manage agent reads them once a
// pass (objects of the kind kube/pinned-pod): a pod whose claim is bound to
// a volume whose required node affinity fits only its node. Drained, it
// waits Pending until that node is back. The hub keeps them with the system
// components, of the last snapshot only, beside the holds, and the upgrade
// targets' volumes check reads them, of the agent's current session only.

// MaxPinnedPerMachine is the most pinned pods the hub keeps of a machine,
// as the agent sends them and the contract bounds them.
const MaxPinnedPerMachine = 32

// pinnedPods is what the hub keeps of the pinned pods of a snapshot.
type pinnedPods struct {
	// Machines are the machines with a pinned pod, in the order the view
	// names its machines.
	Machines []server.MachinePinnedPods `json:"machines"`
	// Unread says that the agent could not read the volumes in that pass,
	// or not all of them.
	Unread bool `json:"unread,omitempty"`
	// Denied says that the agent's account may not list what they are read
	// from: minosctl manage on of this release gives the right.
	Denied bool `json:"denied,omitempty"`
	// Read says that the snapshot carried the mark that its pass read the
	// volumes: an agent that sends none and no mark (an earlier build) has
	// not said that no pod is pinned.
	Read bool `json:"read,omitempty"`
	// Epoch is the epoch of the session whose snapshot this is.
	Epoch int64 `json:"epoch,omitempty"`
}

// PinnedOf reads the pinned pods of a view, of the machines it names (by
// address), in their order: an object of a machine the view does not have
// is left out, and said unread, so that no pinned pod makes a machine.
func PinnedOf(clusterID string, v View, order []string) pinnedPods {
	out := pinnedPods{Machines: []server.MachinePinnedPods{}}
	for _, p := range v.Problems {
		if p.GetWhat() == content.KindPinnedPod && (p.GetCode() != "too-many" || p.GetMachine() == "") {
			out.Unread = true
			if p.GetCode() == "permission-denied" && p.GetMachine() == "" {
				out.Denied = true
			}
		}
	}
	by := map[string][]server.PinnedPod{}
	for _, o := range v.Objects {
		if o.GetKind() == content.KindPinnedPodsRead {
			out.Read = true
		}
		if o.GetKind() != content.KindPinnedPod {
			continue
		}
		p, ok := pinnedOf(o)
		if !ok {
			out.Unread = true
			continue
		}
		if len(by[o.GetMachine()]) < MaxPinnedPerMachine {
			by[o.GetMachine()] = append(by[o.GetMachine()], p)
		}
	}
	known := map[string]bool{}
	for _, addr := range order {
		known[addr] = true
	}
	for addr := range by {
		if !known[addr] {
			out.Unread = true
		}
	}
	for _, addr := range order {
		ps := by[addr]
		if len(ps) == 0 {
			continue
		}
		slices.SortFunc(ps, func(a, b server.PinnedPod) int {
			if a.Namespace != b.Namespace {
				return compareStrings(a.Namespace, b.Namespace)
			}
			return compareStrings(a.Pod, b.Pod)
		})
		out.Machines = append(out.Machines, server.MachinePinnedPods{Machine: addr, MachineId: ptr(MachineID(clusterID, addr)), Pods: ps})
	}
	return out
}

// pinnedOf is one pinned pod object in the API's form; false for one
// without its names (the content check took the forms already).
func pinnedOf(o *linkv1alpha1.ObservedObject) (server.PinnedPod, bool) {
	uid, ok := clearOf(o.GetName())
	if !ok {
		return server.PinnedPod{}, false
	}
	text := func(path string) string {
		s, _ := clearOf(fieldOf(o, path))
		return s
	}
	p := server.PinnedPod{PodUid: uid, Namespace: text("namespace"), Pod: text("pod"), Claim: text("claim")}
	if p.Namespace == "" || p.Pod == "" || p.Claim == "" {
		return server.PinnedPod{}, false
	}
	if k, n := text("controllerKind"), text("controllerName"); k != "" && n != "" {
		p.ControllerKind, p.ControllerName = ptr(k), ptr(n)
	}
	return p, true
}
