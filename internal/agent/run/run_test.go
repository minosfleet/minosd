package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// lockedBuffer is a log that the loop writes and the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// scripted is a link that answers from a script: every call is written
// down, and takes the next answer of its queue, or the usual one when the
// queue is empty.
type scripted struct {
	mu    sync.Mutex
	calls []string
	// settings: the sessions take the cluster's settings
	settings bool
	// configImports: the sessions take config imports
	// (configimport_test.go).
	configImports bool
	// readFailures: the sessions take ReadFailed; readFailErrs answer
	// the words one by one, then nil (readfailed_test.go).
	readFailures bool
	readFailErrs []error
	// intentMatch: the sessions take IntentMatch; matchErrs answer the
	// calls one by one, then nil (intentmatch_test.go).
	intentMatch bool
	matchErrs   []error

	// intentErr answers every read of the intent when set; otherwise
	// intentNow is the intent (nil for none). reportErrs answer the
	// reports one by one.
	intentErr  error
	intentNow  *linkclient.Intent
	reportErrs []error

	has     bool // an identity is held
	loadErr error
	// laterLoadErr answers every Load after the first, when set.
	laterLoadErr error
	loads        int
	enrolErrs    []error
	renewalDue   bool
	renewErrs    []error
	// With node set, the certificate has dates: the hub (hub) signs it for
	// life from its own time, the agent's clock (node) decides when it is
	// due and when it has ended, as the link client does. A call with an
	// ended certificate is written down as "lapsed" and fails ErrExpired.
	node, hub           func() time.Time
	life                time.Duration
	notBefore, notAfter time.Time
	hellos              []helloAnswer
	sends               []sendAnswer
	epoch               uint64
	binding             string
	// sendErr, when set, is what every send fails with.
	sendErr error
	// leaveErr is what a Leave answers; with leaveHangs a Leave waits for
	// its context to end.
	leaveErr   error
	leaveHangs bool
	// handOverErr is what a HandOver answers; with handOverHangs a
	// HandOver waits for its context.
	handOverErr   error
	handOverHangs bool
	// numbered makes the usual session say that the hub takes numbered
	// snapshots; refusesReRead makes every send of a snapshot declared a
	// whole re-read fail as the form a hub refuses, as an older hub does.
	numbered      bool
	refusesReRead bool
	// components makes the session say that the hub takes the system
	// components; sentKinds counts the kinds of the objects sent.
	components bool
	hostNames  bool
	etcdStatus bool
	// kernelAndBoot is what the session says; sentPaths counts the fields
	// sent, by kind and path.
	kernelAndBoot bool
	// drainHolds is what the session says of the holds in a snapshot.
	drainHolds bool
	// pinnedPods is what the session says of the pinned pods.
	pinnedPods bool
	// configNames is what the session says of names in the configuration.
	configNames bool
	// apiServerAddrs is what the session says of the member list's code
	// no-api-server-addresses.
	apiServerAddrs bool
	// membersPartial is the same of its code members-partial.
	membersPartial bool
	sentPaths      map[string]int
	// etcdFields counts the fields of etcd statuses sent, by path.
	etcdFields map[string]int
	// clearNames counts host names sent in clear.
	clearNames int
	sentKinds  map[string]int

	// applyRequests makes the session say that the hub takes apply
	// requests; offers answer the polls one by one, then none; pollErr
	// answers every poll when set; stopAfter answers "stop" from the
	// report of that number on (0 never); applied are the reports.
	applyRequests bool
	// applyWaits makes the session say that the hub takes ApplyWait;
	// words gives a wait its word (each wait takes one, or waits for its
	// context); waitErr answers every wait when set.
	applyWaits bool
	words      chan struct{}
	waitErr    error
	// stopNow answers every report "stop" while it is set.
	stopNow   bool
	offers    []linkclient.ApplyOffer
	pollErr   error
	stopAfter int
	applied   []linkclient.ApplyProgress
	// reportErr, when set, fails every report of a run.
	reportErr error
	// agentUpdates makes the session say that the hub takes agent update
	// reports; updated are the reports, as "request refused";
	// updateErrs answer them one by one.
	agentUpdates bool
	updated      []string
	updateErrs   []error
	// upgradeRequests makes the session say that the hub takes upgrade
	// requests, when the Hello said the agent runs them; upgradePolls
	// counts the polls that said so; upgraded are the upgrade reports;
	// upgradeAnswer, when set, answers each of them.
	upgradeRequests bool
	upgradePolls    int
	// applyTakeover makes the session say that the hub takes a running
	// apply request over in the next session; takeoverPolls counts the
	// polls that asked for one.
	applyTakeover bool
	takeoverPolls int
	upgraded      []linkclient.UpgradeProgress
	upgradeAnswer func(p linkclient.UpgradeProgress) (stop bool, err error)
	// checked are the answers to checks of upgrades; checkErrs answer the
	// first of them, one each.
	checked   []linkclient.UpgradeCheckAnswer
	checkErrs []error
	// upgradePauses is the pauses each taken upgrade report is answered
	// with.
	upgradePauses linkclient.UpgradePauses
}

func (s *scripted) Binding() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.has {
		return ""
	}
	if s.binding == "" {
		return "minosd://cluster/cl-1/binding/first"
	}
	return s.binding
}

func (s *scripted) set(fn func(s *scripted)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

type helloAnswer struct {
	sess linkclient.Session
	err  error
}

type sendAnswer struct {
	next int
	err  error
}

func (s *scripted) note(format string, args ...any) {
	s.calls = append(s.calls, fmt.Sprintf(format, args...))
}

func (s *scripted) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// count returns how many calls begin with the prefix.
func (s *scripted) count(prefix string) int {
	n := 0
	for _, c := range s.log() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (s *scripted) Load(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("load")
	if s.loads++; s.laterLoadErr != nil && s.loads > 1 {
		return false, s.laterLoadErr
	}
	return s.has && s.loadErr == nil, s.loadErr
}

func (s *scripted) Enrol(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("enrol")
	if len(s.enrolErrs) > 0 {
		err := s.enrolErrs[0]
		s.enrolErrs = s.enrolErrs[1:]
		if err != nil {
			return err
		}
	}
	s.has, s.loadErr = true, nil
	return nil
}

func (s *scripted) RenewalDue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.node != nil {
		return !s.node().Before(s.notBefore.Add(s.life / 3))
	}
	return s.renewalDue
}

func (s *scripted) NotAfter() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notAfter
}

// sign dates a new certificate by the hub's clock, backdated as the hub's
// CA does.
func (s *scripted) sign() {
	s.notBefore = s.hub().Add(-time.Minute)
	s.notAfter = s.notBefore.Add(s.life)
}

// lapsed reports, and writes down, a call made with a certificate ended by
// the agent's clock.
func (s *scripted) lapsed() bool {
	if s.node != nil && !s.node().Before(s.notAfter) {
		s.note("lapsed")
		return true
	}
	return false
}

func (s *scripted) Renew(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("renew")
	if s.lapsed() {
		return linkclient.ErrExpired
	}
	if len(s.renewErrs) > 0 {
		err := s.renewErrs[0]
		s.renewErrs = s.renewErrs[1:]
		if err != nil {
			return err
		}
	}
	s.renewalDue = false
	if s.node != nil {
		s.sign()
	}
	return nil
}

