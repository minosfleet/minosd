package hub

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/report"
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

// writeTimes keeps every time the store tells of its writes, and every
// time the link tells of its publication gate.
type writeTimes struct {
	mu                       sync.Mutex
	waits, commit            []time.Duration
	gateWaits, gateHeldTimes []time.Duration
}

func (w *writeTimes) gateWaited(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gateWaits = append(w.gateWaits, d)
}

func (w *writeTimes) gateHeld(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gateHeldTimes = append(w.gateHeldTimes, d)
}

func (w *writeTimes) WriterWaited(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waits = append(w.waits, d)
}

func (w *writeTimes) Committed(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.commit = append(w.commit, d)
}

func (w *writeTimes) take() (waits, commits, gateWaits, gateHelds []time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	waits, commits, gateWaits, gateHelds = w.waits, w.commit, w.gateWaits, w.gateHeldTimes
	w.waits, w.commit, w.gateWaits, w.gateHeldTimes = nil, nil, nil, nil
	return waits, commits, gateWaits, gateHelds
}

// quantile returns the q-quantile of sorted (nearest rank).
func quantile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	return sorted[max(i, 0)]
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)
}

// envInt reads a positive whole number from the environment, or def.
func envInt(t *testing.T, name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("%s=%q: want a positive whole number", name, v)
	}
	return n
}

// TestPublishLoad measures how many snapshots the hub publishes when many
// clusters publish at once: N agents over the link's listener, each sending
// snapshots back to back, all into one store. For each N it prints the
// publications per second, the time of a publication from its first chunk
// sent to its last chunk answered, the wait for the link's publication
// gate and how long a publication held it, the wait of a write for the
// store's one writer, and how long a write transaction held it. It is a measurement,
// not a check, and runs only when asked: "make publish-load".
//
// MINOSD_PUBLISH_LOAD_MACHINES is the size of each cluster (20),
// MINOSD_PUBLISH_LOAD_ROUNDS the snapshots each agent sends (5),
// MINOSD_COMMIT_COST_DIR the directory of the database files.
func TestPublishLoad(t *testing.T) {
	if os.Getenv("MINOSD_PUBLISH_LOAD") == "" {
		t.Skip("a measurement, not a check: run make publish-load")
	}
	machines := envInt(t, "MINOSD_PUBLISH_LOAD_MACHINES", 20)
	rounds := envInt(t, "MINOSD_PUBLISH_LOAD_ROUNDS", 5)
	ctx := context.Background()

	config := func(mt machine.Type) []byte {
		in, err := generate.NewInput("minosd-load", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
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
	cluster := fleetCluster{n: machines, controlPlane: config(machine.TypeControlPlane), worker: config(machine.TypeWorker)}
	snap, err := (&observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return cluster, nil }, Keys: observe.StaticKey{K: digestKey}}).Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := report.Chunks(snap)
	if err != nil {
		t.Fatal(err)
	}
	held := int64(0)
	for _, c := range chunks {
		held += content.HeldBytes(&linkv1alpha1.SnapshotChunkRequest{Objects: c.Objects, Problems: c.Problems})
	}
	t.Logf("each cluster: %d machines, %d objects, %d chunks, %d bytes held while assembled; %d snapshots per agent", machines, len(snap.Objects), len(chunks), held, rounds)

	rows := []string{fmt.Sprintf("%8s %8s %10s | %-22s | %-22s | %-14s | %-22s | %-14s", "clusters", "pubs", "pubs/s", "publication p50/p95/max ms",
		"gate wait p50/p95/max ms", "gate held p50/p95 ms", "writer wait p50/p95/max ms", "commit p50/p95 ms")}
	for _, n := range []int{1, 10, 50, 200} {
		rows = append(rows, publishAtOnce(t, n, rounds, held, chunks, snap.KeyGen))
		t.Log(rows[len(rows)-1])
	}
	t.Logf("publication load:\n%s", strings.Join(rows, "\n"))
}

