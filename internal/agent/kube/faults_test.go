package kube

// The Lease and the identity Secret under the API server's failures, made
// with client-go's fake clientset and its reactors.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/faults"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The times of the Lease in these tests.
const (
	// The duration is well apart from the deadline, so that a test can tell
	// a holder that stops by its deadline from one that runs to the end of
	// the Lease.
	fLease    = 3 * time.Second
	fDeadline = 600 * time.Millisecond
	fRetry    = 100 * time.Millisecond
)

func leaseObject() *coordinationv1.Lease {
	return &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: Lease, Namespace: Namespace}}
}

// own is what the agent may write: its Lease and its two Secrets.
var own = faults.Own{Namespace: Namespace, Names: map[string][]string{"leases": {Lease}, "secrets": {LinkSecret, DigestKeySecret}}}

// pod runs a Holder whose work counts how many works run at once.
type faultPod struct {
	client *faults.Client
	holder *Holder
	works  atomic.Int32
	starts atomic.Int32
	stop   context.CancelFunc
	ended  chan error
}

// startPod starts a holder; rules are in force before its first try.
func startPod(t *testing.T, cluster *faults.Cluster, name string, together *atomic.Int32, most *atomic.Int32, rules ...faults.Rule) *faultPod {
	t.Helper()
	p := &faultPod{client: cluster.Client(), ended: make(chan error, 1)}
	for _, r := range rules {
		p.client.Inject(r)
	}
	p.holder = &Holder{Client: p.client.CoordinationV1().Leases(Namespace), Name: Lease, Identity: name,
		LeaseDuration: fLease, RenewDeadline: fDeadline, RetryPeriod: fRetry}
	ctx, stop := context.WithCancel(context.Background())
	p.stop = stop
	go func() {
		p.ended <- p.holder.Run(ctx, func(ctx context.Context) {
			p.starts.Add(1)
			p.works.Add(1)
			if together != nil {
				n := together.Add(1)
				for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
				}
				defer together.Add(-1)
			}
			<-ctx.Done()
			p.works.Add(-1)
		})
	}()
	t.Cleanup(func() { p.end(t) })
	return p
}

func (p *faultPod) end(t *testing.T) {
	t.Helper()
	p.stop()
	select {
	case err := <-p.ended:
		if err != nil {
			t.Errorf("the holder ended with an error: %v", err)
		}
		p.ended <- nil
	case <-time.After(5 * time.Second):
		t.Error("the holder did not end with its context")
	}
}

// running says whether the holder has returned.
func (p *faultPod) running() bool {
	select {
	case err := <-p.ended:
		p.ended <- err
		return false
	default:
		return true
	}
}

func within(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, d)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Under every transient failure of the API server the holder neither
// returns nor works; it asks once per retry period, not in a loop; and
// when the failure ends it takes the Lease by itself.
func TestTheHolderOutlastsTransientFaults(t *testing.T) {
	for _, class := range faults.Transient {
		for _, verb := range []string{"get", "update"} {
			t.Run(class.String()+" on "+verb, func(t *testing.T) {
				t.Parallel()
				cluster := faults.NewCluster(leaseObject())
				p := startPod(t, cluster, "pod-a", nil, nil, faults.Rule{Verb: verb, Resource: "leases", Class: class})
				const window = 700 * time.Millisecond
				time.Sleep(window)
				if !p.running() {
					t.Fatal("the holder returned on a transient failure")
				}
				if p.starts.Load() != 0 {
					t.Fatal("the work started though the Lease was not written")
				}
				// One try per retry period: a get, and an update when the get
				// answered. A loop without a pause makes thousands.
				if n, most := p.client.Calls("get", "leases", Lease), int(window/fRetry)+2; n > most {
					t.Fatalf("%d reads of the Lease in %v: more than one per retry period (%d)", n, window, most)
				}
				p.client.Clear()
				within(t, 2*fRetry+time.Second, "the work after the failure ended", func() bool { return p.works.Load() == 1 })
				if f := p.client.Foreign(own); len(f) != 0 {
					t.Fatalf("requests outside the agent's own objects: %v", f)
				}
			})
		}
	}
}

