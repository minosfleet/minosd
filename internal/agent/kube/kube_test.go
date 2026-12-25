package kube

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

var (
	secretsResource = schema.GroupResource{Resource: "secrets"}
	leasesResource  = schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}
)

// fakeSecrets is one Secret behind the two calls, with the API server's
// rule that an update names the version it read.
type fakeSecrets struct {
	mu        sync.Mutex
	sec       *corev1.Secret
	version   int
	updates   int
	dryRuns   int
	getErr    error
	updateErr error
	// beforeUpdate runs once, between the caller's read and its update.
	beforeUpdate func(f *fakeSecrets)
}

func (f *fakeSecrets) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.sec == nil || f.sec.Name != name {
		return nil, apierrors.NewNotFound(secretsResource, name)
	}
	out := f.sec.DeepCopy()
	out.ResourceVersion = string(rune('0' + f.version))
	return out, nil
}

func (f *fakeSecrets) Update(_ context.Context, s *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if hook := f.beforeUpdate; hook != nil {
		f.beforeUpdate = nil
		hook(f)
	}
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	if s.ResourceVersion != "" && s.ResourceVersion != string(rune('0'+f.version)) {
		return nil, apierrors.NewConflict(secretsResource, s.Name, errors.New("changed"))
	}
	if len(opts.DryRun) != 0 {
		f.dryRuns++
		return s, nil
	}
	f.updates++
	f.version++
	f.sec = s.DeepCopy()
	return s, nil
}

func emptySecret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: LinkSecret, Namespace: Namespace, Labels: map[string]string{"app.kubernetes.io/part-of": "minosd"}}}
}

func identity(t *testing.T) *linkclient.Identity {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()})
	if err != nil {
		t.Fatal(err)
	}
	return &linkclient.Identity{Key: key, Certificate: der}
}

// The names the agent asks for are the ones attach creates.
func TestTheAgentsNamesAreTheManifests(t *testing.T) {
	if Namespace != attach.Namespace || LinkSecret != attach.LinkSecret || DigestKeySecret != attach.DigestKeySecret || Lease != attach.AgentName {
		t.Fatal("the agent asks for other objects than attach creates")
	}
}

// The three interfaces are all this package reaches of the API: read one
// object, update one object.
func TestTheAgentCanOnlyGetAndUpdate(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf((*Secrets)(nil)).Elem(), reflect.TypeOf((*Leases)(nil)).Elem()} {
		var names []string
		for i := 0; i < typ.NumMethod(); i++ {
			names = append(names, typ.Method(i).Name)
		}
		if got := strings.Join(names, " "); got != "Get Update" {
			t.Errorf("%s has the methods %q; the agent's Role allows get and update", typ.Name(), got)
		}
	}
	// Of its own Deployment the agent only reads.
	typ := reflect.TypeOf((*Deployments)(nil)).Elem()
	if typ.NumMethod() != 1 || typ.Method(0).Name != "Get" {
		t.Errorf("%s has %d methods; the agent's Role allows get alone", typ.Name(), typ.NumMethod())
	}
}

// An identity is kept in the Secret attach made and read back as it was;
// the Secret's own labels stay.
func TestTheIdentityIsKeptInTheSecret(t *testing.T) {
	ctx := context.Background()
	f := &fakeSecrets{sec: emptySecret()}
	s := &IdentityStore{Client: f, Name: LinkSecret}
	if got, err := s.Load(ctx); got != nil || err != nil {
		t.Fatalf("an empty Secret: %v, %v", got, err)
	}
	id := identity(t)
	if err := s.Save(ctx, id); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(ctx)
	if err != nil || got == nil || !bytes.Equal(got.Certificate, id.Certificate) || !reflect.DeepEqual(got.Key.Public(), id.Key.Public()) {
		t.Fatalf("what was saved is not what is loaded: %v", err)
	}
	if f.sec.Labels["app.kubernetes.io/part-of"] != "minosd" || len(f.sec.Data) != 2 {
		t.Errorf("the Secret is not the one attach made with the identity in it: %v, %d fields", f.sec.Labels, len(f.sec.Data))
	}
	// A renewal replaces key and certificate together.
	next := identity(t)
	if err := s.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load(ctx); got == nil || !bytes.Equal(got.Certificate, next.Certificate) || !reflect.DeepEqual(got.Key.Public(), next.Key.Public()) {
		t.Error("a second save did not replace the key and the certificate together")
	}
}

