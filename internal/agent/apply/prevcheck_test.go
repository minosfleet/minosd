package apply

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

var (
	pcMu       sync.Mutex
	pcPanicOn  string
	pcPanicked bool
	pcCalls    int
)

func (f *xfake) Version(ctx context.Context, a string) (observe.Version, error) {
	f.c.mu.Lock()
	n := f.c.nodes[a]
	pcMu.Lock()
	hit := n != nil && pcPanicOn != "" && n.hostname == pcPanicOn && n.kept
	if hit {
		pcCalls++
	}
	slow := hit && pcCalls == 1
	boom := hit && pcCalls == 2
	if boom {
		pcPanicked = true
	}
	pcMu.Unlock()
	f.c.mu.Unlock()
	if slow {
		// The first reading holds the others of the batch at its lock.
		time.Sleep(500 * time.Millisecond)
	}
	if boom {
		panic("the reading of the batch before panics")
	}
	return f.fake.Version(ctx, a)
}

// The first reading again of the batch before panics on its first worker;
// worker-c of that batch is not healthy. No machine of the next batch may
// be kept on a reading that never ended.
func TestAReadingOfTheBatchBeforeThatPanicsIsNoPass(t *testing.T) {
	pcMu.Lock()
	pcPanicOn, pcPanicked, pcCalls = "worker-b", false, 0
	pcMu.Unlock()
	defer func() { pcMu.Lock(); pcPanicOn = ""; pcMu.Unlock() }()
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 3, 3}
	n := c.byHost("worker-c")
	n.sickAfterKeep, n.sickKeepAfter = true, time.Minute
	r := batched(t, c, Batch{Count: 3}, nil)
	t.Logf("the rollout: %v; panicked: %v", outcome(c, r), pcPanicked)
	for _, h := range hosts(c, r, Confirmed, "") {
		if h >= "worker-e" {
			t.Errorf("%s was kept though the batch before was never read to its end and worker-c is not healthy", h)
		}
	}
}

// A reading of the batch before is taken by a machine only when it began
// after the machine's own gates passed: a worker that turned sick since an
// earlier reading is read again, and seen.
func TestAnEarlierReadingOfTheBatchBeforeIsNotTaken(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	e := c.engine(t, &events{}, nil)
	n := c.byHost("worker-a")
	n.kept, n.keptAt = true, c.clock.Now()
	n.sickAfterKeep, n.sickKeepAfter = true, time.Minute
	p := &prevCheck{workers: []target{{addr: n.addr, hostname: n.hostname}}}
	if f := p.check(context.Background(), e, nil); f.gate != "" {
		t.Fatalf("the first reading, of a healthy worker: %s", f.gate)
	}
	// The same moment: the reading is taken again, without reading.
	if f := p.check(context.Background(), e, nil); f.gate != "" {
		t.Fatalf("a reading of this moment: %s", f.gate)
	}
	_ = c.clock.Sleep(context.Background(), 2*time.Minute)
	if f := p.check(context.Background(), e, nil); f.gate == "" {
		t.Error("a machine whose gates passed after the worker turned sick took the earlier reading as a pass")
	}
}

// panicky records Events, and panics on the Event of a machine that ended
// unexpectedly: the end of a machine's own recovery panics, so that the
// panic leaves the machine.
type panicky struct{ events }

func (p *panicky) Record(ctx context.Context, s Step) error {
	if s.Reason == ReasonUnexpected {
		panic("the Event of an unexpected end")
	}
	return p.events.Record(ctx, s)
}

// A panic that leaves a machine of a batch is contained in its goroutine:
// the machine is failed, the rest of its batch ends, no later batch begins.
func TestAPanicOutOfAMachineOfABatchIsContained(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	// Its first read is the plan's; the second, its own, panics.
	c.byHost("worker-c").panicOnRead = 2
	e := c.engineWith(t, &panicky{}, long)
	r := e.RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{Count: 3}, nil)
	if m := machineOf(t, c, r, "worker-c"); m.State != Failed || m.Reason != ReasonUnexpected {
		t.Errorf("worker-c ended %s %s, want failed unexpected", m.State, m.Reason)
	}
	if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-a", "worker-b", "worker-d"}) {
		t.Errorf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if got := hosts(c, r, Skipped, ReasonHalted); !slices.Equal(got, []string{"worker-e", "worker-f", "worker-g"}) {
		t.Errorf("skipped: %v", got)
	}
}

// The Talos API the agent opens reads the Nodes exactly when its reader
// does: the engine then waits for the Node, and keeps the settling time
// otherwise (TestNoNodeReaderKeepsTheSettle).
func TestTheTalosAPIReadsNodesOnlyWithAReaderThatDoes(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	if _, ok := wrapTalos(&fake{c: c}, nil).(observe.NodeMetaReader); ok {
		t.Error("a reader without NodeMeta gave a Talos API that says it reads Nodes")
	}
	c.x = newExt()
	w, ok := wrapTalos(&xfake{fake: &fake{c: c}}, nil).(observe.NodeMetaReader)
	if !ok {
		t.Fatal("a reader with NodeMeta gave a Talos API that does not read Nodes")
	}
	if l, _, err := w.NodeMeta(context.Background(), c.order[0]); err != nil || l == nil {
		t.Errorf("the Node read through the Talos API: %v %v", l, err)
	}
}
