package run

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// sends returns the written-down sends of a scripted link.
func sends(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "send ") {
			out = append(out, c)
		}
	}
	return out
}

func number(t *testing.T, call, key string) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(field(call, key), 10, 64)
	if err != nil {
		t.Fatalf("%s of %q: %v", key, call, err)
	}
	return n
}

// For a hub that says it takes numbered snapshots, every read of the
// cluster takes the next position of the stream and is declared a whole
// re-read; a snapshot sent again keeps its number. A Hello tells the
// buffer as empty above the highest position sent (A4).
func TestTheAgentNumbersItsReadsForAHubThatTakesThem(t *testing.T) {
	link := &scripted{has: true, numbered: true, sends: []sendAnswer{{}, {}, {next: 1, err: linkclient.ErrUnavailable}, {}, {next: 1, err: linkclient.ErrFenced}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("five snapshots", func() bool { return f.agent.Status().Published >= 5 })
	f.end()
	calls := link.log()
	asOf := map[string]uint64{}
	var last uint64
	var hellos []string
	for _, c := range calls {
		switch {
		case strings.HasPrefix(c, "hello "):
			hellos = append(hellos, c)
			if want := " buffered=" + strconv.FormatUint(last+1, 10) + ".." + strconv.FormatUint(last, 10); !strings.HasSuffix(c, want) {
				t.Errorf("a Hello after position %d was %q", last, c)
			}
		case strings.HasPrefix(c, "send "):
			id, n := field(c, "snap"), number(t, c, "asOf")
			if field(c, "reason") != strconv.Itoa(int(linkclient.ReasonReRead)) {
				t.Errorf("a numbered snapshot was not declared a whole re-read: %q", c)
			}
			if seen, ok := asOf[id]; ok {
				if seen != n {
					t.Errorf("%s was sent at %d and again at %d", id, seen, n)
				}
				continue
			}
			if n != last+1 {
				t.Errorf("a new read was numbered %d after %d: %q", n, last, c)
			}
			asOf[id], last = n, n
		}
	}
	if len(hellos) != 2 || len(asOf) < 5 {
		t.Errorf("%d Hellos and %d snapshots; calls:\n  %s", len(hellos), len(asOf), strings.Join(calls, "\n  "))
	}
}

// For a hub that does not say it takes numbered snapshots (an older
// version), the agent numbers nothing: every snapshot stands at position
// 0 of its stream and declares no reason, and nothing is refused.
func TestTheAgentNumbersNothingForAHubThatDoesNot(t *testing.T) {
	link := &scripted{has: true, refusesReRead: true, sends: []sendAnswer{{}, {next: 1, err: linkclient.ErrFenced}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("three snapshots", func() bool { return f.agent.Status().Published >= 3 })
	f.end()
	for _, c := range link.log() {
		switch {
		case strings.HasPrefix(c, "hello ") && !strings.HasSuffix(c, " buffered=1..0"):
			t.Errorf("a Hello to a hub that does not number: %q", c)
		case strings.HasPrefix(c, "send ") && (field(c, "asOf") != "0" || field(c, "reason") != "0"):
			t.Errorf("a snapshot to a hub that does not number: %q", c)
		}
	}
	if s := streams(link.log()); len(s) != 1 || strings.Contains(f.logs.String(), "refused") {
		t.Errorf("the streams were %q; log:\n%s", s, f.logs)
	}
}

// A snapshot read before a session is not sent in it: a new session,
// whether after a new term of the Lease or after Fenced, is begun with a
// new read. While this process did not hold the session, another process
// of the agent may have published a newer snapshot on its own stream, and
// nothing orders a snapshot of one stream against one of another. This
// holds for a hub of either kind.
func TestAPendingSnapshotIsNotCarriedIntoANewSession(t *testing.T) {
	for _, numbered := range []bool{true, false} {
		t.Run("numbered="+strconv.FormatBool(numbered), func(t *testing.T) {
			link := &scripted{has: true, numbered: numbered, sendErr: linkclient.ErrUnavailable}
			f := newFixture(t, link)
			// A period long enough that the snapshot does not age out: it
			// would be sent again as it is within this term.
			f.agent.cfg.Period = time.Minute
			f.start()
			f.eventually("the snapshot is tried twice", func() bool { return len(sends(link.log())) >= 2 })
			f.end()
			before := sends(link.log())
			held := field(before[len(before)-1], "snap")
			link.set(func(s *scripted) { s.sendErr = nil })
			f.start()
			f.eventually("a snapshot in the next term", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			after := sends(link.log())[len(before):]
			if len(after) == 0 || field(after[0], "snap") == held || f.collected() != 2 {
				t.Fatalf("the next term sent %q; the snapshot of the term before was %s; the cluster was read %d times", after, held, f.collected())
			}
			if numbered && number(t, after[0], "asOf") <= number(t, before[len(before)-1], "asOf") {
				t.Errorf("the new read %q is not numbered above the one before %q", after[0], before[len(before)-1])
			}
		})
	}
}

// A hub may go back to an older version while the agent holds a session
// that the newer one granted: the store keeps the session, and the older
// hub refuses a whole re-read for its form. Or the older hub answers a
// Hello of the numbered stream (here after a Fenced, before any re-read
// reached it) without saying that it takes numbered snapshots. Either way
// the agent starts a new stream, for that reason and no other, numbers
// nothing on it, and its snapshots are taken.
func TestAHubThatNoLongerTakesNumberedSnapshotsGetsANewStream(t *testing.T) {
	const byRefusal, byHello = "the hub refused a numbered snapshot", "the hub no longer takes numbered snapshots"
	for name, c := range map[string]struct {
		downgrade func(s *scripted)
		why, not  string
	}{
		"the refusal of a re-read": {func(s *scripted) { s.numbered, s.refusesReRead = false, true }, byRefusal, byHello},
		// The hub answers Fenced, and the Hello after it on the numbered
		// stream gets a session that does not say it takes numbered
		// snapshots. Nothing refuses a re-read: only that answer can
		// start the new stream.
		"a Hello's answer": {func(s *scripted) {
			s.numbered = false
			s.sends = []sendAnswer{{next: 1, err: linkclient.ErrFenced}}
		}, byHello, byRefusal},
	} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, numbered: true}
			f := newFixture(t, link)
			f.start()
			f.eventually("two numbered snapshots", func() bool { return f.agent.Status().Published >= 2 })
			link.set(c.downgrade)
			f.eventually("a new stream", func() bool { return len(streams(link.log())) >= 2 })
			published := f.agent.Status().Published
			f.eventually("a snapshot on the new stream", func() bool { return f.agent.Status().Published > published })
			f.end()
			calls := link.log()
			s := streams(calls)
			if len(s) != 2 {
				t.Fatalf("the streams were %q", s)
			}
			for _, call := range sends(calls) {
				if field(call, "stream") == s[1] && (field(call, "asOf") != "0" || field(call, "reason") != "0") {
					t.Errorf("a snapshot on the new stream for a hub that does not number: %q", call)
				}
			}
			if logs := f.logs.String(); !strings.Contains(logs, c.why) || strings.Contains(logs, c.not) {
				t.Errorf("the new stream was not started because %s:\n%s", c.why, logs)
			}
			if c.why == byHello {
				hellos := 0
				for _, call := range calls {
					if strings.HasPrefix(call, "hello ") && field(call, "stream") == s[0] {
						hellos++
					}
				}
				if hellos < 2 {
					t.Errorf("%d Hellos on the numbered stream; the new stream must follow the answer to the second", hellos)
				}
			}
		})
	}
}

// Stale to a numbered snapshot: the hub's mark is within what the agent
// sent (A4), and the agent's next read is numbered above all of it, so
// the agent reads the cluster again and stays on its stream.
func TestAStaleNumberedSnapshotIsReadAgainOnItsStream(t *testing.T) {
	link := &scripted{has: true, numbered: true, sends: []sendAnswer{{}, {next: 1, err: &linkclient.StaleError{Position: 1}}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("two snapshots", func() bool { return f.agent.Status().Published >= 2 })
	f.end()
	calls := link.log()
	if s := streams(calls); len(s) != 1 || link.count("hello ") != 1 {
		t.Errorf("the streams were %q in %d Hellos", s, link.count("hello "))
	}
	sent := sends(calls)
	if len(sent) < 3 || field(sent[2], "snap") == field(sent[1], "snap") || number(t, sent[2], "asOf") <= number(t, sent[1], "asOf") {
		t.Errorf("after the Stale the agent sent %q", sent)
	}
}

// recorded is a snapshot the agent sent, with the session it was sent in.
type recorded struct {
	epoch uint64
	snap  linkclient.Snapshot
}

// recorder is put between the agent and its link: it keeps every
// snapshot the agent sent, in the order of their first send, and fails
// every send of the snapshots it is told to lose, as a network that loses
// every request of them.
type recorder struct {
	Link
	mu    sync.Mutex
	snaps []recorded
	lose  map[int]bool // by number, from 1
}

func (r *recorder) SendSnapshot(ctx context.Context, epoch uint64, s linkclient.Snapshot, from int) (int, error) {
	r.mu.Lock()
	i := slices.IndexFunc(r.snaps, func(x recorded) bool { return x.snap.ID == s.ID })
	if i < 0 {
		r.snaps = append(r.snaps, recorded{epoch: epoch, snap: s})
		i = len(r.snaps) - 1
	}
	lost := r.lose[i+1]
	r.mu.Unlock()
	if lost {
		return from, linkclient.ErrUnavailable
	}
	return r.Link.SendSnapshot(ctx, epoch, s, from)
}

func (r *recorder) snapshot(n int) recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snaps[n-1]
}

// A late copy of a snapshot the agent sent earlier does not take the
// hub's view back, against the hub itself, in each case where a copy of a
// snapshot that is not numbered does: a snapshot never published in its
// session, a copy that reaches another hub process on the same database
// (one started again), a copy older than the eight publications a hub
// process remembers. The copy comes after the agent moved on; its answer
// goes to nobody.
func TestALateCopyDoesNotTakeTheViewBack(t *testing.T) {
	cases := map[string]struct {
		lose      int
		published int
		copyOf    int
		otherHub  bool
	}{
		"never published":               {lose: 2, published: 3, copyOf: 2},
		"after the hub started again":   {published: 2, copyOf: 1, otherHub: true},
		"older than eight publications": {published: 10, copyOf: 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			hub := newHubStand(t, 0)
			hub.cluster("cl-1")
			p := newPod(t, hub, "cl-1")
			rec := &recorder{lose: map[int]bool{c.lose: true}}
			p.wrap = func(l Link) Link { rec.Link = l; return rec }
			pr := p.run()
			p.eventually("the snapshots published", pr, func() bool { return pr.agent.Status().Published >= c.published })
			pr.end()
			before, _ := hub.view("cl-1")
			late := rec.snapshot(c.copyOf)
			if late.snap.ID == before.Snapshot {
				t.Fatalf("the copy is of the view's own snapshot %s", late.snap.ID)
			}
			addr := hub.addr
			if c.otherHub {
				addr = hub.serve(0)
			}
			client, err := linkclient.New(linkclient.Config{HubURL: "https://" + addr, HubCAPEM: hub.ca.CertificatePEM(), ClusterID: "cl-1",
				Store: &kube.IdentityStore{Client: p.linkSec, Name: kube.LinkSecret}, Now: p.now})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if ok, err := client.Load(context.Background()); !ok || err != nil {
				t.Fatalf("the identity: %v, %v", ok, err)
			}
			_, err = client.SendSnapshot(context.Background(), late.epoch, late.snap, 1)
			var stale *linkclient.StaleError
			if !errors.As(err, &stale) && !errors.Is(err, linkclient.ErrStreamTaken) {
				t.Errorf("the late copy of snapshot %d (at %d) was answered %v; want Stale", c.copyOf, late.snap.AsOf, err)
			}
			if after, _ := hub.view("cl-1"); after != before {
				t.Errorf("the late copy of snapshot %d took the view back:\n now    %+v\n before %+v", c.copyOf, after, before)
			}
		})
	}
}

// The system components go only to a hub whose session says it takes them:
// an older hub refuses a chunk with a kind it does not know.
func TestTheAgentSendsComponentsOnlyToAHubThatTakesThem(t *testing.T) {
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.5"}}}},
			{Machine: "10.0.0.1", Kind: observe.KindStaticPod, Name: observe.Value{Kind: observe.KindClear, Clear: "kube-apiserver"}},
			{Kind: observe.KindDeployment, Name: observe.Value{Kind: observe.KindClear, Clear: "coredns"}},
		},
		Problems: []observe.Problem{{What: observe.KindDaemonSet, Code: observe.ProblemDenied}},
	}
	for _, takes := range []bool{false, true} {
		link := &scripted{has: true, components: takes}
		f := newFixture(t, link)
		f.reads = read
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		kinds := link.sentKinds
		link.mu.Unlock()
		if kinds[observe.KindVersion] == 0 {
			t.Fatalf("takes=%v: nothing was sent: %v", takes, kinds)
		}
		sent := kinds[observe.KindStaticPod] + kinds[observe.KindDeployment] + kinds["problem "+observe.KindDaemonSet]
		if takes && sent == 0 {
			t.Errorf("a hub that takes the components was sent none: %v", kinds)
		}
		if !takes && sent != 0 {
			t.Errorf("a hub that does not take the components was sent them: %v", kinds)
		}
	}
}

