package observe

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/cosi-project/runtime/pkg/state"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// How the agent lists a cluster's machines.
//
// Talos's cluster discovery (the Member resources) is the first source:
// it names every machine, workers included. A cluster may run without
// it: an owner switches it off, an air-gapped site never had it. Talos
// 1.14 then publishes no Member at all, not even the machine's own, and
// 1.13 may publish the machine's own alone. With no other source the
// agent would list nothing and see no machine.
//
// So the members are taken only when they name every control plane that
// the API servers' own addresses name (Endpoints.kubernetes.talos.dev
// `kube-apiserver`, which Talos fills from Kubernetes) and, where the
// Nodes can be listed, every Node. Otherwise the machines are listed
// without discovery:
//
//   - a control plane is an address of that resource, or a Node whose
//     name is an etcd member's, as a control plane lists them, or a Node
//     whose machine says it is one; never by a Node's label, and never by
//     a Member's own word;
//   - every other Node of Kubernetes is a worker, at its InternalIPs;
//   - a control plane address that no Node holds is listed by its address;
//   - each machine so listed is asked its MachineType through Talos at
//     every address it was listed with. An address that does not answer
//     gives ErrRolesUnconfirmed; answers that differ, or a worker's answer
//     from a control plane, give ErrRolesConflict. The list is then shown
//     and never taken by an engine.
//
// Discovery's members that name every control plane while the Nodes
// cannot be listed are kept and come with ErrNodesUnchecked. Without the
// right to list Nodes (an agent attached before the right existed, or an
// owner who took it away) and members that miss a control plane, the
// control planes they miss are added by their address and the list comes
// with ErrWorkersUnseen: a partial list is never handed out as the whole.
// A Node list that failed otherwise, or came back empty, gives no list at
// all: the pass sends nothing and the hub keeps its last view. Apply and
// upgrade refuse every list that comes with an error. In a list made from
// the Nodes that comes with one, the machines discovery still names are
// shown as it names them (shownAsMembers).

// KubeNode is what the agent reads of a Kubernetes Node: its name and its
// InternalIP addresses, in the order the Node lists them. Nothing else of
// the Node is kept.
type KubeNode struct {
	Name        string
	InternalIPs []netip.Addr
}

// NodeLister lists the cluster's Kubernetes Nodes.
type NodeLister interface {
	ListNodes(ctx context.Context) ([]KubeNode, error)
}

// ErrWorkersUnseen says that the machines were listed without Talos
// discovery and without the Kubernetes Nodes: the list holds the control
// planes alone. The members that come with it are true but not all.
var ErrWorkersUnseen = errors.New("observe: Talos discovery names no machine and the Kubernetes Nodes cannot be listed: only the control planes are seen")

// errNoControlPlanes says that neither discovery nor the API servers'
// addresses name a control plane: the Nodes alone cannot tell control
// planes from workers.
var errNoControlPlanes = errors.New("observe: Talos discovery names no machine and the API servers' addresses cannot be read")

// ErrNodesUnchecked says that discovery's members name every control
// plane and that the Nodes could not be listed to check that they name
// every worker too. The members stand for a view, as they did before the
// Nodes were read; an apply or an upgrade refuses them.
var ErrNodesUnchecked = errors.New("observe: the Nodes could not be listed to check Talos discovery's members")

// ErrRolesUnconfirmed says that a machine listed from a Node did not say
// at each of its addresses what it is; ErrRolesConflict, that what it said
// contradicts its place in the list or itself. The list stands for a view;
// an apply or an upgrade refuses it.
var (
	ErrRolesUnconfirmed = errors.New("observe: a machine listed from a Node did not say what it is")
	ErrRolesConflict    = errors.New("observe: a machine listed from a Node says it is other than the API servers and etcd make it")
)

// confirmWidth bounds the machines asked their type at once.
const confirmWidth = 16