func (s *scripted) Hello(_ context.Context, h linkclient.Hello) (linkclient.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update := ""
	if h.Image != "" || h.Updates {
		// Said only when the agent says them: the other tests read the
		// line as it was.
		update = fmt.Sprintf(" image=%s updates=%v", h.Image, h.Updates)
	}
	if h.Upgrades {
		update += " upgrades=true"
	}
	if h.UpgradeChecks {
		update += " checks=true"
	}
	s.note("hello stream=%s manage=%v version=%s gen=%s buffered=%d..%d%s", h.Stream, h.Manage, h.AgentVersion, h.KeyGeneration, h.BufferedLow, h.BufferedHigh, update)
	if s.lapsed() {
		return linkclient.Session{}, linkclient.ErrExpired
	}
	if len(s.hellos) > 0 {
		a := s.hellos[0]
		s.hellos = s.hellos[1:]
		if a.err != nil || a.sess.Epoch != 0 {
			if a.err == nil {
				s.epoch = a.sess.Epoch
			}
			return a.sess, a.err
		}
	}
	s.epoch++
	return linkclient.Session{Epoch: s.epoch, Snapshot: true, Numbered: s.numbered, Components: s.components, HostNames: s.hostNames, EtcdMemberStatus: s.etcdStatus, KernelAndBoot: s.kernelAndBoot, DrainHolds: s.drainHolds, PinnedPods: s.pinnedPods, ConfigNames: s.configNames, ApplyRequests: s.applyRequests, ApplyTakeover: s.applyTakeover, ApplyWait: s.applyWaits, AgentUpdates: s.agentUpdates,
		UpgradeRequests: s.upgradeRequests && h.Upgrades, ConfigImports: s.configImports, Settings: s.settings, ReadFailures: s.readFailures, IntentMatch: s.intentMatch, APIServerAddressesProblem: s.apiServerAddrs, MembersPartialProblem: s.membersPartial}, nil
}

func (s *scripted) SendSnapshot(_ context.Context, epoch uint64, snap linkclient.Snapshot, from int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("send epoch=%d stream=%s snap=%s asOf=%d from=%d of=%d reason=%d", epoch, snap.Stream, snap.ID, snap.AsOf, from, len(snap.Chunks), snap.Reason)
	if s.sentKinds == nil {
		s.sentKinds = map[string]int{}
	}
	for _, c := range snap.Chunks {
		for _, o := range c.Objects {
			s.sentKinds[o.GetKind()]++
			for _, f := range o.GetFields() {
				if f.GetPath() == "hostname" && f.GetValue().GetClear() != "" {
					s.clearNames++
				}
				if s.sentPaths == nil {
					s.sentPaths = map[string]int{}
				}
				s.sentPaths[o.GetKind()+" "+f.GetPath()]++
				if o.GetKind() == observe.KindEtcdStatus {
					if s.etcdFields == nil {
						s.etcdFields = map[string]int{}
					}
					s.etcdFields[f.GetPath()]++
				}
			}
		}
		for _, p := range c.Problems {
			s.sentKinds["problem "+p.GetWhat()]++
			s.sentKinds["problem "+p.GetWhat()+" "+p.GetCode()]++
		}
	}
	if s.lapsed() {
		return from, linkclient.ErrExpired
	}
	if s.refusesReRead && snap.Reason == linkclient.ReasonReRead {
		return from, linkclient.ErrRequest
	}
	if s.sendErr != nil {
		return from, s.sendErr
	}
	if len(s.sends) > 0 {
		a := s.sends[0]
		s.sends = s.sends[1:]
		if a.err != nil {
			return a.next, a.err
		}
	}
	return len(snap.Chunks) + 1, nil
}

func (s *scripted) Leave(ctx context.Context, epoch uint64, stream string) error {
	s.mu.Lock()
	s.note("leave epoch=%d stream=%s", epoch, stream)
	hangs, err := s.leaveHangs, s.leaveErr
	s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err() // the real client sends nothing on a done context
	}
	if hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (s *scripted) HandOver(ctx context.Context, epoch uint64, stream, upgradeRequest string) error {
	s.mu.Lock()
	if upgradeRequest != "" {
		s.note("handover epoch=%d stream=%s upgrade=%s", epoch, stream, upgradeRequest)
	} else {
		s.note("handover epoch=%d stream=%s", epoch, stream)
	}
	hangs, err := s.handOverHangs, s.handOverErr
	s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err() // the real client sends nothing on a done context
	}
	if hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (s *scripted) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("close")
}

// field returns the value of key=value in a written-down call.
func field(call, key string) string {
	for _, f := range strings.Fields(call) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

// fixture is an agent on a scripted link, with times short enough to
// watch.
type fixture struct {
	t        *testing.T
	link     *scripted
	agent    *Agent
	logs     *lockedBuffer
	token    string
	collects int
	// reads is what a read of the cluster returns; empty by default.
	reads   observe.Snapshot
	mu      sync.Mutex
	canKeep error
	asked   int
	stop    context.CancelFunc
	ended   chan struct{}
}

func newFixture(t *testing.T, link *scripted) *fixture {
	t.Helper()
	return newFixtureOn(t, link, link)
}

// newFixtureOn is newFixture with the agent on as its link, which wraps
// link.
func newFixtureOn(t *testing.T, link *scripted, on Link) *fixture {
	t.Helper()
	f := &fixture{t: t, link: link, logs: &lockedBuffer{}, token: filepath.Join(t.TempDir(), "token"), ended: make(chan struct{})}
	if err := os.WriteFile(f.token, []byte("minosd_join_LEAK-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	f.agent, err = New(Config{
		Link: on,
		Collect: func(context.Context) (observe.Snapshot, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.collects++
			if f.reads.KeyGen != "" {
				return f.reads, nil
			}
			return observe.Snapshot{KeyGen: "k1"}, nil
		},
		KeyGeneration: func(context.Context) (string, error) { return "k1", nil },
		Version:       "v0.2.0",
		JoinTokenFile: f.token,
		CanKeepIdentity: func(context.Context) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked++
			return f.canKeep
		},
		Period:     20 * time.Millisecond,
		Log:        slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		BackoffMin: 2 * time.Millisecond, BackoffMax: 10 * time.Millisecond,
		BusyMin: 2 * time.Millisecond, BusyMax: 4 * time.Millisecond,
		StoppedPoll: 3 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// start begins a term of the loop, as the Lease holder does; after end it
// may be called again for the next term.
func (f *fixture) start() {
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	f.stop, f.ended = stop, ended
	go func() {
		defer close(ended)
		f.agent.Run(ctx)
	}()
	f.t.Cleanup(func() { stop(); <-ended })
}

func (f *fixture) end() {
	f.stop()
	select {
	case <-f.ended:
	case <-time.After(5 * time.Second):
		f.t.Error("the loop did not end with its context")
	}
}

func (f *fixture) collected() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.collects
}

func (f *fixture) eventually(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			f.t.Fatalf("%s: not within ten seconds; state %+v; calls:\n  %s\nlog:\n%s", what, f.agent.Status(), strings.Join(f.link.log(), "\n  "), f.logs)
		}
		time.Sleep(time.Millisecond)
	}
}

