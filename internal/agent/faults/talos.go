package faults

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// The methods of observe.TalosReader, as Talos names them in a fault.
const (
	Members       = "Members"
	Version       = "Version"
	MachineStatus = "MachineStatus"
	Services      = "Services"
	EtcdMembers   = "EtcdMembers"
	MachineConfig = "MachineConfig"

	StaticPodStatuses = "StaticPodStatuses"
	KubeletImage      = "KubeletImage"
	EtcdStatus        = "EtcdStatus"
	NodeIP            = "NodeIP"
	KernelRelease     = "KernelRelease"
	BootTime          = "BootTime"
)

// TalosOptional lists the reads of one machine that it is shown without:
// when one fails, its field is left out and nothing else is missing.
var TalosOptional = []string{KernelRelease, BootTime}

// TalosMethods lists the methods that read one machine. Each leaves a
// problem when it fails, except NodeIP: when it fails the machine keeps the
// name it had, and nothing of the machine is missing.
var TalosMethods = []string{Version, MachineStatus, Services, EtcdMembers, MachineConfig, StaticPodStatuses, KubeletImage, EtcdStatus, NodeIP}

// TalosFault is what one call answers instead of the machine.
type TalosFault struct {
	// Err is returned instead of an answer.
	Err error
	// Hang holds the call until its context ends: a machine that took the
	// call and does not answer.
	Hang bool
	// Garble changes the text of the owner's part of the machine
	// configuration that is returned, which is then read as the agent's
	// readers read (observe.ReadConfigBytes): a text Talos's loader no
	// longer reads is agentdocs.ErrUnreadable.
	Garble func([]byte) []byte
}

// Unreachable is the error of a machine that cannot be reached; it quotes
// Canary as a Talos error may quote what it failed on.
var Unreachable = status.Error(codes.Unavailable, "connection refused: "+Canary)

// Denied is the error of a call the credential does not allow.
var Denied = status.Error(codes.PermissionDenied, "not authorized: "+Canary)

// Talos is an observe.TalosReader that answers from another one, except
// where a fault is set.
type Talos struct {
	Inner observe.TalosReader

	mu     sync.Mutex
	faults map[string]TalosFault
	calls  map[string]int
}

// Fail sets what calls of the method for the node answer; an empty node
// for every node. Members takes no node.
func (t *Talos) Fail(method, node string, f TalosFault) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.faults == nil {
		t.faults = map[string]TalosFault{}
	}
	t.faults[method+" "+node] = f
}

// Clear ends every fault.
func (t *Talos) Clear() {
	t.mu.Lock()
	t.faults = nil
	t.mu.Unlock()
}

// Calls returns how many calls of the method were made for the node.
func (t *Talos) Calls(method, node string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls[method+" "+node]
}

// enter counts the call and returns its fault; ok is false for none.
func (t *Talos) enter(ctx context.Context, method, node string) (TalosFault, error, bool) {
	t.mu.Lock()
	if t.calls == nil {
		t.calls = map[string]int{}
	}
	t.calls[method+" "+node]++
	f, ok := t.faults[method+" "+node]
	if !ok {
		f, ok = t.faults[method+" "]
	}
	t.mu.Unlock()
	if !ok {
		return f, nil, false
	}
	if f.Hang {
		<-ctx.Done()
		return f, ctx.Err(), true
	}
	return f, f.Err, true
}

func (t *Talos) Close() error { return t.Inner.Close() }

func (t *Talos) Members(ctx context.Context) ([]observe.Member, error) {
	if _, err, ok := t.enter(ctx, Members, ""); ok && err != nil {
		return nil, err
	}
	return t.Inner.Members(ctx)
}

func (t *Talos) Version(ctx context.Context, node string) (observe.Version, error) {
	if _, err, ok := t.enter(ctx, Version, node); ok && err != nil {
		return observe.Version{}, err
	}
	return t.Inner.Version(ctx, node)
}