// ErrMembersPartial says that discovery's members do not name every Node,
// and that the control planes cannot be told without them: the members
// that come with it are true but not all.
var ErrMembersPartial = errors.New("observe: Talos discovery does not name every Node, and the API servers' addresses cannot be read")

// sightSource is what listing the machines reads through Talos.
type sightSource interface {
	// discoveryMembers lists Talos's Member resources.
	discoveryMembers(ctx context.Context) ([]Member, error)
	APIServerAddresses(ctx context.Context) ([]netip.Addr, error)
	EtcdMembers(ctx context.Context, node string) ([]EtcdMember, error)
	// machineType reads the machine's own type at node, in Talos's words
	// (MachineTypes.config.talos.dev): "controlplane", "init" or "worker".
	machineType(ctx context.Context, node string) (string, error)
	// NodeIP reads the kubelet's node IP the machine at node picks: what
	// tells one machine from another when two entries are answered by it.
	NodeIP(ctx context.Context, node string) ([]netip.Addr, error)
}

// MachineTypeControlPlane and MachineTypeWorker are the machine types of
// members listed without discovery, in Talos's own words.
const (
	MachineTypeControlPlane = "controlplane"
	MachineTypeWorker       = "worker"
)

// errNoLister is the Node list's error when the process has no lister.
var errNoLister = errors.New("observe: no lister of Nodes")

// errNoNodes is the Node list's error when the API server lists none.
var errNoNodes = errors.New("observe: the API server lists no Node")

// ErrNoAPIServerAddresses says that Talos holds no address of an API
// server: the resource Endpoints.kubernetes.talos.dev `kube-apiserver` is
// missing or names none that may be dialled. Talos fills it from
// Kubernetes, so the control planes' Talos did not reach the API through
// the cluster endpoint (a name that resolves where nothing answers, as with
// split DNS, keeps it empty until the endpoint answers). A list made
// without it comes with it: shown, and refused by every engine.
var ErrNoAPIServerAddresses = errors.New("observe: Talos holds no address of an API server (Endpoints.kubernetes.talos.dev kube-apiserver): the control planes' Talos may not reach the cluster endpoint")

// What listing the machines found of each source, in words that name no
// value of the cluster. They are the agent's log's and the reason the hub
// is told; nothing of an error's text is kept in them.
const (
	sightListed     = "listed"
	sightNone       = "none"
	sightMissing    = "missing"
	sightForbidden  = "forbidden"
	sightUnreadable = "unreadable"
	sightTimeout    = "timeout"
)

// SightFailure says why listing the machines gave none: what each source
// gave, in the words above, and the errors it gave, for errors.Is. Its
// text is made of those words only.
type SightFailure struct {
	// Discovery is what Talos's Member resources gave.
	Discovery string
	// APIServers is what Endpoints.kubernetes.talos.dev kube-apiserver
	// gave.
	APIServers string
	// Nodes is what the Kubernetes Nodes gave.
	Nodes string
	// Roles, when the Nodes were listed and no machine said through Talos
	// that it is a control plane: "conflict" when an answer was no machine
	// type or two Nodes named one address, else "unconfirmed" when some did
	// not answer, else "noneSaid": every one said it is a worker. "" when
	// the Nodes were not listed.
	Roles string
	errs  []error
}

func (e *SightFailure) Error() string {
	s := "observe: no machine listed: discovery " + e.Discovery + ", API servers' addresses " + e.APIServers + ", Nodes " + e.Nodes
	if e.Roles != "" {
		s += ", control planes " + e.Roles
	}
	return s
}

// Unwrap gives the errors of the sources.
func (e *SightFailure) Unwrap() []error { return e.errs }

// Is says that the failure is ErrNoAPIServerAddresses when Talos holds no
// API server's address.
func (e *SightFailure) Is(target error) bool {
	return target == ErrNoAPIServerAddresses && e.APIServers == sightMissing
}