// newToken replaces the join token file, as a Secret volume does when the
// owner puts another token into the Secret.
func (f *fixture) newToken() {
	f.t.Helper()
	next := f.token + ".next"
	if err := os.WriteFile(next, []byte("minosd_join_LEAK-another-token-value\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(next, later, later); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(next, f.token); err != nil {
		f.t.Fatal(err)
	}
}

// streams returns the streams of the Hellos, in order, each once.
func streams(calls []string) []string {
	var out []string
	for _, c := range calls {
		if s := field(c, "stream"); strings.HasPrefix(c, "hello ") && (len(out) == 0 || out[len(out)-1] != s) {
			out = append(out, s)
		}
	}
	return out
}

// Model trace L1 (broken variant "L1": the agent never sends a snapshot)
// and A1: a new stream starts with a snapshot, from its first chunk, and
// snapshots follow every period. The Hello tells an empty buffer and the
// agent's version.
func TestANewStreamStartsWithASnapshot(t *testing.T) {
	f := newFixture(t, &scripted{has: true})
	f.start()
	f.eventually("three snapshots", func() bool { return f.agent.Status().Published >= 3 })
	f.end()
	calls := f.link.log()
	if calls[0] != "load" || !strings.HasPrefix(calls[1], "hello ") || !strings.HasPrefix(calls[2], "send ") {
		t.Fatalf("the agent began with %q", calls[:3])
	}
	if !strings.HasSuffix(calls[1], " version=v0.2.0 gen=k1 buffered=1..0") {
		t.Errorf("the Hello was %q", calls[1])
	}
	if field(calls[2], "from") != "1" || field(calls[2], "asOf") != "0" || field(calls[2], "stream") != field(calls[1], "stream") {
		t.Errorf("the first snapshot was %q after %q", calls[2], calls[1])
	}
	snaps := map[string]bool{}
	for _, c := range calls {
		if strings.HasPrefix(c, "send ") {
			snaps[field(c, "snap")] = true
		}
	}
	if len(snaps) < 3 || f.link.count("hello ") != 1 || f.link.count("enrol") != 0 {
		t.Errorf("%d snapshots, %d Hellos, %d enrolments", len(snaps), f.link.count("hello "), f.link.count("enrol"))
	}
	if st := f.agent.Status(); st.State != StateReporting || st.Why != "" {
		t.Errorf("the agent says %+v", st)
	}
}

// Model trace L4 (broken variant "L4": the agent ignores Fenced) and A2:
// after Fenced the agent disconnects, backs off and says Hello again, on
// the same stream, and in the new session sends a snapshot of a new read
// from its first chunk: a snapshot read before a session is not sent in it.
func TestFencedLeadsToHello(t *testing.T) {
	link := &scripted{has: true, sends: []sendAnswer{{next: 1, err: linkclient.ErrFenced}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot after the Fenced", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	calls := link.log()
	want := []string{"load", "hello", "send", "close", "hello", "send"}
	if len(calls) < len(want) {
		t.Fatalf("the calls were %q", calls)
	}
	for i, w := range want {
		if !strings.HasPrefix(calls[i], w) {
			t.Fatalf("call %d was %q, want %s; all: %q", i, calls[i], w, calls[:len(want)])
		}
	}
	if field(calls[1], "stream") != field(calls[4], "stream") {
		t.Error("the agent gave its stream up after a Fenced")
	}
	if field(calls[2], "epoch") == field(calls[5], "epoch") || field(calls[5], "from") != "1" || field(calls[2], "snap") == field(calls[5], "snap") || f.collected() < 2 {
		t.Errorf("after the Fenced the agent sent %q, before it %q", calls[5], calls[2])
	}
}

// A2: Busy is waited out. Nothing is read and nothing is sent meanwhile.
func TestBusyIsWaitedOut(t *testing.T) {
	busy := helloAnswer{err: linkclient.ErrBusy}
	link := &scripted{has: true, hellos: []helloAnswer{busy, busy, busy}}
	f := newFixture(t, link)
	f.start()
	f.eventually("the agent says that it waits", func() bool { return f.agent.Status().State == StateWaiting || f.agent.Status().Published > 0 })
	f.eventually("a snapshot after the Busy answers", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	calls := link.log()
	for i := 1; i <= 4; i++ {
		if !strings.HasPrefix(calls[i], "hello ") || field(calls[i], "stream") != field(calls[1], "stream") {
			t.Fatalf("call %d was %q", i, calls[i])
		}
	}
	if !strings.HasPrefix(calls[5], "send ") {
		t.Errorf("after the session the agent did %q", calls[5])
	}
	if !strings.Contains(f.logs.String(), "another stream holds the cluster's session") {
		t.Error("the log does not say why the agent waits")
	}
}

// The owner replaces the cluster's CA under a running agent: the agent asks
// for a session once, to say it. A CA that cannot be read asks for none.
func TestAReplacedCAIsSaidInANewSession(t *testing.T) {
	link := &scripted{has: true}
	f := newFixture(t, link)
	var mu sync.Mutex
	ca := []string{"a"}
	f.agent.cfg.KubernetesCA = func() []string { mu.Lock(); defer mu.Unlock(); return ca }
	set := func(now []string) { mu.Lock(); ca = now; mu.Unlock() }
	f.start()
	published := func(what string) {
		at := f.agent.Status().Published
		f.eventually(what, func() bool { return f.agent.Status().Published >= at+3 })
	}
	published("snapshots with the first CA")
	set(nil)
	published("snapshots while the CA cannot be read")
	if n := link.count("hello"); n != 1 {
		t.Fatalf("%d sessions before the CA was replaced, want 1", n)
	}
	set([]string{"b"})
	f.eventually("a session that says the new CA", func() bool { return link.count("hello") == 2 })
	published("snapshots with the new CA")
	f.end()
	if n := link.count("hello"); n != 2 {
		t.Errorf("%d sessions in all, want 2", n)
	}
}

// A2: Unknown and Revoked, and a certificate the hub does not take, stop
// the reporting, after the answer came a second time on a fresh
// connection. The process stays and says so; it reads nothing and asks the
// hub nothing more, until the owner puts another join token into the file:
// then it enrols and reports on a new stream.
func TestAFinalAnswerStopsTheReporting(t *testing.T) {
	for name, final := range map[string]error{"revoked": linkclient.ErrRevoked, "unknown": linkclient.ErrUnknown, "certificate": linkclient.ErrCertificate} {
		t.Run(name, func(t *testing.T) {
			// The token in the file is the one this agent enrolled with: used.
			link := &scripted{has: true, hellos: []helloAnswer{{err: final}, {err: final}}, enrolErrs: []error{linkclient.ErrJoinRefused}}
			f := newFixture(t, link)
			f.start()
			f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped && link.count("enrol") == 1 })
			// A stopped agent reads its own Secret at every look, and asks
			// the hub nothing.
			hub := func() (out []string) {
				for _, c := range link.log() {
					if c != "load" {
						out = append(out, c)
					}
				}
				return out
			}
			at := len(hub())
			time.Sleep(50 * time.Millisecond)
			if calls := hub(); len(calls) != at {
				t.Errorf("a stopped agent went on calling the hub: %q", calls[at:])
			}
			calls := append([]string{"load"}, hub()...)
			want := []string{"load", "hello", "close", "hello", "enrol"}
			for i, w := range want {
				if !strings.HasPrefix(calls[i], w) {
					t.Fatalf("call %d was %q, want %s; all: %q", i, calls[i], w, calls)
				}
			}
			if f.collected() != 0 {
				t.Error("a stopped agent read the cluster")
			}
			select {
			case <-f.ended:
				t.Fatal("the loop ended: the pod would restart for ever")
			default:
			}
			log := f.logs.String()
			if !strings.Contains(log, "the pod stays up") || !strings.Contains(log, "minosd-agent-join-token") {
				t.Errorf("the log does not say what the owner can do:\n%s", log)
			}
			// Why it stopped stays in what it says, also after the token
			// in its file was refused.
			began := map[string]string{"revoked": "the hub has revoked", "unknown": "the hub does not know", "certificate": "the hub did not accept"}[name]
			if why := f.agent.Status().Why; !strings.HasPrefix(why, began) || !strings.Contains(why, "refused the join token") {
				t.Errorf("the agent says it stopped because %q", why)
			}
			// The owner's next join token.
			f.newToken()
			f.eventually("the agent reports again", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			calls = link.log()
			if link.count("enrol") != 2 {
				t.Errorf("%d enrolments", link.count("enrol"))
			}
			if s := streams(calls); len(s) != 2 {
				t.Errorf("the streams were %q; a new binding has a new stream", s)
			}
			if st := f.agent.Status(); st.State != StateReporting {
				t.Errorf("the agent says %+v", st)
			}
		})
	}
}

// A refusal that does not come again on a fresh connection was the
// refusal of a connection made before a renewal or a new enrolment: it is
// not final.
func TestARefusalIsAskedForOnceMoreOnAFreshConnection(t *testing.T) {
	for name, once := range map[string]error{"revoked": linkclient.ErrRevoked, "certificate": linkclient.ErrCertificate} {
		t.Run(name+" at Hello", func(t *testing.T) {
			link := &scripted{has: true, hellos: []helloAnswer{{err: once}}}
			f := newFixture(t, link)
			f.start()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			calls := link.log()
			if !strings.HasPrefix(calls[1], "hello") || calls[2] != "close" || !strings.HasPrefix(calls[3], "hello") || !strings.HasPrefix(calls[4], "send") {
				t.Errorf("the calls were %q", calls[:5])
			}
			if link.count("enrol") != 0 || strings.Contains(f.logs.String(), `"state":"stopped"`) {
				t.Error("the agent took the first refusal as final")
			}
		})
		t.Run(name+" at a chunk", func(t *testing.T) {
			link := &scripted{has: true, sends: []sendAnswer{{next: 1, err: once}}}
			f := newFixture(t, link)
			f.start()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			calls := link.log()
			if !strings.HasPrefix(calls[2], "send") || calls[3] != "close" || !strings.HasPrefix(calls[4], "send") || field(calls[2], "snap") != field(calls[4], "snap") {
				t.Errorf("the calls were %q", calls[:5])
			}
		})
		t.Run(name+" at a renewal", func(t *testing.T) {
			link := &scripted{has: true, renewalDue: true, renewErrs: []error{once}}
			f := newFixture(t, link)
			f.start()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			if calls := link.log(); calls[1] != "renew" || calls[2] != "close" || calls[3] != "renew" || !strings.HasPrefix(calls[4], "hello") {
				t.Errorf("the calls were %q", calls[:5])
			}
		})
	}
}

// Model traces A4-session and A4-stale (broken variants "A4-session":
// the position check switched off at Session alone; "A4-stale": at a
// refused snapshot alone): a position of the hub beyond everything this
// agent sent on its stream means that someone else wrote on it. The agent
// raises an alert and starts a new stream with a snapshot.
func TestAPositionBeyondWhatWasSentStartsANewStream(t *testing.T) {
	cases := map[string]*scripted{
		"A4-session": {has: true, hellos: []helloAnswer{{sess: linkclient.Session{Epoch: 7, HasPosition: true, Position: 1}}}},
		"A4-stale":   {has: true, sends: []sendAnswer{{next: 1, err: linkclient.ErrStreamTaken}}},
	}
	for name, link := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, link)
			f.start()
			f.eventually("a snapshot on a new stream", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			calls := link.log()
			s := streams(calls)
			if len(s) != 2 {
				t.Fatalf("the streams were %q, want the first given up for a second", s)
			}
			for _, c := range calls {
				if strings.HasPrefix(c, "send ") && field(c, "stream") == s[0] && name == "A4-session" {
					t.Errorf("the agent sent on the stream someone else wrote on: %q", c)
				}
			}
			last := calls[len(calls)-1]
			for i := len(calls) - 1; i >= 0; i-- {
				if strings.HasPrefix(calls[i], "send ") {
					last = calls[i]
					break
				}
			}
			if field(last, "stream") != s[1] || field(last, "from") != "1" || field(last, "asOf") != "0" {
				t.Errorf("the snapshot on the new stream was %q", last)
			}
			if !strings.Contains(f.logs.String(), "ALERT") {
				t.Error("no alert was raised")
			}
		})
	}
	// A position the agent did send is not an alert.
	link := &scripted{has: true, hellos: []helloAnswer{{sess: linkclient.Session{Epoch: 7, HasPosition: true, Position: 0}}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	if s := streams(link.log()); len(s) != 1 || strings.Contains(f.logs.String(), "ALERT") {
		t.Errorf("a position within what was sent cost the stream: %q", s)
	}
}

// The hub asks for the snapshot from its first chunk: the same snapshot,
// from chunk 1, at once.
func TestTheHubAsksForTheSnapshotAgain(t *testing.T) {
	link := &scripted{has: true, sends: []sendAnswer{{next: 1, err: linkclient.ErrSnapshotAgain}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	calls := link.log()
	if !strings.HasPrefix(calls[3], "send ") || field(calls[3], "from") != "1" || field(calls[3], "snap") != field(calls[2], "snap") || f.collected() < 1 {
		t.Errorf("after the hub asked again the agent did %q, before %q", calls[3], calls[2])
	}
	if link.count("hello ") != 1 {
		t.Error("asking again cost the session")
	}
}

// A3: a chunk whose answer did not come is sent again, the same snapshot
// from that chunk, after a pause; overload and a hub that cannot answer
// are the same to the agent. That holds while the snapshot is younger than
// a period; at a period it is read anew. The agent's clock moves only at
// each send, so however long the pauses take on a loaded machine, the
// snapshot is one nanosecond short of a period at its second and third
// send, and exactly a period old after the third.
func TestAChunkWhoseAnswerDidNotComeIsSentAgain(t *testing.T) {
	unavailable := sendAnswer{next: 1, err: linkclient.ErrUnavailable}
	link := &scripted{has: true, sends: []sendAnswer{unavailable, {next: 1, err: errors.New("linkclient: snapshot chunk failed: unavailable")}, unavailable}}
	f := newFixture(t, link)
	period := f.agent.cfg.Period
	start := time.Now()
	var step atomic.Int64
	f.agent.now = func() time.Time { return start.Add(time.Duration(step.Load())) }
	// The first read ends at start; its age is the clock's step.
	f.agent.cfg.Link = steppedSends{link, func(n int) {
		switch n {
		case 1:
			step.Store(int64(period - time.Nanosecond))
		case 3:
			step.Store(int64(period))
		}
	}}
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	// After the publication the next pass is due a period later by the
	// agent's clock, which does not move again: a read in these three
	// periods of real time would be one that is not due.
	time.Sleep(3 * period)
	f.end()
	calls := link.log()
	for i := 3; i <= 4; i++ {
		if !strings.HasPrefix(calls[i], "send ") || field(calls[i], "snap") != field(calls[2], "snap") || field(calls[i], "epoch") != field(calls[2], "epoch") {
			t.Errorf("call %d, one nanosecond short of a period, was %q after %q", i, calls[i], calls[2])
		}
	}
	if !strings.HasPrefix(calls[5], "send ") || field(calls[5], "snap") == field(calls[2], "snap") {
		t.Errorf("call 5, a period after the read, was %q after %q; want a new snapshot", calls[5], calls[2])
	}
	if n, p := f.collected(), f.agent.Status().Published; n != 2 || p != 1 {
		t.Errorf("the cluster was read %d times and %d snapshots were published; want two reads and one", n, p)
	}
}

// steppedSends calls step after each answer to a snapshot, with the count
// of sends so far.
type steppedSends struct {
	*scripted
	step func(n int)
}

func (s steppedSends) SendSnapshot(ctx context.Context, epoch uint64, snap linkclient.Snapshot, from int) (int, error) {
	next, err := s.scripted.SendSnapshot(ctx, epoch, snap, from)
	s.step(s.scripted.count("send "))
	return next, err
}

// What the hub refuses for its content or its size is not sent again: the
// cluster is read anew, after a pause, and the log says what to look at.
func TestARefusedSnapshotIsNotSentAgain(t *testing.T) {
	for name, refusal := range map[string]error{"report": linkclient.ErrReportRefused, "size": linkclient.ErrSnapshotTooLarge} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, sends: []sendAnswer{{next: 1, err: refusal}}}
			f := newFixture(t, link)
			f.start()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			calls := link.log()
			if !strings.HasPrefix(calls[3], "send ") || field(calls[3], "snap") == field(calls[2], "snap") || f.collected() < 2 {
				t.Errorf("after the refusal the agent did %q, before %q, with %d reads", calls[3], calls[2], f.collected())
			}
			if link.count("hello ") != 1 || !strings.Contains(f.logs.String(), `"hint"`) {
				t.Error("the refusal cost the session, or the log has no hint")
			}
		})
	}
}

