package run

// The loop against the hub's own link listener, with the Kubernetes API
// and the clock failing under it: the agent's two Secrets are served by
// client-go's fake clientset, whose reactors fail as the API server does.

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/faults"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The backoff of the loop in these tests.
const (
	fBackoffMin = 10 * time.Millisecond
	fBackoffMax = 160 * time.Millisecond
)

// mostTries is the most tries a loop that backs off between fBackoffMin
// and fBackoffMax makes in d: one per pause of at least half the maximum
// once the backoff has grown, and the few of the growth before that
// (pauses of at least 5, 10, 20 and 40 ms). A loop that waits a fixed 30 ms
// makes more.
func mostTries(d time.Duration) int {
	return int(d/(fBackoffMax/2)) + 4
}

var ownObjects = faults.Own{Namespace: kube.Namespace, Names: map[string][]string{"secrets": {kube.LinkSecret, kube.DigestKeySecret}}}

// faultPod is a pod whose two Secrets are in a cluster of the kit.
type faultPod struct {
	*pod
	client *faults.Client
	clock  *faults.Clock
}

func newFaultPod(t *testing.T, hub *hubStand, clusterID string) *faultPod {
	t.Helper()
	cluster := faults.NewCluster(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.LinkSecret, Namespace: kube.Namespace}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.DigestKeySecret, Namespace: kube.Namespace}},
	)
	return &faultPod{pod: newPod(t, hub, clusterID), client: cluster.Client(), clock: &faults.Clock{}}
}

// run starts the agent as the command does, on the kit's clients and
// clock.
func (p *faultPod) run() *process {
	p.t.Helper()
	secrets := p.client.CoreV1().Secrets(kube.Namespace)
	idStore := &kube.IdentityStore{Client: secrets, Name: kube.LinkSecret}
	client, err := linkclient.New(linkclient.Config{HubURL: "https://" + p.hub.addr, HubCAPEM: p.hub.ca.CertificatePEM(), ClusterID: p.clusterID, Store: idStore, Now: p.clock.Now})
	if err != nil {
		p.t.Fatal(err)
	}
	keys := &observe.SecretKeyStore{Client: secrets, Name: kube.DigestKeySecret}
	collector := &observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return p.talos, nil }, Keys: keys}
	agent, err := New(Config{
		Link: client, Collect: collector.Collect,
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
		BackoffMin: fBackoffMin, BackoffMax: fBackoffMax,
		BusyMin: 5 * time.Millisecond, BusyMax: 20 * time.Millisecond, StoppedPoll: 5 * time.Millisecond,
		Now: p.clock.Now,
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

func (pr *process) running() bool {
	select {
	case <-pr.ended:
		return false
	default:
		return true
	}
}

// secretOf returns a field of one of the pod's Secrets, read past the
// kit's faults.
func (p *faultPod) secretOf(name, field string) []byte {
	p.t.Helper()
	sec, err := p.client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), kube.Namespace, name)
	if err != nil {
		p.t.Fatal(err)
	}
	return sec.(*corev1.Secret).Data[field]
}

