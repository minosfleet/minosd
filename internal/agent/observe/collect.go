package observe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/talosline"
)

// The kinds of objects that are not documents of the configuration.
const (
	KindMember        = "talos/member"
	KindVersion       = "talos/version"
	KindMachineStatus = "talos/machine-status"
	KindService       = "talos/service"
	KindEtcdMember    = "talos/etcd-member"
	// WhatConfig names the machine configuration in a Problem.
	WhatConfig = "config"
)

// KeyStore gives the digest key of the cluster.
type KeyStore interface {
	Key(ctx context.Context) (*Key, error)
}

// StaticKey is a KeyStore that holds one key in memory.
type StaticKey struct{ K *Key }

// Key returns the held key.
func (s StaticKey) Key(context.Context) (*Key, error) {
	if s.K == nil {
		return nil, errors.New("observe: no digest key")
	}
	return s.K, nil
}

// Collector makes snapshots of a cluster.
type Collector struct {
	// Open returns a reader for one pass. The agent opens the credential
	// mounted in its pod; a pass closes the reader when it ends.
	Open func(ctx context.Context) (TalosReader, error)
	// Keys gives the digest key. Without a key there is no snapshot.
	Keys KeyStore
	// Nodes are addresses to read when the member list cannot be read or is
	// empty. Members that are listed are always read.
	Nodes []string
	// MachineTimeout is the longest all reads of one machine may take
	// together, and the longest the member list may take. Zero means
	// DefaultMachineTimeout. A machine that accepts the call and never
	// answers costs a pass this long, and no longer.
	MachineTimeout time.Duration
	// MaxMachines is the most machines one pass reads. Zero means
	// DefaultMaxMachines.
	MaxMachines int
	// Workloads reads the Deployments and DaemonSets of kube-system once a
	// pass, as Tables. Nil reads none.
	Workloads SystemWorkloads
	// Holds reads the pods disruption budgets hold now, once a pass: set
	// only in the manage build. Nil reads none.
	Holds DrainHolds
	// Pinned reads the pods a drain cannot move, once a pass: set only in
	// the manage build. Nil reads none.
	Pinned PinnedPods
	// Log says when the machines begin to be listed without the API
	// servers' addresses, and when that ends. Nil logs nothing.
	Log *slog.Logger

	// nodeIPs is the last node IP read of each member, by member id, kept
	// for the passes that cannot read it: a machine is not renamed by a
	// read that failed (nodeAddress). In memory only; it starts empty when
	// the agent does.
	mu      sync.Mutex
	nodeIPs map[string]netip.Addr
	// sightSaid is what sayAPIServers said last.
	sightSaid int
}

// The limits of a pass. What Talos answers is not trusted to be small.
const (
	DefaultMachineTimeout = 30 * time.Second
	DefaultMaxMachines    = 1024
	// MaxConfigBytes is the largest machine configuration that is read
	// into the pipeline.
	MaxConfigBytes = 8 << 20

	maxAddresses   = 32
	maxServices    = 256
	maxEtcdMembers = 64
	maxUnmet       = 64
)

// sendable says whether an address may be sent in clear and used to reach a
// machine. An address with a zone is not: the zone is free text, and the
// configuration pipeline refuses it as well.
func sendable(a netip.Addr) bool { return a.IsValid() && a.Zone() == "" }

// The failures of a read the agent tells the hub by name (ReadFailed): the
// reader did not open, no machine was found to read, no digest key. Any
// other error of Collect is told as a failure of the read.
var (
	ErrTalosUnreachable = errors.New("observe: the reader of the Talos API did not open")
	ErrNoMachines       = errors.New("observe: no machine to read: the member list is empty or unreadable, and no node was named")
	ErrNoDigestKey      = errors.New("observe: no digest key; nothing is sent without one")
)

// apiServerAddrsReader is a reader that says in what state its last
// Members found the API servers' addresses.
type apiServerAddrsReader interface{ apiServerAddrs() int }

// The states the collector logs, as they change.
const (
	sightSaidNone    = iota
	sightSaidHeld    // Talos holds the addresses
	sightSaidNodes   // it holds none; the list is made without them and refused by the engines
	sightSaidMembers // it holds none; discovery's members are used
	sightSaidRefused // it holds none; discovery's members are listed and refused
	sightSaidNothing // it holds none; no machine is listed
)