// A Secret that holds anything but an identity is neither used nor written
// over, and a missing one is named as missing.
func TestTheIdentityStoreRefusesWhatItCannotBeSureAbout(t *testing.T) {
	ctx := context.Background()
	id := identity(t)
	good := &fakeSecrets{sec: emptySecret()}
	if err := (&IdentityStore{Client: good, Name: LinkSecret}).Save(ctx, id); err != nil {
		t.Fatal(err)
	}
	with := func(change func(data map[string][]byte)) *fakeSecrets {
		sec := good.sec.DeepCopy()
		change(sec.Data)
		return &fakeSecrets{sec: sec}
	}
	cases := map[string]*fakeSecrets{
		"a foreign field alone":  {sec: &corev1.Secret{ObjectMeta: emptySecret().ObjectMeta, Data: map[string][]byte{"password": []byte("x")}}},
		"a foreign field beside": with(func(d map[string][]byte) { d["extra"] = []byte("x") }),
		"only the key":           with(func(d map[string][]byte) { delete(d, identityCertField) }),
		"only the certificate":   with(func(d map[string][]byte) { delete(d, identityKeyField) }),
		"a key that is not one": with(func(d map[string][]byte) {
			d[identityKeyField] = []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")
		}),
		"text after the certificate": with(func(d map[string][]byte) {
			d[identityCertField] = append(d[identityCertField], []byte("more")...)
		}),
		"a certificate where the key is": with(func(d map[string][]byte) { d[identityKeyField] = d[identityCertField] }),
	}
	for name, f := range cases {
		before := f.sec.DeepCopy()
		s := &IdentityStore{Client: f, Name: LinkSecret}
		if got, err := s.Load(ctx); err == nil || got != nil {
			t.Errorf("%s: loaded", name)
		}
		if err := s.Save(ctx, id); err == nil {
			t.Errorf("%s: written over", name)
		}
		if err := s.Writable(ctx); err == nil {
			t.Errorf("%s: called writable", name)
		}
		if f.updates != 0 || !reflect.DeepEqual(before, f.sec) {
			t.Errorf("%s: the Secret was changed", name)
		}
	}
	missing := &IdentityStore{Client: &fakeSecrets{}, Name: LinkSecret}
	if _, err := missing.Load(ctx); !errors.Is(err, ErrSecretMissing) {
		t.Errorf("a missing Secret: %v", err)
	}
	if err := missing.Save(ctx, id); !errors.Is(err, ErrSecretMissing) {
		t.Errorf("saving into a missing Secret: %v", err)
	}
	if err := (&IdentityStore{Client: good, Name: LinkSecret}).Save(ctx, &linkclient.Identity{}); err == nil {
		t.Error("nothing was saved as an identity")
	}
}

// No error of the store quotes the Secret or the API server's message.
func TestNoErrorOfTheStoreQuotesTheSecret(t *testing.T) {
	ctx := context.Background()
	const leak = "LEAK-from-the-api-server"
	apiErr := apierrors.NewForbidden(secretsResource, LinkSecret, errors.New(leak))
	id := identity(t)
	for name, f := range map[string]*fakeSecrets{
		"get":    {sec: emptySecret(), getErr: apiErr},
		"update": {sec: emptySecret(), updateErr: apiErr},
		"plain":  {sec: emptySecret(), updateErr: errors.New(leak)},
	} {
		s := &IdentityStore{Client: f, Name: LinkSecret}
		for _, err := range []error{s.Save(ctx, id), s.Writable(ctx)} {
			if err == nil || strings.Contains(err.Error(), leak) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	// The key is in no error either: a Secret with a broken field.
	keyPEM := "-----BEGIN PRIVATE KEY-----\nTEVBSy1rZXk=\n-----END PRIVATE KEY-----\n"
	f := &fakeSecrets{sec: &corev1.Secret{ObjectMeta: emptySecret().ObjectMeta, Data: map[string][]byte{identityKeyField: []byte(keyPEM), identityCertField: []byte("LEAK-cert")}}}
	_, err := (&IdentityStore{Client: f, Name: LinkSecret}).Load(ctx)
	if err == nil || strings.Contains(err.Error(), "LEAK") || strings.Contains(err.Error(), "TEVBSy1rZXk") {
		t.Errorf("a broken identity: %v", err)
	}
}

// Before a join token is spent the agent asks whether the Secret can be
// written, and asking changes nothing.
func TestWritableAsksWithoutChanging(t *testing.T) {
	ctx := context.Background()
	f := &fakeSecrets{sec: emptySecret()}
	s := &IdentityStore{Client: f, Name: LinkSecret}
	if err := s.Writable(ctx); err != nil {
		t.Fatal(err)
	}
	if f.dryRuns != 1 || f.updates != 0 || len(f.sec.Data) != 0 {
		t.Errorf("asking made %d dry runs and %d updates", f.dryRuns, f.updates)
	}
	yes := true
	f.sec.Immutable = &yes
	if err := s.Writable(ctx); err == nil {
		t.Error("a Secret marked immutable was called writable")
	}
	f.sec.Immutable = nil
	f.updateErr = apierrors.NewForbidden(secretsResource, LinkSecret, errors.New("no"))
	if err := s.Writable(ctx); err == nil {
		t.Error("a Secret the account may not update was called writable")
	}
}

// A save names the version it read. A Secret that changed meanwhile is read
// again: written when it still holds nothing foreign, left when it does.
func TestSaveDoesNotWriteOverAChange(t *testing.T) {
	ctx := context.Background()
	id := identity(t)
	f := &fakeSecrets{sec: emptySecret()}
	f.beforeUpdate = func(f *fakeSecrets) { f.version++; f.sec.Labels["someone"] = "else" }
	if err := (&IdentityStore{Client: f, Name: LinkSecret}).Save(ctx, id); err != nil {
		t.Fatalf("a label changed meanwhile: %v", err)
	}
	if f.sec.Labels["someone"] != "else" || len(f.sec.Data) != 2 {
		t.Error("the save after a conflict lost the other change, or the identity")
	}
	f = &fakeSecrets{sec: emptySecret()}
	f.beforeUpdate = func(f *fakeSecrets) { f.version++; f.sec.Data = map[string][]byte{"password": []byte("x")} }
	if err := (&IdentityStore{Client: f, Name: LinkSecret}).Save(ctx, id); err == nil {
		t.Error("a Secret that came to hold something foreign was written over")
	}
	if string(f.sec.Data["password"]) != "x" || len(f.sec.Data) != 1 {
		t.Error("the foreign content is gone")
	}
}

// fakeLeases is one Lease behind the two calls, with versions.
type fakeLeases struct {
	mu      sync.Mutex
	lease   *coordinationv1.Lease
	version int
	calls   []string
	// down, when set, is what every call fails with.
	down error
}

func (f *fakeLeases) setDown(err error) {
	f.mu.Lock()
	f.down = err
	f.mu.Unlock()
}

func (f *fakeLeases) Get(_ context.Context, name string, _ metav1.GetOptions) (*coordinationv1.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "get "+name)
	if f.down != nil {
		return nil, f.down
	}
	if f.lease == nil || f.lease.Name != name {
		return nil, apierrors.NewNotFound(leasesResource, name)
	}
	out := f.lease.DeepCopy()
	out.ResourceVersion = string(rune('0' + f.version%64))
	return out, nil
}

func (f *fakeLeases) Update(_ context.Context, l *coordinationv1.Lease, _ metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "update "+l.Name)
	if f.down != nil {
		return nil, f.down
	}
	if f.lease == nil {
		return nil, apierrors.NewNotFound(leasesResource, l.Name)
	}
	// As the API server does: an update that names no version is taken
	// whatever the object has become.
	if l.ResourceVersion != "" && l.ResourceVersion != string(rune('0'+f.version%64)) {
		return nil, apierrors.NewConflict(leasesResource, l.Name, errors.New("changed"))
	}
	f.version++
	f.lease = l.DeepCopy()
	out := l.DeepCopy()
	out.ResourceVersion = string(rune('0' + f.version%64))
	return out, nil
}