// A host name goes in clear only to a hub whose session says it takes it:
// an older hub refuses the chunk. Any other hub is sent its digest.
func TestTheAgentSendsHostNamesInClearOnlyToAHubThatTakesThem(t *testing.T) {
	name := observe.Value{Kind: observe.KindClear, Clear: "cp-1", Digest: [32]byte{1}, KeyGen: "k1"}
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindMember, Fields: []observe.Field{{Path: "hostname", Value: name}}},
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.5"}}}},
		},
	}
	for _, takes := range []bool{false, true} {
		link := &scripted{has: true, hostNames: takes}
		f := newFixture(t, link)
		f.reads = read
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		clear, members := link.clearNames, link.sentKinds[observe.KindMember]
		link.mu.Unlock()
		if members == 0 {
			t.Fatalf("takes=%v: no member was sent", takes)
		}
		if takes && clear == 0 {
			t.Errorf("a hub that takes host names was sent none in clear")
		}
		if !takes && clear != 0 {
			t.Errorf("a hub that does not take host names was sent %d in clear", clear)
		}
	}
}

// Kernel parameter names and registry hosts in the configuration are read
// in clear only for a hub whose session says it takes them, whatever else
// the session leaves out; any other hub gets their digests.
func TestTheAgentTakesConfigNamesInClearOnlyForAHubThatTakesThem(t *testing.T) {
	read := observe.Snapshot{KeyGen: "k1", Objects: []observe.Object{
		{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.5"}}}},
	}}
	for _, takes := range []bool{false, true} {
		link := &scripted{has: true, configNames: takes}
		f := newFixture(t, link)
		var mu sync.Mutex
		marked := map[bool]int{}
		f.agent.cfg.Collect = func(ctx context.Context) (observe.Snapshot, error) {
			mu.Lock()
			defer mu.Unlock()
			marked[observe.ConfigNamesTaken(ctx)]++
			return read, nil
		}
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		mu.Lock()
		if marked[takes] == 0 || marked[!takes] != 0 {
			t.Errorf("takes=%v: passes marked to take names in clear, and not: %v", takes, marked)
		}
		mu.Unlock()
	}
}

// etcd's member id, error count and leader flag go only to a hub whose
// session says it takes them; another hub is sent etcd's version alone.
func TestTheAgentSendsEtcdMemberStatusOnlyToAHubThatTakesIt(t *testing.T) {
	clear := func(s string) observe.Value { return observe.Value{Kind: observe.KindClear, Clear: s} }
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: clear("v1.14.5")}}},
			{Machine: "10.0.0.1", Kind: observe.KindEtcdStatus, Fields: []observe.Field{
				{Path: "errors", Value: clear("0")}, {Path: "hasLeader", Value: clear("true")}, {Path: "memberId", Value: clear("a1")}, {Path: "version", Value: clear("3.6.5")}}},
		},
	}
	for _, takes := range []bool{false, true} {
		link := &scripted{has: true, components: true, etcdStatus: takes}
		f := newFixture(t, link)
		f.reads = read
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		got := link.etcdFields
		link.mu.Unlock()
		if got["version"] == 0 {
			t.Fatalf("takes=%v: etcd's version was not sent: %v", takes, got)
		}
		member := got["memberId"] + got["errors"] + got["hasLeader"]
		if takes && member == 0 {
			t.Errorf("a hub that takes etcd's member status was sent none of it: %v", got)
		}
		if !takes && member != 0 {
			t.Errorf("a hub that does not take etcd's member status was sent it: %v", got)
		}
	}
}