// sayAPIServers logs, when it changes, what the pass found of the API
// servers' addresses and what the list is made of. A state it cannot tell
// changes nothing.
func (c *Collector) sayAPIServers(r TalosReader, listed int, err error) {
	// whenMissing is what the list is when Talos holds no address.
	whenMissing := func() int {
		switch {
		case listed == 0:
			return sightSaidNothing
		case errors.Is(err, ErrNoAPIServerAddresses):
			return sightSaidNodes
		case err == nil:
			return sightSaidMembers
		default:
			return sightSaidRefused
		}
	}
	said := sightSaidNone
	if a, ok := r.(apiServerAddrsReader); ok {
		switch a.apiServerAddrs() {
		case addrsHeld:
			said = sightSaidHeld
		case addrsMissing:
			said = whenMissing()
		}
	} else if errors.Is(err, ErrNoAPIServerAddresses) {
		said = whenMissing()
	}
	if said == sightSaidNone || said == c.sightSaid {
		return
	}
	was := c.sightSaid
	c.sightSaid = said
	if c.Log == nil {
		return
	}
	const missing = "agent: Talos holds no address of an API server (talosctl get endpoints kube-apiserver on a control plane): the control planes' Talos may not reach the cluster endpoint"
	switch said {
	case sightSaidNodes:
		c.Log.Warn(missing + "; the machines are listed without them, a control plane only where its own Talos says it is one, and apply and upgrade refuse the list")
	case sightSaidMembers:
		c.Log.Warn(missing + "; Talos discovery's members name every machine and are used")
	case sightSaidRefused:
		c.Log.Warn(missing + "; Talos discovery's members are listed, and apply and upgrade refuse the list while it cannot be checked")
	case sightSaidNothing:
		c.Log.Warn(missing + "; no machine is listed")
	case sightSaidHeld:
		if was != sightSaidNone {
			c.Log.Info("agent: Talos holds the API servers' addresses again")
		}
	}
}

