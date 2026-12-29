package run

// The loop against the hub's own link listener, in this process, with the
// agent's parts as the command puts them together: the link's client, the
// identity in a Secret, the digest key in a Secret, the collector over a
// Talos that answers from memory.

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"google.golang.org/protobuf/encoding/prototext"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
	"github.com/minosfleet/minosd/internal/talostest"
)

// memSecret is one Secret of the cluster behind get and update.
type memSecret struct {
	mu      sync.Mutex
	sec     *corev1.Secret
	version int
	updates int
}

func newMemSecret(name string) *memSecret {
	return &memSecret{sec: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kube.Namespace}}}
}

func (m *memSecret) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.Secret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sec.Name != name {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
	}
	out := m.sec.DeepCopy()
	out.ResourceVersion = fmt.Sprint(m.version)
	return out, nil
}

func (m *memSecret) Update(_ context.Context, s *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Name != m.sec.Name || s.ResourceVersion != fmt.Sprint(m.version) {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, s.Name, errors.New("changed"))
	}
	if len(opts.DryRun) == 0 {
		m.version++
		m.updates++
		m.sec = s.DeepCopy()
	}
	return s, nil
}

func (m *memSecret) data(field string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.sec.Data[field]...)
}

// memTalos is a cluster of one control plane machine and one worker that
// answers from memory, with a generated machine configuration: its secrets
// are what must not leave.
type memTalos struct {
	mu      sync.Mutex
	configs map[string][]byte
	opened  int
	// calls counts every call; a write would have no method to go through.
	calls int
}

const cpAddr, workerAddr = "10.0.0.2", "10.0.0.3"

func newMemTalos(t *testing.T) *memTalos {
	t.Helper()
	in, err := generate.NewInput("minosd-test", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
	if err != nil {
		t.Fatal(err)
	}
	m := &memTalos{configs: map[string][]byte{}}
	for addr, mt := range map[string]machine.Type{cpAddr: machine.TypeControlPlane, workerAddr: machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		if m.configs[addr], err = p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled)); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (m *memTalos) call() {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
}
func (m *memTalos) Close() error { return nil }
func (m *memTalos) Members(context.Context) ([]observe.Member, error) {
	m.call()
	return []observe.Member{
		{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cpAddr)}},
		{ID: "w-1", Hostname: "w-1", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(workerAddr)}},
	}, nil
}
func (m *memTalos) Version(context.Context, string) (observe.Version, error) {
	m.call()
	return observe.Version{Tag: "v1.14.5", OS: "linux", Arch: "amd64"}, nil
}
func (m *memTalos) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	m.call()
	return observe.MachineStatus{Stage: "running", Ready: true}, nil
}
func (m *memTalos) Services(context.Context, string) ([]observe.Service, error) {
	m.call()
	return []observe.Service{{ID: "kubelet", State: "Running", Healthy: true}}, nil
}
func (m *memTalos) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) {
	m.call()
	return []observe.EtcdMember{{ID: 0xabc, Hostname: "cp-1"}}, nil
}

func (*memTalos) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return nil, nil
}
func (*memTalos) KubeletImage(context.Context, string) (string, error) { return "", nil }
func (*memTalos) NodeIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (*memTalos) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{}, nil
}

func (m *memTalos) rawConfig(_ context.Context, node string) ([]byte, error) {
	m.call()
	return m.configs[node], nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (m *memTalos) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(m.rawConfig(ctx, node))
}

// hubStand is the hub's link listener on a store of its own.
type hubStand struct {
	t     *testing.T
	ca    *pki.CA
	store *sqlite.Store
	addr  string
	logs  *lockedBuffer

	mu        sync.Mutex
	published []link.Publication
	tokens    int
	// apply gives the next hub served the apply requests and the intent.
	apply bool
	// servers are the hubs served, the newest last.
	servers []*link.Server
}

func newHubStand(t *testing.T, sessionTimeout time.Duration) *hubStand {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := &hubStand{t: t, ca: ca, store: st, logs: &lockedBuffer{}}
	t.Cleanup(func() { _ = st.Close() })
	h.addr = h.serve(sessionTimeout)
	return h
}

