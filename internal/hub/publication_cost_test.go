package hub

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/report"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
	"github.com/minosfleet/minosd/internal/talostest"
)

// fleetCluster answers as a cluster of n machines would, three of them
// control plane machines, each with the configuration Talos generates.
type fleetCluster struct {
	n            int
	controlPlane []byte
	worker       []byte
}

func (c fleetCluster) addr(i int) netip.Addr {
	return netip.AddrFrom4([4]byte{10, 0, byte(i / 250), byte(1 + i%250)})
}
func (fleetCluster) Close() error { return nil }
func (c fleetCluster) Members(context.Context) ([]observe.Member, error) {
	var out []observe.Member
	for i := range c.n {
		m := observe.Member{ID: fmt.Sprintf("node-%d", i), Hostname: fmt.Sprintf("node-%d", i), MachineType: "worker", Addresses: []netip.Addr{c.addr(i)}}
		if i < 3 {
			m.MachineType, m.ControlPlane = "controlplane", true
		}
		out = append(out, m)
	}
	return out, nil
}
func (fleetCluster) Version(context.Context, string) (observe.Version, error) {
	return observe.Version{Tag: "v1.14.5", OS: "linux", Arch: "amd64"}, nil
}
func (fleetCluster) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	return observe.MachineStatus{Stage: "running", Ready: true}, nil
}
func (fleetCluster) Services(context.Context, string) ([]observe.Service, error) {
	var out []observe.Service
	for _, id := range []string{"apid", "containerd", "cri", "kubelet", "machined", "trustd", "udevd", "etcd"} {
		out = append(out, observe.Service{ID: id, State: "Running", Healthy: true})
	}
	return out, nil
}
func (fleetCluster) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) {
	return []observe.EtcdMember{{ID: 1, Hostname: "node-0"}, {ID: 2, Hostname: "node-1"}, {ID: 3, Hostname: "node-2"}}, nil
}

func (fleetCluster) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return nil, nil
}
func (fleetCluster) KubeletImage(context.Context, string) (string, error) { return "", nil }
func (fleetCluster) NodeIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (fleetCluster) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{}, nil
}

func (c fleetCluster) rawConfig(_ context.Context, node string) ([]byte, error) {
	for i := range 3 {
		if c.addr(i).String() == node {
			return c.controlPlane, nil
		}
	}
	return c.worker, nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (c fleetCluster) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(c.rawConfig(ctx, node))
}

// TestPublicationCost measures what it costs the hub to take and publish
// the snapshot of a cluster of 200 machines as the agent's collector makes
// it: over the link's listener, through the check of every chunk, the
// derivation of the view and the one commit. It is a measurement, not a
// check, and runs only when asked: "make commit-cost"
// (docs/adr/0039-snapshot-commits.md).
func TestPublicationCost(t *testing.T) {
	if os.Getenv("MINOSD_COMMIT_COST") == "" {
		t.Skip("a measurement, not a check: run make commit-cost")
	}
	ctx := context.Background()
	dir := t.TempDir()
	if d := os.Getenv("MINOSD_COMMIT_COST_DIR"); d != "" {
		var err error
		if dir, err = os.MkdirTemp(d, "minosd-publication-cost-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, id.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", AttachmentState: "attached"}); err != nil {
			return err
		}
		if err := q.InsertLinkBinding(ctx, string(id.Binding), "cl-1", 1); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, string(id.Binding))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	srv, err := link.New(link.Options{CA: ca, Store: st, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: log,
		Publish: ViewPublisher(log, func() events.Publisher { return noEvents{} })})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- srv.Serve(serveCtx, ln, 2*time.Second) }()
	t.Cleanup(func() { stop(); <-ended })

	config := func(mt machine.Type) []byte {
		in, err := generate.NewInput("minosd-cost", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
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
	digestKey, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cluster := fleetCluster{n: 200, controlPlane: config(machine.TypeControlPlane), worker: config(machine.TypeWorker)}
	collected := time.Now()
	snap, err := (&observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return cluster, nil }, Keys: observe.StaticKey{K: digestKey}}).Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := report.Chunks(snap)
	if err != nil {
		t.Fatal(err)
	}
	fields, wire := 0, 0
	for _, o := range snap.Objects {
		fields += len(o.Fields)
	}
	held := int64(0)
	for _, c := range chunks {
		m := &linkv1alpha1.SnapshotChunkRequest{Objects: c.Objects, Problems: c.Problems}
		wire += proto.Size(m)
		held += content.HeldBytes(m)
	}
	t.Logf("a cluster of %d machines: %d objects, %d fields, %d bytes on the wire in %d chunks, counted as %d bytes of the room for snapshots (%d in all); collected and put into chunks in %s",
		cluster.n, len(snap.Objects), fields, wire, len(chunks), held, int64(link.DefaultMaxAssemblyBytes), time.Since(collected).Round(time.Millisecond))

	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool(), Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, ForceAttemptHTTP2: true}
	t.Cleanup(tr.CloseIdleConnections)
	agent := linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: tr, Timeout: time.Minute}, "https://"+ln.Addr().String())
	hello, err := agent.Hello(ctx, connect.NewRequest(&linkv1alpha1.HelloRequest{Stream: "s1", KeyGeneration: snap.KeyGen, BufferedLow: 1}))
	if err != nil || hello.Msg.GetSession() == nil {
		t.Fatalf("Hello: %v, %v", hello, err)
	}
	const rounds = 15
	whole, last := make([]time.Duration, rounds), make([]time.Duration, rounds)
	for r := range rounds {
		start := time.Now()
		for i, c := range chunks {
			at := time.Now()
			resp, err := agent.SnapshotChunk(ctx, connect.NewRequest(&linkv1alpha1.SnapshotChunkRequest{
				Epoch: hello.Msg.GetSession().GetEpoch(), Stream: "s1", Snapshot: fmt.Sprintf("snap-%d", r), AsOf: 1, KeyGeneration: snap.KeyGen,
				Index: uint32(i + 1), Count: uint32(len(chunks)), Objects: c.Objects, Problems: c.Problems}))
			if err != nil || resp.Msg.GetChunkAck() == nil {
				t.Fatalf("round %d, chunk %d: %v, %v", r, i+1, resp, err)
			}
			last[r] = time.Since(at)
		}
		whole[r] = time.Since(start)
	}
	// The first publication has no view to be held against; the others
	// replace a view of the same key, as every later snapshot of an agent
	// does.
	first, firstLast := whole[0], last[0]
	slices.Sort(whole[1:])
	slices.Sort(last[1:])
	t.Logf("the first snapshot: %s from its first chunk to its publication, of which the last chunk (the view derived and checked, one commit) %s",
		first.Round(time.Millisecond), firstLast.Round(time.Millisecond))
	t.Logf("%d snapshots that replace a view: median %s, slowest %s; the last chunk alone: median %s, slowest %s",
		rounds-1, whole[1:][(rounds-1)/2].Round(time.Millisecond), whole[rounds-1].Round(time.Millisecond),
		last[1:][(rounds-1)/2].Round(time.Millisecond), last[rounds-1].Round(time.Millisecond))
}

func (fleetCluster) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (fleetCluster) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