// A holder that cannot renew stops its work by the renew deadline, by its
// own clock: also when every renewal conflicts and the Lease it reads
// names it, with a renewal time an hour ahead (written by a clock that
// ran ahead, or read by one set back).
func TestALeaderThatCannotRenewStopsByTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule faults.Rule
	}{
		{"500 on every request", faults.Rule{Resource: "leases", Class: faults.Internal}},
		{"409 on every update", faults.Rule{Verb: "update", Resource: "leases", Class: faults.Conflict}},
		{"client timeout on every request", faults.Rule{Resource: "leases", Class: faults.ClientTimeout}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cluster := faults.NewCluster(leaseObject())
			p := startPod(t, cluster, "pod-a", nil, nil)
			within(t, 2*time.Second, "the Lease taken", func() bool { return p.works.Load() == 1 })
			// The Lease as a clock an hour ahead would leave it.
			other := cluster.Client().CoordinationV1().Leases(Namespace)
			l, err := other.Get(context.Background(), Lease, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ahead := metav1.NewMicroTime(time.Now().Add(time.Hour))
			l.Spec.RenewTime, l.Spec.AcquireTime = &ahead, &ahead
			if _, err := other.Update(context.Background(), l, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			p.client.Inject(tc.rule)
			failedAt := time.Now()
			within(t, fDeadline+2*fRetry+300*time.Millisecond, "the work stopped", func() bool { return p.works.Load() == 0 })
			if !p.running() {
				t.Fatal("the holder returned")
			}
			t.Logf("the work stopped %v after the failures began", time.Since(failedAt).Round(time.Millisecond))
			if f := p.client.Foreign(own); len(f) != 0 {
				t.Fatalf("requests outside the agent's own objects: %v", f)
			}
		})
	}
}

// Two pods on one Lease, the first one's requests failing now and then:
// at no moment do two works run, whatever fails; and each pod asks for
// nothing but its Lease.
func TestTwoPodsNeverWorkAtOnce(t *testing.T) {
	cluster := faults.NewCluster(leaseObject())
	var together, most atomic.Int32
	a := startPod(t, cluster, "pod-a", &together, &most)
	within(t, 2*time.Second, "pod-a holds the Lease", func() bool { return a.works.Load() == 1 })
	b := startPod(t, cluster, "pod-b", &together, &most)
	for i, class := range []faults.Class{faults.Conflict, faults.Internal, faults.ClientTimeout, faults.TooManyRequests} {
		holder, other := a, b
		if i%2 == 1 {
			holder, other = b, a
		}
		within(t, 2*fLease, "a pod holds the Lease", func() bool {
			if m := most.Load(); m > 1 {
				t.Fatalf("%d works ran at once", m)
			}
			return holder.works.Load()+other.works.Load() == 1
		})
		if holder.works.Load() == 0 {
			holder, other = other, holder
		}
		holder.client.Inject(faults.Rule{Verb: "update", Resource: "leases", Class: class})
		within(t, 2*fLease, "the other pod takes the Lease after "+class.String(), func() bool { return other.works.Load() == 1 })
		holder.client.Clear()
	}
	if m := most.Load(); m != 1 {
		t.Fatalf("%d works ran at once", m)
	}
	for _, p := range []*faultPod{a, b} {
		if f := p.client.Foreign(faults.Own{Namespace: Namespace, Names: map[string][]string{"leases": {Lease}}}); len(f) != 0 {
			t.Fatalf("requests outside the Lease: %v", f)
		}
	}
}

func faultIdentity(t *testing.T, cert string) *linkclient.Identity {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &linkclient.Identity{Key: key, Certificate: []byte(cert)}
}

func linkSecretObject() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: LinkSecret, Namespace: Namespace}}
}

// noCanary fails when an error quotes the API server's message.
func noCanary(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), faults.Canary) {
		t.Fatalf("an error quotes the API server: %v", err)
	}
}

