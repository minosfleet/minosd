package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	machineconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/cluster"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// MountedTalosConfig is where a pod finds the credential that its cluster
// issues for the Talos API ("Talos API access from Kubernetes").
const MountedTalosConfig = "/var/run/secrets/talos.dev/config"

// TalosReader is everything the agent asks of the Talos API. Every method
// reads; there is nothing here that could change a machine. The reads of
// machines are called side by side; Members and Close are not.
type TalosReader interface {
	// Members lists the machines of the cluster: Talos discovery's
	// members, or without discovery the API servers' addresses, etcd and
	// the Kubernetes Nodes (sight.go). With ErrWorkersUnseen the list
	// holds the control planes alone.
	Members(ctx context.Context) ([]Member, error)
	Version(ctx context.Context, node string) (Version, error)
	MachineStatus(ctx context.Context, node string) (MachineStatus, error)
	Services(ctx context.Context, node string) ([]Service, error)
	// EtcdMembers lists the etcd members as a control plane machine sees
	// them.
	EtcdMembers(ctx context.Context, node string) ([]EtcdMember, error)
	// MachineConfig returns the machine configuration as the machine holds
	// it, secrets included, split: its consumers get the owner's part and
	// a count of the agent's documents and the others of a reserved name
	// left out (agentdocs). It never leaves the process in that form.
	MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error)
	// StaticPodStatuses lists the status of each static pod the kubelet of
	// the machine runs: the resource StaticPodStatuses.kubernetes.talos.dev.
	// Never the static pods themselves (StaticPods), which hold the
	// owner's arguments and environment.
	StaticPodStatuses(ctx context.Context, node string) ([]StaticPodStatus, error)
	// KubeletImage reads the image of the kubelet from the resource
	// KubeletStatuses.kubernetes.talos.dev, which Talos 1.14 has and 1.13
	// has not. Never KubeletSpec, which holds the kubelet's arguments.
	KubeletImage(ctx context.Context, node string) (string, error)
	// EtcdStatus reads what the etcd server of a control plane machine
	// says about itself through MachineService/EtcdStatus: its version, its
	// own member id, the number of errors it reports and whether it knows a
	// leader. Never the errors' text.
	EtcdStatus(ctx context.Context, node string) (EtcdStatus, error)
	// NodeIP reads the addresses Talos picks for the kubelet's node IP
	// (NodeIPs.kubernetes.talos.dev, id "kubelet"): those the node registers
	// in Kubernetes as its InternalIP, unless the owner passes the kubelet a
	// node-ip argument of their own.
	NodeIP(ctx context.Context, node string) ([]netip.Addr, error)
	// KernelRelease reads the release of the running kernel, as uname -r
	// says it, from the one file /proc/sys/kernel/osrelease through
	// MachineService/Read: no Talos resource holds it. Read takes any path;
	// the agent passes this constant and nothing else.
	KernelRelease(ctx context.Context, node string) (string, error)
	// BootTime reads when the machine booted: MachineService/SystemStat's
	// boot_time (the kernel's btime, wall clock), and nothing else of it.
	BootTime(ctx context.Context, node string) (time.Time, error)
	Close() error
}

// kernelReleaseFile is the one file the agent reads through
// MachineService/Read (TestTheAgentReadsTheReviewedTalosTypes).
const kernelReleaseFile = "/proc/sys/kernel/osrelease"

// maxKernelRelease bounds what is read of it: a release is a few dozen
// bytes.
const maxKernelRelease = 64

// StaticPodStatus is what is read of one static pod: its id, as Talos
// names the resource ("<namespace>/<pod name>"), whether its Ready
// condition is true, the images of its containers, and of each container
// the few facts that say it cannot start (Containers). Nothing else of the
// status is read, its messages least of all; a waiting reason only when it
// is one of the closed list below.
type StaticPodStatus struct {
	ID     string
	Ready  bool
	Images []string
	// Containers are the pod's containers, in the order of Images. They
	// stay in the agent: no snapshot carries them.
	Containers []ContainerStatus
}

// ContainerStatus is what is read of one container of a static pod.
type ContainerStatus struct {
	Image string
	// Restarts is the kubelet's restart count of the container.
	Restarts int
	// Waiting is the reason the container waits, only when it is one of
	// the Waiting* words below; "" for any other reason or none.
	Waiting string
	// LastFailed says that the container's last termination ended with an
	// exit code that is not 0. The code itself is not kept.
	LastFailed bool
}