// Collect reads the cluster once. An error means that there is no snapshot
// at all; what could not be read on one machine is a Problem in a snapshot
// that holds the rest.
func (c *Collector) Collect(ctx context.Context) (Snapshot, error) {
	if c.Open == nil || c.Keys == nil {
		return Snapshot{}, errors.New("observe: a collector needs a reader and a key store")
	}
	key, err := c.Keys.Key(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if key == nil {
		return Snapshot{}, ErrNoDigestKey
	}
	r, err := c.Open(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrTalosUnreachable, err)
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	b := &builder{key: key, snap: Snapshot{KeyGen: key.Gen()}}
	// One pass at a time reads and writes the node IPs kept.
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodeIPs == nil {
		c.nodeIPs = map[string]netip.Addr{}
	}

	timeout := c.MachineTimeout
	if timeout <= 0 {
		timeout = DefaultMachineTimeout
	}
	maxMachines := c.MaxMachines
	if maxMachines <= 0 {
		maxMachines = DefaultMaxMachines
	}

	var targets []target
	seen, member := map[string]bool{}, map[string]bool{}
	members, err := func() ([]Member, error) {
		mctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return r.Members(mctx)
	}()
	c.sayAPIServers(r, len(members), err)
	switch {
	case errors.Is(err, ErrNoAPIServerAddresses) && len(members) > 0:
		// Listed while Talos holds no API server's address: said by its
		// own code; the engines refuse it.
		b.limit("", KindMember, ProblemNoAPIServerAddresses)
		switch {
		case errors.Is(err, ErrMembersPartial):
			b.limit("", KindMember, ProblemMembersPartial)
		case errors.Is(err, ErrRolesConflict) || errors.Is(err, ErrRolesUnconfirmed):
			b.problem("", KindMember, err)
		}
	case errors.Is(err, ErrMembersPartial):
		b.limit("", KindMember, ProblemMembersPartial)
	case errors.Is(err, ErrNodesUnchecked):
		// Discovery's members, as before the Nodes were read: no
		// problem for a view; the engines refuse them.
	case errors.Is(err, ErrWorkersUnseen):
		// The control planes alone: listed, and said to be not all.
		b.limit("", KindMember, ProblemDenied)
	case err != nil:
		b.problem("", KindMember, err)
	}
	if len(members) > maxMachines {
		members = members[:maxMachines]
		b.limit("", KindMember, ProblemTooMany)
	}
	// What is kept is bounded by the members listed: a member that left
	// the list is forgotten. A list that could not be read forgets nothing.
	if err == nil {
		listed := map[string]bool{}
		for _, m := range members {
			listed[m.ID] = true
		}
		for id := range c.nodeIPs {
			if !listed[id] {
				delete(c.nodeIPs, id)
			}
		}
	}
	for _, m := range members {
		// The machine is first reached at its first address that may be
		// sent. Talos sorts a member's addresses by value, so on a machine
		// with several networks that is not always the address Kubernetes
		// knows it by: the read of the machine names it by its node IP
		// (nodeAddress) before anything else.
		addr := ""
		for _, a := range m.Addresses {
			if sendable(a) {
				addr = a.String()
				break
			}
		}
		if addr == "" {
			b.limit("", KindMember, ProblemNoAddress)
			continue
		}
		// Of two members at one address the first is shown (join).
		targets = append(targets, target{addr: addr, controlPlane: m.ControlPlane, name: m.ID, member: &m})
		// A node named to the collector by any of a member's addresses is
		// that member, whichever address the member is named by.
		for _, a := range m.Addresses {
			if sendable(a) {
				member[a.String()] = true
			}
		}
	}
	for _, n := range c.Nodes {
		a, err := netip.ParseAddr(n)
		if err != nil || !sendable(a) {
			return Snapshot{}, errors.New("observe: a node to read is not an address without a zone")
		}
		if !seen[a.String()] && !member[a.String()] {
			seen[a.String()] = true
			targets = append(targets, target{addr: a.String()})
		}
	}
	if len(targets) == 0 {
		// Why the list gave none goes with it, in its words only.
		if f := (*SightFailure)(nil); errors.As(err, &f) {
			return Snapshot{}, fmt.Errorf("%w: %w", ErrNoMachines, f)
		}
		return Snapshot{}, ErrNoMachines
	}
	if len(targets) > maxMachines {
		targets = targets[:maxMachines]
		b.limit("", KindMember, ProblemTooMany)
	}

	b.join(targets, c.machines(ctx, r, key, targets, timeout), c.nodeIPs)
	if c.Workloads != nil {
		b.workloads(ctx, c.Workloads, timeout)
	}
	if c.Holds != nil && !DrainHoldsSkipped(ctx) {
		// Only of the machines this pass named: the hub makes no machine of
		// a hold.
		named := map[string]bool{}
		for _, o := range b.snap.Objects {
			if o.Machine != "" {
				named[o.Machine] = true
			}
		}
		b.drainHolds(ctx, c.Holds, timeout, named)
	}
	if c.Pinned != nil && !PinnedPodsSkipped(ctx) {
		named := map[string]bool{}
		for _, o := range b.snap.Objects {
			if o.Machine != "" {
				named[o.Machine] = true
			}
		}
		b.pinnedPods(ctx, c.Pinned, timeout, named)
	}
	// A pass that was called off is not a view of the cluster: its problems
	// would say that every machine failed.
	if ctx.Err() != nil {
		return Snapshot{}, errors.New("observe: the pass was stopped before it ended; there is no snapshot")
	}

	// By machine; within a machine in the order read, which keeps the
	// documents of a configuration in their own order.
	sort.SliceStable(b.snap.Objects, func(i, j int) bool { return b.snap.Objects[i].Machine < b.snap.Objects[j].Machine })
	return b.snap, nil
}

// target is a machine to read.
type target struct {
	addr         string
	controlPlane bool
	// name is the member's name: the node's own name, by which the kubelet
	// names the static pods of the machine. Empty for a machine named only
	// by its address.
	name string
	// member is the member the machine was listed as; nil for a node named
	// to the collector.
	member *Member
}

// readWidth bounds the machines read at once.
const readWidth = 16

// machines reads the targets side by side, at most readWidth at once, each
// into a builder of its own: a machine that does not answer costs its own
// deadline and not the others' turn, so that many of them (a rack without
// power) do not make the pass longer than the hub waits for an agent. The
// builders come back in the order of the targets.
func (c *Collector) machines(ctx context.Context, r TalosReader, key *Key, targets []target, timeout time.Duration) []*builder {
	out := make([]*builder, len(targets))
	var decode sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, readWidth)
	for i, t := range targets {
		one := &builder{key: key, decode: &decode}
		if t.member != nil {
			one.kept = c.nodeIPs[t.member.ID]
		}
		out[i] = one
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			one.machine(ctx, r, t, timeout)
		})
	}
	wg.Wait()
	return out
}