// publishAtOnce runs n agents of n clusters against one hub, each sending
// rounds snapshots, and returns the row of figures.
func publishAtOnce(t *testing.T, n, rounds int, held int64, chunks []report.Chunk, keyGen string) string {
	ctx := context.Background()
	dir := t.TempDir()
	if d := os.Getenv("MINOSD_COMMIT_COST_DIR"); d != "" {
		var err error
		if dir, err = os.MkdirTemp(d, "minosd-publish-load-"); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	times := &writeTimes{}
	st.Observe(times)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}

	type agentOf struct {
		client linkv1alpha1connect.AgentLinkClient
		tr     *http.Transport
		epoch  uint64
	}
	agents := make([]agentOf, n)
	certs := make([]tls.Certificate, n)
	if err := st.Write(ctx, func(q store.Queries) error {
		for i := range n {
			id := pki.AgentIdentity{ClusterID: fmt.Sprintf("cl-%d", i), Binding: pki.NewBinding()}
			key, err := pki.NewAgentKey()
			if err != nil {
				return err
			}
			csr, err := pki.NewAgentCSR(key, id.ClusterID)
			if err != nil {
				return err
			}
			der, err := ca.SignAgent(csr, id)
			if err != nil {
				return err
			}
			certs[i] = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
			if err := q.InsertCluster(ctx, store.Cluster{ID: id.ClusterID, Name: fmt.Sprintf("c%d", i), Etag: "e", AttachmentState: "attached"}); err != nil {
				return err
			}
			if err := q.InsertLinkBinding(ctx, string(id.Binding), id.ClusterID, 1); err != nil {
				return err
			}
			if _, err := q.ActivateLinkBinding(ctx, string(id.Binding)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	// The room for snapshots being assembled is set so that it never
	// refuses one here: this measures the store, not that bound.
	srv, err := link.New(link.Options{CA: ca, Store: st, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: log,
		MaxAssemblyBytes: max(int64(link.DefaultMaxAssemblyBytes), 2*held*int64(n)),
		Publish:          ViewPublisher(log, func() events.Publisher { return noEvents{} }),
		OnGateWaited:     times.gateWaited, OnGateHeld: times.gateHeld})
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
	defer func() { stop(); <-ended }()

	for i := range n {
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool(), Certificates: []tls.Certificate{certs[i]}}, ForceAttemptHTTP2: true}
		defer tr.CloseIdleConnections()
		client := linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: tr, Timeout: 5 * time.Minute}, "https://"+ln.Addr().String())
		hello, err := client.Hello(ctx, connect.NewRequest(&linkv1alpha1.HelloRequest{Stream: "s1", KeyGeneration: keyGen, BufferedLow: 1}))
		if err != nil || hello.Msg.GetSession() == nil {
			t.Fatalf("cluster %d, Hello: %v, %v", i, hello, err)
		}
		agents[i] = agentOf{client: client, tr: tr, epoch: hello.Msg.GetSession().GetEpoch()}
	}
	times.take() // the setup's writes are not part of the figures

	latencies := make([][]time.Duration, n)
	failures := make(chan error, n)
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			a := agents[i]
			for r := range rounds {
				start := time.Now()
				for j, c := range chunks {
					resp, err := a.client.SnapshotChunk(ctx, connect.NewRequest(&linkv1alpha1.SnapshotChunkRequest{
						Epoch: a.epoch, Stream: "s1", Snapshot: fmt.Sprintf("snap-%d", r), AsOf: 1, KeyGeneration: keyGen,
						Index: uint32(j + 1), Count: uint32(len(chunks)), Objects: c.Objects, Problems: c.Problems}))
					if err != nil || resp.Msg.GetChunkAck() == nil {
						failures <- fmt.Errorf("cluster %d, round %d, chunk %d: %v, %v", i, r, j+1, resp, err)
						return
					}
				}
				latencies[i] = append(latencies[i], time.Since(start))
			}
		}()
	}
	began := time.Now()
	close(gate)
	wg.Wait()
	wall := time.Since(began)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}

	var pubs []time.Duration
	for _, l := range latencies {
		pubs = append(pubs, l...)
	}
	waits, commits, gateWaits, gateHelds := times.take()
	for _, s := range [][]time.Duration{pubs, waits, commits, gateWaits, gateHelds} {
		slices.Sort(s)
	}
	if len(gateWaits) != len(pubs) || len(gateHelds) != len(pubs) {
		t.Fatalf("%d publications, %d gate waits and %d gate held times told", len(pubs), len(gateWaits), len(gateHelds))
	}
	return fmt.Sprintf("%8d %8d %10.1f | %6s %7s %7s | %6s %7s %7s | %6s %7s | %6s %7s %7s | %6s %7s",
		n, len(pubs), float64(len(pubs))/wall.Seconds(),
		ms(quantile(pubs, 0.5)), ms(quantile(pubs, 0.95)), ms(quantile(pubs, 1)),
		ms(quantile(gateWaits, 0.5)), ms(quantile(gateWaits, 0.95)), ms(quantile(gateWaits, 1)),
		ms(quantile(gateHelds, 0.5)), ms(quantile(gateHelds, 0.95)),
		ms(quantile(waits, 0.5)), ms(quantile(waits, 0.95)), ms(quantile(waits, 1)),
		ms(quantile(commits, 0.5)), ms(quantile(commits, 0.95)))
}
