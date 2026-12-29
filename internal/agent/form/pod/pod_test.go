package pod

import (
	"context"
	"errors"
	"os"
	"regexp"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
)

// ownOf is the pod's Own on the clients of cs, as Open makes it from the
// pod's service account.
func ownOf(cs *fake.Clientset) *Own {
	ns := "minosd-system"
	return ownOn(kube.Clients{Secrets: cs.CoreV1().Secrets(ns), Leases: cs.CoordinationV1().Leases(ns),
		Deployments: cs.AppsV1().Deployments(ns)})
}

// gets are the objects read, as resource/namespace/name.
func gets(cs *fake.Clientset) []string {
	var out []string
	for _, a := range cs.Actions() {
		if g, ok := a.(clienttesting.GetAction); ok && a.GetVerb() == "get" {
			out = append(out, a.GetResource().Resource+"/"+a.GetNamespace()+"/"+g.GetName())
		}
	}
	return out
}

// The pod keeps its identity, its digest key, its Lease and its going in
// the objects the attach manifest names, in the agent's namespace
// (internal/attach/templates): minosd-agent-link, minosd-agent-digest-key,
// the Lease minosd-agent and the Deployment minosd-agent.
func TestThePodReadsItsOwnObjectsByTheirNames(t *testing.T) {
	ctx := context.Background()
	gone := metav1.Now()
	cs := fake.NewSimpleClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "minosd-agent", Namespace: "minosd-system",
		DeletionTimestamp: &gone, Finalizers: []string{"x"}}})
	own := ownOf(cs)

	_, _ = own.Identity().Load(ctx)
	_, _ = own.DigestKey().Key(ctx)
	going, err := own.Going(ctx)
	if err != nil || !going {
		t.Errorf("a Deployment being deleted: going %v, %v", going, err)
	}
	leases, err := LeasesOf(own)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = leases.Get(ctx, "minosd-agent", metav1.GetOptions{})

	want := []string{"secrets/minosd-system/minosd-agent-link", "secrets/minosd-system/minosd-agent-digest-key",
		"deployments/minosd-system/minosd-agent", "leases/minosd-system/minosd-agent"}
	got := gets(cs)
	if len(got) < len(want) {
		t.Fatalf("read %v, want %v first", got, want)
	}
	// No Secret is there: each store reads its own and writes nothing.
	for i, w := range want {
		if got[i] != w {
			t.Errorf("read %d is %s, want %s", i, got[i], w)
		}
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() != "get" {
			t.Errorf("the reads made a %s of %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// otherOwn is what another form would open.
type otherOwn struct{}

func (otherOwn) Identity() form.Identity             { return nil }
func (otherOwn) DigestKey() observe.KeyStore         { return nil }
func (otherOwn) Going(context.Context) (bool, error) { return false, nil }

// Only what the pod opened has a Lease: another form's, none, or a pod's
// that holds no client is refused, never given a Lease of nothing.
func TestOnlyAPodHasALease(t *testing.T) {
	for name, own := range map[string]form.Own{"another form": otherOwn{}, "none": nil, "a nil pod": (*Own)(nil), "a pod without clients": &Own{}} {
		if l, err := LeasesOf(own); l != nil || !errors.Is(err, ErrNoLease) {
			t.Errorf("%s: %v, %v", name, l, err)
		}
	}
}

// The pod's Talos credential is where Talos's "Talos API access from
// Kubernetes" mounts it into a pod.
func TestThePodsTalosIsTheMountedCredential(t *testing.T) {
	if got := (Form{}).Talos(); got != "/var/run/secrets/talos.dev/config" {
		t.Errorf("the pod's talosconfig is %q", got)
	}
}

// Outside a pod nothing of Kubernetes is made: each says so.
func TestOutsideAPodNothingOpens(t *testing.T) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		t.Skip("runs in a pod")
	}
	f := Form{}
	if own, err := f.Open(); own != nil || err == nil {
		t.Errorf("Open outside a pod: %v, %v", own, err)
	}
	if w, err := f.Workloads(); w != nil || err == nil {
		t.Errorf("Workloads outside a pod: %v, %v", w, err)
	}
	if n, err := f.Nodes(); n != nil || err == nil {
		t.Errorf("Nodes outside a pod: %v, %v", n, err)
	}
}

// The process is named by its host's name, which in a pod is the pod's
// name, and 16 hex digits of the system's randomness; a host without a
// name is minosd-agent; without randomness there is no name.
func TestEachProcessHasItsOwnName(t *testing.T) {
	savedHost, savedRandom := hostname, random
	defer func() { hostname, random = savedHost, savedRandom }()
	hostname = func() (string, error) { return "minosd-agent-6b8f9c7d4-x2k9q", nil }
	random = func(b []byte) (int, error) {
		for i := range b {
			b[i] = 0xa5
		}
		return len(b), nil
	}
	if got, err := (Form{}).Self(); got != "minosd-agent-6b8f9c7d4-x2k9q_a5a5a5a5a5a5a5a5" || err != nil {
		t.Errorf("in a pod: %q, %v", got, err)
	}
	for name, h := range map[string]func() (string, error){
		"no name":      func() (string, error) { return "", nil },
		"a failed one": func() (string, error) { return "x", errors.New("no host name") },
	} {
		hostname = h
		if got, err := (Form{}).Self(); got != "minosd-agent_a5a5a5a5a5a5a5a5" || err != nil {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	random = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	if got, err := (Form{}).Self(); got != "" || err == nil || err.Error() != "no random bytes from the system" {
		t.Errorf("without randomness: %q, %v", got, err)
	}
	// And with the system's own: two processes, two names.
	hostname, random = savedHost, savedRandom
	a, _ := (Form{}).Self()
	b, _ := (Form{}).Self()
	if a == b || !regexp.MustCompile(`_[0-9a-f]{16}$`).MatchString(a) {
		t.Errorf("names %q and %q", a, b)
	}
}

// An Own gives one identity store and one key store, whatever the number
// of calls: the identity store remembers what it last read, so that a
// change by another writer is seen.
func TestAnOwnHasOneStoreOfEach(t *testing.T) {
	own := ownOf(fake.NewSimpleClientset())
	if own.Identity() != own.Identity() || own.DigestKey() != own.DigestKey() {
		t.Error("a second call gives another store")
	}
}