func (f *fakeLeases) holder() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lease == nil || f.lease.Spec.HolderIdentity == nil {
		return ""
	}
	return *f.lease.Spec.HolderIdentity
}

func emptyLease() *coordinationv1.Lease {
	return &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: Lease, Namespace: Namespace, Labels: map[string]string{"app.kubernetes.io/part-of": "minosd"}}}
}

func quick(h *Holder) *Holder {
	// The Lease carries its duration in whole seconds: nothing shorter
	// than a second can be held.
	h.LeaseDuration, h.RenewDeadline, h.RetryPeriod = 2*time.Second, time.Second, 50*time.Millisecond
	h.YieldPause = time.Second
	return h
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within ten seconds", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two pods of the agent: one works at a time. When the first ends, it
// gives the Lease up after its work has returned, and the second works.
func TestOnePodWorksAtATime(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	var working atomic.Int32
	var most atomic.Int32
	var who sync.Map
	work := func(name string) func(context.Context) {
		return func(ctx context.Context) {
			if n := working.Add(1); n > most.Load() {
				most.Store(n)
			}
			who.Store(name, true)
			<-ctx.Done()
			// The work takes a moment to end; the Lease is not given up
			// before it has.
			time.Sleep(100 * time.Millisecond)
			if f.holder() != name {
				t.Errorf("the Lease was given up, or taken, while %s still worked: held by %q", name, f.holder())
			}
			working.Add(-1)
		}
	}
	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	defer stopB()
	endedA, endedB := make(chan error, 1), make(chan error, 1)
	go func() {
		endedA <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-a"}).Run(ctxA, work("pod-a"))
	}()
	eventually(t, "pod-a works", func() bool { _, ok := who.Load("pod-a"); return ok })
	var waited atomic.Int32
	go func() {
		endedB <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-b", OnWaiting: func(w Waiting) {
			if !w.Missing && w.Failed == "" && w.Holder == "pod-a" {
				waited.Add(1)
			}
		}}).Run(ctxB, work("pod-b"))
	}()
	eventually(t, "pod-b is told that pod-a holds the Lease", func() bool { return waited.Load() > 0 })
	if _, ok := who.Load("pod-b"); ok {
		t.Fatal("pod-b worked while pod-a held the Lease")
	}
	stopA()
	if err := <-endedA; err != nil {
		t.Fatal(err)
	}
	eventually(t, "pod-b works after pod-a ended", func() bool { _, ok := who.Load("pod-b"); return ok })
	stopB()
	if err := <-endedB; err != nil {
		t.Fatal(err)
	}
	if most.Load() != 1 {
		t.Errorf("%d pods worked at once", most.Load())
	}
	if f.holder() != "" {
		t.Errorf("the Lease is still held by %q after both ended", f.holder())
	}
	if f.lease.Labels["app.kubernetes.io/part-of"] != "minosd" {
		t.Error("the Lease lost the labels attach gave it")
	}
}

// A holder that loses the Lease stops its work, leaves the Lease to the one
// that holds it, and takes it again when it is free.
func TestWorkEndsWhenTheLeaseIsLost(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	var starts, ends atomic.Int32
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		ended <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-a"}).Run(ctx, func(ctx context.Context) {
			starts.Add(1)
			<-ctx.Done()
			ends.Add(1)
		})
	}()
	eventually(t, "the work starts", func() bool { return starts.Load() == 1 })
	// Someone else takes the Lease by force, for longer than this holder
	// waits before it gives up.
	f.mu.Lock()
	other := "someone-else"
	now := metav1.NewMicroTime(time.Now())
	secs := int32(60)
	f.lease.Spec = coordinationv1.LeaseSpec{HolderIdentity: &other, RenewTime: &now, AcquireTime: &now, LeaseDurationSeconds: &secs}
	f.version++
	f.mu.Unlock()
	eventually(t, "the work ends", func() bool { return ends.Load() == 1 })
	time.Sleep(300 * time.Millisecond)
	if starts.Load() != 1 || f.holder() != other {
		t.Fatal("the holder worked again, or wrote the Lease, while someone else held it")
	}
	// The other one gives the Lease up: it is taken again.
	f.mu.Lock()
	f.lease.Spec = coordinationv1.LeaseSpec{}
	f.version++
	f.mu.Unlock()
	eventually(t, "the work starts again", func() bool { return starts.Load() == 2 })
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