// The waiting reasons a container's status keeps: the kubelet's words for
// a container that cannot start. Any other reason is dropped where the
// status is read.
const (
	WaitingCrashLoop         = "CrashLoopBackOff"
	WaitingRunContainerError = "RunContainerError"
	WaitingInvalidImageName  = "InvalidImageName"
	WaitingErrImageNeverPull = "ErrImageNeverPull"
)

// waitingKept is the closed list of waiting reasons a container's status
// keeps.
var waitingKept = map[string]bool{
	WaitingCrashLoop: true, WaitingRunContainerError: true, WaitingInvalidImageName: true, WaitingErrImageNeverPull: true,
}

// Member is a machine of the cluster.
type Member struct {
	ID           string
	Hostname     string
	MachineType  string
	Addresses    []netip.Addr
	ControlPlane bool
	// FromNode says that the machine was listed without Talos discovery
	// (sight.go): from a Kubernetes Node, whose addresses its kubelet
	// wrote, or as an API server's address that no Node holds. An engine
	// that changes machines names such a machine only by a node IP that
	// the machine itself gives and that is one of those addresses, so a
	// machine listed twice at two of its addresses is refused, not
	// changed twice. It never leaves the agent.
	FromNode bool
}

// Version is what a machine runs.
type Version struct {
	Tag  string
	OS   string
	Arch string
	// Mode is Talos's word for how the machine runs (metal, cloud,
	// container), "" when it says none.
	Mode string
}

// MachineStatus is the stage of a machine and what keeps it from ready.
type MachineStatus struct {
	Stage string
	Ready bool
	Unmet []UnmetCondition
}

// UnmetCondition is one thing that keeps a machine from ready.
type UnmetCondition struct {
	Name   string
	Reason string
}

// Service is a Talos service on a machine.
type Service struct {
	ID            string
	State         string
	HealthUnknown bool
	Healthy       bool
	LastMessage   string
}

// EtcdMember is a member of etcd.
type EtcdMember struct {
	ID       uint64
	Hostname string
	Learner  bool
}

// EtcdStatus is what the etcd server of one control plane says about
// itself. Errors is a count: their text can name anything.
type EtcdStatus struct {
	Version   string
	MemberID  uint64
	Errors    int
	HasLeader bool
}

// talosClient reads through the Talos machinery client.
type talosClient struct {
	c *client.Client
	// nodes lists the Kubernetes Nodes when discovery does not name every
	// machine (sight.go); nil when the process has no such right.
	nodes NodeLister
	// addrs is the state of the API servers' addresses that the last
	// Members found.
	addrs int
}

// OpenTalos returns a reader that uses the credential in the talosconfig
// file at path. The file is read once: the certificate in it is short-lived
// and renewed by the cluster, so a reader is opened for one pass and closed
// after it. The file is never written or created. The reader reaches
// Talos through the context's own endpoints and, beside them, the
// API servers' addresses learned (ClientOptions); learned may be nil.
// nodes lists the machines that Talos discovery does not name (sight.go);
// it may be nil.
func OpenTalos(ctx context.Context, path, contextName string, learned *TalosEndpoints, nodes NodeLister) (TalosReader, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		// The error of the system names the path and nothing of the file.
		return nil, fmt.Errorf("observe: the Talos credential cannot be read: %w", err)
	}
	cfg, err := clientconfig.FromBytes(raw)
	if err != nil {
		return nil, errors.New("observe: the Talos credential file is not a talosconfig")
	}
	c, err := client.New(ctx, ClientOptions(cfg, contextName, learned)...)
	if err != nil {
		return nil, errors.New("observe: no Talos client can be made from the credential file")
	}
	return &talosClient{c: c, nodes: nodes}, nil
}

func (t *talosClient) Close() error { return t.c.Close() }

// APIServerAddresses reads the addresses of the cluster's API servers as
// Talos holds them: Endpoints.kubernetes.talos.dev `kube-apiserver` in the
// namespace `controlplane`, which Talos fills from Kubernetes. Addresses
// only; the resource's host names are not read.
func (t *talosClient) APIServerAddresses(ctx context.Context) ([]netip.Addr, error) {
	ep, err := safe.StateGetByID[*k8s.Endpoint](ctx, t.c.COSI, k8s.ControlPlaneAPIServerEndpointsID)
	if err != nil {
		return nil, err
	}
	// TalosEndpoints.set filters and bounds them.
	return ep.TypedSpec().Addresses, nil
}