// A machine's kernel release and boot time go only to a hub whose session
// says it takes them; another hub is sent the version and status without.
func TestTheAgentSendsKernelAndBootOnlyToAHubThatTakesThem(t *testing.T) {
	clear := func(s string) observe.Value { return observe.Value{Kind: observe.KindClear, Clear: s} }
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: clear("v1.14.5")}, {Path: "kernel", Value: clear("6.18.5-talos")}}},
			{Machine: "10.0.0.1", Kind: observe.KindMachineStatus, Fields: []observe.Field{{Path: "ready", Value: clear("true")}, {Path: "bootTime", Value: clear("1796112000")}}},
		},
	}
	for _, takes := range []bool{false, true} {
		link := &scripted{has: true, kernelAndBoot: takes}
		f := newFixture(t, link)
		f.reads = read
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		got := link.sentPaths
		link.mu.Unlock()
		if got[observe.KindVersion+" tag"] == 0 || got[observe.KindMachineStatus+" ready"] == 0 {
			t.Fatalf("takes=%v: the version or the status was not sent: %v", takes, got)
		}
		sent := got[observe.KindVersion+" kernel"] + got[observe.KindMachineStatus+" bootTime"]
		if takes && sent != 2*got[observe.KindVersion+" tag"] {
			t.Errorf("a hub that takes the kernel and boot time was sent %d of them: %v", sent, got)
		}
		if !takes && sent != 0 {
			t.Errorf("a hub that does not take the kernel and boot time was sent them: %v", got)
		}
	}
}