// serve starts a hub's link listener on the stand's store and returns its
// address. Another one on the same store is another hub process on the same
// database: it shares the store and none of the memory.
func (h *hubStand) serve(sessionTimeout time.Duration) string {
	t := h.t
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	var (
		applyHooks link.ApplyHooks
		reports    link.IntentReportFunc
	)
	if h.apply {
		applyHooks = &apiserver.ApplyLink{}
		reports = (&apiserver.IntentReports{Store: h.store}).Prepare
	}
	srv, err := link.New(link.Options{
		Apply: applyHooks, ApplyWords: h.apply, IntentReport: reports, IntentSet: apiserver.LinkIntent, ConfigImport: &apiserver.ImportLink{},
		CA: h.ca, Store: h.store, IPs: []net.IP{net.ParseIP("127.0.0.1")},
		Log:            slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		SessionTimeout: sessionTimeout,
		Publish: func(_ context.Context, p link.Publication) (func(context.Context, store.Queries) (func(), error), error) {
			return func(context.Context, store.Queries) (func(), error) {
				return func() {
					h.mu.Lock()
					defer h.mu.Unlock()
					h.published = append(h.published, p)
				}, nil
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.servers = append(h.servers, srv)
	h.mu.Unlock()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- srv.Serve(ctx, ln, 2*time.Second) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return ln.Addr().String()
}

func (h *hubStand) write(fn func(ctx context.Context, q store.Queries) error) {
	h.t.Helper()
	ctx := context.Background()
	if err := h.store.Write(ctx, func(q store.Queries) error { return fn(ctx, q) }); err != nil {
		h.t.Fatal(err)
	}
}

// cluster records a cluster, as the owner's first step of an attach does.
func (h *hubStand) cluster(id string) {
	h.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-of-" + id, Etag: "e", AttachmentState: "pending"})
	})
}

// joinToken issues a join token for the cluster and returns its value.
func (h *hubStand) joinToken(clusterID string) string {
	value, hash := auth.NewSecret(auth.JoinTokenPrefix)
	h.mu.Lock()
	h.tokens++
	id := fmt.Sprintf("jt-%d", h.tokens)
	h.mu.Unlock()
	now := time.Now()
	h.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertJoinToken(ctx, store.JoinToken{ID: id, ClusterID: clusterID, SecretHash: hash, State: "active",
			ExpiresAt: store.Micros(now.Add(time.Hour)), CreatedAt: store.Micros(now)})
	})
	return value
}

func (h *hubStand) view(clusterID string) (v store.LinkView, found bool) {
	h.t.Helper()
	ctx := context.Background()
	err := h.store.Read(ctx, func(q store.Queries) (err error) {
		v, err = q.GetLinkView(ctx, clusterID)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return v, false
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return v, true
}

func (h *hubStand) publications() []link.Publication {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]link.Publication(nil), h.published...)
}

// pod is what one cluster gives its agent: the two Secrets, the join token
// file and the Talos API. A process is one run of the agent in it.
type pod struct {
	t         *testing.T
	hub       *hubStand
	clusterID string
	linkSec   *memSecret
	keySec    *memSecret
	talos     *memTalos
	tokenFile string
	tokens    []string
	logs      *lockedBuffer
	// ahead is how far this pod's clock runs ahead.
	mu    sync.Mutex
	ahead time.Duration
	// wrap, when set, is put between the agent and its link.
	wrap func(Link) Link
	// applier, when set, is the agent's engine: it is in the manage mode.
	applier Applier
	// applyPoll, when set, is how often the agent polls for requests and
	// reports a run that did not change.
	applyPoll time.Duration
}

func newPod(t *testing.T, hub *hubStand, clusterID string) *pod {
	t.Helper()
	p := &pod{t: t, hub: hub, clusterID: clusterID, linkSec: newMemSecret(kube.LinkSecret), keySec: newMemSecret(kube.DigestKeySecret),
		talos: newMemTalos(t), tokenFile: filepath.Join(t.TempDir(), "token"), logs: &lockedBuffer{}}
	p.putToken()
	return p
}

// putToken issues a join token and puts it into the pod's file.
func (p *pod) putToken() {
	p.t.Helper()
	value := p.hub.joinToken(p.clusterID)
	p.tokens = append(p.tokens, value)
	next := p.tokenFile + ".next"
	if err := os.WriteFile(next, []byte(value+"\n"), 0o600); err != nil {
		p.t.Fatal(err)
	}
	stamp := time.Now().Add(time.Duration(len(p.tokens)) * time.Minute)
	if err := os.Chtimes(next, stamp, stamp); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(next, p.tokenFile); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pod) now() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Add(p.ahead)
}

func (p *pod) setAhead(d time.Duration) {
	p.mu.Lock()
	p.ahead = d
	p.mu.Unlock()
}

// process is one run of the agent in a pod.
type process struct {
	agent *Agent
	stop  context.CancelFunc
	ended chan struct{}
}