// The certificate is renewed when it is due, before anything else is
// asked. A renewal that fails for now does not stop the reporting, and is
// asked for again.
func TestTheCertificateIsRenewedWhenDue(t *testing.T) {
	link := &scripted{has: true, renewalDue: true, renewErrs: []error{linkclient.ErrUnavailable, errors.New("linkclient: the renewed identity is not used by this process")}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot and three renewals", func() bool { return f.agent.Status().Published >= 1 && link.count("renew") == 3 })
	time.Sleep(30 * time.Millisecond)
	f.end()
	calls := link.log()
	if calls[1] != "renew" || !strings.HasPrefix(calls[2], "hello ") {
		t.Errorf("the calls began %q", calls[:3])
	}
	if link.count("renew") != 3 {
		t.Errorf("%d renewals; the third was taken", link.count("renew"))
	}
	if !strings.Contains(f.logs.String(), "goes on with the one it has") || !strings.Contains(f.logs.String(), "was renewed and is kept") {
		t.Error("the log does not tell the renewals")
	}
}

// An agent whose clock is ahead of the hub's by more than a third of the
// certificate's life, while days pass on both clocks: each certificate is
// due on arrival. The agent renews at half of what is left of each by its
// own clock, so no certificate ends by that clock before it is renewed
// (that would stop the agent), and it does not renew at every step. The
// log says to check the clock.
func TestAClockFarAheadRenewsBeforeItsOwnEndAtABoundedPace(t *testing.T) {
	const life = 7 * 24 * time.Hour
	for _, c := range []struct {
		ahead    time.Duration
		min, max int // renewals in ten days, the first included
	}{
		{60 * time.Hour, 5, 7},    // half of 108 h left: one in 54 h
		{120 * time.Hour, 10, 12}, // half of 48 h: one in 24 h
		{160 * time.Hour, 55, 62}, // half of 8 h: one in 4 h
	} {
		t.Run(c.ahead.String(), func(t *testing.T) {
			// Each skew has its own fixture and clocks, and the agent's
			// periods are real time: the three run side by side.
			t.Parallel()
			var passed atomic.Int64
			hub := func() time.Time { return time.Now().Add(time.Duration(passed.Load())) }
			node := func() time.Time { return hub().Add(c.ahead) }
			link := &scripted{has: true, node: node, hub: hub, life: life}
			link.sign()
			f := newFixture(t, link)
			f.agent.now = node
			f.start()
			for h := 0; h < 240; h++ {
				passed.Store(int64(time.Duration(h) * time.Hour))
				at := f.agent.Status().Published
				f.eventually("a snapshot in this hour", func() bool { return f.agent.Status().Published > at || link.count("lapsed") > 0 })
				if link.count("lapsed") > 0 {
					f.end()
					t.Fatalf("hour %d: a certificate ended by the agent's clock before it was renewed (%d renewals); state %+v", h, link.count("renew"), f.agent.Status())
				}
			}
			f.end()
			if n := link.count("renew"); n < c.min || n > c.max {
				t.Errorf("%d renewals in ten days; want %d to %d", n, c.min, c.max)
			}
			logs := f.logs.String()
			if !strings.Contains(logs, "the node's clock is ahead of the hub's") || !strings.Contains(logs, "check the clock of the node") {
				t.Error("the log does not say to check the clock")
			}
		})
	}
}

// The hold is half of what is left, and never below the floor: a
// certificate about to end, or ended, is not asked for in a loop.
func TestSkewHold(t *testing.T) {
	floor := time.Second
	for _, c := range []struct{ left, want time.Duration }{
		{108 * time.Hour, 54 * time.Hour},
		{48 * time.Hour, 24 * time.Hour},
		{8 * time.Hour, 4 * time.Hour},
		{time.Second, floor},
		{0, floor},
		{-time.Hour, floor},
	} {
		if got := skewHold(c.left, floor); got != c.want {
			t.Errorf("skewHold(%s) = %s, want %s", c.left, got, c.want)
		}
	}
}

// A renewed certificate that is not due (the node's clock agrees with the
// hub's) holds nothing and says nothing of the clock.
func TestARightClockIsNotHeldOrWarned(t *testing.T) {
	link := &scripted{has: true, renewalDue: true}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot after the renewal", func() bool { return link.count("renew") == 1 && f.agent.Status().Published >= 1 })
	// Due again later: renewed at once, with no hold of a third of the
	// life in the way.
	link.set(func(s *scripted) { s.renewalDue = true })
	f.eventually("the second renewal", func() bool { return link.count("renew") == 2 })
	f.end()
	if strings.Contains(f.logs.String(), "clock is ahead") {
		t.Error("a right clock was warned about")
	}
}

// Without an identity the agent enrols: after it asked whether the new
// identity can be kept, and not when it cannot. A refused token is not
// sent again. An identity that cannot be used is never enrolled over.
func TestEnrolment(t *testing.T) {
	t.Run("an empty Secret", func(t *testing.T) {
		link := &scripted{}
		f := newFixture(t, link)
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		if calls := link.log(); calls[0] != "load" || calls[1] != "enrol" || !strings.HasPrefix(calls[2], "hello ") || f.asked != 1 {
			t.Errorf("the calls began %q; asked %d times whether the identity can be kept", calls[:3], f.asked)
		}
	})
	t.Run("an identity that has ended", func(t *testing.T) {
		link := &scripted{has: true, loadErr: linkclient.ErrExpired}
		f := newFixture(t, link)
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		if link.count("enrol") != 1 {
			t.Errorf("%d enrolments", link.count("enrol"))
		}
	})
	t.Run("an identity that could not be kept", func(t *testing.T) {
		link := &scripted{}
		f := newFixture(t, link)
		f.canKeep = errors.New("kube: the agent's Secret for the hub cannot be written: Forbidden")
		f.start()
		f.eventually("the agent asked several times", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.asked >= 3 })
		f.end()
		if link.count("enrol") != 0 {
			t.Error("the join token was spent for an identity that cannot be kept")
		}
	})
	for name, refusal := range map[string]error{"a refused token": linkclient.ErrJoinRefused, "a file that holds no token": linkclient.ErrJoinTokenForm, "a record of another cluster": linkclient.ErrOtherCluster} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{enrolErrs: []error{refusal}}
			f := newFixture(t, link)
			f.start()
			f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
			time.Sleep(50 * time.Millisecond)
			if link.count("enrol") != 1 {
				t.Errorf("%s was tried %d times", name, link.count("enrol"))
			}
			if refusal == linkclient.ErrOtherCluster && !strings.Contains(f.logs.String(), "attach this cluster under a record of its own") {
				t.Errorf("the log does not say what to do:\n%s", f.logs.String())
			}
			f.newToken()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
		})
	}
	t.Run("an identity that cannot be used", func(t *testing.T) {
		link := &scripted{loadErr: errors.New("linkclient: the stored identity is not this cluster's certificate of the pinned CA")}
		f := newFixture(t, link)
		f.start()
		f.eventually("the agent tried several times", func() bool { return link.count("load") >= 3 })
		f.end()
		if link.count("enrol") != 0 || f.asked != 0 {
			t.Error("the agent enrolled over an identity it could not use")
		}
	})
	t.Run("a hub that is not the pinned one", func(t *testing.T) {
		link := &scripted{enrolErrs: []error{linkclient.ErrHubNotPinned, linkclient.ErrHubNotPinned}}
		f := newFixture(t, link)
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		if link.count("enrol") != 3 || !strings.Contains(f.logs.String(), "did not show a certificate of the pinned CA") {
			t.Errorf("%d enrolments; or no hint in the log", link.count("enrol"))
		}
	})
	t.Run("a refused request", func(t *testing.T) {
		link := &scripted{enrolErrs: []error{linkclient.ErrRequest}}
		f := newFixture(t, link)
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		if !strings.Contains(f.logs.String(), "the cluster id the agent was given") {
			t.Errorf("the enrolment's hint is not in the log:\n%s", f.logs)
		}
	})
}