// holdsUpgrader is an upgrader whose account may list budgets, or not.
type holdsUpgrader struct {
	*upgrader
	may bool
}

func (h holdsUpgrader) DrainHolds(context.Context) bool { return h.may }

// The pods disruption budgets hold go only to a hub whose session says it
// takes them, and only in a session whose Hello said that a held drain
// pauses: the hub reads them of no other.
func TestTheAgentSendsHoldsOnlyWhenTheSessionTakesThemAndTheHelloSaidIt(t *testing.T) {
	clear := func(s string) observe.Value { return observe.Value{Kind: observe.KindClear, Clear: s} }
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: clear("v1.14.5")}}},
			{Machine: "10.0.0.1", Kind: observe.KindDrainHold, Name: clear("0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01")},
		},
	}
	for _, tc := range []struct{ takes, may bool }{{false, true}, {true, false}, {true, true}} {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true, drainHolds: tc.takes}
		f := newFixture(t, link)
		managing(f, newEngine())
		f.agent.cfg.Upgrade = holdsUpgrader{upgrader: &upgrader{}, may: tc.may}
		var mu sync.Mutex
		skipped := map[bool]int{}
		f.agent.cfg.Collect = func(ctx context.Context) (observe.Snapshot, error) {
			mu.Lock()
			defer mu.Unlock()
			skipped[observe.DrainHoldsSkipped(ctx)]++
			return read, nil
		}
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		kinds := link.sentKinds
		link.mu.Unlock()
		if kinds[observe.KindVersion] == 0 {
			t.Fatalf("%+v: nothing was sent: %v", tc, kinds)
		}
		if sent, want := kinds[observe.KindDrainHold] > 0, tc.takes && tc.may; sent != want {
			t.Errorf("%+v: holds sent %v, want %v", tc, sent, want)
		}
		// Holds that would not be sent are not read.
		mu.Lock()
		if want := !(tc.takes && tc.may); skipped[!want] != 0 || skipped[want] == 0 {
			t.Errorf("%+v: passes that read the holds or skipped them: %v", tc, skipped)
		}
		mu.Unlock()
	}
}

