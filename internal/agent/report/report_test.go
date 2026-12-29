package report

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/talostest"
)

// cluster answers as two machines of a cluster would.
type cluster struct{ configs map[string][]byte }

func (cluster) Close() error { return nil }
func (cluster) Members(context.Context) ([]observe.Member, error) {
	return []observe.Member{
		{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("fe80::1%eth0")}},
		{ID: "A Node", Hostname: "A Host", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr("fd00::3")}},
		{ID: "nowhere", Hostname: "nowhere"},
	}, nil
}
func (cluster) Version(_ context.Context, node string) (observe.Version, error) {
	if node == "10.0.0.2" {
		return observe.Version{Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, nil
	}
	return observe.Version{Tag: "not a tag", OS: "linux", Arch: "arm64"}, nil
}
func (cluster) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	return observe.MachineStatus{Stage: "running", Unmet: []observe.UnmetCondition{{Name: "nodeReady", Reason: "the node is not ready, says the owner"}}}, nil
}
func (cluster) Services(context.Context, string) ([]observe.Service, error) {
	return []observe.Service{{ID: "kubelet", State: "Running", Healthy: true, LastMessage: "a sentence"}, {ID: "Not A Name", State: "two words"}}, nil
}
func (cluster) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) {
	return []observe.EtcdMember{{ID: 0x8e9e05c52164694d, Hostname: "cp-1"}, {ID: 7, Hostname: "cp-2", Learner: true}}, nil
}

func (cluster) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return nil, nil
}
func (cluster) KubeletImage(context.Context, string) (string, error) { return "", nil }
func (cluster) NodeIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (cluster) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{}, nil
}

func (c cluster) rawConfig(_ context.Context, node string) ([]byte, error) {
	return c.configs[node], nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (c cluster) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(c.rawConfig(ctx, node))
}