func (p *faultPod) cert() *x509.Certificate {
	p.t.Helper()
	block, _ := pem.Decode(p.secretOf(kube.LinkSecret, "certificate.pem"))
	if block == nil {
		p.t.Fatal("the agent's Secret holds no certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		p.t.Fatal(err)
	}
	return cert
}

// clean fails when the agent asked for anything but its two Secrets, or
// when its log or its status holds the API server's message, the join
// token, its key or the digest key.
func (p *faultPod) clean(pr *process) {
	p.t.Helper()
	if f := p.client.Foreign(ownObjects); len(f) != 0 {
		p.t.Errorf("requests outside the agent's own Secrets: %v", f)
	}
	st := pr.agent.Status()
	for where, text := range map[string]string{"the agent's log": p.logs.String(), "the agent's status": fmt.Sprint(st)} {
		if strings.Contains(text, faults.Canary) {
			p.t.Errorf("%s quotes the API server's message", where)
		}
		for _, tok := range p.tokens {
			if strings.Contains(text, tok) {
				p.t.Errorf("%s holds the join token", where)
			}
		}
		if key := p.secretOf(kube.LinkSecret, "key.pem"); len(key) > 0 && strings.Contains(text, strings.Split(string(key), "\n")[1]) {
			p.t.Errorf("%s holds the agent's key", where)
		}
		// The JSON log writes bytes as base64.
		if key := p.secretOf(kube.DigestKeySecret, "key"); len(key) > 0 && (strings.Contains(text, fmt.Sprintf("%x", key)) || strings.Contains(text, string(key)) ||
			strings.Contains(text, base64.StdEncoding.EncodeToString(key)) || strings.Contains(text, base64.RawURLEncoding.EncodeToString(key))) {
			p.t.Errorf("%s holds the digest key", where)
		}
	}
}

// Under every transient failure of the API server, on every request the
// agent makes, the loop stays, backs off within its bounds, says it does
// not report, and reports by itself once the failure ends.
func TestTheAgentOutlastsKubernetesFaults(t *testing.T) {
	hub := newHubStand(t, 0)
	targets := []struct {
		name string
		rule faults.Rule
		// lost: the hub has signed when the write fails, so the token is
		// spent and the identity is not kept. The agent stops and waits
		// for the owner's next token; it does not enrol with the spent
		// one again.
		lost bool
	}{
		{"read of its identity", faults.Rule{Verb: "get", Name: kube.LinkSecret}, false},
		{"dry run of its identity", faults.Rule{Verb: "update", Name: kube.LinkSecret, DryRun: true}, false},
		{"write of its identity", faults.Rule{Verb: "update", Name: kube.LinkSecret, Real: true}, true},
		{"read of the digest key", faults.Rule{Verb: "get", Name: kube.DigestKeySecret}, false},
		{"write of the digest key", faults.Rule{Verb: "update", Name: kube.DigestKeySecret}, false},
	}
	n := 0
	for _, class := range faults.Transient {
		for _, target := range targets {
			n++
			id := fmt.Sprintf("cl-%d", n)
			hub.cluster(id)
			t.Run(class.String()+" on the "+target.name, func(t *testing.T) {
				t.Parallel()
				p := newFaultPod(t, hub, id)
				rule := target.rule
				rule.Resource, rule.Class = "secrets", class
				r := p.client.Inject(rule)
				pr := p.run()
				p.eventually("the fault met", pr, func() bool { return p.client.Hits(r) > 0 })
				before := p.client.Hits(r)
				const window = 500 * time.Millisecond
				time.Sleep(window)
				if !pr.running() {
					t.Fatal("the loop ended on a transient failure")
				}
				if got, most := p.client.Hits(r)-before, mostTries(window); got > most {
					t.Fatalf("%d failed requests in %v: more tries than a backoff makes (%d)", got, window, most)
				}
				if st := pr.agent.Status(); st.Published != 0 || st.State == StateReporting && st.Why == "" || st.State == StateStarting {
					t.Fatalf("while its Secrets fail the agent says %+v", st)
				}
				p.client.Clear()
				if target.lost {
					p.eventually("the agent stopped for a token", pr, func() bool { return pr.agent.Status().State == StateStopped })
					if id := p.secretOf(kube.LinkSecret, "certificate.pem"); len(id) != 0 {
						t.Fatal("the Secret holds an identity though its write failed")
					}
					p.putToken()
				}
				p.eventually("a published snapshot after the fault ended", pr, func() bool { return pr.agent.Status().Published >= 1 })
				if c := strings.Count(p.logs.String(), "enrolled with the join token"); c != 1 {
					t.Fatalf("the agent enrolled %d times", c)
				}
				pr.end()
				p.clean(pr)
			})
		}
	}
}

// Forbidden and NotFound do not pass by themselves: the agent says so, with
// the class the API server gave, and asks again only at the backoff's
// pace; when the owner repairs the Role or the Secret, it reports.
func TestForbiddenAndMissingAreReportedNotHammered(t *testing.T) {
	hub := newHubStand(t, 0)
	for i, tc := range []struct {
		class faults.Class
		says  string
	}{
		{faults.Forbidden, `Forbidden`},
		{faults.NotFound, `apply agent.yaml again`},
	} {
		id := fmt.Sprintf("cl-%d", i)
		hub.cluster(id)
		t.Run(tc.class.String(), func(t *testing.T) {
			t.Parallel()
			p := newFaultPod(t, hub, id)
			r := p.client.Inject(faults.Rule{Verb: "get", Resource: "secrets", Name: kube.LinkSecret, Class: tc.class})
			pr := p.run()
			p.eventually("the fault met", pr, func() bool { return p.client.Hits(r) > 0 })
			before := p.client.Hits(r)
			const window = 800 * time.Millisecond
			time.Sleep(window)
			if got, most := p.client.Hits(r)-before, mostTries(window); got > most {
				t.Fatalf("%d failed requests in %v: more tries than a backoff makes (%d)", got, window, most)
			}
			st := pr.agent.Status()
			if st.State != StateEnrolling || !strings.Contains(st.Why, "cannot be used") {
				t.Fatalf("the agent says %+v", st)
			}
			if !strings.Contains(p.logs.String(), tc.says) {
				t.Fatalf("the log does not say %q:\n%s", tc.says, p.logs)
			}
			p.client.Clear()
			p.eventually("a published snapshot after the repair", pr, func() bool { return pr.agent.Status().Published >= 1 })
			pr.end()
			p.clean(pr)
		})
	}
}

// When the Secret cannot be written, the join token is not spent: the
// agent asks the API server for a dry run first, and does not enrol while
// that fails. When the write is allowed again it enrols with the same
// token. A conflict on the real write is read again and written once.
func TestTheJoinTokenIsNotSpentForAnIdentityThatCannotBeKept(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newFaultPod(t, hub, "cl-1")
	dry := p.client.Inject(faults.Rule{Verb: "update", Resource: "secrets", Name: kube.LinkSecret, DryRun: true, Class: faults.Forbidden})
	pr := p.run()
	p.eventually("the dry run refused three times", pr, func() bool { return p.client.Hits(dry) >= 3 })
	if p.client.Calls("update", "secrets", kube.LinkSecret) != p.client.Hits(dry) {
		t.Fatal("the identity was written though the dry run was refused")
	}
	if st := pr.agent.Status(); st.State != StateEnrolling || !strings.Contains(st.Why, "join token is not spent") {
		t.Fatalf("the agent says %+v", st)
	}
	p.client.Clear()
	conflict := p.client.Inject(faults.Rule{Verb: "update", Resource: "secrets", Name: kube.LinkSecret, Real: true, Class: faults.Conflict, Times: 1})
	p.eventually("a published snapshot with the one token", pr, func() bool { return pr.agent.Status().Published >= 1 })
	pr.end()
	if p.client.Hits(conflict) != 1 {
		t.Fatal("the write of the identity met no conflict: the test proves nothing about it")
	}
	if len(p.tokens) != 1 || strings.Count(p.logs.String(), "enrolled with the join token") != 1 {
		t.Fatalf("%d tokens; the log:\n%s", len(p.tokens), p.logs)
	}
	p.clean(pr)
}

// The agent's clock jumps ahead by hours, short of a third of the
// certificate's life: no renewal is asked for, and the agent reports.
func TestAClockAheadByHoursDoesNotRenew(t *testing.T) {
	hub := newHubStand(t, 0)
	for i, skew := range []time.Duration{time.Hour, 3 * time.Hour, 30 * time.Hour} {
		id := fmt.Sprintf("cl-%d", i)
		hub.cluster(id)
		t.Run(skew.String(), func(t *testing.T) {
			t.Parallel()
			p := newFaultPod(t, hub, id)
			pr := p.run()
			p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
			cert := p.cert()
			p.clock.Set(skew)
			at := pr.agent.Status().Published
			p.eventually("ten snapshots with the clock moved", pr, func() bool { return pr.agent.Status().Published >= at+10 })
			if !p.cert().Equal(cert) {
				t.Fatal("the certificate was renewed with the clock ahead by hours")
			}
			pr.end()
			p.clean(pr)
		})
	}
}

// The agent's clock behind the hub's by hours, from its start: the hub's
// certificate is not yet valid by that clock, so the agent does not take
// it for the hub (it fails closed), says to check the node's clock, asks
// at the backoff's pace, and reports once the clock is right.
func TestAClockBehindByHoursFailsClosedAndSaysSo(t *testing.T) {
	hub := newHubStand(t, 0)
	for i, skew := range []time.Duration{-3 * time.Hour, -30 * time.Hour} {
		id := fmt.Sprintf("cl-%d", i)
		hub.cluster(id)
		t.Run(skew.String(), func(t *testing.T) {
			t.Parallel()
			p := newFaultPod(t, hub, id)
			p.clock.Set(skew)
			pr := p.run()
			p.eventually("the clock named", pr, func() bool { return strings.Contains(p.logs.String(), "Check the node's clock") })
			// Each try of an enrolment asks for a dry run of the identity's
			// write first; the log says a lasting state only once.
			tries := func() int { return p.client.Calls("update", "secrets", kube.LinkSecret) }
			// It keeps trying: waited for, not timed, so a slow runner
			// cannot fail it. The window bounds only how often it tries.
			first := tries()
			p.eventually("another try", pr, func() bool { return tries() > first })
			before := tries()
			const window = 500 * time.Millisecond
			time.Sleep(window)
			if got, most := tries()-before, mostTries(window); got > most {
				t.Fatalf("%d tries in %v: more than a backoff makes (%d)", got, window, most)
			}
			if pr.agent.Status().Published != 0 || len(p.secretOf(kube.LinkSecret, "certificate.pem")) != 0 {
				t.Fatal("the agent took a hub it could not check")
			}
			p.clock.Set(0)
			p.eventually("a published snapshot with the clock right", pr, func() bool { return pr.agent.Status().Published >= 1 })
			pr.end()
			p.clean(pr)
		})
	}
}

// The agent's clock past a third of the certificate's life, up to just
// before its end: the agent renews; it does not let the certificate lapse
// without trying.
func TestAClockPastTheRenewalRenews(t *testing.T) {
	hub := newHubStand(t, 0)
	for i, skew := range []time.Duration{60 * time.Hour, 167 * time.Hour} {
		id := fmt.Sprintf("cl-%d", i)
		hub.cluster(id)
		t.Run(skew.String(), func(t *testing.T) {
			t.Parallel()
			p := newFaultPod(t, hub, id)
			pr := p.run()
			p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
			first := p.cert()
			p.clock.Set(skew)
			p.eventually("a renewed certificate", pr, func() bool { return !p.cert().Equal(first) })
			at := pr.agent.Status().Published
			p.eventually("snapshots after the renewal", pr, func() bool { return pr.agent.Status().Published >= at+3 })
			pr.end()
			p.clean(pr)
		})
	}
}

// The agent's clock past the certificate's end for a while, then right
// again: the agent stops, since by its clock the certificate has ended, and
// reports again by itself once the certificate is within its dates; the hub
// refused nothing, so no join token is spent and the identity stays.
func TestAClockPastTheEndAndRightAgainReportsAgain(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newFaultPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
	cert := p.cert()
	p.clock.Set(8 * 24 * time.Hour)
	p.eventually("the agent stopped", pr, func() bool { return pr.agent.Status().State == StateStopped })
	at := pr.agent.Status().Published
	p.clock.Set(0)
	p.eventually("snapshots with the clock right", pr, func() bool { return pr.agent.Status().Published >= at+3 })
	if st := pr.agent.Status(); st.State != StateReporting {
		t.Errorf("the agent is %s: %s", st.State, st.Why)
	}
	if !p.cert().Equal(cert) {
		t.Error("the agent took another identity")
	}
	if !strings.Contains(p.logs.String(), "within its dates by this node's clock") {
		t.Error("the log does not say why the agent reports again")
	}
	pr.end()
	p.clean(pr)
}

// A renewal that is due and cannot be kept (the API server refuses the dry
// run) is tried at the backoff's pace, not at every step; the agent goes on
// reporting with the certificate it has.
func TestARenewalThatCannotBeKeptIsNotAskedForInALoop(t *testing.T) {
	hub := newHubStand(t, 0)
	hub.cluster("cl-1")
	p := newFaultPod(t, hub, "cl-1")
	pr := p.run()
	p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
	cert := p.cert()
	dry := p.client.Inject(faults.Rule{Verb: "update", Resource: "secrets", Name: kube.LinkSecret, DryRun: true, Class: faults.Internal})
	p.clock.Set(60 * time.Hour)
	p.eventually("the renewal refused", pr, func() bool { return p.client.Hits(dry) >= 1 })
	at, before := pr.agent.Status().Published, p.client.Hits(dry)
	const window = 800 * time.Millisecond
	time.Sleep(window)
	if got, most := p.client.Hits(dry)-before, mostTries(window); got > most {
		t.Fatalf("%d dry runs in %v: the renewal is asked for at every step (most %d)", got, window, most)
	}
	p.eventually("five snapshots with the certificate it has", pr, func() bool { return pr.agent.Status().Published >= at+5 })
	if !p.cert().Equal(cert) {
		t.Fatal("the certificate changed though its write was refused")
	}
	pr.end()
	p.clean(pr)
}

// The agent's clock ahead of the hub's by more than a third of its
// certificate's life: the certificate the hub signs at the renewal is due
// again by that clock as soon as it arrives. The agent must not ask for a
// certificate at every step while its clock stays where it is: each one is
// a signature at the hub and a write of the agent's Secret.
func TestAClockFarAheadDoesNotRenewAgainAndAgain(t *testing.T) {
	hub := newHubStand(t, 0)
	// 60 h is past a third of the life; 120 h past two thirds, where the
	// new certificate has 48 h left by the agent's clock; 160 h leaves it
	// 8 h. The hub's clock does not move here: days passing on both clocks
	// are run against a scripted link (TestAClockFarAheadRenewsBeforeItsOwnEndAtABoundedPace).
	for i, skew := range []time.Duration{60 * time.Hour, 120 * time.Hour, 160 * time.Hour} {
		id := fmt.Sprintf("cl-%d", i)
		hub.cluster(id)
		t.Run(skew.String(), func(t *testing.T) {
			t.Parallel()
			p := newFaultPod(t, hub, id)
			pr := p.run()
			p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 1 })
			first := p.cert()
			p.clock.Set(skew)
			p.eventually("a renewed certificate", pr, func() bool { return !p.cert().Equal(first) })
			renewals := func() int { return strings.Count(p.logs.String(), "certificate for the hub was renewed") }
			at, was := pr.agent.Status().Published, renewals()
			p.eventually("ten snapshots after the renewal", pr, func() bool { return pr.agent.Status().Published >= at+10 })
			if more := renewals() - was; more > 1 {
				t.Fatalf("%d more renewals in ten snapshots: the agent renews at every step", more)
			}
			if st := pr.agent.Status(); st.State != StateReporting {
				t.Fatalf("the agent is %s: %s", st.State, st.Why)
			}
			pr.end()
			p.clean(pr)
		})
	}
}
