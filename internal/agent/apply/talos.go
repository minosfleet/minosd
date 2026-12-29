package apply

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/minosfleet/minosd/internal/agent/apigate"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// Mode is how a configuration is applied: in TRY, which Talos activates
// without keeping and takes back after its window, or in NO_REBOOT, which
// Talos activates and keeps. The engine never asks for any other mode: no
// reboot, no staged change.
type Mode int

const (
	ModeTry Mode = iota + 1
	ModeNoReboot
)

// Talos is what the engine asks of the Talos API: the observe mode's reads,
// five reads of its own, and Apply, the one call of the apply engine that
// changes a machine.
type Talos interface {
	observe.TalosReader
	// StoredConfig is the configuration the machine keeps (the resource
	// MachineConfig "persistent"); found is false when the resource does
	// not exist, which after a boot it does not until an apply that keeps:
	// a missing one says nothing about what the machine keeps (pending,
	// with ActiveVersion, decides).
	// It is split as MachineConfig is (agentdocs).
	StoredConfig(ctx context.Context, node string) (stored agentdocs.Machine, found bool, err error)
	// ActiveVersion is the version of the active MachineConfig resource.
	// A machine starts it at 1; every apply, a try's and its rollback
	// included, raises it. Two stands (Talos 1.13.12, 1.14.5) were seen at 1
	// after a reboot, 2 under a try and 3 after its rollback, with no stored
	// configuration resource at any point.
	ActiveVersion(ctx context.Context, node string) (uint64, error)
	// StaticPods are the statuses of the static pods of a machine with the
	// version of each status resource, which grows with every change.
	StaticPods(ctx context.Context, node string) ([]PodReading, error)
	// EtcdMemberHealthy asks the etcd member of a control plane, now, for
	// its status and the cluster's alarms: no error, a leader, no alarm.
	EtcdMemberHealthy(ctx context.Context, node string) (bool, error)
	// APIServerPort is the port the machine's active configuration gives
	// its API server (apigate.ReadPort): 6443 when it gives none.
	APIServerPort(ctx context.Context, node string) (int, error)
	// Apply sends a whole machine configuration to one machine. The error
	// is ErrLocked when the machine was applying another configuration,
	// and otherwise carries nothing Talos said.
	Apply(ctx context.Context, node string, cfg []byte, mode Mode, window time.Duration) error
}

// PodReading is one static pod's status as read: its id, whether its Ready
// condition is true, and the version of the resource.
type PodReading struct {
	ID      string
	Ready   bool
	Version uint64
}

// ErrLocked is Talos's answer to an apply while another apply on the same
// machine is in progress.
var ErrLocked = errors.New("apply: the machine is applying another configuration")

// applyError is the class of an error of an apply, and nothing of its text:
// Talos answers FailedPrecondition when another apply holds the machine.
func applyError(err error) error {
	// FailedPrecondition is also Talos's answer while the machine reboots
	// after an apply; only the lock's own words are taken for the lock.
	// The text is read here and never kept.
	if st, ok := status.FromError(err); ok && st.Code() == codes.FailedPrecondition &&
		strings.Contains(st.Message(), "another apply configuration is already in progress") {
		return ErrLocked
	}
	var ne *client.NodeError
	if errors.As(err, &ne) {
		return applyError(ne.Err)
	}
	return ErrApply
}

// ErrApply is every other refusal of an apply. What Talos said is dropped:
// its message can quote the configuration (Talos 1.13 puts a difference
// with secrets in it).
var ErrApply = errors.New("apply: Talos refused the configuration or could not be asked")

// talos reads through observe's reader and applies through its own client,
// both made from the credential the cluster mounts into the pod.
type talos struct {
	observe.TalosReader
	c *client.Client
}

// OpenTalos opens the reader and the writer of one machine step from the
// talosconfig at path, both through the same endpoints
// (observe.ClientOptions). The file is never written.
func OpenTalos(ctx context.Context, path, contextName string, learned *observe.TalosEndpoints, nodes observe.NodeLister) (Talos, error) {
	r, err := observe.OpenTalos(ctx, path, contextName, learned, nodes)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("apply: the Talos credential cannot be read")
	}
	cfg, err := clientconfig.FromBytes(raw)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("apply: the Talos credential file is not a talosconfig")
	}
	c, err := client.New(ctx, observe.ClientOptions(cfg, contextName, learned)...)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("apply: no Talos client can be made from the credential file")
	}
	return wrapTalos(r, c), nil
}

// wrapTalos is the Talos API of the reader r and the client c: one that
// reads the machines' Nodes (observe.NodeMetaReader) when r does, and one
// that does not otherwise, so that the engine keeps the settling time
// rather than wait for a Node it cannot read.
func wrapTalos(r observe.TalosReader, c *client.Client) Talos {
	t := &talos{TalosReader: r, c: c}
	if _, ok := r.(observe.NodeMetaReader); ok {
		return &metaTalos{talos: t}
	}
	return t
}

// The Talos API the engine opens reads keys and Nodes' labels: a wrapper
// that lost either would refuse every rollout of a layer by keys.
var (
	_ observe.KeyReader   = (*talos)(nil)
	_ observe.KeyReader   = (*metaTalos)(nil)
	_ observe.LabelReader = (*talos)(nil)
)