// always fails every call, at once.
type always struct {
	scripted
	err error
}

func (a *always) Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error) {
	_, _ = a.scripted.Hello(ctx, h)
	return linkclient.Session{}, a.err
}

// Never a tight loop: whatever fails, and however fast, the agent pauses
// between its tries, longer each time.
func TestNoTightLoop(t *testing.T) {
	for name, err := range map[string]error{
		"busy": linkclient.ErrBusy, "not pinned": linkclient.ErrHubNotPinned, "handshake": linkclient.ErrHandshakeRefused,
		"unavailable": linkclient.ErrUnavailable, "bad answer": linkclient.ErrBadAnswer, "request": linkclient.ErrRequest, "network": errors.New("linkclient: hello failed: unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			link := &always{scripted: scripted{has: true}, err: err}
			f := newFixture(t, &link.scripted)
			f.agent.cfg.Link = link
			f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = 20*time.Millisecond, 40*time.Millisecond
			f.agent.cfg.BusyMin, f.agent.cfg.BusyMax = 20*time.Millisecond, 40*time.Millisecond
			f.start()
			time.Sleep(300 * time.Millisecond)
			f.end()
			// Pauses of at least 10 ms (half of the shortest): at most 30
			// tries in 300 ms, and a loop without pauses makes thousands.
			if n := link.count("hello "); n < 2 || n > 31 {
				t.Errorf("%d Hellos in 300 ms", n)
			}
			if f.collected() != 0 {
				t.Error("the cluster was read without a session")
			}
		})
	}
	// A hub that takes everything, and a period of nothing: the passes
	// still keep their distance.
	link := &scripted{has: true}
	f := newFixture(t, link)
	f.agent.cfg.Period = time.Nanosecond
	f.agent.cfg.BackoffMin = 20 * time.Millisecond
	f.start()
	time.Sleep(300 * time.Millisecond)
	f.end()
	if n := f.collected(); n < 2 || n > 16 {
		t.Errorf("%d passes in 300 ms with 20 ms between them", n)
	}
}