// Without its Lease the agent does not work, says that it is missing, and
// asks the API server for nothing but to read it: it creates nothing.
func TestAMissingLeaseIsNotCreated(t *testing.T) {
	f := &fakeLeases{}
	var missing atomic.Int32
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", OnWaiting: func(w Waiting) {
			if w.Missing {
				missing.Add(1)
			}
		}}).Run(ctx, func(context.Context) { t.Error("worked without a Lease") })
	}()
	eventually(t, "the missing Lease is reported", func() bool { return missing.Load() > 1 })
	// The owner applies agent.yaml again: the agent takes the Lease.
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c != "get "+Lease {
			t.Fatalf("the agent asked for %q; without a Lease it may only read", c)
		}
	}
}

// What the API server is asked, through client-go's own typed clients: get
// and update of the agent's Secret and its Lease, by name, in the agent's
// namespace, and nothing else: no create, list, watch, patch or delete,
// and no Event. With the Lease gone, only to read it.
func TestTheRequestsStayInsideTheRole(t *testing.T) {
	cs := fake.NewClientset(emptySecret(), emptyLease())
	ctx, stop := context.WithCancel(context.Background())
	store := &IdentityStore{Client: cs.CoreV1().Secrets(Namespace), Name: LinkSecret}
	if err := store.Writable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, identity(t)); err != nil {
		t.Fatal(err)
	}
	worked := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- quick(&Holder{Client: cs.CoordinationV1().Leases(Namespace), Name: Lease, Identity: "pod-a"}).Run(ctx, func(ctx context.Context) {
			close(worked)
			<-ctx.Done()
		})
	}()
	<-worked
	time.Sleep(200 * time.Millisecond)
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range cs.Actions() {
		name := ""
		switch act := a.(type) {
		case clienttesting.GetAction:
			name = act.GetName()
		case clienttesting.UpdateAction:
			if m, ok := act.GetObject().(metav1.Object); ok {
				name = m.GetName()
			}
		}
		seen[a.GetVerb()+" "+a.GetResource().Resource+" "+a.GetNamespace()+"/"+name+" "+a.GetSubresource()] = true
	}
	var got []string
	for s := range seen {
		got = append(got, s)
	}
	sort.Strings(got)
	want := []string{
		"get leases minosd-system/minosd-agent ",
		"get secrets minosd-system/minosd-agent-link ",
		"update leases minosd-system/minosd-agent ",
		"update secrets minosd-system/minosd-agent-link ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the agent asked the API server for\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	// And with the Lease gone.
	if err := cs.Tracker().Delete(coordinationv1.SchemeGroupVersion.WithResource("leases"), Namespace, Lease); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()
	ctx2, stop2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop2()
	if err := quick(&Holder{Client: cs.CoordinationV1().Leases(Namespace), Name: Lease, Identity: "pod-a"}).Run(ctx2, func(context.Context) { t.Error("worked without a Lease") }); err != nil {
		t.Fatal(err)
	}
	if len(cs.Actions()) == 0 {
		t.Error("the Lease was not asked for")
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() != "get" {
			t.Errorf("with the Lease gone the agent asked to %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// The Roles of the attach manifest allow exactly what the agent asks for
// (get and update of two Secrets and the Lease, get of the agent's own
// Deployment; in kube-system, list of Deployments and DaemonSets, which
// package observe asks for as Tables; and list of Nodes, where Talos
// discovery does not name every machine), and the Deployment gives the agent
// no directory to write.
func TestTheManifestAllowsWhatTheAgentAsksFor(t *testing.T) {
	raw, err := os.ReadFile("../../attach/templates/agent.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := string(raw)
	for _, want := range []string{
		"    resourceNames: [\"" + LinkSecret + "\"]\n    verbs: [\"get\", \"update\"]",
		"    resourceNames: [\"" + Lease + "\"]\n    verbs: [\"get\", \"update\"]",
		"    resourceNames: [\"" + DigestKeySecret + "\"]\n    verbs: [\"get\", \"update\"]",
		"    resources: [\"deployments\"]\n    resourceNames: [\"" + Deployment + "\"]\n    verbs: [\"get\"]",
		"    resources: [\"deployments\", \"daemonsets\"]\n    verbs: [\"list\"]",
		"    resources: [\"nodes\"]\n    verbs: [\"list\"]",
	} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("the manifest does not hold %q", want)
		}
	}
	if n := strings.Count(tmpl, "verbs:"); n != 6 {
		t.Errorf("the manifest holds %d rules; the agent asks for six", n)
	}
	for _, line := range strings.Split(tmpl, "\n") {
		if strings.Contains(line, "verbs:") && line != `    verbs: ["get", "update"]` && line != `    verbs: ["get"]` && line != `    verbs: ["list"]` {
			t.Errorf("the manifest allows %q", strings.TrimSpace(line))
		}
	}
	// The key for the hub is in the Secret and in memory: the pod has no
	// directory to write.
	for _, not := range []string{"emptyDir", "--state-dir"} {
		if strings.Contains(tmpl, not) {
			t.Errorf("the manifest holds %s", not)
		}
	}
}

// The Lease carries its duration in whole seconds, and the other pod reads
// it from there: a holder is not started with a duration that would be
// read as shorter than it is held, or that it would not give up in.
func TestLeaseTimesAreWholeSeconds(t *testing.T) {
	for name, h := range map[string]*Holder{
		"under a second":            {LeaseDuration: 600 * time.Millisecond, RenewDeadline: 400 * time.Millisecond, RetryPeriod: 50 * time.Millisecond},
		"a second and a half":       {LeaseDuration: 1500 * time.Millisecond, RenewDeadline: time.Second, RetryPeriod: 50 * time.Millisecond},
		"given up after it ran out": {LeaseDuration: 2 * time.Second, RenewDeadline: 2 * time.Second, RetryPeriod: 50 * time.Millisecond},
	} {
		h.Client, h.Name, h.Identity = &fakeLeases{lease: emptyLease()}, Lease, "pod-a"
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		if err := h.Run(ctx, func(context.Context) {}); err == nil {
			t.Errorf("%s: a holder was started", name)
		}
		stop()
	}
	// Work that is told to end has 15 seconds before another pod may start.
	if LeaseDuration%time.Second != 0 || LeaseDuration-RenewDeadline < 15*time.Second {
		t.Error("the agent's own times are not whole seconds, or it gives up too late")
	}
}

// A holder that runs a request that changes machines outlasts an API server
// that is away for longer than it is held otherwise, and another pod waits
// as long. Times: held for 2 s and given up after 1; in a request for 5 s
// and given up after 4.
func TestTheLeaseIsHeldLongerDuringAChange(t *testing.T) {
	for _, changing := range []bool{true, false} {
		t.Run(fmt.Sprintf("changing %v", changing), func(t *testing.T) {
			t.Parallel()
			f := &fakeLeases{lease: emptyLease()}
			var starts, ends atomic.Int32
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", Changing: func() bool { return changing }})
			h.ChangingDuration = 5 * time.Second
			ended := make(chan error, 1)
			go func() {
				ended <- h.Run(ctx, func(ctx context.Context) { starts.Add(1); <-ctx.Done(); ends.Add(1) })
			}()
			eventually(t, "the work starts", func() bool { return starts.Load() == 1 })
			want := int32(2)
			if changing {
				want = 5
			}
			eventually(t, "the Lease names its duration", func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				s := f.lease.Spec.LeaseDurationSeconds
				return s != nil && *s == want
			})
			f.setDown(errors.New("away"))
			away := time.Now()
			time.Sleep(2 * time.Second)
			if gone := ends.Load() == 1; gone == changing {
				t.Errorf("after 2 s without the API server the work has ended: %v", gone)
			}
			// It is given up all the same, a second before the 5 are over.
			for ends.Load() == 0 && time.Since(away) < 6*time.Second {
				time.Sleep(20 * time.Millisecond)
			}
			if d := time.Since(away); changing && (d < 3*time.Second || d > 4500*time.Millisecond) {
				t.Errorf("given up after %v, want about 4 s", d)
			}
			stop()
			<-ended
		})
	}
}

// lostAnswers takes the first update with another duration and does not
// answer it, once lost is set: the Lease is written, and the holder does not
// know. The API server is away from then on.
type lostAnswers struct {
	*fakeLeases
	lost atomic.Bool
}

func (l *lostAnswers) Update(ctx context.Context, u *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	if !l.lost.Load() {
		return l.fakeLeases.Update(ctx, u, opts)
	}
	l.mu.Lock()
	first := l.lease.Spec.LeaseDurationSeconds == nil || *l.lease.Spec.LeaseDurationSeconds != *u.Spec.LeaseDurationSeconds
	l.mu.Unlock()
	if !first {
		return l.fakeLeases.Update(ctx, u, opts)
	}
	_, _ = l.fakeLeases.Update(ctx, u, opts)
	l.setDown(errors.New("away"))
	return nil, errors.New("no answer")
}

// The request ends and the shorter duration is written, but the answer is
// lost and the API server is away from then on: another pod counts the 2 s
// from that write, so the work ends within them, not at the 4 s of the last
// answered renewal.
func TestAShorterLeaseThatMayBeWrittenBinds(t *testing.T) {
	f := &lostAnswers{fakeLeases: &fakeLeases{lease: emptyLease()}}
	var changing atomic.Bool
	changing.Store(true)
	var starts, ends atomic.Int32
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", Changing: changing.Load})
	h.ChangingDuration = 5 * time.Second
	ended := make(chan error, 1)
	go func() {
		ended <- h.Run(ctx, func(ctx context.Context) { starts.Add(1); <-ctx.Done(); ends.Add(1) })
	}()
	seconds := func() int32 {
		f.mu.Lock()
		defer f.mu.Unlock()
		if s := f.lease.Spec.LeaseDurationSeconds; s != nil {
			return *s
		}
		return 0
	}
	eventually(t, "the work starts under the longer Lease", func() bool { return starts.Load() == 1 && seconds() == 5 })
	f.lost.Store(true)
	changing.Store(false)
	eventually(t, "the shorter one is written", func() bool { return seconds() == 2 })
	written := time.Now()
	for ends.Load() == 0 && time.Since(written) < 6*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	if d := time.Since(written); d >= 2*time.Second {
		t.Errorf("the work ended %v after another pod began to count 2 s", d)
	}
	stop()
	<-ended
}

// lateAnswer answers one update two seconds after it wrote it, and the API
// server is away from then on.
type lateAnswer struct {
	*fakeLeases
	late    atomic.Bool
	written atomic.Int64
}

func (l *lateAnswer) Update(ctx context.Context, u *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	out, err := l.fakeLeases.Update(ctx, u, opts)
	if l.late.Load() && l.written.CompareAndSwap(0, time.Now().UnixNano()) {
		time.Sleep(2 * time.Second)
		l.setDown(errors.New("away"))
	}
	return out, err
}

// Another pod counts the Lease's duration from the write. An answer that
// comes late gives the holder no more time: its work ends before the 5 s
// written are over, not 4 s after the answer.
func TestALateAnswerGivesNoMoreTime(t *testing.T) {
	f := &lateAnswer{fakeLeases: &fakeLeases{lease: emptyLease()}}
	var starts atomic.Int32
	var ended atomic.Int64
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", Changing: func() bool { return true }})
	h.ChangingDuration = 5 * time.Second
	done := make(chan error, 1)
	go func() {
		done <- h.Run(ctx, func(ctx context.Context) { starts.Add(1); <-ctx.Done(); ended.CompareAndSwap(0, time.Now().UnixNano()) })
	}()
	eventually(t, "the work starts", func() bool { return starts.Load() == 1 })
	f.late.Store(true)
	eventually(t, "the work ends", func() bool { return ended.Load() != 0 })
	if d := time.Duration(ended.Load() - f.written.Load()); d >= 5*time.Second {
		t.Errorf("the work ended %v after the write of 5 s", d)
	}
	stop()
	<-done
}

// The agent's own times: a change's duration outlasts the 95 s a stand's
// only API server was away for, and another pod waits for the whole of it.
func TestTheTimesOfAChange(t *testing.T) {
	if gives := ChangingDuration - (LeaseDuration - RenewDeadline); gives-2*RetryPeriod < 2*95*time.Second {
		t.Errorf("the holder gives up after %v", gives)
	}
	if ChangingDuration > MaxForeignDuration {
		t.Error("another pod would not wait for the duration a holder names")
	}
	for name, long := range map[string]time.Duration{"shorter": time.Second, "not whole seconds": 2500 * time.Millisecond, "longer than another pod waits": 6 * time.Minute} {
		h := quick(&Holder{Client: &fakeLeases{lease: emptyLease()}, Name: Lease, Identity: "pod-a"})
		h.ChangingDuration = long
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		if err := h.Run(ctx, func(context.Context) {}); err == nil {
			t.Errorf("%s: a holder was started", name)
		}
		stop()
	}
}

// An update of the Lease names the version that was read: when someone
// wrote the Lease between this holder's read and its update, the update
// is refused and nothing is taken.
func TestALeaseThatChangedIsNotWrittenOver(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	h := &Holder{Client: &racing{fakeLeases: f}, Name: Lease, Identity: "pod-a"}
	if got, why := h.try(context.Background(), 2*time.Second); got != failed || why != "the Lease cannot be written: Conflict" {
		t.Errorf("the try ended with %d, %q", got, why)
	}
	if f.holder() != "pod-b" {
		t.Errorf("the Lease is held by %q; pod-b took it first", f.holder())
	}
}

// racing lets another pod take the Lease between a read and the update
// that follows it.
type racing struct{ *fakeLeases }

func (r *racing) Update(ctx context.Context, l *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	r.mu.Lock()
	other := "pod-b"
	r.lease.Spec.HolderIdentity = &other
	r.version++
	r.mu.Unlock()
	return r.fakeLeases.Update(ctx, l, opts)
}

// A holder that cannot renew for the renew deadline stops the work, while
// the Lease still names it: the API server cannot be reached, and another
// pod will take the Lease once its duration has run out. The holder is
// told why, and so is whoever waits.
func TestWorkEndsWhenTheLeaseCannotBeRenewed(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	var starts, ends atomic.Int32
	var lost, waiting atomic.Value
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a",
		OnLost:    func(w Waiting) { lost.Store(w) },
		OnWaiting: func(w Waiting) { waiting.Store(w) }})
	go func() {
		ended <- h.Run(ctx, func(ctx context.Context) {
			starts.Add(1)
			<-ctx.Done()
			ends.Add(1)
		})
	}()
	eventually(t, "the work starts", func() bool { return starts.Load() == 1 })
	f.setDown(apierrors.NewForbidden(leasesResource, Lease, errors.New("LEAK-from-the-api-server")))
	began := time.Now()
	eventually(t, "the work ends", func() bool { return ends.Load() == 1 })
	// The deadline is one second, a try comes every 50 ms.
	if took := time.Since(began); took < 800*time.Millisecond || took > 1800*time.Millisecond {
		t.Errorf("the work ended %s after the API server went away; the deadline is one second", took)
	}
	if f.holder() != "pod-a" {
		t.Errorf("the Lease names %q", f.holder())
	}
	eventually(t, "the holder is told why, and that it waits for the API server", func() bool {
		l, _ := lost.Load().(Waiting)
		w, _ := waiting.Load().(Waiting)
		return l.Failed == "the Lease cannot be read: Forbidden" && w.Failed == "the Lease cannot be read: Forbidden" && w.Holder == "" && !w.Missing
	})
	f.setDown(nil)
	eventually(t, "the work starts again", func() bool { return starts.Load() == 2 })
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

// A pod that waits takes the Lease of a holder that is gone after it saw
// the Lease unchanged for the duration the holder named, counted from its
// first sight of it, and not before.
func TestADeadHoldersLeaseIsTakenAfterItsDuration(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	dead, secs, written := "pod-gone", int32(1), metav1.NewMicroTime(time.Now().Add(-time.Hour))
	f.lease.Spec = coordinationv1.LeaseSpec{HolderIdentity: &dead, LeaseDurationSeconds: &secs, RenewTime: &written, AcquireTime: &written}
	var starts atomic.Int32
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	began := time.Now()
	go func() {
		ended <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-b"}).Run(ctx, func(ctx context.Context) {
			starts.Add(1)
			<-ctx.Done()
		})
	}()
	eventually(t, "the waiting pod works", func() bool { return starts.Load() == 1 })
	// The time the dead holder wrote an hour ago is not what counts: the
	// pod's own first sight is.
	if took := time.Since(began); took < time.Second || took > 3*time.Second {
		t.Errorf("the Lease of a dead holder was taken after %s; it names one second", took)
	}
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

