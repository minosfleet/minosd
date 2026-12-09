package observe

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// The pods disruption budgets hold now, before any drain.
//
// The manage agent reads them once a pass (Collector.Holds, set only in the
// manage build, on the rights of the manage mode's ClusterRole) so that the
// hub can say before an upgrade on which machines a drain would pause. Of a
// pod and its budget only names and counts leave: the pod's namespace,
// name and UID, the budgets' names, the one budget's status counts and
// whether it always holds, and the pod's controller by kind and name. The
// observe build has no reader: nothing of this is read there.

// KindDrainHold is one pod disruption budgets hold now, of the machine its
// node is, named by the pod's UID.
const KindDrainHold = "kube/drain-hold"

// KindDrainHoldsRead is the cluster's mark that the pass read the budgets,
// so that no hold sent says that nothing holds.
const KindDrainHoldsRead = "kube/drain-holds-read"

// DrainHold is one pod disruption budgets hold, as the reader found it.
type DrainHold struct {
	Namespace, Pod, UID string
	// Budgets are the budgets of the pod's namespace that select it, by
	// name; more than one holds the pod whatever they allow.
	Budgets []string
	// Of the one budget: its status.
	Allowed, CurrentHealthy, DesiredHealthy, Expected int32
	// Always: the budget holds the pod also with every pod it counts
	// healthy, or two budgets select it.
	Always bool
	// The pod's controller.
	ControllerKind, ControllerName string
}

// HeldNode is a node with the pods held on it, by every address the node
// has (a pass names its machine by one of them).
type HeldNode struct {
	Addresses []string
	Holds     []DrainHold
}

// DrainHolds reads the holds of the whole cluster, by node.
type DrainHolds func(ctx context.Context) ([]HeldNode, error)

// The bounds of what one pass sends of the holds.
const (
	maxHoldsPerMachine = 32
	maxBudgetsPerHold  = 8
	maxHeldMachines    = 256
)

type skipHolds struct{}

// SkipDrainHolds marks a pass whose holds would not be sent: the collector
// then does not read them.
func SkipDrainHolds(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipHolds{}, true)
}

// DrainHoldsSkipped says whether SkipDrainHolds marked the pass.
func DrainHoldsSkipped(ctx context.Context) bool {
	v, _ := ctx.Value(skipHolds{}).(bool)
	return v
}

// The forms a hold's names are sent in; a hold whose names do not have
// them is not sent (Kubernetes gives no other).
var (
	reLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	reSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	reKubeKind  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,62}$`)
	reUID       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// holdFormed says whether a hold's names may be sent.
func holdFormed(h DrainHold) bool {
	if !reLabel.MatchString(h.Namespace) || !reSubdomain.MatchString(h.Pod) || !reUID.MatchString(h.UID) || len(h.Budgets) == 0 {
		return false
	}
	for _, b := range h.Budgets {
		if !reSubdomain.MatchString(b) {
			return false
		}
	}
	if h.ControllerKind != "" || h.ControllerName != "" {
		return reKubeKind.MatchString(h.ControllerKind) && reSubdomain.MatchString(h.ControllerName)
	}
	return true
}

// drainHolds reads the holds once a pass, for the machines the pass named
// (named: the addresses of the objects read so far). A reading that failed
// is a problem of the cluster as a whole; none says that nothing holds. So
// is a held node the pass names no machine of (or names by an address
// another held node also has), a hold that cannot be sent, and held
// machines past the bound: what is sent is never taken for all that holds.
func (b *builder) drainHolds(ctx context.Context, read DrainHolds, timeout time.Duration, named map[string]bool) {
	hctx, cancel := context.WithTimeout(ctx, timeout)
	nodes, err := read(hctx)
	cancel()
	switch {
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || errors.Is(err, ErrHoldsDenied):
		b.limit("", KindDrainHold, ProblemDenied)
		return
	case err != nil:
		b.limit("", KindDrainHold, ProblemRead)
		return
	}
	b.add(Object{Kind: KindDrainHoldsRead})
	partial := false
	by := map[string][]DrainHold{}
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
			by[addr] = n.Holds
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
		b.limit("", KindDrainHold, ProblemTooMany)
	}
	for _, a := range addrs {
		seen := map[string]bool{}
		sent := 0
		for _, h := range by[a] {
			if seen[h.UID] {
				continue
			}
			if !holdFormed(h) {
				partial = true
				continue
			}
			if sent == maxHoldsPerMachine {
				b.limit(a, KindDrainHold, ProblemTooMany)
				break
			}
			seen[h.UID] = true
			sent++
			b.add(holdObject(a, h))
		}
	}
	if partial {
		b.limit("", KindDrainHold, ProblemRead)
	}
}

// ErrHoldsDenied is the reader's word that the agent's account may not
// list what the holds are read from.
var ErrHoldsDenied = errors.New("observe: the agent's account may not read disruption budgets")

// holdObject is a hold as an object, its fields sorted by path.
func holdObject(addr string, h DrainHold) Object {
	o := Object{Machine: addr, Kind: KindDrainHold, Name: Value{Kind: KindClear, Clear: h.UID}}
	clear := func(path, s string) Field { return Field{Path: path, Value: Value{Kind: KindClear, Clear: s}} }
	o.Fields = append(o.Fields, flag("always", h.Always))
	for i, name := range h.Budgets {
		if i == maxBudgetsPerHold {
			break
		}
		o.Fields = append(o.Fields, clear("budgets["+strconv.Itoa(i)+"]", name))
	}
	if h.ControllerKind != "" {
		o.Fields = append(o.Fields, clear("controllerKind", h.ControllerKind), clear("controllerName", h.ControllerName))
	}
	if len(h.Budgets) == 1 {
		o.Fields = append(o.Fields,
			countField("currentHealthy", int64(h.CurrentHealthy)),
			countField("desiredHealthy", int64(h.DesiredHealthy)),
			countField("disruptionsAllowed", int64(h.Allowed)),
			countField("expectedPods", int64(h.Expected)),
		)
	}
	o.Fields = append(o.Fields, clear("namespace", h.Namespace), clear("pod", h.Pod))
	sort.Slice(o.Fields, func(i, j int) bool { return o.Fields[i].Path < o.Fields[j].Path })
	return o
}

// WithoutDrainHolds is the snapshot without the holds: what a hub that does
// not take them is sent.
func WithoutDrainHolds(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen}
	for _, o := range s.Objects {
		if o.Kind != KindDrainHold && o.Kind != KindDrainHoldsRead {
			out.Objects = append(out.Objects, o)
		}
	}
	for _, p := range s.Problems {
		if p.What != KindDrainHold {
			out.Problems = append(out.Problems, p)
		}
	}
	return out
}