// A cluster that cannot be read, or a digest key that cannot, sends
// nothing and is tried again.
func TestNothingIsSentOfAClusterThatCannotBeRead(t *testing.T) {
	link := &scripted{has: true}
	f := newFixture(t, link)
	fails := 2
	f.agent.cfg.Collect = func(context.Context) (observe.Snapshot, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.collects++
		if f.collects <= fails {
			return observe.Snapshot{}, errors.New("observe: the digest key Secret cannot be read: Forbidden")
		}
		return observe.Snapshot{KeyGen: "k1"}, nil
	}
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	if f.collected() < 3 || link.count("send ") < 1 {
		t.Errorf("%d reads, %d sends", f.collected(), link.count("send "))
	}
	if calls := link.log(); !strings.HasPrefix(calls[2], "send ") {
		t.Errorf("the calls began %q", calls[:3])
	}
}

// The join token's value is in no log line, whatever happened.
func TestTheJoinTokenIsNotLogged(t *testing.T) {
	link := &scripted{enrolErrs: []error{linkclient.ErrJoinRefused}}
	f := newFixture(t, link)
	f.start()
	f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
	f.newToken()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	if strings.Contains(f.logs.String(), "LEAK") {
		t.Errorf("the log holds the join token:\n%s", f.logs)
	}
}