// join takes what each target's machine was read as, in the order of the
// targets, so that a snapshot does not depend on which machine answered
// first, and keeps the members' node IPs for the next pass. A second member
// at a taken address leaves nothing: the hub refuses a snapshot in which
// one machine has two member objects. The problem too-many of the kind
// member at that machine says that another member stands there.
func (b *builder) join(targets []target, read []*builder, nodeIPs map[string]netip.Addr) {
	named, crowded := map[string]bool{}, map[string]bool{}
	for i, t := range targets {
		one := read[i]
		if t.member != nil {
			if one.kept.IsValid() {
				nodeIPs[t.member.ID] = one.kept
			} else {
				delete(nodeIPs, t.member.ID)
			}
		}
		if named[one.at] {
			if t.member != nil && !crowded[one.at] {
				crowded[one.at] = true
				b.limit(one.at, KindMember, ProblemTooMany)
			}
			continue
		}
		named[one.at] = true
		b.snap.Objects = append(b.snap.Objects, one.snap.Objects...)
		b.snap.Problems = append(b.snap.Problems, one.snap.Problems...)
	}
}

// machine reads one machine. All its reads share one deadline: a machine
// that does not answer leaves problems behind and the pass goes on. A
// member is first named by its node IP (nodeAddress); at is the address the
// machine is named by.
func (b *builder) machine(ctx context.Context, r TalosReader, t target, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	another := false
	if t.member != nil {
		t.addr, another = b.nodeAddress(ctx, r, t.addr, *t.member, timeout)
		b.member(t.addr, *t.member)
	}
	b.at = t.addr
	if another {
		b.notRead(t)
		return
	}

	var list *allowlist.List
	v, err := r.Version(ctx, t.addr)
	if err != nil {
		b.problem(t.addr, KindVersion, err)
		v = Version{}
	} else {
		// The kernel's release goes with the version; one that cannot be
		// read is left out, and the version stands.
		kernel := optional(ctx, timeout, func(ctx context.Context) (string, error) { return r.KernelRelease(ctx, t.addr) })
		b.version(t.addr, v, kernel)
		if line, ok := talosLine(v.Tag); ok {
			list, _ = allowlist.Load(line)
		}
	}
	if st, err := r.MachineStatus(ctx, t.addr); err != nil {
		b.problem(t.addr, KindMachineStatus, err)
	} else {
		// When the machine booted goes with its status; left out when it
		// cannot be read.
		booted := optional(ctx, timeout, func(ctx context.Context) (time.Time, error) { return r.BootTime(ctx, t.addr) })
		b.machineStatus(t.addr, st, booted)
	}
	if svcs, err := r.Services(ctx, t.addr); err != nil {
		b.problem(t.addr, KindService, err)
	} else {
		if len(svcs) > maxServices {
			svcs = svcs[:maxServices]
			b.limit(t.addr, KindService, ProblemTooMany)
		}
		for _, s := range svcs {
			b.service(t.addr, s)
		}
	}
	if t.controlPlane {
		if ms, err := r.EtcdMembers(ctx, t.addr); err != nil {
			b.problem(t.addr, KindEtcdMember, err)
		} else {
			if len(ms) > maxEtcdMembers {
				ms = ms[:maxEtcdMembers]
				b.limit(t.addr, KindEtcdMember, ProblemTooMany)
			}
			for _, m := range ms {
				b.etcdMember(t.addr, m)
			}
		}
	}
	// The components are read last, after the configuration: a slow
	// answer of one of them cannot use up the deadline of the machine
	// before its configuration is read.
	defer b.components(ctx, r, t, v.Tag)

	if _, ok := talosline.Of(v.Tag); ok && talosline.BeyondNewest(v.Tag) {
		// A machine of a line newer than the newest supported one: its
		// configuration is not read, and it alone says so.
		b.limit(t.addr, WhatConfig, ProblemLineNotSupported)
		b.limit(t.addr, WhatSettings, ProblemLineNotSupported)
		return
	}
	m, err := r.MachineConfig(ctx, t.addr)
	switch {
	case errors.Is(err, ErrConfigTooLarge):
		b.limit(t.addr, WhatConfig, ProblemTooLarge)
		b.limit(t.addr, WhatSettings, ProblemTooLarge)
		return
	case errors.Is(err, agentdocs.ErrUnreadable):
		b.limit(t.addr, WhatConfig, ProblemConfigNotUnderstood)
		b.limit(t.addr, WhatSettings, ProblemConfigNotUnderstood)
		return
	case err != nil:
		b.problem(t.addr, WhatConfig, err)
		b.problem(t.addr, WhatSettings, err)
		return
	}
	// The owner's part only: the agent's documents, and the others of a
	// reserved name, are not the owner's configuration.
	raw, err := m.Bytes()
	if err != nil {
		b.limit(t.addr, WhatConfig, ProblemRead)
		b.limit(t.addr, WhatSettings, ProblemRead)
		return
	}
	if len(raw) > MaxConfigBytes {
		b.limit(t.addr, WhatConfig, ProblemTooLarge)
		b.limit(t.addr, WhatSettings, ProblemTooLarge)
		return
	}
	if list == nil {
		// No list for this machine's line, or its version is unknown: its
		// configuration leaves as digests only.
		b.limit(t.addr, WhatConfig, ProblemLineNotSupported)
	}
	// One configuration is decoded at a time, by design and not by a
	// measured need: what decoding takes in memory does not grow with the
	// machines read side by side.
	b.decode.Lock()
	defer b.decode.Unlock()
	objects, err := ConfigObjects(t.addr, raw, list, b.key, ConfigNamesTaken(ctx))
	if err != nil {
		code := ProblemRead
		if errors.Is(err, ErrConfigNotUnderstood) {
			code = ProblemConfigNotUnderstood
		}
		b.limit(t.addr, WhatConfig, code)
		b.limit(t.addr, WhatSettings, code)
		return
	}
	b.snap.Objects = append(b.snap.Objects, objects...)
	b.settings(t.addr, raw, v.Tag, list)
}