// Members lists the cluster's machines: Talos discovery's members, or,
// where they do not name every control plane, the machines as sight.go
// lists them without discovery.
func (t *talosClient) Members(ctx context.Context) ([]Member, error) {
	ms, addrs, err := listMachinesSaying(ctx, t, t.nodes)
	t.addrs = addrs
	return ms, err
}

// apiServerAddrs is the state of the API servers' addresses that the last
// Members found (addrsHeld, addrsMissing or addrsUnknown).
func (t *talosClient) apiServerAddrs() int { return t.addrs }

// machineType reads the machine's own type: the singleton
// MachineTypes.config.talos.dev of the machine at node.
func (t *talosClient) machineType(ctx context.Context, node string) (string, error) {
	r, err := safe.StateGetByID[*config.MachineType](client.WithNode(ctx, node), t.c.COSI, config.MachineTypeID)
	if err != nil {
		return "", err
	}
	return r.MachineType().String(), nil
}

// discoveryMembers lists Talos's Member resources.
func (t *talosClient) discoveryMembers(ctx context.Context) ([]Member, error) {
	list, err := safe.StateListAll[*cluster.Member](ctx, t.c.COSI)
	if err != nil {
		return nil, err
	}
	out := make([]Member, 0, list.Len())
	for m := range list.All() {
		spec := m.TypedSpec()
		out = append(out, Member{
			ID:           m.Metadata().ID(),
			Hostname:     spec.Hostname,
			MachineType:  spec.MachineType.String(),
			Addresses:    spec.Addresses,
			ControlPlane: spec.ControlPlane != nil,
		})
	}
	return out, nil
}

func (t *talosClient) Version(ctx context.Context, node string) (Version, error) {
	resp, err := t.c.Version(client.WithNode(ctx, node))
	if err != nil {
		return Version{}, err
	}
	for _, m := range resp.GetMessages() {
		if v := m.GetVersion(); v != nil {
			return Version{Tag: v.GetTag(), OS: v.GetOs(), Arch: v.GetArch(), Mode: m.GetPlatform().GetMode()}, nil
		}
	}
	return Version{}, errors.New("observe: a version answer without a version")
}

func (t *talosClient) MachineStatus(ctx context.Context, node string) (MachineStatus, error) {
	st, err := safe.StateGetByID[*runtime.MachineStatus](client.WithNode(ctx, node), t.c.COSI, runtime.MachineStatusID)
	if err != nil {
		return MachineStatus{}, err
	}
	spec := st.TypedSpec()
	out := MachineStatus{Stage: spec.Stage.String(), Ready: spec.Status.Ready}
	for _, u := range spec.Status.UnmetConditions {
		out.Unmet = append(out.Unmet, UnmetCondition{Name: u.Name, Reason: u.Reason})
	}
	return out, nil
}

func (t *talosClient) Services(ctx context.Context, node string) ([]Service, error) {
	resp, err := t.c.ServiceList(client.WithNode(ctx, node))
	if err != nil {
		return nil, err
	}
	var out []Service
	for _, m := range resp.GetMessages() {
		for _, s := range m.GetServices() {
			h := s.GetHealth()
			out = append(out, Service{ID: s.GetId(), State: s.GetState(), HealthUnknown: h.GetUnknown(), Healthy: h.GetHealthy(), LastMessage: h.GetLastMessage()})
		}
	}
	return out, nil
}

func (t *talosClient) EtcdMembers(ctx context.Context, node string) ([]EtcdMember, error) {
	resp, err := t.c.EtcdMemberList(client.WithNode(ctx, node), &machineapi.EtcdMemberListRequest{QueryLocal: true})
	if err != nil {
		return nil, err
	}
	var out []EtcdMember
	for _, m := range resp.GetMessages() {
		for _, e := range m.GetMembers() {
			out = append(out, EtcdMember{ID: e.GetId(), Hostname: e.GetHostname(), Learner: e.GetIsLearner()})
		}
	}
	return out, nil
}

func (t *talosClient) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	r, err := safe.StateGetByID[*k8s.NodeIP](client.WithNode(ctx, node), t.c.COSI, k8s.KubeletID)
	if err != nil {
		return nil, err
	}
	return r.TypedSpec().Addresses, nil
}