// A Stale answer whose position is within what the agent sent: this agent
// numbers nothing, so it is never above the snapshot it sent, and starts a
// new stream with a snapshot. It is no alert.
func TestAStaleSnapshotStartsANewStream(t *testing.T) {
	link := &scripted{has: true, sends: []sendAnswer{{next: 1, err: &linkclient.StaleError{Position: 0}}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	calls := link.log()
	if s := streams(calls); len(s) != 2 {
		t.Fatalf("the streams were %q, want a second after the Stale", s)
	}
	if strings.Contains(f.logs.String(), "ALERT") {
		t.Error("a position within what was sent raised an alert")
	}
}

// Every term of the Lease reads the identity from the Secret again:
// another pod may have renewed it, or enrolled anew, meanwhile. The stream
// is kept while the binding is the same, and given up when it changed.
func TestANewLeaseTermReadsTheIdentityAgain(t *testing.T) {
	link := &scripted{has: true}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	f.start()
	f.eventually("a snapshot in the second term", func() bool { return f.agent.Status().Published >= 3 && link.count("load") == 2 })
	f.end()
	if s := streams(link.log()); len(s) != 1 || link.count("hello ") != 2 {
		t.Errorf("the streams were %q in %d Hellos; the binding did not change", s, link.count("hello "))
	}
	link.set(func(s *scripted) { s.binding = "minosd://cluster/cl-1/binding/second" })
	at := f.agent.Status().Published
	f.start()
	f.eventually("a snapshot in the third term", func() bool { return f.agent.Status().Published > at && link.count("load") == 3 })
	f.end()
	if s := streams(link.log()); len(s) != 2 {
		t.Errorf("the streams were %q; the binding changed between the terms", s)
	}
	if link.count("enrol") != 0 {
		t.Error("a term enrolled")
	}
}

// A join token the hub refused is not sent again by the same process in a
// later term of the Lease. A stopped agent reads the Secret at every look
// (every 3 ms here), so how many reads a term makes depends on the timing;
// the test holds what the second term concludes, not a count of reads.
func TestARefusedTokenIsRememberedAcrossLeaseTerms(t *testing.T) {
	link := &scripted{enrolErrs: []error{linkclient.ErrJoinRefused}}
	f := newFixture(t, link)
	f.start()
	f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
	f.end()
	if why := f.agent.Status().Why; strings.Contains(why, "already used or refused") {
		t.Fatalf("the first term says %q", why)
	}
	loads := link.count("load")
	f.start()
	// The second term starts without a stopped state, reads the Secret,
	// finds no identity, and stops on the token it remembers as tried:
	// that is the only path to this reason.
	f.eventually("the second term stops on the token it tried", func() bool {
		return link.count("load") > loads && strings.Contains(f.agent.Status().Why, "already used or refused")
	})
	time.Sleep(50 * time.Millisecond)
	f.end()
	if link.count("enrol") != 1 {
		t.Errorf("the refused token was sent %d times", link.count("enrol"))
	}
	if f.agent.Status().State != StateStopped {
		t.Errorf("the agent says %+v", f.agent.Status())
	}
}

// A snapshot that cannot be sent is tried again as it is while it is
// younger than a period; after that the cluster is read anew. Its age
// counts from the end of the read, so a read that takes longer than a
// period is not thrown away at the first failure.
func TestAPendingSnapshotAges(t *testing.T) {
	link := &scripted{has: true, sendErr: linkclient.ErrUnavailable}
	f := newFixture(t, link)
	f.agent.cfg.Period = 60 * time.Millisecond
	collect := f.agent.cfg.Collect
	f.agent.cfg.Collect = func(ctx context.Context) (observe.Snapshot, error) {
		time.Sleep(80 * time.Millisecond) // longer than the period
		return collect(ctx)
	}
	f.start()
	f.eventually("the cluster is read a second time", func() bool { return f.collected() >= 2 })
	link.set(func(s *scripted) { s.sendErr = nil })
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()
	var snaps []string
	perSnap := map[string]int{}
	for _, c := range link.log() {
		if id := field(c, "snap"); strings.HasPrefix(c, "send ") {
			if perSnap[id] == 0 {
				snaps = append(snaps, id)
			}
			perSnap[id]++
		}
	}
	if len(snaps) < 2 {
		t.Fatalf("one snapshot was sent for ever: %v", perSnap)
	}
	// The first read took longer than the period: its snapshot is still
	// tried more than once.
	if perSnap[snaps[0]] < 2 {
		t.Errorf("the first snapshot was sent %d times before the cluster was read again", perSnap[snaps[0]])
	}
}

// A renewed certificate that could not be kept is not asked for: the hub
// would sign one at every try. The reporting goes on.
func TestNoRenewalIsAskedForThatCouldNotBeKept(t *testing.T) {
	link := &scripted{has: true, renewalDue: true}
	f := newFixture(t, link)
	f.canKeep = errors.New("kube: the agent's Secret for the hub cannot be written: Forbidden")
	f.start()
	f.eventually("snapshots", func() bool { return f.agent.Status().Published >= 3 })
	if link.count("renew") != 0 {
		t.Errorf("%d renewals were asked for", link.count("renew"))
	}
	f.mu.Lock()
	f.canKeep = nil
	f.mu.Unlock()
	f.eventually("a renewal once the Secret can be written", func() bool { return link.count("renew") == 1 })
	f.end()
}

// The hints say what has an effect on a running pod.
func TestTheHintsNameWhatHelps(t *testing.T) {
	if h := hint(linkclient.ErrHubNotPinned); !strings.Contains(h, "clock") || !strings.Contains(h, "restart the agent's pod") {
		t.Errorf("the hint for a hub that is not the pinned one: %q", h)
	}
	if h := hint(linkclient.ErrHandshakeRefused); !strings.Contains(h, "restart the agent's pod") {
		t.Errorf("the hint for a refused handshake: %q", h)
	}
	// A refused enrolment request is, in practice, a cluster id that is
	// not the token's: the hint names it before the versions.
	if h := enrolHint(linkclient.ErrRequest); !strings.Contains(h, "cluster id") || strings.Index(h, "cluster id") > strings.Index(h, "version") {
		t.Errorf("the hint for a refused enrolment request: %q", h)
	}
	if h := enrolHint(linkclient.ErrHubNotPinned); h != hint(linkclient.ErrHubNotPinned) {
		t.Errorf("an enrolment's other hints changed: %q", h)
	}
}

// A stopped agent reads its Secret again at every look. When another pod
// has put an identity of another binding there (a pod that lost the Lease
// while the hub answered its enrolment writes it late), the agent takes it
// and reports, and spends no join token.
func TestAStoppedAgentTakesAnIdentityAnotherPodWrote(t *testing.T) {
	for name, link := range map[string]*scripted{
		"with no identity":       {enrolErrs: []error{linkclient.ErrJoinRefused}},
		"with a revoked binding": {has: true, hellos: []helloAnswer{{err: linkclient.ErrRevoked}, {err: linkclient.ErrRevoked}}, enrolErrs: []error{linkclient.ErrJoinRefused}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, link)
			f.start()
			f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped && link.count("enrol") == 1 })
			loads := link.count("load")
			f.eventually("the stopped agent reads the Secret again", func() bool { return link.count("load") >= loads+3 })
			if f.agent.Status().State != StateStopped || f.agent.Status().Published != 0 {
				t.Fatalf("the agent left the stop by itself: %+v", f.agent.Status())
			}
			link.set(func(s *scripted) { s.has, s.binding = true, "minosd://cluster/cl-1/binding/of-another-pod" })
			f.eventually("the agent reports with the identity of the Secret", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			if link.count("enrol") != 1 {
				t.Errorf("%d enrolments; the identity was in the Secret", link.count("enrol"))
			}
			if st := f.agent.Status(); st.State != StateReporting {
				t.Errorf("the agent says %+v", st)
			}
		})
	}
}

// busyUntil is a hub that answers Busy until a moment, as the hub does
// while the session of a stream it last heard of is live: the stream of
// the pod before, until the hub's session timeout. It notes when the first
// snapshot was sent after each reset.
type busyUntil struct {
	*scripted
	mu        sync.Mutex
	free      time.Time
	firstSend time.Time
}

func (b *busyUntil) Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error) {
	b.mu.Lock()
	busy := time.Now().Before(b.free)
	b.mu.Unlock()
	if busy {
		b.scripted.note("hello busy")
		return linkclient.Session{}, linkclient.ErrBusy
	}
	return b.scripted.Hello(ctx, h)
}

func (b *busyUntil) SendSnapshot(ctx context.Context, epoch uint64, snap linkclient.Snapshot, from int) (int, error) {
	b.mu.Lock()
	if b.firstSend.IsZero() {
		b.firstSend = time.Now()
	}
	b.mu.Unlock()
	return b.scripted.SendSnapshot(ctx, epoch, snap, from)
}

// reset makes the hub busy for d from now and forgets the first send.
func (b *busyUntil) reset(d time.Duration) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free, b.firstSend = time.Now().Add(d), time.Time{}
	return b.free
}

func (b *busyUntil) sent() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.firstSend
}