func generated(t *testing.T, mt machine.Type) []byte {
	t.Helper()
	in, err := generate.NewInput("minosd-test", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func collected(t *testing.T) observe.Snapshot {
	t.Helper()
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c := cluster{configs: map[string][]byte{"10.0.0.2": generated(t, machine.TypeControlPlane), "fd00::3": generated(t, machine.TypeWorker)}}
	snap, err := (&observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return c, nil }, Keys: observe.StaticKey{K: key}}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// What the agent's collector reads of a cluster goes into chunks that the
// hub takes, every object and every problem of it, each chunk within what a
// chunk may hold.
func TestTheHubTakesTheChunksOfACollectedSnapshot(t *testing.T) {
	snap := collected(t)
	if len(snap.Problems) == 0 || len(snap.Objects) < 10 {
		t.Fatalf("the stand gave %d objects and %d problems; a member without an address and two machines were expected", len(snap.Objects), len(snap.Problems))
	}
	chunks, err := Chunks(snap)
	if err != nil {
		t.Fatal(err)
	}
	objects, problems := 0, 0
	for i, c := range chunks {
		if err := content.Check(c.Objects, c.Problems); err != nil {
			t.Errorf("chunk %d of what the agent sends is refused by the hub: %v", i+1, err)
		}
		objects += len(c.Objects)
		problems += len(c.Problems)
	}
	if objects != len(snap.Objects) || problems != len(snap.Problems) {
		t.Errorf("%d objects and %d problems in the chunks, %d and %d in the snapshot", objects, problems, len(snap.Objects), len(snap.Problems))
	}
	if one, err := Chunks(observe.Snapshot{KeyGen: snap.KeyGen}); err != nil || len(one) != 1 {
		t.Errorf("a snapshot of nothing is %d chunks, %v; want one empty chunk", len(one), err)
	}
}

// twins is a cluster whose two members stand at the same addresses, with
// the node IP read or not.
type twins struct {
	cluster
	nodeIP []netip.Addr
}

func (twins) Members(context.Context) ([]observe.Member, error) {
	addrs := []netip.Addr{netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("10.0.0.9")}
	return []observe.Member{
		{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: addrs},
		{ID: "cp-1-again", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: addrs},
	}, nil
}

func (w twins) NodeIP(context.Context, string) ([]netip.Addr, error) {
	if w.nodeIP == nil {
		return nil, errors.New("no node IP")
	}
	return w.nodeIP, nil
}

// Two members at one address: the hub takes what the collector makes of
// them, chunk by chunk and whole, with the node IP read and not.
func TestTheHubTakesTwoMembersAtOneAddress(t *testing.T) {
	cfg := map[string][]byte{"10.0.0.2": generated(t, machine.TypeControlPlane), "10.0.0.9": generated(t, machine.TypeControlPlane)}
	for _, nodeIP := range [][]netip.Addr{{netip.MustParseAddr("10.0.0.9")}, nil} {
		key, err := observe.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		r := twins{cluster: cluster{configs: cfg}, nodeIP: nodeIP}
		snap, err := (&observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Keys: observe.StaticKey{K: key}}).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		chunks, err := Chunks(snap)
		if err != nil {
			t.Fatal(err)
		}
		var all []*linkv1alpha1.ObservedObject
		for i, c := range chunks {
			if err := content.Check(c.Objects, c.Problems); err != nil {
				t.Errorf("node IP %v: chunk %d is refused by the hub: %v", nodeIP, i+1, err)
			}
			all = append(all, c.Objects...)
		}
		if err := content.CheckWhole(all); err != nil {
			t.Errorf("node IP %v: the snapshot is refused whole by the hub: %v", nodeIP, err)
		}
	}
}

// A snapshot larger than a chunk is split, in order, and no chunk is
// larger than the hub takes.
func TestALargeSnapshotIsSplit(t *testing.T) {
	snap := collected(t)
	one := snap.Objects
	var want []string
	for i := range 400 {
		for _, o := range one {
			o.Machine = netip.AddrFrom4([4]byte{10, 1, byte(i / 250), byte(i % 250)}).String()
			snap.Objects = append(snap.Objects, o)
		}
	}
	for _, o := range snap.Objects {
		want = append(want, o.Machine+" "+o.Kind)
	}
	chunks, err := Chunks(snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) < 2 {
		t.Fatalf("%d chunks for %d objects; the snapshot of the test no longer needs two", len(chunks), len(snap.Objects))
	}
	var got []string
	for i, c := range chunks {
		if n := (&linkChunk{c}).size(); n > content.MaxChunkBytes-chunkHeadroom {
			t.Errorf("chunk %d has %d bytes of content, more than a chunk takes", i+1, n)
		}
		if len(c.Objects) > content.MaxChunkObjects {
			t.Errorf("chunk %d has %d objects", i+1, len(c.Objects))
		}
		for _, o := range c.Objects {
			got = append(got, o.GetMachine()+" "+o.GetKind())
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Error("the chunks do not hold the objects of the snapshot in their order")
	}
}

// A digest of another key generation than the snapshot's is not sent: the
// hub would read it as one of the snapshot's generation and compare it.
// Model trace: A7-key-change (S6, A7), the agent's half.
func TestADigestOfAnotherKeyGenerationIsNotSent(t *testing.T) {
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	d := key.Digest(observe.KindMember, "hostname", []byte("s:x"))
	s := observe.Snapshot{KeyGen: key.Gen() + "-next", Objects: []observe.Object{{Machine: "10.0.0.2", Kind: observe.KindMember, Fields: []observe.Field{{Path: "hostname", Value: d}}}}}
	if _, err := Chunks(s); err == nil {
		t.Fatal("a snapshot with a digest of another key generation was put into chunks")
	}
	s.KeyGen = key.Gen()
	if _, err := Chunks(s); err != nil {
		t.Fatal(err)
	}
}

// linkChunk measures a chunk as it goes onto the wire.
type linkChunk struct{ c Chunk }

func (l *linkChunk) size() int {
	return proto.Size(&linkv1alpha1.SnapshotChunkRequest{Objects: l.c.Objects, Problems: l.c.Problems})
}

func (cluster) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (cluster) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