// KeyReader reads the keys a machine is named by: its host name, the MAC
// addresses of its physical links and its system serial number. The agent
// reads them only to tell which machine a layer of the intent that names
// its machine by keys matches; they never leave it. A key whose read fails
// is not known; a machine that has no system information (a container) is
// known to have no serial.
type KeyReader interface {
	MachineKeys(ctx context.Context, node string) machinekeys.Seen
}

// The agent's reader reads keys: without them no layer by keys is held
// to a machine in a rollout.
var _ KeyReader = (*talosClient)(nil)

// MachineKeys reads a machine's keys through the Talos API: HostnameStatus,
// the LinkStatus of every link and SystemInformation, all NonSensitive.
// Only the host name, the MACs of physical links (Type ether, no Kind) and
// the serial number are kept; the rest of the answers is not. Beside them,
// the machine's own type (MachineTypes.config.talos.dev), to which a layer
// that says a role is held: "init" is a control plane, a failed read or
// any other type is no role.
func (t *talosClient) MachineKeys(ctx context.Context, node string) machinekeys.Seen {
	out := machinekeys.Seen{Name: node}
	switch mt, err := t.machineType(ctx, node); {
	case err != nil:
	case mt == MachineTypeControlPlane || mt == "init":
		out.Role = machinekeys.RoleControlPlane
	case mt == MachineTypeWorker:
		out.Role = machinekeys.RoleWorker
	}
	ctx = client.WithNode(ctx, node)
	if h, err := safe.StateGetByID[*network.HostnameStatus](ctx, t.c.COSI, network.HostnameID); err == nil {
		spec := h.TypedSpec()
		out.Hostnames, out.HostnameKnown = []string{spec.Hostname}, spec.Hostname != ""
		if f := spec.FQDN(); f != spec.Hostname {
			out.Hostnames = append(out.Hostnames, f)
		}
	}
	if links, err := safe.StateListAll[*network.LinkStatus](ctx, t.c.COSI); err == nil {
		out.MACsKnown = true
		for l := range links.All() {
			spec := l.TypedSpec()
			if !spec.Physical() {
				continue
			}
			// The permanent address: a bond or a driver may change the
			// one in use.
			addr := spec.PermanentAddr
			if !slices.ContainsFunc(addr, func(b byte) bool { return b != 0 }) {
				addr = spec.HardwareAddr
			}
			if m, ok := machinekeys.NormalMAC(net.HardwareAddr(addr).String()); ok {
				out.MACs = append(out.MACs, m)
			}
		}
	}
	switch si, err := safe.StateGetByID[*hardware.SystemInformation](ctx, t.c.COSI, hardware.SystemInformationID); {
	case err == nil:
		out.Serial, out.SerialKnown = si.TypedSpec().SerialNumber, true
	case state.IsNotFoundError(err):
		out.SerialKnown = true
	}
	return out
}

// LabelReader reads the labels of a machine's Kubernetes node. The agent
// reads them only to tell which targeted layers of the intent reach the
// machine; they never leave it.
type LabelReader interface {
	NodeLabels(ctx context.Context, node string) (map[string]string, error)
}

// ErrNodeLabels says that a machine's node labels could not be told: Talos
// holds no status of its node, or more than one.
var ErrNodeLabels = errors.New("observe: the machine does not hold exactly one status of its node")

// NodeLabels are the labels of the machine's Kubernetes node as Talos
// itself last read the Node (the NodeStatus resource of the machine's own
// node): read through the Talos API the agent holds, with no right in
// Kubernetes. Annotations, the other part of the status, are not kept.
func (t *talosClient) NodeLabels(ctx context.Context, node string) (map[string]string, error) {
	list, err := safe.StateListAll[*k8s.NodeStatus](client.WithNode(ctx, node), t.c.COSI)
	if err != nil {
		return nil, err
	}
	if list.Len() != 1 {
		return nil, ErrNodeLabels
	}
	out := map[string]string{}
	for r := range list.All() {
		for k, v := range r.TypedSpec().Labels {
			out[k] = v
		}
	}
	return out, nil
}

// NodeMetaReader reads the labels and annotations of a machine's
// Kubernetes node. Only the manage mode's engine reads them, to see that a
// change of node metadata it applied shows on the node; they never leave
// the agent.
type NodeMetaReader interface {
	NodeMeta(ctx context.Context, node string) (labels, annotations map[string]string, err error)
}