// notRead says of a machine what is said of one that answers nothing: each
// part of it as a failed read. Another machine answers at its addresses,
// and is not asked.
func (b *builder) notRead(t target) {
	whats := []string{KindVersion, KindMachineStatus, KindService}
	if t.controlPlane {
		whats = append(whats, KindEtcdMember)
	}
	whats = append(whats, WhatConfig, WhatSettings)
	if t.controlPlane {
		whats = append(whats, KindStaticPod, KindEtcdStatus)
	}
	for _, what := range append(whats, KindKubeletStatus) {
		b.limit(t.addr, what, ProblemRead)
	}
}

// settings adds the settings of a machine whose configuration was read.
// Whatever keeps them from being made is said as a problem of the settings,
// so that the hub tells "none were sent" from "none could be made".
func (b *builder) settings(addr string, raw []byte, tag string, list *allowlist.List) {
	if list == nil {
		b.limit(addr, WhatSettings, ProblemLineNotSupported)
		return
	}
	objects, tooMany, err := SettingsObjects(addr, raw, tag, list, b.key)
	switch {
	case errors.Is(err, ErrLineNotManaged):
		b.limit(addr, WhatSettings, ProblemLineNotSupported)
		return
	case errors.Is(err, ErrConfigNotUnderstood):
		b.limit(addr, WhatSettings, ProblemConfigNotUnderstood)
		return
	case err != nil:
		b.limit(addr, WhatSettings, ProblemRead)
		return
	}
	if tooMany {
		b.limit(addr, WhatSettings, ProblemTooMany)
	}
	if len(objects) == 0 {
		// A machine with no setting set still says that it was read.
		objects = []Object{{Machine: addr, Kind: SettingsKindPrefix + allowlist.LegacyKind}}
	}
	b.snap.Objects = append(b.snap.Objects, objects...)
}