// run starts the agent as the command does.
func (p *pod) run() *process {
	p.t.Helper()
	idStore := &kube.IdentityStore{Client: p.linkSec, Name: kube.LinkSecret}
	client, err := linkclient.New(linkclient.Config{HubURL: "https://" + p.hub.addr, HubCAPEM: p.hub.ca.CertificatePEM(), ClusterID: p.clusterID, Store: idStore, Now: p.now})
	if err != nil {
		p.t.Fatal(err)
	}
	keys := &observe.SecretKeyStore{Client: p.keySec, Name: kube.DigestKeySecret}
	collector := &observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return p.talos, nil }, Keys: keys}
	var l Link = client
	if p.wrap != nil {
		l = p.wrap(client)
	}
	agent, err := New(Config{
		Link: l, Collect: collector.Collect,
		KeyGeneration: func(ctx context.Context) (string, error) {
			k, err := keys.Key(ctx)
			if err != nil {
				return "", err
			}
			return k.Gen(), nil
		},
		JoinTokenFile: p.tokenFile, CanKeepIdentity: idStore.Writable,
		Period:     30 * time.Millisecond,
		Log:        slog.New(slog.NewJSONHandler(io.MultiWriter(p.logs), &slog.HandlerOptions{Level: slog.LevelDebug})),
		BackoffMin: 5 * time.Millisecond, BackoffMax: 40 * time.Millisecond,
		BusyMin: 5 * time.Millisecond, BusyMax: 20 * time.Millisecond, StoppedPoll: 5 * time.Millisecond,
		Apply: p.applier, ApplyPoll: cmp.Or(p.applyPoll, 10*time.Millisecond), ApplyBeat: cmp.Or(p.applyPoll, 10*time.Millisecond),
	})
	if err != nil {
		p.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	pr := &process{agent: agent, stop: stop, ended: make(chan struct{})}
	go func() {
		defer close(pr.ended)
		defer client.Close()
		agent.Run(ctx)
	}()
	p.t.Cleanup(pr.end)
	return pr
}

func (pr *process) end() {
	pr.stop()
	<-pr.ended
}

func (p *pod) eventually(what string, pr *process, ok func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			p.t.Fatalf("%s: not within twenty seconds; the agent says %+v\nagent log:\n%s\nhub log:\n%s", what, pr.agent.Status(), p.logs, p.hub.logs)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// certificate returns the certificate the pod's Secret holds.
func (p *pod) certificate() *x509.Certificate {
	p.t.Helper()
	block, _ := pem.Decode(p.linkSec.data("certificate.pem"))
	if block == nil {
		p.t.Fatal("the agent's Secret holds no certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		p.t.Fatal(err)
	}
	return cert
}

// secretsOf returns the secret values of a generated configuration: the
// lines of the keys, tokens and certificates.
func secretsOf(t *testing.T, raw []byte) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		switch strings.TrimPrefix(k, "- ") {
		case "key", "crt", "token", "secret", "id", "aescbcEncryptionSecret", "secretboxEncryptionSecret":
			if v = strings.Trim(v, `"' `); len(v) >= 12 {
				out = append(out, v)
			}
		}
	}
	if len(out) < 3 {
		t.Fatalf("only %d secret values were found in a generated configuration", len(out))
	}
	return out
}

