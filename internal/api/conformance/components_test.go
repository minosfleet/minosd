package conformance_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
)

// wireNamed is wireObject with a name in clear.
func wireNamed(machine, kind, name string, fields ...any) *linkv1alpha1.ObservedObject {
	o := wireObject(machine, kind, fields...)
	o.Name = wireClear(name)
	return o
}

// The system components an agent sends over the link are what the API
// shows: the control plane's static pods, etcd and the kubelet by what
// Talos reports, the workloads of kube-system by their Table rows. A
// cluster whose agent may not list kube-system (attached before the Role
// was part of attach) shows the Talos part and says that the Kubernetes
// part was denied; its health is not made worse by that.
func TestTheComponentsOfTheLinkAreWhatTheAPIShows(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "components")

	before, err := h.c.GetClusterComponentsWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "components before a report", before.StatusCode(), http.StatusOK, before.Body)
	if c := before.JSON200; c.Kubernetes != client.KubernetesComponentsReadNotReported || len(c.Components) != 0 || c.ObservedAt != nil {
		t.Errorf("components before any report: %s", before.Body)
	}
	missing, err := h.c.GetClusterComponentsWithResponse(ctx, "cl-none")
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "components of no cluster", missing.StatusCode(), http.StatusNotFound, missing.Body)

	jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")},
		Log:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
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
	if !session.Components {
		t.Fatal("the hub's session does not say that it takes the system components")
	}
	asOf := uint64(0)
	send := func(objects []*linkv1alpha1.ObservedObject, problems []*linkv1alpha1.Problem) {
		t.Helper()
		asOf++
		snap := linkclient.Snapshot{Stream: "s1", ID: fmt.Sprintf("snap-%d", asOf), AsOf: asOf, HighestSent: asOf, KeyGeneration: "k1",
			Reason: linkclient.ReasonReRead, Chunks: []linkclient.SnapshotChunk{{Objects: objects, Problems: problems}}}
		if _, err := agent.SendSnapshot(ctx, session.Epoch, snap, 1); err != nil {
			t.Fatalf("snapshot %d: %v", asOf, err)
		}
	}
	read := func() *client.ClusterComponents {
		t.Helper()
		r, err := h.c.GetClusterComponentsWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "components", r.StatusCode(), http.StatusOK, r.Body)
		return r.JSON200
	}
	shown := func(c *client.ClusterComponents) []string {
		var out []string
		for _, x := range c.Components {
			more := ""
			if x.MoreImages {
				more = " +more"
			}
			out = append(out, fmt.Sprintf("%s %s %s %d/%d %s %v %v%s", x.Name, x.Kind, x.Source, x.Ready, x.Desired, x.State, x.Versions, x.Images, more))
		}
		return out
	}

	const cp1, cp2, w = "10.0.0.1", "10.0.0.2", "10.0.0.3"
	service := func(machine, id string, up bool) *linkv1alpha1.ObservedObject {
		state := "Running"
		if !up {
			state = "Failed"
		}
		return wireNamed(machine, content.KindService, id, "health.healthy", wireClear(fmt.Sprint(up)), "health.unknown", wireClear("false"), "state", wireClear(state))
	}
	var objects []*linkv1alpha1.ObservedObject
	objects = append(objects, wireMachine(cp1, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')...)
	objects = append(objects, wireMachine(cp2, true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')...)
	objects = append(objects, wireMachine(w, false, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')...)
	for _, m := range []string{cp1, cp2} {
		objects = append(objects,
			service(m, "etcd", m == cp1), service(m, "kubelet", true),
			wireNamed(m, content.KindStaticPod, "kube-apiserver", "images[0]", wireClear("registry.k8s.io/kube-apiserver:v1.34.1"), "ready", wireClear("true")),
			wireNamed(m, content.KindStaticPod, "kube-scheduler", "images[0]", wireDigest('i'), "ready", wireClear(fmt.Sprint(m == cp1))),
			wireObject(m, content.KindEtcdStatus, "version", wireClear("3.6.5")),
			wireObject(m, content.KindKubeletStatus, "image", wireClear("ghcr.io/siderolabs/kubelet:v1.34.2")),
		)
	}
	objects = append(objects, service(w, "kubelet", true),
		wireNamed("", content.KindDeployment, "coredns", "desired", wireClear("2"), "imagesCut", wireClear("true"), "images[0]", wireClear("registry.k8s.io/coredns/coredns:v1.12.4"), "ready", wireClear("2")),
		wireNamed("", content.KindDaemonSet, "kube-flannel", "desired", wireClear("3"), "images[0]", wireClear("ghcr.io/flannel-io/flannel:v0.27.4"), "ready", wireClear("2")),
	)
	digestName := wireObject("", content.KindDaemonSet, "desired", wireClear("0"), "ready", wireClear("0"))
	digestName.Name = wireDigest('x')
	objects = append(objects, digestName)
	send(objects, nil)

	got := read()
	want := []string{
		"kube-apiserver staticPod talos 2/2 healthy [v1.34.1] [registry.k8s.io/kube-apiserver:v1.34.1]",
		"kube-controller-manager staticPod talos 0/2 unhealthy [] []",
		"kube-scheduler staticPod talos 1/2 degraded [] []",
		"etcd service talos 1/2 degraded [3.6.5] []",
		// The worker has no status of its kubelet: its version comes from
		// its configuration, as on Talos 1.13.
		"kubelet service talos 3/3 healthy [v1.34.1 v1.34.2] [ghcr.io/siderolabs/kubelet:v1.34.2]",
		"#7878787878787878 daemonSet kubernetes 0/0 healthy [] []",
		// It had more images than the agent sends: said of it alone.
		"coredns deployment kubernetes 2/2 healthy [v1.12.4] [registry.k8s.io/coredns/coredns:v1.12.4] +more",
		"kube-flannel daemonSet kubernetes 2/3 degraded [v0.27.4] [ghcr.io/flannel-io/flannel:v0.27.4]",
	}
	if g := shown(got); !slices.Equal(g, want) {
		t.Errorf("the components:\n %s\nwant\n %s", strings.Join(g, "\n "), strings.Join(want, "\n "))
	}
	if got.Kubernetes != client.KubernetesComponentsReadRead || got.ObservedAt == nil {
		t.Errorf("read: %s, observedAt %v", got.Kubernetes, got.ObservedAt)
	}
	if len(got.TalosNotRead) != 0 {
		t.Errorf("every Talos part was read, and the read says %v", got.TalosNotRead)
	}
	byName := func(c *client.ClusterComponents) map[string]string {
		m := map[string]string{}
		for i, x := range shown(c) {
			m[c.Components[i].Name] = x
		}
		return m
	}

	// A control plane machine that does not answer: only its line in the
	// member list is there. It is wanted all the same, and not ready.
	var cp2Silent []*linkv1alpha1.ObservedObject
	for _, o := range objects {
		if o.GetMachine() != cp2 || o.GetKind() == content.KindMember {
			cp2Silent = append(cp2Silent, o)
		}
	}
	send(cp2Silent, []*linkv1alpha1.Problem{{Machine: cp2, What: content.KindVersion, Code: "read-failed"},
		{Machine: cp2, What: content.KindStaticPod, Code: "read-failed"}, {Machine: cp2, What: content.KindService, Code: "read-failed"}})
	got = read()
	silent := byName(got)
	for name, want := range map[string]string{
		"kube-apiserver": "kube-apiserver staticPod talos 1/2 degraded",
		"etcd":           "etcd service talos 1/2 degraded",
		"kubelet":        "kubelet service talos 2/3 degraded",
	} {
		if !strings.HasPrefix(silent[name], want) {
			t.Errorf("with a control plane machine silent, %s: %q, want %q", name, silent[name], want)
		}
	}
	if len(got.TalosNotRead) != 0 {
		t.Errorf("a machine that did not answer at all is not a part that failed: %v", got.TalosNotRead)
	}

	// A control plane machine that answers and whose static pods cannot be
	// read: those rows are unknown, and the read names the part.
	var podsFailed []*linkv1alpha1.ObservedObject
	for _, o := range objects {
		if !(o.GetMachine() == cp1 && o.GetKind() == content.KindStaticPod) {
			podsFailed = append(podsFailed, o)
		}
	}
	send(podsFailed, []*linkv1alpha1.Problem{{Machine: cp1, What: content.KindStaticPod, Code: "read-failed"}})
	got = read()
	failedRows := byName(got)
	for _, name := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
		if !strings.Contains(failedRows[name], " unknown ") {
			t.Errorf("%s with its read failed on a machine that answered: %q, want unknown", name, failedRows[name])
		}
	}
	if !strings.Contains(failedRows["etcd"], " degraded ") || len(got.TalosNotRead) != 1 || got.TalosNotRead[0] != client.StaticPods {
		t.Errorf("etcd %q, not read %v; want etcd as before and staticPods named", failedRows["etcd"], got.TalosNotRead)
	}

	// More DaemonSets than the agent reads: the first ones shown, and said.
	send(objects, []*linkv1alpha1.Problem{{What: content.KindDaemonSet, Code: "too-many"}})
	got = read()
	if got.Kubernetes != client.KubernetesComponentsReadTooMany || !strings.HasPrefix(byName(got)["kube-flannel"], "kube-flannel daemonSet") {
		t.Errorf("a list with more than the agent reads: %s, %v", got.Kubernetes, shown(got))
	}

	// The agent of an older attach may not list kube-system.
	var talosOnly []*linkv1alpha1.ObservedObject
	for _, o := range objects {
		if o.GetMachine() != "" {
			talosOnly = append(talosOnly, o)
		}
	}
	send(talosOnly, []*linkv1alpha1.Problem{
		{What: content.KindDeployment, Code: "permission-denied"}, {What: content.KindDaemonSet, Code: "permission-denied"},
	})
	got = read()
	if got.Kubernetes != client.KubernetesComponentsReadDenied || len(got.Components) != 5 {
		t.Errorf("an agent that may not list kube-system: %s, %v", got.Kubernetes, shown(got))
	}
	health, err := h.c.GetClusterHealthWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range health.JSON200.Conditions {
		if c.Type == "observed" {
			t.Errorf("a component that could not be read is a condition of the cluster's health: %+v", c)
		}
	}
	machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(machines.JSON200.Items); n != 3 {
		t.Errorf("%d machines; the workloads of kube-system are no machine", n)
	}

	// An agent older than the hub sends none of it.
	var plain []*linkv1alpha1.ObservedObject
	for _, o := range talosOnly {
		switch o.GetKind() {
		case content.KindStaticPod, content.KindEtcdStatus, content.KindKubeletStatus:
		default:
			plain = append(plain, o)
		}
	}
	send(plain, nil)
	got = read()
	if got.Kubernetes != client.KubernetesComponentsReadNotReported {
		t.Errorf("an agent that sends no components: %s", got.Kubernetes)
	}
	if g := shown(got); len(g) != 2 || !strings.HasPrefix(g[0], "etcd ") || !strings.HasPrefix(g[1], "kubelet ") {
		t.Errorf("an agent that sends no components still has etcd and the kubelet as Talos services: %v", g)
	}
}