// What another holder wrote into the Lease does not keep the agent out for
// longer than MaxForeignDuration, and does not make the count of
// transitions wrap.
func TestWhatAForeignHolderWroteIsBounded(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	other, year, most := "someone-else", int32(365*24*3600), int32(math.MaxInt32)
	f.lease.Spec = coordinationv1.LeaseSpec{HolderIdentity: &other, LeaseDurationSeconds: &year, LeaseTransitions: &most}
	h := &Holder{Client: f, Name: Lease, Identity: "pod-a"}
	ctx := context.Background()
	if got, _ := h.try(ctx, 2*time.Second); got != others {
		t.Fatalf("the first try ended with %d", got)
	}
	h.seenAt = time.Now().Add(-MaxForeignDuration + 2*time.Second)
	if got, _ := h.try(ctx, 2*time.Second); got != others {
		t.Errorf("the Lease was taken before %s had passed: %d", MaxForeignDuration, got)
	}
	h.seenAt = time.Now().Add(-MaxForeignDuration - time.Second)
	if got, why := h.try(ctx, 2*time.Second); got != held {
		t.Fatalf("a Lease that names a year was not taken after %s: %d, %q", MaxForeignDuration, got, why)
	}
	if n := *f.lease.Spec.LeaseTransitions; n != math.MaxInt32 {
		t.Errorf("the transitions went from %d to %d", most, n)
	}
	if MaxForeignDuration < LeaseDuration {
		t.Error("the bound is below the agent's own duration")
	}
}