// Pinned pods go only to a hub whose session takes them, and only from a
// session that runs upgrades; a pass that would not send them does not
// read them.
func TestTheAgentSendsPinnedPodsOnlyWhenTheSessionTakesThem(t *testing.T) {
	clear := func(s string) observe.Value { return observe.Value{Kind: observe.KindClear, Clear: s} }
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{
			{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: clear("v1.14.5")}}},
			{Machine: "10.0.0.1", Kind: observe.KindPinnedPod, Name: clear("0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01")},
			{Kind: observe.KindPinnedPodsRead},
		},
	}
	for _, tc := range []struct{ takes, upgrades bool }{{false, true}, {true, false}, {true, true}} {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: tc.upgrades, pinnedPods: tc.takes}
		f := newFixture(t, link)
		managing(f, newEngine())
		f.agent.cfg.Upgrade = &upgrader{}
		var mu sync.Mutex
		skipped := map[bool]int{}
		f.agent.cfg.Collect = func(ctx context.Context) (observe.Snapshot, error) {
			mu.Lock()
			defer mu.Unlock()
			skipped[observe.PinnedPodsSkipped(ctx)]++
			return read, nil
		}
		f.start()
		f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
		f.end()
		link.mu.Lock()
		kinds := link.sentKinds
		link.mu.Unlock()
		if kinds[observe.KindVersion] == 0 {
			t.Fatalf("%+v: nothing was sent: %v", tc, kinds)
		}
		want := tc.takes && tc.upgrades
		if sent := kinds[observe.KindPinnedPod] > 0 || kinds[observe.KindPinnedPodsRead] > 0; sent != want {
			t.Errorf("%+v: pinned pods sent %v, want %v", tc, sent, want)
		}
		mu.Lock()
		if skipped[want] != 0 || skipped[!want] == 0 {
			t.Errorf("%+v: passes that read the pinned pods or skipped them: %v", tc, skipped)
		}
		mu.Unlock()
	}
}

