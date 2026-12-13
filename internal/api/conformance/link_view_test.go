package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
)

func wireClear(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

func wireDigest(b byte) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: []byte(strings.Repeat(string(rune(b)), 32))}}
}

func wireObject(machine, kind string, fields ...any) *linkv1alpha1.ObservedObject {
	o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
	for i := 0; i < len(fields); i += 2 {
		o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i].(string), Value: fields[i+1].(*linkv1alpha1.ObservedValue)})
	}
	return o
}

// wireMachine is what an agent sends of one machine: the member, the
// version, the status and the legacy document of its configuration, with
// the given kubelet image and a digest for its cluster name.
func wireMachine(addr string, controlPlane, ready bool, kubelet string, name byte) []*linkv1alpha1.ObservedObject {
	machineType := "worker"
	if controlPlane {
		machineType = "controlplane"
	}
	return []*linkv1alpha1.ObservedObject{
		wireObject(addr, content.KindMember, "addresses[0]", wireClear(addr), "controlPlane", wireClear(fmt.Sprint(controlPlane)), "hostname", wireDigest('h')),
		wireObject(addr, content.KindVersion, "tag", wireClear("v1.14.5")),
		wireObject(addr, content.KindMachineStatus, "ready", wireClear(fmt.Sprint(ready)), "stage", wireClear("running")),
		wireObject(addr, content.ConfigKindPrefix+"v1alpha1",
			"cluster.apiServer.image", wireClear("registry.k8s.io/kube-apiserver:v1.34.1"),
			"cluster.clusterName", wireDigest(name),
			"machine.kubelet.image", wireClear(kubelet),
			"machine.token", &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: linkv1alpha1.Withheld_WITHHELD_SECRET}},
			"machine.type", wireClear(machineType)),
	}
}

// wideSnapshotAllocBound is what the hub may allocate for the widest
// snapshot a view holds; see where it is used.
const wideSnapshotAllocBound = 128 << 20

