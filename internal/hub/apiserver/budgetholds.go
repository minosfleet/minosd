package apiserver

import (
	"slices"
	"strconv"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The pods disruption budgets hold now, before any drain, as the manage
// agent reads them once a pass (objects of the kind kube/drain-hold). The
// hub keeps them with the system components, of the last snapshot only,
// and the upgrade targets' budgets check reads them: only while the
// cluster's session is one whose Hello said that a held drain pauses its
// runs, since only such a session sends them, and then a snapshot with
// none says that nothing holds.

// budgetHolds is what the hub keeps of the holds of a snapshot.
type budgetHolds struct {
	// Machines are the machines with a pod held, in the order the view
	// names its machines, each with its holds.
	Machines []server.MachineDrainHolds `json:"machines"`
	// Unread says that the agent could not read the budgets in that pass,
	// or not all of them: what holds is then not all that holds.
	Unread bool `json:"unread,omitempty"`
	// Read says that the snapshot carried the mark that its pass read the
	// budgets: an agent that says a held drain pauses and sends no holds
	// (an earlier build) has not said that nothing holds.
	Read bool `json:"read,omitempty"`
	// Epoch is the epoch of the session whose snapshot this is: only that
	// session's Hello says whether it sends the holds.
	Epoch int64 `json:"epoch,omitempty"`
}

// storedComponents is the document the hub keeps of a cluster's
// components: the API's form, which the components read decodes field by
// field (any other field is not read), and beside it the holds, which the
// upgrade targets show.
type storedComponents struct {
	server.ClusterComponents
	Holds *budgetHolds `json:"budgetHolds,omitempty"`
	// Pinned are the pods a drain could not move (pinnedpods.go).
	Pinned *pinnedPods `json:"pinnedPods,omitempty"`
}

// HoldsOf reads the holds of a view, of the machines it names (ids: by
// address), in their order: an object of a machine the view does not have
// is left out, so that no hold makes a machine.
func HoldsOf(clusterID string, v View, order []string) budgetHolds {
	out := budgetHolds{Machines: []server.MachineDrainHolds{}}
	for _, p := range v.Problems {
		// Too many of one machine is said with what was sent of it; any
		// other problem, or one of the cluster, leaves holds unsaid.
		if p.GetWhat() == content.KindDrainHold && (p.GetCode() != "too-many" || p.GetMachine() == "") {
			out.Unread = true
		}
	}
	by := map[string][]server.DrainHold{}
	for _, o := range v.Objects {
		if o.GetKind() == content.KindDrainHoldsRead {
			out.Read = true
		}
		if o.GetKind() != content.KindDrainHold {
			continue
		}
		h, ok := holdOf(o)
		if !ok {
			out.Unread = true
			continue
		}
		if len(by[o.GetMachine()]) < 32 {
			by[o.GetMachine()] = append(by[o.GetMachine()], h)
		}
	}
	known := map[string]bool{}
	for _, addr := range order {
		known[addr] = true
	}
	for addr := range by {
		if !known[addr] {
			// A hold of no machine of the view makes no machine, and is
			// not left out unsaid.
			out.Unread = true
		}
	}
	for _, addr := range order {
		hs := by[addr]
		if len(hs) == 0 {
			continue
		}
		slices.SortFunc(hs, func(a, b server.DrainHold) int {
			if a.Namespace != b.Namespace {
				return compareStrings(a.Namespace, b.Namespace)
			}
			return compareStrings(a.Pod, b.Pod)
		})
		out.Machines = append(out.Machines, server.MachineDrainHolds{Machine: addr, MachineId: ptr(MachineID(clusterID, addr)), Holds: hs})
	}
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// holdOf is one hold object in the API's form; false for one without its
// names (the content check took the forms already).
func holdOf(o *linkv1alpha1.ObservedObject) (server.DrainHold, bool) {
	uid, ok := clearOf(o.GetName())
	if !ok {
		return server.DrainHold{}, false
	}
	text := func(path string) string {
		s, _ := clearOf(fieldOf(o, path))
		return s
	}
	h := server.DrainHold{PodUid: uid, Namespace: text("namespace"), Pod: text("pod"), Always: text("always") == "true", Budgets: []string{}}
	for i := 0; i < 8; i++ {
		if b := text("budgets[" + strconv.Itoa(i) + "]"); b != "" {
			h.Budgets = append(h.Budgets, b)
		}
	}
	if h.Namespace == "" || h.Pod == "" || len(h.Budgets) == 0 {
		return server.DrainHold{}, false
	}
	count := func(path string) *int32 {
		n, err := strconv.ParseInt(text(path), 10, 32)
		if err != nil || n < 0 {
			return nil
		}
		v := int32(n)
		return &v
	}
	if len(h.Budgets) == 1 {
		h.DisruptionsAllowed, h.CurrentHealthy, h.DesiredHealthy, h.ExpectedPods = count("disruptionsAllowed"), count("currentHealthy"), count("desiredHealthy"), count("expectedPods")
	}
	if k, n := text("controllerKind"), text("controllerName"); k != "" && n != "" {
		h.ControllerKind, h.ControllerName = ptr(k), ptr(n)
	}
	return h, true
}