// The identity Secret under every failure: no error quotes the API
// server; a write that conflicts with another pod's identity never writes
// over it; a dry run that fails leaves the Secret as it was; Forbidden and
// NotFound say what they are.
func TestTheIdentitySecretUnderFaults(t *testing.T) {
	ctx := context.Background()
	for _, class := range faults.Classes {
		for _, verb := range []string{"get", "update"} {
			cluster := faults.NewCluster(linkSecretObject())
			cl := cluster.Client()
			store := &IdentityStore{Client: cl.CoreV1().Secrets(Namespace), Name: LinkSecret}
			if _, err := store.Load(ctx); err != nil {
				t.Fatal(err)
			}
			cl.Inject(faults.Rule{Verb: verb, Resource: "secrets", Class: class})
			_, lerr := store.Load(ctx)
			werr := store.Writable(ctx)
			serr := store.Save(ctx, faultIdentity(t, "mine"))
			for _, err := range []error{lerr, werr, serr} {
				noCanary(t, err)
			}
			if werr == nil || serr == nil || (verb == "get" && lerr == nil) {
				t.Errorf("%v on %s: a failure was not reported: load %v, writable %v, save %v", class, verb, lerr, werr, serr)
			}
			if class == faults.Forbidden && !strings.Contains(serr.Error(), "Forbidden") {
				t.Errorf("403 on %s is not named: %v", verb, serr)
			}
			if class == faults.NotFound && verb == "get" && !errors.Is(serr, ErrSecretMissing) {
				t.Errorf("404 is not the missing Secret: %v", serr)
			}
			cl.Clear()
			if id, err := store.Load(ctx); err != nil || id != nil {
				t.Errorf("%v on %s: the Secret holds %v, %v after failed writes", class, verb, id, err)
			}
			if f := cl.Foreign(own); len(f) != 0 {
				t.Errorf("requests outside the agent's objects: %v", f)
			}
		}
	}
}

// Another pod writes its identity between this pod's read and its update:
// the update conflicts, the Secret is read again, and this pod's identity
// is not written over the other's.
func TestAConflictNeverWritesOverAnotherIdentity(t *testing.T) {
	ctx := context.Background()
	cluster := faults.NewCluster(linkSecretObject())
	mine, theirs := cluster.Client(), cluster.Client()
	store := &IdentityStore{Client: mine.CoreV1().Secrets(Namespace), Name: LinkSecret}
	other := &IdentityStore{Client: theirs.CoreV1().Secrets(Namespace), Name: LinkSecret}
	if _, err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	mine.Inject(faults.Rule{Verb: "update", Resource: "secrets", Real: true, Then: func() {
		once.Do(func() {
			if err := other.Save(ctx, faultIdentity(t, "theirs")); err != nil {
				t.Error(err)
			}
		})
	}})
	err := store.Save(ctx, faultIdentity(t, "mine"))
	if !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("the save over another identity answered %v", err)
	}
	got, err := (&IdentityStore{Client: theirs.CoreV1().Secrets(Namespace), Name: LinkSecret}).Load(ctx)
	if err != nil || got == nil || string(got.Certificate) != "theirs" {
		t.Fatalf("the Secret holds %v, %v", got, err)
	}
	if n := mine.Calls("update", "secrets", LinkSecret); n != 1 {
		t.Fatalf("%d updates: the conflict was not read again before a second write", n)
	}
	for _, cl := range []*faults.Client{mine, theirs} {
		if f := cl.Foreign(own); len(f) != 0 {
			t.Fatalf("requests outside the agent's own objects: %v", f)
		}
	}
}

// timedLeases is the Lease client of one pod, with a note of when the try
// of each renewal that the API server took began, and an API server that
// can stop answering: a request then waits until its context ends, as a
// request to an API server that took the connection and never answers.
type timedLeases struct {
	Leases
	mu        sync.Mutex
	tryAt     time.Time // when the last read began
	renewedAt time.Time // when the try of the last renewal that was taken began
	silent    atomic.Bool
}