// nodeAddress is the address a member is named by and read at: the first
// address of its node IP, as Talos picks it for the kubelet and Kubernetes
// shows it as the node's InternalIP, when that address is one of the
// member's addresses that are sent in clear (the first maxAddresses, without
// a zone). The node IP is asked at the member's addresses in turn, first at
// at, until the machine that answers is not another one (AskNodeIP), within
// a quarter of the machine's deadline, so that a machine that hangs on this
// read is still read for the rest.
//
// An answer of the member's own machine decides, and is kept by member id: a
// node IP that is not a sent address, or none at all, names the member by
// the address that answered. A read that fails decides nothing, and nor do
// the answers of other machines: the member keeps the node IP kept from an
// earlier pass while it is still one of its sent addresses and no other
// machine answered there, and is named by the address that did not answer
// when none is kept. So a machine that cannot be read for a while keeps its
// name, and its hub id, and its problems stand under it; and one that is
// gone is not shown with the answers of the machine that took its address:
// when another machine answers at every address, another is true, and the
// machine is not to be read at the address it is named by, the kept one or
// its first. No address leaves here that the member's addresses do not already send.
func (b *builder) nodeAddress(ctx context.Context, r TalosReader, at string, m Member, timeout time.Duration) (name string, another bool) {
	var own []netip.Addr
	for _, a := range m.Addresses[:min(len(m.Addresses), maxAddresses)] {
		if sendable(a) {
			own = append(own, a)
		}
	}
	if len(own) == 0 {
		return at, false
	}
	rctx, cancel := context.WithTimeout(ctx, timeout/4)
	defer cancel()
	asked, ip, err := AskNodeIP(rctx, r.NodeIP, own, m.Addresses)
	switch {
	case ip.IsValid():
		b.kept = ip
		return ip.String(), false
	case err != nil:
		another = errors.Is(err, ErrAnotherMachine)
		// Another machine answered at each address before asked: a kept
		// one among them is not where the member is read.
		if i := slices.Index(own, b.kept); i >= 0 && i >= slices.Index(own, asked) {
			return b.kept.String(), another
		}
	default:
		b.kept = netip.Addr{}
	}
	return asked.String(), another
}

// talosLine returns the line of a Talos version tag: "1.14" for "v1.14.5".
func talosLine(tag string) (string, bool) {
	if _, ok := allowlist.StringFormats[allowlist.FormatVersion](tag); !ok {
		return "", false
	}
	parts := strings.SplitN(strings.TrimPrefix(tag, "v"), ".", 3)
	if len(parts) < 2 {
		return "", false
	}
	return parts[0] + "." + parts[1], true
}

// builder turns what Talos reports about itself into objects. The same rule
// holds as for the configuration: a text is in clear only when it has the
// form expected at its place, and a digest otherwise.
type builder struct {
	key  *Key
	snap Snapshot
	// A machine's own builder: at is the address it is named by, kept the
	// node IP kept of its member (not valid for none), decode is held while
	// a configuration is decoded, by one machine of the pass at a time.
	at     string
	kept   netip.Addr
	decode *sync.Mutex
}

// problem records a failed read by its class. The error's text is dropped:
// an error of the Talos client can quote what it failed to decode.
func (b *builder) problem(machine, what string, err error) {
	code := ProblemRead
	if status.Code(err) == codes.PermissionDenied {
		code = ProblemDenied
	}
	b.snap.Problems = append(b.snap.Problems, Problem{Machine: machine, What: what, Code: code})
}

// limit records a problem that is not a failed call.
func (b *builder) limit(machine, what, code string) {
	b.snap.Problems = append(b.snap.Problems, Problem{Machine: machine, What: what, Code: code})
}

func (b *builder) formed(kind, path string, f allowlist.Format, s string) Field {
	if form, ok := allowlist.StringFormats[f]; ok {
		if text, ok := form(s); ok && len(text) <= allowlist.MaxClear {
			return Field{Path: path, Value: Value{Kind: KindClear, Clear: text}}
		}
	}
	return b.digest(kind, path, s)
}