// MachineKeys reads a machine's keys through the reader
// (observe.KeyReader), so that a layer that names its machine by keys and
// a described machine are held to the machine in a rollout as in a
// comparison; a reader that reads no keys knows none of them.
func (t *talos) MachineKeys(ctx context.Context, node string) machinekeys.Seen {
	kr, ok := t.TalosReader.(observe.KeyReader)
	if !ok {
		return machinekeys.Seen{Name: node}
	}
	return kr.MachineKeys(ctx, node)
}

// metaTalos is a talos whose reader reads the machines' Nodes.
type metaTalos struct{ *talos }

// NodeLabels reads the labels of the machine's node through the reader,
// which reads them as Talos holds them (observe.LabelReader).
func (t *talos) NodeLabels(ctx context.Context, node string) (map[string]string, error) {
	lr, ok := t.TalosReader.(observe.LabelReader)
	if !ok {
		return nil, observe.ErrNodeLabels
	}
	return lr.NodeLabels(ctx, node)
}

// NodeMeta reads the labels and annotations of the machine's node through
// the reader, as Talos holds them (observe.NodeMetaReader).
func (t *metaTalos) NodeMeta(ctx context.Context, node string) (map[string]string, map[string]string, error) {
	return t.TalosReader.(observe.NodeMetaReader).NodeMeta(ctx, node)
}

func (t *talos) Close() error {
	err := t.c.Close()
	if rerr := t.TalosReader.Close(); err == nil {
		err = rerr
	}
	return err
}

func (t *talos) Apply(ctx context.Context, node string, cfg []byte, mode Mode, window time.Duration) error {
	req := &machineapi.ApplyConfigurationRequest{Data: cfg}
	switch mode {
	case ModeTry:
		req.Mode = machineapi.ApplyConfigurationRequest_TRY
		req.TryModeTimeout = durationpb.New(window)
	case ModeNoReboot:
		req.Mode = machineapi.ApplyConfigurationRequest_NO_REBOOT
	default:
		return ErrApply
	}
	resp, err := t.c.ApplyConfiguration(client.WithNode(ctx, node), req)
	if err != nil {
		return applyError(err)
	}
	// One answer, in the mode asked for: anything else is not what was
	// meant to happen.
	msgs := resp.GetMessages()
	if len(msgs) != 1 || msgs[0].GetMode() != req.Mode {
		return ErrApply
	}
	return nil
}

func (t *talos) StoredConfig(ctx context.Context, node string) (agentdocs.Machine, bool, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), t.c.COSI, config.PersistentID)
	if err != nil {
		// The resource client says "not found" in its own error, not in a
		// gRPC status (a stand showed it after a reboot).
		if state.IsNotFoundError(err) || status.Code(err) == codes.NotFound {
			return agentdocs.Machine{}, false, nil
		}
		return agentdocs.Machine{}, false, errors.New("apply: the stored configuration cannot be read")
	}
	m, err := observe.ReadConfig(mc.Provider())
	if err != nil {
		return agentdocs.Machine{}, false, err
	}
	return m, true, nil
}

func (t *talos) ActiveVersion(ctx context.Context, node string) (uint64, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), t.c.COSI, config.ActiveID)
	if err != nil {
		return 0, errors.New("apply: the active configuration cannot be read")
	}
	return mc.Metadata().Version().Value(), nil
}

// podReady is the part of a pod's status read: its conditions, nothing else.
type podReady struct {
	Conditions []struct {
		Type   string `json:"type"`
		Status string `json:"status"`
	} `json:"conditions"`
}

func (t *talos) StaticPods(ctx context.Context, node string) ([]PodReading, error) {
	list, err := safe.StateListAll[*k8s.StaticPodStatus](client.WithNode(ctx, node), t.c.COSI)
	if err != nil {
		return nil, errors.New("apply: the static pods cannot be read")
	}
	var out []PodReading
	for r := range list.All() {
		raw, err := json.Marshal(r.TypedSpec().PodStatus)
		if err != nil {
			return nil, errors.New("apply: a static pod status cannot be read")
		}
		var st podReady
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, errors.New("apply: a static pod status cannot be read")
		}
		p := PodReading{ID: r.Metadata().ID(), Version: r.Metadata().Version().Value()}
		for _, c := range st.Conditions {
			if c.Type == "Ready" {
				p.Ready = c.Status == "True"
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// APIServerPort reads the machine's active configuration and takes the one
// number; nothing else of it is kept.
func (t *talos) APIServerPort(ctx context.Context, node string) (int, error) {
	return apigate.ReadPort(ctx, t, node)
}

func (t *talos) EtcdMemberHealthy(ctx context.Context, node string) (bool, error) {
	ctx = client.WithNode(ctx, node)
	st, err := t.c.EtcdStatus(ctx)
	if err != nil {
		return false, errors.New("apply: etcd's status cannot be read")
	}
	msgs := st.GetMessages()
	if len(msgs) != 1 {
		return false, nil
	}
	ms := msgs[0].GetMemberStatus()
	if ms == nil || len(ms.GetErrors()) > 0 || ms.GetLeader() == 0 || ms.GetIsLearner() {
		return false, nil
	}
	al, err := t.c.EtcdAlarmList(ctx)
	if err != nil {
		return false, errors.New("apply: etcd's alarms cannot be read")
	}
	for _, a := range al.GetMessages() {
		if len(a.GetMemberAlarms()) > 0 {
			return false, nil
		}
	}
	return true, nil
}