func (l *timedLeases) Get(ctx context.Context, name string, opts metav1.GetOptions) (*coordinationv1.Lease, error) {
	l.mu.Lock()
	l.tryAt = time.Now()
	l.mu.Unlock()
	if l.silent.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return l.Leases.Get(ctx, name, opts)
}

func (l *timedLeases) Update(ctx context.Context, lease *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	if l.silent.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	out, err := l.Leases.Update(ctx, lease, opts)
	if err == nil {
		l.mu.Lock()
		l.renewedAt = l.tryAt
		l.mu.Unlock()
	}
	return out, err
}

// A holder that cannot renew tells its work to end by the renew deadline,
// counted from the try of its last renewal, not up to a retry period after
// it: when the retry period does not divide the deadline, and when the
// last try waits for an API server that does not answer until the time
// left runs out. Another pod waits for the Lease from a moment that is not
// earlier than that try, so the deadline is what keeps the two apart.
func TestTheWorkIsToldToEndByTheRenewDeadline(t *testing.T) {
	// How late the work may be told, for the scheduler: well below the
	// retry periods below, so that a pause after the deadline is seen.
	// The old loop told 250 ms late in both cases; 120 ms leaves room for a
	// loaded runner and still sees that.
	const late = 120 * time.Millisecond
	for _, tc := range []struct {
		name  string
		retry time.Duration
		fail  func(c *faults.Client, l *timedLeases)
	}{
		{"500 on every request, a retry period that does not divide the deadline", 250 * time.Millisecond,
			func(c *faults.Client, _ *timedLeases) {
				c.Inject(faults.Rule{Resource: "leases", Class: faults.Internal})
			}},
		{"an API server that does not answer", 250 * time.Millisecond,
			func(_ *faults.Client, l *timedLeases) { l.silent.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cluster := faults.NewCluster(leaseObject())
			client := cluster.Client()
			leases := &timedLeases{Leases: client.CoordinationV1().Leases(Namespace)}
			h := &Holder{Client: leases, Name: Lease, Identity: "pod-a",
				LeaseDuration: fLease, RenewDeadline: fDeadline, RetryPeriod: tc.retry}
			var mu sync.Mutex
			var started, told time.Time
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan error, 1)
			go func() {
				ended <- h.Run(ctx, func(ctx context.Context) {
					mu.Lock()
					if started.IsZero() {
						started = time.Now()
					}
					mu.Unlock()
					<-ctx.Done()
					mu.Lock()
					if told.IsZero() {
						told = time.Now()
					}
					mu.Unlock()
				})
			}()
			defer func() {
				leases.silent.Store(false)
				cancel()
				if err := <-ended; err != nil {
					t.Errorf("the holder ended with an error: %v", err)
				}
			}()
			within(t, 2*time.Second, "the Lease taken", func() bool { mu.Lock(); defer mu.Unlock(); return !started.IsZero() })
			// A few renewals first, so that the failures begin in the middle
			// of a retry period.
			time.Sleep(2*tc.retry + tc.retry/3)
			tc.fail(client, leases)
			within(t, fDeadline+2*tc.retry+time.Second, "the work told to end", func() bool { mu.Lock(); defer mu.Unlock(); return !told.IsZero() })
			mu.Lock()
			defer mu.Unlock()
			leases.mu.Lock()
			renewed := leases.renewedAt
			leases.mu.Unlock()
			after := told.Sub(renewed)
			t.Logf("the work was told to end %v after the try of the last renewal (deadline %v, retry %v)", after.Round(time.Millisecond), fDeadline, tc.retry)
			if after > fDeadline+late {
				t.Fatalf("the work was told to end %v after the try of the last renewal: past the renew deadline of %v", after.Round(time.Millisecond), fDeadline)
			}
			if after < fDeadline-late {
				t.Fatalf("the work was told to end %v after the try of the last renewal: before the renew deadline of %v", after.Round(time.Millisecond), fDeadline)
			}
		})
	}
}