func (t *Talos) MachineStatus(ctx context.Context, node string) (observe.MachineStatus, error) {
	if _, err, ok := t.enter(ctx, MachineStatus, node); ok && err != nil {
		return observe.MachineStatus{}, err
	}
	return t.Inner.MachineStatus(ctx, node)
}

func (t *Talos) Services(ctx context.Context, node string) ([]observe.Service, error) {
	if _, err, ok := t.enter(ctx, Services, node); ok && err != nil {
		return nil, err
	}
	return t.Inner.Services(ctx, node)
}

func (t *Talos) EtcdMembers(ctx context.Context, node string) ([]observe.EtcdMember, error) {
	if _, err, ok := t.enter(ctx, EtcdMembers, node); ok && err != nil {
		return nil, err
	}
	return t.Inner.EtcdMembers(ctx, node)
}

func (t *Talos) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	f, err, ok := t.enter(ctx, MachineConfig, node)
	if ok && err != nil {
		return agentdocs.Machine{}, err
	}
	m, err := t.Inner.MachineConfig(ctx, node)
	if err != nil || !ok || f.Garble == nil {
		return m, err
	}
	raw, err := m.Bytes()
	if err != nil {
		return agentdocs.Machine{}, err
	}
	return observe.ReadConfigBytes(f.Garble(raw))
}

func (t *Talos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	if _, err, ok := t.enter(ctx, StaticPodStatuses, node); ok && err != nil {
		return nil, err
	}
	return t.Inner.StaticPodStatuses(ctx, node)
}

func (t *Talos) KubeletImage(ctx context.Context, node string) (string, error) {
	if _, err, ok := t.enter(ctx, KubeletImage, node); ok && err != nil {
		return "", err
	}
	return t.Inner.KubeletImage(ctx, node)
}

func (t *Talos) EtcdStatus(ctx context.Context, node string) (observe.EtcdStatus, error) {
	if _, err, ok := t.enter(ctx, EtcdStatus, node); ok && err != nil {
		return observe.EtcdStatus{}, err
	}
	return t.Inner.EtcdStatus(ctx, node)
}

func (t *Talos) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	if _, err, ok := t.enter(ctx, NodeIP, node); ok && err != nil {
		return nil, err
	}
	return t.Inner.NodeIP(ctx, node)
}

func (t *Talos) KernelRelease(ctx context.Context, node string) (string, error) {
	if _, err, ok := t.enter(ctx, KernelRelease, node); ok && err != nil {
		return "", err
	}
	return t.Inner.KernelRelease(ctx, node)
}

func (t *Talos) BootTime(ctx context.Context, node string) (time.Time, error) {
	if _, err, ok := t.enter(ctx, BootTime, node); ok && err != nil {
		return time.Time{}, err
	}
	return t.Inner.BootTime(ctx, node)
}

// MachineKeys passes to the reader inside, which must read keys; a reader
// that does not knows none of them.
func (t *Talos) MachineKeys(ctx context.Context, node string) machinekeys.Seen {
	kr, ok := t.Inner.(observe.KeyReader)
	if !ok {
		return machinekeys.Seen{Name: node}
	}
	return kr.MachineKeys(ctx, node)
}

// NodeLabels passes to the reader inside, which must read labels; a
// reader that cannot is an error, as a machine whose labels cannot be told.
func (t *Talos) NodeLabels(ctx context.Context, node string) (map[string]string, error) {
	lr, ok := t.Inner.(observe.LabelReader)
	if !ok {
		return nil, observe.ErrNodeLabels
	}
	return lr.NodeLabels(ctx, node)
}

// Truncate cuts a configuration after n bytes: a reply that ended early.
func Truncate(n int) func([]byte) []byte {
	return func(b []byte) []byte { return b[:min(n, len(b))] }
}

// Flip changes the byte at i: a reply damaged on its way.
func Flip(i int) func([]byte) []byte {
	return func(b []byte) []byte {
		if i < len(b) {
			b[i] ^= 0x5a
		}
		return b
	}
}

var _ observe.TalosReader = (*Talos)(nil)