// sourceWord is what a source gave, in a word: a timeout, a refusal, or any
// other failure; n is how many it listed when it did not fail.
func sourceWord(err error, n int) string {
	switch {
	case err == nil && n > 0:
		return sightListed
	case err == nil:
		return sightNone
	case errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded:
		return sightTimeout
	case errors.Is(err, errNoLister) || apierrors.IsForbidden(err) || status.Code(err) == codes.PermissionDenied:
		return sightForbidden
	case errors.Is(err, errNoNodes):
		return sightNone
	case state.IsNotFoundError(err):
		return sightMissing
	}
	return sightUnreadable
}

// listMachines lists the cluster's machines as the comment above says.
func listMachines(ctx context.Context, src sightSource, nodes NodeLister) ([]Member, error) {
	ms, _, err := listMachinesSaying(ctx, src, nodes)
	return ms, err
}

// The state of the API servers' addresses in Talos, as one listing read it.
const (
	// addrsUnknown: the resource could not be read.
	addrsUnknown = iota
	// addrsHeld: it names an address that may be dialled.
	addrsHeld
	// addrsMissing: it is missing, or names none that may be dialled.
	addrsMissing
)

// listMachinesSaying lists the machines and says in what state it found
// the API servers' addresses.
func listMachinesSaying(ctx context.Context, src sightSource, nodes NodeLister) ([]Member, int, error) {
	ms, cerr, cps, err := listMachinesRead(ctx, src, nodes)
	switch {
	case len(cps) > 0:
		return ms, addrsHeld, err
	case cerr == nil || state.IsNotFoundError(cerr):
		return ms, addrsMissing, err
	}
	return ms, addrsUnknown, err
}

// listMachinesRead lists the machines, and gives what the API servers'
// addresses read gave.
func listMachinesRead(ctx context.Context, src sightSource, nodes NodeLister) (_ []Member, cerr error, cps []netip.Addr, _ error) {
	ms, err := func() ([]Member, error) {
		members, merr := src.discoveryMembers(ctx)
		var cpAddrs []netip.Addr
		cpAddrs, cerr = src.APIServerAddresses(ctx)
		if cerr == nil {
			for _, a := range cpAddrs {
				if a = a.Unmap(); dialable(a) {
					cps = append(cps, a)
				}
			}
			slices.SortFunc(cps, netip.Addr.Compare)
			cps = slices.Compact(cps)
		}
		var kube []KubeNode
		kerr := errNoLister
		if nodes != nil {
			kube, kerr = nodes.ListNodes(ctx)
			if kerr == nil && len(kube) == 0 {
				// A live API server lists at least the agent's own Node.
				kerr = errNoNodes
			}
		}
		// Not allowed to list them: no other answer will come.
		unseen := kerr != nil && (nodes == nil || apierrors.IsForbidden(kerr))
		haveMembers := merr == nil && len(members) > 0
		// failure is the answer when no machine is listed.
		failure := func(roles string, errs ...error) error {
			f := &SightFailure{
				Discovery: sourceWord(merr, len(members)), APIServers: sourceWord(cerr, len(cps)),
				Nodes: sourceWord(kerr, len(kube)), Roles: roles,
			}
			if cerr == nil && len(cps) == 0 {
				// Read, and naming no address that may be dialled.
				f.APIServers = sightMissing
			}
			f.errs = errs
			return f
		}

		if haveMembers && membersCover(members, cps) {
			if kerr != nil {
				return members, errors.Join(ErrNodesUnchecked, kerr)
			}
			if membersHoldNodes(members, kube) {
				return members, nil
			}
		}
		if len(cps) == 0 {
			// Nothing tells a control plane but discovery, or each machine's
			// own type read through Talos.
			noAddrs := cerr == nil || state.IsNotFoundError(cerr)
			if kerr == nil {
				out, err := fromNodesAlone(ctx, src, kube)
				if out != nil {
					// It always comes with an error.
					shownAsMembers(out, members)
					if noAddrs {
						err = errors.Join(ErrNoAPIServerAddresses, err)
					} else {
						err = errors.Join(errNoControlPlanes, cerr, err)
					}
					return out, err
				}
				if !haveMembers && merr == nil {
					return nil, failure(rolesWord(err), errNoControlPlanes, err)
				}
			}
			// Any members cover no address, so those that the Nodes did not
			// confirm are here.
			switch {
			case haveMembers:
				// It misses Nodes: what it names, said to be not all.
				if noAddrs {
					return members, errors.Join(ErrMembersPartial, ErrNoAPIServerAddresses)
				}
				return members, ErrMembersPartial
			case merr != nil:
				return nil, failure("", merr, cerr, kerr)
			}
			return nil, failure("", errNoControlPlanes, cerr, kerr)
		}
		if kerr != nil {
			if !unseen {
				return nil, failure("", kerr)
			}
			var out []Member
			if merr == nil {
				out = append(out, members...)
			}
			for _, a := range cps {
				if !membersCover(out, []netip.Addr{a}) {
					out = append(out, Member{MachineType: MachineTypeControlPlane, Addresses: []netip.Addr{a}, ControlPlane: true})
				}
			}
			return out, ErrWorkersUnseen
		}
		out, err := confirmRoles(ctx, src, fromNodes(kube, cps, etcdHostnames(ctx, src, cps)))
		if err != nil {
			shownAsMembers(out, members)
		}
		return out, err
	}()
	return ms, cerr, cps, err
}