// A snapshot that an agent sends over the link is what the API then shows
// of its cluster: an agent enrols with a join token of the API, says Hello
// and sends a snapshot in two chunks through the agent's client; the
// machines, the health and the summary are read through
// the API, each answer held against the contract, and the event stream is
// told. A second snapshot records what changed, and one with digests of
// another key records no change.
func TestASnapshotOfTheLinkIsWhatTheAPIShows(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "link-view")
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)

	// The link, on the hub's own store, publishing into the hub's view.
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	// The link's clock in a zone two hours east, as on a host with TZ set:
	// every time the API returns must still be in UTC.
	east := time.FixedZone("east", 2*60*60)
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")},
		Log:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:     func() time.Time { return time.Now().In(east) },
		Publish: hub.ViewPublisher(slog.New(slog.NewJSONHandler(io.Discard, nil)), func() events.Publisher { return h.hub.api.Events })})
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
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})

	// The agent.
	tokenFile := filepath.Join(t.TempDir(), "join-token")
	if err := os.WriteFile(tokenFile, []byte(jt.JSON201.Secret), 0o600); err != nil {
		t.Fatal(err)
	}
	agent, err := linkclient.New(linkclient.Config{HubURL: "https://" + ln.Addr().String(), HubCAPEM: ca.CertificatePEM(), ClusterID: cl.Id, Store: &linkclient.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Enrol(ctx, tokenFile); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	session, err := agent.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil || !session.Snapshot {
		t.Fatalf("Hello: %+v, %v", session, err)
	}
	const cp, w1, w2 = "10.0.0.1", "10.0.0.2", "10.0.0.3"
	send := func(snap linkclient.Snapshot) error {
		snap.Stream, snap.HighestSent = "s1", max(snap.HighestSent, snap.AsOf)
		next, err := agent.SendSnapshot(ctx, session.Epoch, snap, 1)
		if err == nil && next != len(snap.Chunks)+1 {
			t.Fatalf("SendSnapshot stopped at chunk %d of %d without an error", next, len(snap.Chunks))
		}
		return err
	}
	first := linkclient.Snapshot{ID: "snap-1", AsOf: 1, KeyGeneration: "k1", Chunks: []linkclient.SnapshotChunk{
		{Objects: append(wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n'), wireMachine(w1, false, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')...)},
		{Objects: wireMachine(w2, false, false, "ghcr.io/siderolabs/kubelet:v1.33.4", 'n'),
			Problems: []*linkv1alpha1.Problem{{Machine: w2, What: content.KindService, Code: "read-failed"}}},
	}}
	// One worker has no token set at all. A withheld value compares with
	// nothing, an absent one included: the hub cannot say that they differ.
	legacy := first.Chunks[1].Objects[3]
	if legacy.Fields[3].GetPath() != "machine.token" {
		t.Fatal("the stand's document changed: field 3 is not the token")
	}
	legacy.Fields = append(legacy.Fields[:3:3], legacy.Fields[4:]...)
	before := h.hub.api.Events.Current()
	if err := send(first); err != nil {
		t.Fatalf("the snapshot: %v", err)
	}

	id := func(addr string) string { return apiserver.MachineID(cl.Id, addr) }
	machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "machines", machines.StatusCode(), http.StatusOK, machines.Body)
	var got []string
	for _, m := range machines.JSON200.Items {
		kubelet := "-"
		if m.Versions.Kubelet != nil {
			kubelet = *m.Versions.Kubelet
		}
		got = append(got, fmt.Sprintf("%s %s %s %s ready=%v talos=%s kubelet=%s %v", m.Id, m.Hostname, m.Role, m.Stage, m.Ready, m.Versions.Talos, kubelet, m.Addresses))
	}
	want := []string{
		fmt.Sprintf("%s %s controlplane running ready=true talos=v1.14.5 kubelet=v1.34.1 [%s]", id(cp), cp, cp),
		fmt.Sprintf("%s %s worker running ready=true talos=v1.14.5 kubelet=v1.34.1 [%s]", id(w1), w1, w1),
		fmt.Sprintf("%s %s worker running ready=false talos=v1.14.5 kubelet=v1.33.4 [%s]", id(w2), w2, w2),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the machines of the API:\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}

	health, err := h.c.GetClusterHealthWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "health", health.StatusCode(), http.StatusOK, health.Body)
	if hl := health.JSON200; hl.Status != client.HealthStatusDegraded || len(hl.Conditions) != 4 {
		t.Errorf("health %s with %d conditions; want degraded (one machine is not ready, one read failed) with 4", hl.Status, len(hl.Conditions))
	}

	one, err := h.c.GetClusterWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "cluster", one.StatusCode(), http.StatusOK, one.Body)
	if o := one.JSON200.Observed; o == nil || o.Machines.Total != 3 || o.Machines.Ready != 2 || o.Machines.ControlPlane != 1 ||
		o.KubernetesVersion == nil || *o.KubernetesVersion != "v1.34.1" || !slices.Equal(o.TalosVersions, []string{"v1.14.5"}) ||
		o.KubernetesVersions == nil || !slices.Equal(*o.KubernetesVersions, []string{"v1.33.4", "v1.34.1"}) {
		t.Errorf("the cluster's summary: %s", one.Body)
	}

	announced, _, _ := h.hub.api.Events.After(before)
	kinds := map[string]int{}
	for _, e := range announced {
		if e.ClusterID == cl.Id {
			kinds[string(e.Kind)]++
		}
	}
	for what, n := range map[string]int{
		string(server.ResourceKindMachine):       3,
		string(server.ResourceKindClusterHealth): 1,
		string(server.ResourceKindCluster):       1,
	} {
		if kinds[what] != n {
			t.Errorf("the event stream was told %d times of %q, want %d (all: %v)", kinds[what], what, n, kinds)
		}
	}

	changes := func() []client.Change {
		t.Helper()
		resp, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{ClusterId: &[]string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "changes", resp.StatusCode(), http.StatusOK, resp.Body)
		var raw struct {
			Items []struct {
				ObservedAt string `json:"observedAt"`
			} `json:"items"`
		}
		if err := json.Unmarshal(resp.Body, &raw); err != nil {
			t.Fatal(err)
		}
		for _, c := range raw.Items {
			if !strings.HasSuffix(c.ObservedAt, "Z") {
				t.Errorf("a change was observed at %q: want UTC, ending in Z", c.ObservedAt)
			}
		}
		return resp.JSON200.Items
	}
	if c := changes(); len(c) != 0 {
		t.Errorf("the first view recorded %d changes", len(c))
	}
	seen := func(addr string) (time.Time, bool) {
		t.Helper()
		resp, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "machines", resp.StatusCode(), http.StatusOK, resp.Body)
		for _, m := range resp.JSON200.Items {
			if m.Id == id(addr) {
				return m.LastSeenAt, true
			}
		}
		return time.Time{}, false
	}
	w1Seen, _ := seen(w1)
	cpSeen, _ := seen(cp)
	time.Sleep(5 * time.Millisecond)
	// The same position again: the second worker was upgraded, one cluster
	// name differs, and the first worker did not answer: only its line in
	// the member list is there.
	second := linkclient.Snapshot{ID: "snap-2", AsOf: 1, KeyGeneration: "k1", Chunks: []linkclient.SnapshotChunk{
		{Objects: append(append(wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'm'), wireMachine(w2, false, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')...),
			wireMachine(w1, false, false, "", 'n')[0])},
	}}
	if err := send(second); err != nil {
		t.Fatalf("the second snapshot: %v", err)
	}
	// The machine resource itself keeps what was last read of it.
	if one, err := h.c.GetMachineWithResponse(ctx, id(w1)); err != nil || one.JSON200 == nil || one.JSON200.Versions.Talos != "v1.14.5" ||
		one.JSON200.Versions.Kubelet == nil || *one.JSON200.Versions.Kubelet != "v1.34.1" || !one.JSON200.LastSeenAt.Equal(w1Seen) {
		t.Errorf("a machine of which nothing was read in this pass: %s, %v; want the versions and the time it was last seen with", one.Body, err)
	}
	if at, ok := seen(w1); !ok || !at.Equal(w1Seen) {
		t.Errorf("a machine of which nothing was read was last seen at %s (shown: %v); want the time before, %s", at, ok, w1Seen)
	}
	if at, _ := seen(cp); !at.After(cpSeen) {
		t.Errorf("a machine that was read was last seen at %s, as before", at)
	}
	if one, err := h.c.GetClusterWithResponse(ctx, cl.Id); err != nil || one.JSON200.Observed == nil || !slices.Equal(one.JSON200.Observed.TalosVersions, []string{"v1.14.5"}) {
		t.Errorf("the Talos versions with a machine whose version was not read: %s, %v", one.Body, err)
	}
	var paths []string
	for _, c := range changes() {
		paths = append(paths, fmt.Sprintf("%s %s %s", *c.MachineId, c.Kind, c.Path))
	}
	slices.Sort(paths)
	wantPaths := []string{id(cp) + " modified cluster.clusterName", id(w2) + " modified machine.kubelet.image"}
	slices.Sort(wantPaths)
	if !slices.Equal(paths, wantPaths) {
		t.Errorf("the changes: %v, want %v", paths, wantPaths)
	}
	machines, err = h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
	if err != nil || len(machines.JSON200.Items) != 3 {
		t.Errorf("after the second snapshot the API shows %d machines, %v; want the three the snapshot holds", len(machines.JSON200.Items), err)
	}
	// Another key: every digest is another, and none is a change.
	third := linkclient.Snapshot{ID: "snap-3", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{
		{Objects: append(wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'x'), wireMachine(w2, false, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'y')...)},
	}}
	// The control plane's host name comes in clear, in the form of a DNS
	// name: the machine is named by it, and still read at its address.
	third.Chunks[0].Objects[0].Fields[2].Value = wireClear("cp-1.example.com")
	if err := send(third); err != nil {
		t.Fatalf("the snapshot of another key: %v", err)
	}
	// The snapshot holds no w1: it left the cluster, which is no change of
	// a configuration.
	var config, left []client.Change
	for _, c := range changes() {
		if c.Membership != nil {
			left = append(left, c)
		} else {
			config = append(config, c)
		}
	}
	if len(config) != 2 {
		t.Errorf("%d changes after a snapshot of another key generation, want the 2 from before it: digests of two keys were compared", len(config))
	}
	if len(left) != 1 || left[0].Membership.Event != client.MembershipLeft || left[0].MachineId == nil || *left[0].MachineId != id(w1) {
		t.Errorf("the machine that went from the snapshot: %+v", left)
	}
	if one, err := h.c.GetMachineWithResponse(ctx, id(cp)); err != nil || one.JSON200 == nil || one.JSON200.Hostname != "cp-1.example.com" ||
		len(one.JSON200.Addresses) == 0 || one.JSON200.Addresses[0] != cp {
		t.Errorf("a machine whose host name came in clear: %s, %v; want it named cp-1.example.com, read at %s", one.Body, err, cp)
	}
	if one, err := h.c.GetMachineWithResponse(ctx, id(w2)); err != nil || one.JSON200 == nil || one.JSON200.Hostname != w2 {
		t.Errorf("a machine whose host name came as a digest: %s, %v; want it named by its address %s", one.Body, err, w2)
	}

	// The same object twice in one snapshot, across its chunks: refused
	// whole, whichever of the two the view would have been made of.
	twice := wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'x')
	again := wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.30.0", 'y')[3]
	err = send(linkclient.Snapshot{ID: "snap-twice", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{{Objects: twice}, {Objects: []*linkv1alpha1.ObservedObject{again}}}})
	if !errors.Is(err, linkclient.ErrReportRefused) {
		t.Errorf("a snapshot with one object twice: %v, want %v", err, linkclient.ErrReportRefused)
	}
	// What the hub does not take is refused, and the view stays.
	bad := wireMachine(cp, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'x')
	bad[0].Fields[2].Value = wireClear("The Owner's Host Name")
	err = send(linkclient.Snapshot{ID: "snap-4", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{{Objects: bad}}})
	if !errors.Is(err, linkclient.ErrReportRefused) {
		t.Errorf("a snapshot with a host name in clear out of form: %v, want %v", err, linkclient.ErrReportRefused)
	}
	if storeHolds(t, h, "The Owner's Host Name") {
		t.Error("the store holds the value of the refused snapshot")
	}
	// A snapshot as wide as a view can be (256 machines, 9984 paths, none
	// twice) is published in the time and the memory of its size: about
	// 35 ms and 20 MiB on a laptop; the race detector makes it about 0.5 s
	// there and 2.2 s on a shared CI runner, and changes the allocations
	// little. So the memory is the bound that holds on every machine and
	// build: 128 MiB, six times what it takes. The time is held too, for a
	// slow path that does not allocate: 2 s, and 10 s under the race
	// detector. A view derived inside the write transaction, at machines
	// times paths, takes 2.7 s and 958 MiB here, and fails both bounds.
	var wideObjects []*linkv1alpha1.ObservedObject
	for i := range apiserver.MaxViewMachines {
		o := &linkv1alpha1.ObservedObject{Machine: fmt.Sprintf("10.1.%d.%d", i/250, i%250), Kind: content.ConfigKindPrefix + "VRFConfig"}
		for j := range 39 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fmt.Sprintf("routes[%05d].mtu", i*39+j), Value: wireClear("1")})
		}
		wideObjects = append(wideObjects, o)
	}
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	start := time.Now()
	if err := send(linkclient.Snapshot{ID: "snap-wide", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{{Objects: wideObjects}}}); err != nil {
		t.Errorf("a wide snapshot within the bounds: %v", err)
	}
	took := time.Since(start)
	runtime.ReadMemStats(&memAfter)
	allocated := memAfter.TotalAlloc - memBefore.TotalAlloc
	t.Logf("a snapshot of 9984 fields: %s and %d MiB allocated from its chunk to its publication (race detector: %v)", took, allocated>>20, raceBuild)
	if allocated > wideSnapshotAllocBound {
		t.Errorf("a snapshot of 9984 fields allocated %d MiB from its chunk to its publication; the bound is %d MiB", allocated>>20, wideSnapshotAllocBound>>20)
	}
	timeBound := 2 * time.Second
	if raceBuild {
		timeBound = 10 * time.Second
	}
	if took > timeBound {
		t.Errorf("a snapshot of 9984 fields took %s from its chunk to its publication; the bound is %s", took, timeBound)
	}
	// One more machine than a view holds: refused for its size, by name.
	wideObjects = append(wideObjects, &linkv1alpha1.ObservedObject{Machine: "10.2.0.1", Kind: content.ConfigKindPrefix + "VRFConfig"})
	if err := send(linkclient.Snapshot{ID: "snap-wider", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{{Objects: wideObjects}}}); !errors.Is(err, linkclient.ErrSnapshotTooLarge) {
		t.Errorf("a snapshot of more machines than a view holds: %v, want %v", err, linkclient.ErrSnapshotTooLarge)
	}
	// A stale snapshot names the hub's mark, within what the agent sent.
	err = send(linkclient.Snapshot{ID: "snap-5", AsOf: 0, KeyGeneration: "k2", HighestSent: 1, Chunks: []linkclient.SnapshotChunk{{}}})
	var stale *linkclient.StaleError
	if !errors.As(err, &stale) || stale.Position != 1 {
		t.Errorf("a snapshot below the mark: %v, want a stale snapshot with the mark 1", err)
	}
	// A4: the same answer to an agent that never sent that far is someone
	// else's writing on its stream.
	next, err := agent.SendSnapshot(ctx, session.Epoch, linkclient.Snapshot{Stream: "s1", ID: "snap-6", AsOf: 0, KeyGeneration: "k2", HighestSent: 0, Chunks: []linkclient.SnapshotChunk{{}}}, 1)
	if !errors.Is(err, linkclient.ErrStreamTaken) || next != 1 {
		t.Errorf("a mark beyond what the agent sent: chunk %d, %v; want %v", next, err, linkclient.ErrStreamTaken)
	}
	// A2: after another Hello the older session is fenced.
	if _, err := agent.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k2", BufferedLow: 1}); err != nil {
		t.Fatal(err)
	}
	if err := send(linkclient.Snapshot{ID: "snap-7", AsOf: 1, KeyGeneration: "k2", Chunks: []linkclient.SnapshotChunk{{}}}); !errors.Is(err, linkclient.ErrFenced) {
		t.Errorf("a chunk of the older session: %v, want %v", err, linkclient.ErrFenced)
	}
}