// hostname is the field "hostname" of a member or an etcd member: in clear
// in the form of a host name, carrying its digest as well for a hub that
// does not take it in clear (WithoutHostNames); a digest otherwise.
func (b *builder) hostname(kind, s string) Field {
	f := b.formed(kind, "hostname", allowlist.FormatHostname, s)
	if f.Value.Kind == KindClear {
		d := b.digest(kind, "hostname", s).Value
		f.Value.Digest, f.Value.KeyGen = d.Digest, d.KeyGen
	}
	return f
}

// WithoutHostNames is the snapshot with every host name in clear replaced
// by its digest: for a hub that does not take host names in clear.
func WithoutHostNames(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen, Problems: s.Problems}
	for _, o := range s.Objects {
		if o.Kind == KindMember || o.Kind == KindEtcdMember {
			fields := make([]Field, len(o.Fields))
			for i, f := range o.Fields {
				if f.Path == "hostname" && f.Value.Kind == KindClear {
					f.Value = Value{Kind: KindDigest, Digest: f.Value.Digest, KeyGen: f.Value.KeyGen}
				}
				fields[i] = f
			}
			o.Fields = fields
		}
		out.Objects = append(out.Objects, o)
	}
	return out
}

func (b *builder) word(kind, path, s string) Field {
	if allowlist.Word(s) {
		return Field{Path: path, Value: Value{Kind: KindClear, Clear: s}}
	}
	return b.digest(kind, path, s)
}

func (b *builder) digest(kind, path, s string) Field {
	return Field{Path: path, Value: b.key.Digest(kind, templatePath(path), []byte("s:"+s))}
}

func flag(path string, v bool) Field {
	return Field{Path: path, Value: Value{Kind: KindClear, Clear: strconv.FormatBool(v)}}
}

// templatePath drops list positions, so that equal values in one list have
// equal digests wherever they stand.
func templatePath(path string) string {
	var sb strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] == '[' {
			if j := strings.IndexByte(path[i:], ']'); j > 0 {
				sb.WriteString("[]")
				i += j
				continue
			}
		}
		sb.WriteByte(path[i])
	}
	return sb.String()
}

func (b *builder) add(o Object) {
	sort.SliceStable(o.Fields, func(i, j int) bool { return o.Fields[i].Path < o.Fields[j].Path })
	b.snap.Objects = append(b.snap.Objects, o)
}

func (b *builder) member(addr string, m Member) {
	o := Object{Machine: addr, Kind: KindMember}
	o.Fields = append(o.Fields,
		// A host name is the owner's text. It leaves in clear only in the
		// strict form of a DNS name, which has no room for a sentence, a
		// URL or a key=value pair; any other text is a digest. In the
		// configuration it stays a digest. Machines are still told apart
		// by their addresses.
		b.hostname(KindMember, m.Hostname),
		b.word(KindMember, "machineType", m.MachineType),
		flag("controlPlane", m.ControlPlane),
		// The member's identifier in the cluster is the owner's choice of
		// node name: a digest keeps it comparable without showing it.
		b.digest(KindMember, "id", m.ID),
	)
	addrs := m.Addresses
	if len(addrs) > maxAddresses {
		addrs = addrs[:maxAddresses]
		b.limit(addr, KindMember, ProblemTooMany)
	}
	for i, a := range addrs {
		path := "addresses[" + strconv.Itoa(i) + "]"
		if !sendable(a) {
			o.Fields = append(o.Fields, b.digest(KindMember, path, a.String()))
			continue
		}
		o.Fields = append(o.Fields, Field{Path: path, Value: Value{Kind: KindClear, Clear: a.String()}})
	}
	b.add(o)
}

func (b *builder) version(addr string, v Version, kernel string) {
	o := Object{Machine: addr, Kind: KindVersion, Fields: []Field{
		b.formed(KindVersion, "tag", allowlist.FormatVersion, v.Tag),
		b.word(KindVersion, "os", v.OS),
		b.word(KindVersion, "arch", v.Arch),
	}}
	if kernel != "" {
		o.Fields = append(o.Fields, b.formed(KindVersion, "kernel", allowlist.FormatKernel, kernel))
	}
	b.add(o)
}

// bootTimeBounds: a boot time is sent in clear only between these, as
// whole seconds; anything else is a clock that was wrong at boot.
var bootTimeBounds = [2]time.Time{time.Date(2001, 9, 9, 1, 46, 40, 0, time.UTC), time.Date(5138, 11, 16, 9, 46, 39, 0, time.UTC)}