// NodeMeta are the labels and annotations of the machine's Kubernetes node
// as Talos itself last read the Node (the NodeStatus resource of the
// machine's own node, which Talos keeps from its watch of the Node through
// the Kubernetes API): read through the Talos API the agent holds, with no
// right in Kubernetes. Taints are not in that resource.
func (t *talosClient) NodeMeta(ctx context.Context, node string) (map[string]string, map[string]string, error) {
	list, err := safe.StateListAll[*k8s.NodeStatus](client.WithNode(ctx, node), t.c.COSI)
	if err != nil {
		return nil, nil, err
	}
	if list.Len() != 1 {
		return nil, nil, ErrNodeLabels
	}
	labels, annotations := map[string]string{}, map[string]string{}
	for r := range list.All() {
		for k, v := range r.TypedSpec().Labels {
			labels[k] = v
		}
		for k, v := range r.TypedSpec().Annotations {
			annotations[k] = v
		}
	}
	return labels, annotations, nil
}

func (t *talosClient) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), t.c.COSI, config.ActiveID)
	if err != nil {
		return agentdocs.Machine{}, err
	}
	return ReadConfig(mc.Provider())
}

// ErrConfigTooLarge is a reader's answer for a machine configuration larger
// than MaxConfigBytes: it is not split, and nothing of it is given.
var ErrConfigTooLarge = errors.New("observe: the machine configuration is larger than the agent reads")

// ReadConfig is a machine's configuration as every reader gives it: its
// text bounded by MaxConfigBytes (ErrConfigTooLarge), then split
// (agentdocs.Read); a configuration that cannot be split is
// agentdocs.ErrUnreadable. p is taken over.
func ReadConfig(p machineconfig.Provider) (agentdocs.Machine, error) {
	if p == nil {
		return agentdocs.Machine{}, agentdocs.ErrUnreadable
	}
	// A configuration whose text cannot be had is judged by the split.
	if err := WithinBound(p); errors.Is(err, ErrConfigTooLarge) {
		return agentdocs.Machine{}, err
	}
	m, err := agentdocs.Read(p)
	if err != nil {
		return agentdocs.Machine{}, agentdocs.ErrUnreadable
	}
	return m, nil
}

// ErrConfigNoText is WithinBound's answer for a configuration whose text
// cannot be had, so that its length is not known.
var ErrConfigNoText = errors.New("observe: the machine configuration gives no text to bound")

// WithinBound is ReadConfig's bound alone: ErrConfigTooLarge when the
// text of p is longer than MaxConfigBytes, ErrConfigNoText when p is nil
// or its text cannot be had. It is for a reader that takes only the parts
// of the configuration that the agent's own documents cannot hold, and so
// need not split it: such a reader refuses on either. ReadConfig refuses
// on the first only, and leaves the second to the split.
func WithinBound(p machineconfig.Provider) error {
	if p == nil {
		return ErrConfigNoText
	}
	raw, err := providerBytes(p)
	if err != nil {
		return ErrConfigNoText
	}
	if len(raw) > MaxConfigBytes {
		return ErrConfigTooLarge
	}
	return nil
}

// ReadConfigBytes is ReadConfig of a text, read as Talos's loader reads
// it without validation: for the readers that are given text, and for
// fakes, which answer as the agent's readers do.
func ReadConfigBytes(raw []byte) (agentdocs.Machine, error) {
	if len(raw) > MaxConfigBytes {
		return agentdocs.Machine{}, ErrConfigTooLarge
	}
	m, err := agentdocs.Parse(raw)
	if err != nil {
		return agentdocs.Machine{}, agentdocs.ErrUnreadable
	}
	return m, nil
}

// providerBytes is a provider's text; a provider without it panics in
// Talos's library.
func providerBytes(p machineconfig.Provider) (raw []byte, err error) {
	defer func() {
		if recover() != nil {
			raw, err = nil, agentdocs.ErrUnreadable
		}
	}()
	return p.Bytes()
}

// podStatus is the part of a pod's status the agent reads. Talos keeps the
// whole status of the pod as Kubernetes reports it; everything else in it,
// messages included, is never decoded.
type podStatus struct {
	Conditions []struct {
		Type   string `json:"type"`
		Status string `json:"status"`
	} `json:"conditions"`
	ContainerStatuses []struct {
		Image        string `json:"image"`
		RestartCount int32  `json:"restartCount"`
		State        struct {
			Waiting *struct {
				Reason string `json:"reason"`
			} `json:"waiting"`
		} `json:"state"`
		LastState struct {
			Terminated *struct {
				ExitCode int32 `json:"exitCode"`
			} `json:"terminated"`
		} `json:"lastState"`
	} `json:"containerStatuses"`
}