// shownAsMembers gives the machines listed from the Nodes the host name and
// the addresses of discovery's member of the same name, when the member has
// every address of the entry: discovery forgets a machine that is gone for
// half an hour while its Node stays, and the others, which did not change,
// would be shown under their Node's name and address until the Node is
// deleted. Never a role, and only in a list that every engine refuses.
func shownAsMembers(out, members []Member) {
	byID := map[string]Member{}
	for _, m := range members {
		byID[m.ID] = m
	}
	for i := range out {
		m, ok := byID[out[i].ID]
		if !ok || slices.ContainsFunc(out[i].Addresses, func(a netip.Addr) bool { return !slices.Contains(m.Addresses, a) }) {
			continue
		}
		out[i].Hostname, out[i].Addresses = m.Hostname, slices.Clone(m.Addresses)
	}
}

// rolesWord is the Roles word of a SightFailure for what confirming the
// roles of the Nodes' machines gave.
func rolesWord(err error) string {
	switch {
	case errors.Is(err, ErrRolesConflict):
		return "conflict"
	case errors.Is(err, ErrRolesUnconfirmed):
		return "unconfirmed"
	}
	return "noneSaid"
}

// fromNodesAlone lists the machines from the Nodes when Talos names no API
// server's address: each machine is asked its type through Talos at every
// address its Node gives, and only one that says it is a control plane is
// one (confirmRoles); a Node's label or name never makes one. etcd, as a
// confirmed control plane lists it, is read after: a Node it names whose
// machine said it is a worker is ErrRolesConflict, and so is an address
// that two Nodes name. With no machine that
// says it is a control plane there is no list: nil, and why.
func fromNodesAlone(ctx context.Context, src sightSource, kube []KubeNode) ([]Member, error) {
	out := fromNodes(kube, nil, nil)
	out, err := confirmRoles(ctx, src, out)
	// No address of an API server tells which Node truly holds an
	// address: one that two Nodes name is a conflict.
	held := map[netip.Addr]bool{}
	for _, m := range out {
		for _, a := range m.Addresses {
			if held[a] {
				err = errors.Join(err, ErrRolesConflict)
			}
			held[a] = true
		}
	}
	var cps []netip.Addr
	for _, m := range out {
		if m.ControlPlane {
			cps = append(cps, m.Addresses...)
		}
	}
	if len(cps) == 0 {
		return nil, err
	}
	names := etcdHostnames(ctx, src, cps)
	for _, m := range out {
		if names[m.ID] && !m.ControlPlane {
			err = errors.Join(err, ErrRolesConflict)
			break
		}
	}
	return out, err
}