// A write of the identity goes through only while the Secret still holds
// what this process last read there. A pod that lost its Lease while the
// hub answered its enrolment does not write over the identity the next
// pod put there, and is not told that it could.
func TestAnIdentityAnotherPodWroteIsNotWrittenOver(t *testing.T) {
	ctx := context.Background()
	f := &fakeSecrets{sec: emptySecret()}
	late := &IdentityStore{Client: f, Name: LinkSecret}
	if got, err := late.Load(ctx); got != nil || err != nil {
		t.Fatal(got, err)
	}
	if err := late.Writable(ctx); err != nil {
		t.Fatal(err)
	}
	// Another pod takes the Lease, enrols and writes its identity.
	theirs := identity(t)
	if err := (&IdentityStore{Client: f, Name: LinkSecret}).Save(ctx, theirs); err != nil {
		t.Fatal(err)
	}
	if err := late.Save(ctx, identity(t)); !errors.Is(err, ErrIdentityChanged) {
		t.Errorf("the late pod's write: %v, want ErrIdentityChanged", err)
	}
	if err := late.Writable(ctx); !errors.Is(err, ErrIdentityChanged) {
		t.Errorf("the late pod asking whether it may write: %v, want ErrIdentityChanged", err)
	}
	if got, _ := (&IdentityStore{Client: f, Name: LinkSecret}).Load(ctx); got == nil || !bytes.Equal(got.Certificate, theirs.Certificate) {
		t.Fatal("the other pod's identity was written over")
	}
	// Once it has read the Secret again, the store writes what follows
	// from that identity: a renewal.
	if _, err := late.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := late.Save(ctx, identity(t)); err != nil {
		t.Errorf("a write after reading again: %v", err)
	}
	if err := late.Save(ctx, identity(t)); err != nil {
		t.Errorf("a second write of the same store: %v", err)
	}
}