func (b *builder) machineStatus(addr string, s MachineStatus, booted time.Time) {
	o := Object{Machine: addr, Kind: KindMachineStatus, Fields: []Field{
		b.word(KindMachineStatus, "stage", s.Stage),
		flag("ready", s.Ready),
	}}
	if !booted.Before(bootTimeBounds[0]) && !booted.After(bootTimeBounds[1]) {
		o.Fields = append(o.Fields, Field{Path: "bootTime", Value: Value{Kind: KindClear, Clear: strconv.FormatInt(booted.Unix(), 10)}})
	}
	unmet := s.Unmet
	if len(unmet) > maxUnmet {
		unmet = unmet[:maxUnmet]
		b.limit(addr, KindMachineStatus, ProblemTooMany)
	}
	for i, u := range unmet {
		p := "unmetConditions[" + strconv.Itoa(i) + "]."
		o.Fields = append(o.Fields,
			b.word(KindMachineStatus, p+"name", u.Name),
			// The reason is a sentence: it can name anything.
			b.digest(KindMachineStatus, p+"reason", u.Reason),
		)
	}
	b.add(o)
}

func (b *builder) service(addr string, s Service) {
	o := Object{Machine: addr, Kind: KindService, Name: b.formed(KindService, "id", allowlist.FormatName, s.ID).Value}
	o.Fields = append(o.Fields,
		b.word(KindService, "state", s.State),
		flag("health.unknown", s.HealthUnknown),
		flag("health.healthy", s.Healthy),
	)
	if s.LastMessage != "" {
		// A health message is a sentence of the service: a digest.
		o.Fields = append(o.Fields, b.digest(KindService, "health.lastMessage", s.LastMessage))
	}
	b.add(o)
}

func (b *builder) etcdMember(addr string, m EtcdMember) {
	b.add(Object{Machine: addr, Kind: KindEtcdMember,
		Name: Value{Kind: KindClear, Clear: strconv.FormatUint(m.ID, 16)},
		Fields: []Field{
			b.hostname(KindEtcdMember, m.Hostname),
			flag("learner", m.Learner),
		}})
}

// optional reads a value a machine is shown without: within an eighth of
// the machine's deadline, so that a machine that hangs on it is still read
// for the rest, and the zero value when it fails.
func optional[T any](ctx context.Context, timeout time.Duration, read func(context.Context) (T, error)) T {
	rctx, cancel := context.WithTimeout(ctx, timeout/8)
	defer cancel()
	v, err := read(rctx)
	if err != nil {
		var zero T
		return zero
	}
	return v
}

// kernelAndBootPaths are the fields, by kind, that an older hub does not
// take.
var kernelAndBootPaths = map[[2]string]bool{{KindVersion, "kernel"}: true, {KindMachineStatus, "bootTime"}: true}

// WithoutAPIServerAddressesProblem is the snapshot with the problem
// ProblemNoAPIServerAddresses told as ProblemRead: for a hub that does
// not take that code.
func WithoutAPIServerAddressesProblem(s Snapshot) Snapshot {
	return toldAsRead(s, ProblemNoAPIServerAddresses)
}

// WithoutMembersPartialProblem is the snapshot with the problem
// ProblemMembersPartial told as ProblemRead: for a hub that does not take
// that code.
func WithoutMembersPartialProblem(s Snapshot) Snapshot {
	return toldAsRead(s, ProblemMembersPartial)
}

func toldAsRead(s Snapshot, code string) Snapshot {
	out := s
	out.Problems = nil
	for _, p := range s.Problems {
		if p.Code == code {
			p.Code = ProblemRead
		}
		out.Problems = append(out.Problems, p)
	}
	return out
}

// WithoutKernelAndBoot is the snapshot without a machine's kernel release
// and boot time: for a hub that does not take them.
func WithoutKernelAndBoot(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen, Problems: s.Problems}
	for _, o := range s.Objects {
		var fields []Field
		for _, f := range o.Fields {
			if !kernelAndBootPaths[[2]string{o.Kind, f.Path}] {
				fields = append(fields, f)
			}
		}
		o.Fields = fields
		out.Objects = append(out.Objects, o)
	}
	return out
}