// The member list's own codes go only to a hub whose session says it takes
// each; another hub is sent read-failed in its place.
func TestTheAgentSendsTheMemberListsCodesOnlyToAHubThatTakesThem(t *testing.T) {
	read := observe.Snapshot{KeyGen: "k1",
		Objects: []observe.Object{{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.7"}}}}},
	}
	for _, code := range []string{observe.ProblemNoAPIServerAddresses, observe.ProblemMembersPartial} {
		for _, takes := range []bool{false, true} {
			link := &scripted{has: true, apiServerAddrs: takes == (code == observe.ProblemNoAPIServerAddresses), membersPartial: takes == (code == observe.ProblemMembersPartial)}
			f := newFixture(t, link)
			read.Problems = []observe.Problem{{What: observe.KindMember, Code: code}}
			f.reads = read
			f.start()
			f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
			f.end()
			link.mu.Lock()
			sent, failed := link.sentKinds["problem "+observe.KindMember+" "+code], link.sentKinds["problem "+observe.KindMember+" "+observe.ProblemRead]
			link.mu.Unlock()
			if takes && (sent == 0 || failed != 0) {
				t.Errorf("a hub that takes %s was sent it %d times and read-failed %d times", code, sent, failed)
			}
			if !takes && (sent != 0 || failed == 0) {
				t.Errorf("a hub that does not take %s was sent it %d times and read-failed %d times", code, sent, failed)
			}
		}
	}
}