// An agent with an empty Secret enrols with its join token, keeps its
// identity in the Secret, fills its digest key, opens a session and sends
// numbered snapshots that the hub publishes, period after period. Nothing secret
// of the cluster is in what the hub got or in either log, and neither the
// join token nor the agent's key.
func TestTheAgentEnrolsAndReports(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("three published snapshots", pr, func() bool { return pr.agent.Status().Published >= 3 })
	pr.end()

	v, ok := hub.view("cl-1")
	// The hub takes numbered snapshots: the view stands at the agent's
	// latest read, at least its third.
	if !ok || v.Position < 3 || v.SnapshotAsOf != v.Position || v.KeyGeneration == "" {
		t.Fatalf("the hub's view is %+v, %v", v, ok)
	}
	cert := p.certificate()
	if len(cert.URIs) != 1 || !strings.HasPrefix(cert.URIs[0].String(), "minosd://cluster/cl-1/binding/") || !strings.HasSuffix(cert.URIs[0].String(), v.Binding) {
		t.Errorf("the Secret holds a certificate for %v; the view is of binding %s", cert.URIs, v.Binding)
	}
	if p.linkSec.updates != 1 || p.keySec.updates != 1 {
		t.Errorf("the identity was written %d times, the digest key %d times", p.linkSec.updates, p.keySec.updates)
	}
	if string(p.keySec.data("generation")) != v.KeyGeneration {
		t.Error("the view's key generation is not the one in the digest key Secret")
	}
	pubs := hub.publications()
	if len(pubs) < 3 {
		t.Fatalf("%d publications", len(pubs))
	}
	machines := map[string]int{}
	var sent strings.Builder
	for _, pub := range pubs {
		for _, o := range pub.Objects {
			sent.WriteString(prototext.Format(o))
		}
		for _, pr := range pub.Problems {
			sent.WriteString(prototext.Format(pr))
		}
	}
	for _, o := range pubs[0].Objects {
		machines[o.GetMachine()]++
	}
	if machines[cpAddr] < 5 || machines[workerAddr] < 4 || len(pubs[0].Problems) != 0 {
		t.Errorf("the first snapshot holds %v objects and %d problems", machines, len(pubs[0].Problems))
	}
	// What must not have left: the secrets of both configurations, the
	// digest key, the agent's key for the hub, the join token.
	var secrets []string
	for _, raw := range p.talos.configs {
		secrets = append(secrets, secretsOf(t, raw)...)
	}
	if len(secrets) < 10 {
		t.Fatalf("only %d secret values were found in the two generated configurations", len(secrets))
	}
	secrets = append(secrets, p.tokens...)
	places := map[string]string{"what the hub got": sent.String(), "the agent's log": p.logs.String(), "the hub's log": hub.logs.String()}
	for where, text := range places {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("%s holds a secret of the cluster, or the join token (%d bytes)", where, len(s))
			}
		}
		if key := p.linkSec.data("key.pem"); len(key) == 0 || strings.Contains(text, strings.Split(string(key), "\n")[1]) {
			t.Errorf("%s holds the agent's key, or the Secret holds none", where)
		}
		if strings.Contains(text, fmt.Sprintf("%x", p.keySec.data("key"))) || strings.Contains(text, string(p.keySec.data("key"))) {
			t.Errorf("%s holds the digest key", where)
		}
	}
	if !strings.Contains(sent.String(), "v1.14.5") {
		t.Error("the snapshots do not hold the machines' version: the check above would see nothing")
	}
}

// Model trace A7, a pod restart: a new process takes the identity from
// the Secret and spends no join token, waits while the hub still holds the
// session of the stream before, and then reports on a new stream, from a
// snapshot, under the same binding and the same digest key.
func TestAPodThatStartsAgainKeepsItsIdentity(t *testing.T) {
	hub := newHubStand(t, 1500*time.Millisecond)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	first := p.run()
	p.eventually("a published snapshot", first, func() bool { return first.agent.Status().Published >= 1 })
	first.end()
	before, _ := hub.view("cl-1")
	cert := p.certificate()

	second := p.run()
	p.eventually("a published snapshot of the second process", second, func() bool { return second.agent.Status().Published >= 1 })
	second.end()
	after, _ := hub.view("cl-1")
	if after.Stream == before.Stream || after.Binding != before.Binding || after.KeyGeneration != before.KeyGeneration {
		t.Errorf("the view went from %+v to %+v", before, after)
	}
	if p.linkSec.updates != 1 || !p.certificate().Equal(cert) || p.keySec.updates != 1 {
		t.Errorf("the second process wrote the identity (%d writes) or the digest key (%d writes)", p.linkSec.updates, p.keySec.updates)
	}
	log := p.logs.String()
	if strings.Count(log, "enrolled with the join token") != 1 || !strings.Contains(log, "was read from the agent's Secret") {
		t.Error("the second process enrolled again, or did not read the Secret")
	}
	if !strings.Contains(log, "another stream holds the cluster's session") {
		t.Error("the second process was not made to wait for the session of the first: the hub's timeout is not what this test thinks")
	}
}

// The certificate is renewed when a third of its life has passed, over
// the link, and the new key and certificate replace the old ones in the
// Secret; the reporting goes on under the same binding.
func TestTheAgentRenewsItsCertificate(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
	old := p.certificate()
	oldKey := p.linkSec.data("key.pem")
	// Three days on, by the agent's clock.
	p.setAhead(3 * 24 * time.Hour)
	p.eventually("another certificate in the Secret", pr, func() bool { return !p.certificate().Equal(old) })
	p.setAhead(0)
	at := pr.agent.Status().Published
	p.eventually("snapshots after the renewal", pr, func() bool { return pr.agent.Status().Published >= at+2 })
	pr.end()
	renewed := p.certificate()
	if renewed.URIs[0].String() != old.URIs[0].String() || string(p.linkSec.data("key.pem")) == string(oldKey) {
		t.Errorf("the renewal kept the key, or changed the binding: %v, %v", old.URIs, renewed.URIs)
	}
	if strings.Contains(p.logs.String(), `"state":"stopped"`) {
		t.Error("the agent stopped over a renewal")
	}
}