// A holder is told when it loses the Lease, and why: to another holder, or
// because the Lease is gone.
func TestTheHolderIsToldHowItLostTheLease(t *testing.T) {
	for name, take := range map[string]func(f *fakeLeases){
		"to another holder": func(f *fakeLeases) {
			other, secs, now := "someone-else", int32(60), metav1.NewMicroTime(time.Now())
			f.lease.Spec = coordinationv1.LeaseSpec{HolderIdentity: &other, LeaseDurationSeconds: &secs, RenewTime: &now}
			f.version++
		},
		"the Lease is gone": func(f *fakeLeases) { f.lease = nil },
	} {
		f := &fakeLeases{lease: emptyLease()}
		var lost atomic.Value
		var starts, ends atomic.Int32
		ctx, stop := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() {
			ended <- quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", OnLost: func(w Waiting) { lost.Store(w) }}).Run(ctx, func(ctx context.Context) {
				starts.Add(1)
				<-ctx.Done()
				ends.Add(1)
			})
		}()
		eventually(t, name+": the work starts", func() bool { return starts.Load() == 1 })
		f.mu.Lock()
		take(f)
		f.mu.Unlock()
		eventually(t, name+": the work ends", func() bool { return ends.Load() == 1 })
		got, _ := lost.Load().(Waiting)
		want := Waiting{Holder: "someone-else"}
		if name == "the Lease is gone" {
			want = Waiting{Missing: true}
		}
		if got != want {
			t.Errorf("%s: the holder was told %+v, want %+v", name, got, want)
		}
		stop()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
	}
}

