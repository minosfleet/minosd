package observe

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agentdocs"
)

// rack is a network of n workers, the first up of which are on.
func rack(t *testing.T, n, up int) *wireNet {
	t.Helper()
	cfg := generatedConfig(t, machine.TypeWorker)
	net := &wireNet{at: map[string]*wireMachine{}}
	for i := range n {
		a := netip.MustParseAddr(fmt.Sprintf("10.0.%d.%d", i/10, i+1))
		name := fmt.Sprintf("w%02d", i)
		net.members = append(net.members, Member{ID: name, Hostname: name, MachineType: MachineTypeWorker, Addresses: []netip.Addr{a}})
		if i < up {
			net.at[a.String()] = &wireMachine{name: name, nodeIP: a, version: "v1.14.6", config: cfg}
		}
	}
	return net
}

// Ten of thirty machines are gone, behind a router that says nothing. The
// hub hears the agent once a pass and shows its cluster stale after two
// minutes, disconnected after three: the ten do not make a pass that long,
// and the twenty others stay seen. Times are a tenth of the real ones: a
// machine's deadline is 3 s for 30 s, the 20 s Talos's proxy gives a
// connection are 2 s.
func TestARackThatDoesNotAnswerLeavesTheOthersSeen(t *testing.T) {
	const deadline = 3 * time.Second
	const scale = DefaultMachineTimeout / deadline
	net := rack(t, 30, 20)
	net.refusedAfter = 20 * time.Second / scale
	c := &Collector{Open: func(context.Context) (TalosReader, error) { return net, nil }, Keys: StaticKey{testKey(t)}, MachineTimeout: deadline}
	pass := func(members []Member) (Snapshot, time.Duration) {
		net.members = members
		start := time.Now()
		s, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s, time.Since(start)
	}
	all := net.members
	_, healthy := pass(all[:20])
	s, whole := pass(all)
	if gone := (whole - healthy) * scale; gone >= 2*time.Minute {
		t.Errorf("ten machines that do not answer make a pass %s longer: the hub shows the whole cluster stale after 2m", gone.Round(time.Second))
	}
	for i, m := range all {
		got := kinds(s, m.Addresses[0].String())
		if got[KindMember] != 1 || (got[KindVersion] == 1) != (i < 20) {
			t.Errorf("%s: %v", m.ID, got)
		}
	}
}

// slowNet answers each read after a time of its own and counts the
// machines being read at once.
type slowNet struct {
	*wireNet
	reading, most atomic.Int32
}

func (n *slowNet) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	now := n.reading.Add(1)
	defer n.reading.Add(-1)
	for was := n.most.Load(); now > was && !n.most.CompareAndSwap(was, now); was = n.most.Load() {
	}
	time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
	return n.wireNet.MachineConfig(ctx, node)
}

// The machines are read side by side, and a snapshot does not say in which
// order they answered: two passes over the same cluster give the same
// snapshot, each machine's problems and a second member at one address
// included. Not more than readWidth are read at once.
func TestASnapshotDoesNotDependOnWhoAnswersFirst(t *testing.T) {
	net := &slowNet{wireNet: rack(t, 40, 37)}
	net.refusedAfter = 5 * time.Millisecond
	twin := net.members[3]
	twin.ID = "twin"
	net.members = append(net.members, twin)
	c := &Collector{Open: func(context.Context) (TalosReader, error) { return net, nil }, Keys: StaticKey{testKey(t)}}
	var first Snapshot
	for i := range 5 {
		s, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = s
			said := 0
			for _, p := range s.Problems {
				if p == (Problem{Machine: twin.Addresses[0].String(), What: KindMember, Code: ProblemTooMany}) {
					said++
				}
			}
			if said != 1 || len(s.Problems) < 4 {
				t.Fatalf("the second member at one address is said %d times: %+v", said, s.Problems)
			}
			continue
		}
		if !reflect.DeepEqual(s, first) {
			t.Fatal("two passes over the same cluster gave two snapshots")
		}
	}
	if most := net.most.Load(); most < 2 || most > readWidth {
		t.Errorf("%d machines were read at once, want 2 to %d", most, readWidth)
	}
}