// membersCover says whether the members name every control plane address:
// each is an address of a member that is a control plane. With no address
// to hold them to, any member list covers.
func membersCover(members []Member, cps []netip.Addr) bool {
	if len(members) == 0 {
		return false
	}
	have := map[netip.Addr]bool{}
	for _, m := range members {
		if !m.ControlPlane {
			continue
		}
		for _, a := range m.Addresses {
			have[a.Unmap()] = true
		}
	}
	for _, a := range cps {
		if !have[a] {
			return false
		}
	}
	return true
}

// membersHoldNodes says whether every Node is a member: by its name, or
// by one of its internal addresses. Talos 1.13 with its registries off
// publishes the answering machine alone, which covers a cluster of one
// control plane and is not the cluster when it has workers.
func membersHoldNodes(members []Member, kube []KubeNode) bool {
	ids, addrs := map[string]bool{}, map[netip.Addr]bool{}
	for _, m := range members {
		ids[m.ID] = true
		for _, a := range m.Addresses {
			addrs[a.Unmap()] = true
		}
	}
	for _, n := range kube {
		held := ids[n.Name]
		for _, a := range n.InternalIPs {
			held = held || addrs[a.Unmap()]
		}
		if !held {
			return false
		}
	}
	return true
}

// confirmRoles asks each machine listed from a Node what it is, at every
// address the Node gives it: a Node is written by its kubelet, which may
// name any address, a control plane's included. A machine that says it is
// a control plane is one, whatever the Node says. A Node whose addresses
// answer apart, or that the API servers or etcd made a control plane and
// whose machine says it is a worker, is ErrRolesConflict; an address that
// does not answer, or an entry with no address that may be dialled, is
// ErrRolesUnconfirmed. The asks run at once, at most confirmWidth
// together, within ctx.
//
// Each answer also names the machine by the kubelet's node IP it picks:
// one machine is one entry. An entry listed by an API server's address
// alone that the same machine answers as a Node's entry is folded into
// that entry; two Nodes answered by one machine (a Node naming another
// machine's second address, or an address every machine answers for
// itself) are ErrRolesConflict. It returns the entries left.
func confirmRoles(ctx context.Context, src sightSource, out []Member) ([]Member, error) {
	type ask struct {
		member int
		addr   netip.Addr
	}
	var asks []ask
	unconfirmed, conflict := false, false
	for i, m := range out {
		if !m.FromNode {
			continue
		}
		if len(m.Addresses) == 0 {
			// Nothing to ask it at: what it is cannot be told.
			unconfirmed = true
		}
		for _, a := range m.Addresses {
			asks = append(asks, ask{i, a})
		}
	}
	answers := make([]string, len(asks))
	idents := make([]string, len(asks))
	failed := make([]bool, len(asks))
	sem := make(chan struct{}, confirmWidth)
	var wg sync.WaitGroup
	for k, q := range asks {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			t, err := src.machineType(ctx, q.addr.String())
			var ips []netip.Addr
			if err == nil {
				ips, err = src.NodeIP(ctx, q.addr.String())
			}
			answers[k], idents[k], failed[k] = t, identity(ips), err != nil || identity(ips) == ""
		}()
	}
	wg.Wait()
	said := map[int]map[string]bool{}
	who := map[int]map[string]bool{}
	for k, q := range asks {
		if failed[k] {
			unconfirmed = true
			continue
		}
		if who[q.member] == nil {
			who[q.member] = map[string]bool{}
		}
		who[q.member][idents[k]] = true
		t := answers[k]
		if t == "init" {
			t = MachineTypeControlPlane
		}
		if t != MachineTypeControlPlane && t != MachineTypeWorker {
			conflict = true
			continue
		}
		if said[q.member] == nil {
			said[q.member] = map[string]bool{}
		}
		said[q.member][t] = true
	}
	for i, ts := range said {
		m := &out[i]
		switch {
		case len(ts) > 1:
			conflict = true
		case ts[MachineTypeControlPlane]:
			m.ControlPlane, m.MachineType = true, MachineTypeControlPlane
		case m.ControlPlane:
			conflict = true
		}
	}
	// One machine, one entry.
	byMachine := map[string]int{}
	drop := map[int]bool{}
	for i := range out {
		ids := who[i]
		if len(ids) > 1 {
			// Its addresses are answered by two machines.
			conflict = true
			continue
		}
		for id := range ids {
			j, seen := byMachine[id]
			if !seen {
				byMachine[id] = i
				continue
			}
			first, second := &out[j], &out[i]
			switch {
			case second.ID == "" && first.ControlPlane == second.ControlPlane:
				first.Addresses = append(first.Addresses, second.Addresses...)
				drop[i] = true
			case first.ID == "" && first.ControlPlane == second.ControlPlane:
				second.Addresses = append(second.Addresses, first.Addresses...)
				drop[j] = true
				byMachine[id] = i
			default:
				conflict = true
			}
		}
	}
	if len(drop) > 0 {
		kept := out[:0:0]
		for i, m := range out {
			if !drop[i] {
				kept = append(kept, m)
			}
		}
		out = kept
	}
	switch {
	case conflict:
		return out, ErrRolesConflict
	case unconfirmed:
		return out, ErrRolesUnconfirmed
	}
	return out, nil
}