// A2 against the hub itself: when the cluster is enrolled again by
// someone else, the hub answers Revoked and the agent stops reporting,
// stays, and reads the cluster no more. With the owner's next join token
// it enrols by itself and reports under the new binding.
func TestARevokedAgentStopsAndEnrolsWithTheNextToken(t *testing.T) {
	hub := newHubStand(t, 150*time.Millisecond)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
	first := p.certificate()

	// Someone else enrols with another join token of the cluster.
	other := newPod(t, hub, "cl-1")
	otherClient, err := linkclient.New(linkclient.Config{HubURL: "https://" + hub.addr, HubCAPEM: hub.ca.CertificatePEM(), ClusterID: "cl-1", Store: &linkclient.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	defer otherClient.Close()
	if err := otherClient.Enrol(context.Background(), other.tokenFile); err != nil {
		t.Fatal(err)
	}
	p.eventually("the agent stops", pr, func() bool { return pr.agent.Status().State == StateStopped })
	p.talos.mu.Lock()
	reads := p.talos.calls
	p.talos.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	p.talos.mu.Lock()
	if p.talos.calls != reads {
		t.Error("a stopped agent went on reading the cluster")
	}
	p.talos.mu.Unlock()
	if !strings.Contains(p.logs.String(), "revoked") || !p.certificate().Equal(first) {
		t.Error("the log does not name the revocation, or the stopped agent changed its Secret")
	}
	select {
	case <-pr.ended:
		t.Fatal("the loop ended")
	default:
	}

	at := pr.agent.Status().Published
	p.putToken()
	p.eventually("snapshots under a new binding", pr, func() bool { return pr.agent.Status().Published >= at+2 })
	pr.end()
	v, _ := hub.view("cl-1")
	second := p.certificate()
	if second.Equal(first) || !strings.HasSuffix(second.URIs[0].String(), v.Binding) {
		t.Errorf("the view is of binding %s, the Secret's certificate of %v", v.Binding, second.URIs)
	}
}

// Two processes with the identity of one cluster at once, as two pods
// without the Lease would be: the hub lets one stream hold the session,
// and the other is answered Busy and sends nothing. Every publication is
// of the stream that holds the session.
func TestASecondAgentOfTheBindingWaits(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	first := p.run()
	p.eventually("a published snapshot", first, func() bool { return first.agent.Status().Published >= 1 })
	v, _ := hub.view("cl-1")
	second := p.run()
	p.eventually("the second process waits", second, func() bool { return second.agent.Status().State == StateWaiting })
	at := first.agent.Status().Published
	p.eventually("the first goes on", first, func() bool { return first.agent.Status().Published >= at+3 })
	if second.agent.Status().Published != 0 {
		t.Error("the second process published")
	}
	second.end()
	first.end()
	if after, _ := hub.view("cl-1"); after.Stream != v.Stream {
		t.Error("the view left the stream of the first process")
	}
}

// The agent reads no more machines of a cluster than the hub takes of one
// view, and says so when a cluster has more.
func TestTheAgentHoldsTheHubsBoundOfMachines(t *testing.T) {
	if MaxMachines != apiserver.MaxViewMachines {
		t.Fatalf("the agent reads up to %d machines, the hub takes %d", MaxMachines, apiserver.MaxViewMachines)
	}
	link := &scripted{has: true}
	f := newFixture(t, link)
	f.agent.cfg.Collect = func(context.Context) (observe.Snapshot, error) {
		return observe.Snapshot{KeyGen: "k1", Problems: []observe.Problem{{What: observe.KindMember, Code: observe.ProblemTooMany}}}, nil
	}
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	if !strings.Contains(f.logs.String(), "more machines than one snapshot holds") {
		t.Error("the log does not say that machines were left out")
	}
}

// A period longer than the hub's session timeout: the session is no
// longer live between two passes, and the agent's snapshots are still
// taken in it while no other stream asked for one. One Hello serves them
// all.
func TestAPeriodAboveTheSessionTimeoutKeepsItsSession(t *testing.T) {
	hub := newHubStand(t, 5*time.Millisecond) // the period of a pod here is 30 ms
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("four published snapshots", pr, func() bool { return pr.agent.Status().Published >= 4 })
	pr.end()
	if n := strings.Count(p.logs.String(), "the hub granted a session"); n != 1 {
		t.Errorf("%d sessions were granted for one agent that nobody competed with", n)
	}
	if strings.Contains(p.logs.String(), "Fenced") {
		t.Error("the agent was fenced without another stream")
	}
}

func (*memTalos) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (*memTalos) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