// decodePodStatus is the agent's reading of a static pod's status, given as
// JSON: the condition Ready, and per container its image, restart count,
// a waiting reason of the closed list, and whether its last termination
// failed.
func decodePodStatus(id string, raw []byte) (StaticPodStatus, error) {
	var st podStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return StaticPodStatus{}, errors.New("observe: a static pod status cannot be read")
	}
	s := StaticPodStatus{ID: id}
	for _, c := range st.Conditions {
		if c.Type == "Ready" {
			s.Ready = c.Status == "True"
		}
	}
	for _, c := range st.ContainerStatuses {
		s.Images = append(s.Images, c.Image)
		cs := ContainerStatus{Image: c.Image, Restarts: int(max(c.RestartCount, 0))}
		if w := c.State.Waiting; w != nil && waitingKept[w.Reason] {
			cs.Waiting = w.Reason
		}
		if t := c.LastState.Terminated; t != nil && t.ExitCode != 0 {
			cs.LastFailed = true
		}
		s.Containers = append(s.Containers, cs)
	}
	return s, nil
}

func (t *talosClient) StaticPodStatuses(ctx context.Context, node string) ([]StaticPodStatus, error) {
	list, err := safe.StateListAll[*k8s.StaticPodStatus](client.WithNode(ctx, node), t.c.COSI)
	if err != nil {
		return nil, err
	}
	out := make([]StaticPodStatus, 0, list.Len())
	for r := range list.All() {
		raw, err := json.Marshal(r.TypedSpec().PodStatus)
		if err != nil {
			return nil, errors.New("observe: a static pod status cannot be read")
		}
		s, err := decodePodStatus(r.Metadata().ID(), raw)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (t *talosClient) KubeletImage(ctx context.Context, node string) (string, error) {
	st, err := safe.StateGetByID[*k8s.KubeletStatus](client.WithNode(ctx, node), t.c.COSI, k8s.KubeletID)
	if err != nil {
		return "", err
	}
	return st.TypedSpec().Image, nil
}

func (t *talosClient) EtcdStatus(ctx context.Context, node string) (EtcdStatus, error) {
	resp, err := t.c.EtcdStatus(client.WithNode(ctx, node))
	if err != nil {
		return EtcdStatus{}, err
	}
	// A call to one node answers with one message: the member of that
	// node. More than one would not say which member is the node's own.
	msgs := resp.GetMessages()
	if len(msgs) != 1 || msgs[0].GetMemberStatus() == nil {
		return EtcdStatus{}, errors.New("observe: an etcd status answer without exactly one member")
	}
	ms := msgs[0].GetMemberStatus()
	// The version etcd's own status reports as its version, which Talos
	// passes on as the protocol version.
	if ms.GetProtocolVersion() == "" {
		return EtcdStatus{}, errors.New("observe: an etcd status answer without a version")
	}
	return EtcdStatus{
		Version:   ms.GetProtocolVersion(),
		MemberID:  ms.GetMemberId(),
		Errors:    len(ms.GetErrors()),
		HasLeader: ms.GetLeader() != 0,
	}, nil
}

func (t *talosClient) KernelRelease(ctx context.Context, node string) (string, error) {
	// The file is a few bytes: its first message holds all of it, and the
	// stream ends with the call's context.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := t.c.MachineClient.Read(client.WithNode(ctx, node), &machineapi.ReadRequest{Path: kernelReleaseFile})
	if err != nil {
		return "", err
	}
	msg, err := stream.Recv()
	if err != nil {
		return "", err
	}
	if msg.GetMetadata().GetError() != "" {
		return "", errors.New("observe: the kernel release could not be read")
	}
	b := msg.GetBytes()
	if len(b) > maxKernelRelease {
		return "", fmt.Errorf("observe: the kernel release is longer than %d bytes", maxKernelRelease)
	}
	return strings.TrimSpace(string(b)), nil
}

func (t *talosClient) BootTime(ctx context.Context, node string) (time.Time, error) {
	resp, err := t.c.MachineClient.SystemStat(client.WithNode(ctx, node), &emptypb.Empty{})
	if err != nil {
		return time.Time{}, err
	}
	for _, m := range resp.GetMessages() {
		if s := m.GetBootTime(); s > 0 && s < 1<<40 {
			return time.Unix(int64(s), 0).UTC(), nil
		}
	}
	return time.Time{}, errors.New("observe: a system stat answer without a boot time")
}