// identity names a machine by the node IPs it picks, sorted; "" for none.
func identity(ips []netip.Addr) string {
	var s []string
	for _, a := range ips {
		if a = a.Unmap(); a.IsValid() {
			s = append(s, a.String())
		}
	}
	slices.Sort(s)
	return strings.Join(slices.Compact(s), ",")
}

// etcdHostnames reads the etcd members' names from the first control
// plane that answers. An etcd member that has not started yet has no
// name and names nothing.
func etcdHostnames(ctx context.Context, src sightSource, cps []netip.Addr) map[string]bool {
	for _, a := range cps {
		list, err := src.EtcdMembers(ctx, a.String())
		if err != nil {
			continue
		}
		names := map[string]bool{}
		for _, m := range list {
			if m.Hostname != "" {
				names[m.Hostname] = true
			}
		}
		return names
	}
	return nil
}

// fromNodes lists the machines from the Nodes: a Node at a control plane
// address, or named as an etcd member, is a control plane; every other
// Node is a worker. Control plane addresses that no Node holds follow,
// by their addresses alone. Sorted by name, then by address.
func fromNodes(list []KubeNode, cps []netip.Addr, etcdNames map[string]bool) []Member {
	isCP := map[netip.Addr]bool{}
	for _, a := range cps {
		isCP[a] = true
	}
	held := map[netip.Addr]bool{}
	var out []Member
	for _, n := range list {
		m := Member{ID: n.Name, Hostname: n.Name, MachineType: MachineTypeWorker, FromNode: true}
		for _, a := range n.InternalIPs {
			a = a.Unmap()
			// Only an address that names a machine on a network is asked:
			// a Node may name a loopback or link-local address, where any
			// machine answers for itself.
			if !dialable(a) {
				continue
			}
			m.Addresses = append(m.Addresses, a)
			if isCP[a] {
				m.ControlPlane = true
				held[a] = true
			}
		}
		if etcdNames[n.Name] {
			m.ControlPlane = true
		}
		if m.ControlPlane {
			m.MachineType = MachineTypeControlPlane
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })
	for _, a := range cps {
		if !held[a] {
			out = append(out, Member{MachineType: MachineTypeControlPlane, Addresses: []netip.Addr{a}, ControlPlane: true, FromNode: true})
		}
	}
	return out
}