// The first report of a Lease term does not wait for the period: a term
// begins with a snapshot owed, in a new pod and in the same process taking
// the Lease again. What it waits for is the hub's session of the stream
// before, and then at most the longest pause between two Hellos that were
// answered Busy. A new pod after one that reported just before it ended
// therefore reports up to the hub's session timeout plus that pause after
// it took the Lease (the stand saw 92 to 115 seconds of 90 plus up to 30).
func TestTheFirstReportOfATermWaitsOnlyForTheSessionBefore(t *testing.T) {
	const (
		busyMax = 80 * time.Millisecond
		// How late the report may be, for the scheduler of a loaded runner:
		// what the test tells apart is the period (an hour) and a second
		// long wait, so a second is room enough and loses nothing.
		late = time.Second
	)
	b := &busyUntil{scripted: &scripted{has: true}}
	f := newFixture(t, b.scripted)
	f.agent.cfg.Link = b
	f.agent.cfg.Period = time.Hour
	f.agent.cfg.BusyMin, f.agent.cfg.BusyMax = 10*time.Millisecond, busyMax
	for _, tc := range []struct {
		name string
		busy time.Duration
	}{
		{"a new pod, the hub free", 0},
		{"the same process, a new term, the hub free", 0},
		{"the same process, a new term, the session before live", 350 * time.Millisecond},
	} {
		began := time.Now()
		free := b.reset(tc.busy)
		f.start()
		f.eventually(tc.name+": the first report", func() bool { return !b.sent().IsZero() })
		f.end()
		sent := b.sent()
		t.Logf("%s: the first report %v after the term began, %v after the hub was free",
			tc.name, sent.Sub(began).Round(time.Millisecond), sent.Sub(free).Round(time.Millisecond))
		if sent.Before(free) {
			t.Fatalf("%s: a snapshot was sent while the hub answered Busy", tc.name)
		}
		from := free
		if from.Before(began) {
			from = began
		}
		if most := from.Add(busyMax + late); sent.After(most) {
			t.Fatalf("%s: the first report came %v after the hub was free; at most the longest pause after Busy (%v) was expected",
				tc.name, sent.Sub(free).Round(time.Millisecond), busyMax)
		}
	}
}

// A version without the form of one is not sent: the hub would take it as
// none, and free text is not what it shows. The agent says none instead.
func TestAVersionOfAnotherFormIsNotSent(t *testing.T) {
	for v, want := range map[string]string{"(devel)": "", "v0.0.0-20261126120000-abcdef123456": "", "Bearer abc": "", "v0.2.0-3-gabc1234": "v0.2.0-3-gabc1234"} {
		link := &scripted{has: true}
		f := newFixture(t, link)
		cfg := f.agent.cfg
		cfg.Version = v
		a, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		f.agent = a
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		for _, c := range link.log() {
			if strings.HasPrefix(c, "hello ") && field(c, "version") != want {
				t.Errorf("with the version %q the Hello was %q, want the version %q", v, c, want)
			}
		}
	}
}

// A request that runs, or an update's report the hub has not taken, keeps
// the session: a replaced CA is said after it.
func TestAReplacedCAWaitsForWhatRuns(t *testing.T) {
	agent := func() *Agent {
		a := &Agent{saidCA: []string{"a"}}
		a.cfg.KubernetesCA = func() []string { return []string{"b"} }
		return a
	}
	if !agent().caReplaced() {
		t.Fatal("a replaced CA is not seen")
	}
	for name, busy := range map[string]func(*Agent){
		"an apply":           func(a *Agent) { a.run = new(applyRun) },
		"an upgrade":         func(a *Agent) { a.up = new(upgradeRun) },
		"an update's report": func(a *Agent) { a.updateReport = new(pendingUpdate) },
	} {
		a := agent()
		if busy(a); a.caReplaced() {
			t.Errorf("%s does not keep the session", name)
		}
	}
}

// pinnedScripted is a scripted link whose key the hub pins: after a refusal
// of its certificate it makes one renewal (RenewRefused), answered in
// order by renewed.
type pinnedScripted struct {
	*scripted
	renewed []error
}

func (p *pinnedScripted) RenewRefused(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note("renew-refused")
	if len(p.renewed) == 0 {
		return linkclient.ErrCertificate
	}
	err := p.renewed[0]
	p.renewed = p.renewed[1:]
	return err
}

// An agent whose key the hub pins, refused its certificate also on a fresh
// connection, makes one renewal before it stops: one that revokes stops it
// as revoked; one that finds a newer identity in its directory goes on with
// it; one the hub refuses stops it as before.
func TestAPinnedAgentRefusedRenewsOnceBeforeItStops(t *testing.T) {
	cert := helloAnswer{err: linkclient.ErrCertificate}
	t.Run("the renewal revokes", func(t *testing.T) {
		link := &pinnedScripted{scripted: &scripted{has: true, hellos: []helloAnswer{cert, cert}, enrolErrs: []error{linkclient.ErrJoinRefused}}, renewed: []error{linkclient.ErrRevoked}}
		f := newFixtureOn(t, link.scripted, link)
		f.start()
		f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
		f.end()
		if n := link.count("renew-refused"); n != 1 {
			t.Errorf("%d renewals after the refusal, want one", n)
		}
		if why := f.agent.Status().Why; !strings.HasPrefix(why, "the hub has revoked") {
			t.Errorf("the agent says it stopped because %q", why)
		}
	})
	t.Run("a newer identity is in the directory", func(t *testing.T) {
		link := &pinnedScripted{scripted: &scripted{has: true, hellos: []helloAnswer{cert, cert}}, renewed: []error{nil}}
		f := newFixtureOn(t, link.scripted, link)
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		if n := link.count("renew-refused"); n != 1 {
			t.Errorf("%d renewals after the refusal, want one", n)
		}
		if link.count("enrol") != 0 || f.agent.Status().State == StateStopped {
			t.Error("the agent stopped though it took a newer identity")
		}
	})
	t.Run("a renewal that got no answer is made again at the next refusal", func(t *testing.T) {
		link := &pinnedScripted{scripted: &scripted{has: true, hellos: []helloAnswer{cert, cert, cert, cert}, enrolErrs: []error{linkclient.ErrJoinRefused}},
			renewed: []error{linkclient.ErrUnavailable, linkclient.ErrRevoked}}
		f := newFixtureOn(t, link.scripted, link)
		f.start()
		f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
		f.end()
		if n := link.count("renew-refused"); n != 2 {
			t.Errorf("%d renewals after the refusals, want two", n)
		}
		if why := f.agent.Status().Why; !strings.HasPrefix(why, "the hub has revoked") {
			t.Errorf("the agent says it stopped because %q", why)
		}
	})
	t.Run("one renewal for each certificate", func(t *testing.T) {
		// A link that says it took another identity and holds the same
		// certificate: the next refusal under it is final.
		link := &pinnedScripted{scripted: &scripted{has: true, hellos: []helloAnswer{cert, cert, cert, cert}, enrolErrs: []error{linkclient.ErrJoinRefused}},
			renewed: []error{nil, nil, nil}}
		f := newFixtureOn(t, link.scripted, link)
		f.start()
		f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
		f.end()
		if n := link.count("renew-refused"); n != 1 {
			t.Errorf("%d renewals under one certificate, want one", n)
		}
	})
	t.Run("the hub refuses the renewal too", func(t *testing.T) {
		link := &pinnedScripted{scripted: &scripted{has: true, hellos: []helloAnswer{cert, cert}, enrolErrs: []error{linkclient.ErrJoinRefused}}, renewed: []error{linkclient.ErrCertificate}}
		f := newFixtureOn(t, link.scripted, link)
		f.start()
		f.eventually("the agent stops", func() bool { return f.agent.Status().State == StateStopped })
		f.end()
		if n := link.count("renew-refused"); n != 1 {
			t.Errorf("%d renewals after the refusal, want one", n)
		}
		if why := f.agent.Status().Why; !strings.HasPrefix(why, "the hub did not accept") {
			t.Errorf("the agent says it stopped because %q", why)
		}
	})
}