// Work that returns on its own ends its term: the Lease is given up at
// once, without waiting for it to run out. A retired holder takes it no
// more until its context ends, and another pod works; one that is not
// retired takes it again.
func TestWorkThatEndsByItselfGivesTheLeaseUp(t *testing.T) {
	for _, retired := range []bool{true, false} {
		t.Run(fmt.Sprintf("retired %v", retired), func(t *testing.T) {
			f := &fakeLeases{lease: emptyLease()}
			var starts atomic.Int32
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			ended := make(chan error, 1)
			h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", Retired: func() bool { return retired }})
			go func() {
				ended <- h.Run(ctx, func(ctx context.Context) {
					if starts.Add(1) > 1 {
						<-ctx.Done()
					}
				})
			}()
			if retired {
				// Given up well before the Lease's two seconds run out.
				eventually(t, "the Lease is given up", func() bool { return starts.Load() == 1 && f.holder() == "" })
				time.Sleep(500 * time.Millisecond)
				if starts.Load() != 1 || f.holder() != "" {
					t.Fatalf("a retired holder took the Lease again: %d starts, held by %q", starts.Load(), f.holder())
				}
				ctxB, stopB := context.WithCancel(context.Background())
				defer stopB()
				var b atomic.Int32
				go quick(&Holder{Client: f, Name: Lease, Identity: "pod-b"}).Run(ctxB, func(ctx context.Context) { b.Add(1); <-ctx.Done() })
				eventually(t, "pod-b works", func() bool { return b.Load() == 1 && f.holder() == "pod-b" })
			} else {
				eventually(t, "the holder takes the Lease again", func() bool { return starts.Load() == 2 && f.holder() == "pod-a" })
			}
			stop()
			select {
			case err := <-ended:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return after its context ended")
			}
		})
	}
}

// A retired holder asks Rejoin while it is out: until Rejoin says yes it
// takes the Lease no more, and then it tries for it again and works.
func TestARetiredHolderTakesTheLeaseAgainWhenRejoinSaysSo(t *testing.T) {
	f := &fakeLeases{lease: emptyLease()}
	var starts, asked atomic.Int32
	var back, retired atomic.Bool
	retired.Store(true)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a",
		Retired: retired.Load,
		Rejoin: func(context.Context) bool {
			asked.Add(1)
			if back.Load() {
				retired.Store(false)
				return true
			}
			return false
		}})
	h.RejoinEvery = 50 * time.Millisecond
	go func() {
		ended <- h.Run(ctx, func(ctx context.Context) {
			if starts.Add(1) > 1 {
				<-ctx.Done()
			}
		})
	}()
	eventually(t, "the Lease is given up and Rejoin asked", func() bool { return starts.Load() == 1 && f.holder() == "" && asked.Load() >= 3 })
	if starts.Load() != 1 || f.holder() != "" {
		t.Fatalf("a retired holder took the Lease again before Rejoin said so: %d starts, held by %q", starts.Load(), f.holder())
	}
	back.Store(true)
	eventually(t, "the holder takes the Lease again", func() bool { return starts.Load() == 2 && f.holder() == "pod-a" })
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}

// A holder whose work handed itself over gives the Lease up and leaves it
// for its pause: another pod that tries meanwhile takes it, and
// with none the holder takes it again only after that time.
func TestAYieldedHolderLeavesTheLeaseForItsPause(t *testing.T) {
	for _, other := range []bool{true, false} {
		t.Run(fmt.Sprintf("another pod %v", other), func(t *testing.T) {
			f := &fakeLeases{lease: emptyLease()}
			var starts atomic.Int32
			var gaveUp atomic.Int64
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			h := quick(&Holder{Client: f, Name: Lease, Identity: "pod-a", Yielded: func() bool { return starts.Load() == 1 }})
			go func() {
				_ = h.Run(ctx, func(ctx context.Context) {
					if starts.Add(1) == 1 {
						gaveUp.Store(time.Now().UnixNano())
						return
					}
					<-ctx.Done()
				})
			}()
			eventually(t, "the Lease is given up", func() bool { return starts.Load() == 1 && f.holder() == "" })
			if other {
				var b atomic.Int32
				go quick(&Holder{Client: f, Name: Lease, Identity: "pod-b"}).Run(ctx, func(ctx context.Context) { b.Add(1); <-ctx.Done() })
				eventually(t, "pod-b works", func() bool { return b.Load() == 1 && f.holder() == "pod-b" })
				time.Sleep(500 * time.Millisecond)
				if starts.Load() != 1 {
					t.Fatalf("the yielded holder worked again beside pod-b: %d", starts.Load())
				}
				return
			}
			eventually(t, "the holder takes the Lease again", func() bool { return starts.Load() == 2 })
			if waited := time.Since(time.Unix(0, gaveUp.Load())); waited < time.Second {
				t.Errorf("taken again after %s, before its pause", waited)
			}
		})
	}
}
