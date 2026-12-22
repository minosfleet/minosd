package apply

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/compare"
)

// ext is what the extended fake adds: the machines' Nodes as Talos reads
// them, and tries held together so that a test sees a batch run at once.
type ext struct {
	// The Node shows what the machine runs, nodeLag after its try; never,
	// for a machine whose address is in stale.
	nodeLag time.Duration
	stale   map[string]bool
	nodeAt  map[string]time.Time // when each machine's last try was sent

	// groups are the sizes of the batches in the order the tries come: the
	// tries of one are held until all of them are sent (or 10 s of real
	// time). active counts tries sent and not yet kept nor taken back;
	// most is the most seen at once.
	mu        sync.Mutex
	cond      *sync.Cond
	groups    []int
	arrived   int
	active    map[string]bool
	most      int
	nodeRead  int
	taintRead int
	noTaints  bool // no Config.Taints
	// taintStale: the Node of an address in it shows the taints of what
	// the machine stored before, and its labels as stale says.
	taintStale map[string]bool
}

func newExt() *ext {
	x := &ext{stale: map[string]bool{}, taintStale: map[string]bool{}, nodeAt: map[string]time.Time{}, active: map[string]bool{}}
	x.cond = sync.NewCond(&x.mu)
	return x
}

type xfake struct{ *fake }

// metaOf are the node labels and annotations a configuration gives, from
// the machine configuration and the KubeNodeConfig document.
func metaOf(t *testing.T, raw []byte) (labels, annotations map[string]string) {
	labels, annotations = map[string]string{}, map[string]string{}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var doc struct {
			Kind        string            `yaml:"kind"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
			Machine     struct {
				NodeLabels      map[string]string `yaml:"nodeLabels"`
				NodeAnnotations map[string]string `yaml:"nodeAnnotations"`
			} `yaml:"machine"`
		}
		if err := dec.Decode(&doc); err != nil {
			return labels, annotations
		}
		for k, v := range doc.Machine.NodeLabels {
			labels[k] = v
		}
		for k, v := range doc.Machine.NodeAnnotations {
			annotations[k] = v
		}
		if doc.Kind == "KubeNodeConfig" {
			for k, v := range doc.Labels {
				labels[k] = v
			}
			for k, v := range doc.Annotations {
				annotations[k] = v
			}
		}
	}
}

func (f *xfake) NodeMeta(_ context.Context, a string) (map[string]string, map[string]string, error) {
	shown, ok := f.c.nodeShown(a)
	if !ok {
		return nil, nil, f.unreachable()
	}
	l, an := metaOf(f.c.t, shown)
	return l, an, nil
}

// nodeShown is the configuration whose node metadata the machine's Node
// shows: what it runs, nodeLag after its try; what it stored before, for a
// machine in stale.
func (c *cluster) nodeShown(a string) ([]byte, bool) {
	x := c.x
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[a]
	if !ok {
		return nil, false
	}
	shown := n.active
	x.mu.Lock()
	x.nodeRead++
	late := c.clock.Now().Before(x.nodeAt[a].Add(x.nodeLag))
	if x.stale[a] || late {
		shown = n.stored
	}
	x.mu.Unlock()
	return shown, true
}

// taints reads the taints of the machine's Node as Kubernetes holds them
// (Config.Taints): those of the configuration it shows.
func (c *cluster) taints(_ context.Context, a string) (map[string][]Taint, error) {
	c.x.mu.Lock()
	c.x.taintRead++
	c.x.mu.Unlock()
	shown, ok := c.nodeShown(a)
	if !ok {
		return nil, errNoNode
	}
	if c.x.taintStale[a] {
		c.mu.Lock()
		shown = c.nodes[a].stored
		c.mu.Unlock()
	}
	out := map[string][]Taint{}
	dec := yaml.NewDecoder(bytes.NewReader(shown))
	for {
		var doc struct {
			Kind    string            `yaml:"kind"`
			Taints  map[string]string `yaml:"taints"`
			Machine struct {
				NodeTaints map[string]string `yaml:"nodeTaints"`
			} `yaml:"machine"`
		}
		if err := dec.Decode(&doc); err != nil {
			return out, nil
		}
		ts := doc.Machine.NodeTaints
		if doc.Kind == "KubeNodeConfig" {
			ts = doc.Taints
		}
		for k, v := range ts {
			val, eff, found := strings.Cut(v, ":")
			if !found {
				val, eff = "", v
			}
			out[k] = append(out[k], Taint{Value: val, Effect: eff})
		}
	}
}

var errNoNode = errors.New("no such Node")

func (f *xfake) Apply(ctx context.Context, a string, cfg []byte, mode Mode, window time.Duration) error {
	x := f.c.x
	err := f.fake.Apply(ctx, a, cfg, mode, window)
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if mode != ModeTry {
		delete(x.active, a)
		return nil
	}
	x.nodeAt[a] = f.c.clock.Now()
	// A try taken back since (its window ended) is not active any more.
	f.c.mu.Lock()
	for addr := range x.active {
		if f.c.nodes[addr].tryUntil.IsZero() {
			delete(x.active, addr)
		}
	}
	f.c.mu.Unlock()
	x.active[a] = true
	x.most = max(x.most, len(x.active))
	x.arrived++
	end := 0
	for _, g := range x.groups {
		if end += g; end >= x.arrived {
			break
		}
	}
	if x.arrived > end {
		return nil
	}
	x.cond.Broadcast()
	deadline := time.Now().Add(10 * time.Second)
	go func() { time.Sleep(10 * time.Second); x.mu.Lock(); x.cond.Broadcast(); x.mu.Unlock() }()
	for x.arrived < end && time.Now().Before(deadline) {
		x.cond.Wait()
	}
	if x.arrived < end {
		f.c.t.Errorf("the tries of a batch of %d did not all come within 10 s: %d of them", end, x.arrived)
	}
	return nil
}

// engineWith is the cluster's engine with cfg changed by set.
func (c *cluster) engineWith(t *testing.T, ev Events, set func(*Config)) *Engine {
	t.Helper()
	cfg := Config{
		Open: c.open, Events: ev, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		APIAnswers: c.apiAnswers, APIServer: c, Roles: c,
		Now: c.clock.Now, Sleep: c.clock.Sleep,
	}
	set(&cfg)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// sysctl is a change of the batch tests: one that waits the settling time,
// so that the tests' times are the usual path's.
const sysctl = "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"

// long gives the tries a window an hour long: the machines of a batch
// share the test's clock, which every one of them moves.
func long(cfg *Config) { cfg.Window, cfg.RestartWindow = time.Hour, 2*time.Hour }

func batched(t *testing.T, c *cluster, b Batch, proceed func(context.Context) error) Report {
	t.Helper()
	if b.Last != nil && b.Values == nil {
		b.Values = c.sysctlValues(t)
	}
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Key = hubKey })
	return e.RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, b, proceed)
}

// workersOf is a cluster of one control plane and n workers.
func workersOf(t *testing.T, n int) *cluster {
	kinds := []string{"cp"}
	for range n {
		kinds = append(kinds, "worker")
	}
	return newCluster(t, "1.13", kinds...)
}

// hosts are the hostnames of the machines of a report in a state.
func hosts(c *cluster, r Report, s State, why Reason) []string {
	var out []string
	for _, m := range r.Machines {
		if m.State == s && m.Reason == why {
			out = append(out, c.nodes[m.Machine].hostname)
		}
	}
	sort.Strings(out)
	return out
}

// The size of a batch: a count, or a percentage of the chosen workers
// rounded up, never 0, never above 50; anything out of bounds is one.
func TestTheSizeOfABatch(t *testing.T) {
	for _, tc := range []struct {
		b       Batch
		workers int
		want    int
	}{
		{Batch{}, 10, 1},
		{Batch{Count: 5}, 10, 5},
		{Batch{Count: 5}, 2, 5},
		{Batch{Count: 50}, 500, 50},
		{Batch{Percent: 10}, 3, 1},
		{Batch{Percent: 10}, 25, 3},
		{Batch{Percent: 10}, 0, 1},
		{Batch{Percent: 1}, 1, 1},
		{Batch{Percent: 50}, 200, 50},
		{Batch{Percent: 50}, 7, 4},
		{Batch{Count: 51}, 100, 1},
		{Batch{Percent: 51}, 100, 1},
		{Batch{Count: -1}, 100, 1},
		{Batch{Count: 2, Percent: 10}, 100, 1},
	} {
		if got := tc.b.size(tc.workers); got != tc.want {
			t.Errorf("%+v of %d workers is %d machines, want %d", tc.b, tc.workers, got, tc.want)
		}
	}
}

// The first machine alone, every control plane alone, the first worker
// alone, then the workers in batches: proceed is asked before each, the
// control planes are gated before each, and the tries of a batch are
// active at once and never more.
func TestWorkersGoInBatchesAfterTheFirst(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 1, 1, 3, 3, 1}
	var bounds []int
	proceed := func(context.Context) error {
		c.mu.Lock()
		bounds = append(bounds, len(c.applies))
		c.mu.Unlock()
		return nil
	}
	r := batched(t, c, Batch{Count: 3}, proceed)
	if got := hosts(c, r, Confirmed, ""); len(got) != 10 {
		t.Fatalf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	// Two applies per machine: the batches begin after 1, 1, 1, 3, 3 machines.
	if want := []int{0, 2, 4, 6, 12, 18}; !slices.Equal(bounds, want) {
		t.Errorf("proceed was asked after %v applies, want %v", bounds, want)
	}
	if c.x.most != 3 {
		t.Errorf("at most %d tries were active at once, want 3", c.x.most)
	}
	// Every machine's own log, in order, whole.
	for _, m := range r.Machines {
		wantLog(t, c, r, c.nodes[m.Machine].hostname, "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
			"sentTry done 3600s", "settled done 80s", "checksAfter done", "kept done")
	}
}

// A percentage of the chosen workers: 10 % of 12 is two at a time.
func TestAPercentageOfTheWorkers(t *testing.T) {
	c := workersOf(t, 12)
	c.x = newExt()
	c.x.groups = []int{1, 1, 2, 2, 2, 2, 2, 1}
	r := batched(t, c, Batch{Percent: 10}, nil)
	if got := hosts(c, r, Confirmed, ""); len(got) != 13 {
		t.Fatalf("confirmed: %v", got)
	}
	if c.x.most != 2 {
		t.Errorf("at most %d tries were active at once, want 2", c.x.most)
	}
}

// A machine of the second batch that fails: the rest of its batch ends on
// its own path (confirmed), every later batch is not touched. (The machine
// is refused, so that its batch ends soon: a gate that fails waits out its
// window on the clock the batch shares.)
func TestAFailureInABatchStopsTheLaterBatches(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.byHost("worker-c").lockAnswers = DefaultLockRetries + 1
	r := batched(t, c, Batch{Count: 3}, nil)
	if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-a", "worker-b", "worker-d"}) {
		t.Errorf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if got := hosts(c, r, Refused, ReasonLocked); !slices.Equal(got, []string{"worker-c"}) {
		t.Errorf("refused: %v", got)
	}
	if got := hosts(c, r, Skipped, ReasonHalted); !slices.Equal(got, []string{"worker-e", "worker-f", "worker-g"}) {
		t.Errorf("skipped: %v", got)
	}
	for _, a := range c.applies {
		if h := c.nodes[strings.Fields(a)[0]].hostname; h >= "worker-e" {
			t.Errorf("a machine of a later batch was applied: %s", a)
		}
	}
}

// A call-off during a batch: its machines end on their own path, and no
// later batch begins.
func TestACallOffStopsAtTheNextBatch(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	ctx, cancel := context.WithCancel(context.Background())
	// The third apply is the first try of the second batch.
	c.cancel, c.cancelAt = cancel, 3
	e := c.engineWith(t, &events{}, long)
	r := e.RunBatched(ctx, []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{Count: 3}, nil)
	if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-a"}) {
		t.Errorf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if got := hosts(c, r, Skipped, ReasonCanceled); !slices.Equal(got, []string{"worker-e", "worker-f", "worker-g"}) {
		t.Errorf("skipped: %v; the rollout: %v", got, outcome(c, r))
	}
	for _, h := range []string{"worker-b", "worker-c", "worker-d"} {
		if m := machineOf(t, c, r, h); (m.State != RolledBack && m.State != Refused) || m.Reason != ReasonCanceled {
			t.Errorf("%s ended %s %s, want ended on its own path by the call-off", h, m.State, m.Reason)
		}
	}
	for _, a := range c.applies {
		if h := c.nodes[strings.Fields(a)[0]].hostname; h >= "worker-e" {
			t.Errorf("a machine of a later batch was applied: %s", a)
		}
	}
}

// Each machine of a batch reads the workers of the batch before again,
// after its own gates: one that turned unhealthy keeps every machine of the
// batch from being kept.
func TestThePreviousBatchIsGatedAgain(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 3, 3}
	n := c.byHost("worker-c")
	n.sickAfterKeep, n.sickKeepAfter = true, time.Minute
	r := batched(t, c, Batch{Count: 3}, nil)
	if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-a", "worker-b", "worker-c", "worker-d"}) {
		t.Errorf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if got := hosts(c, r, RolledBack, ReasonPrevious); !slices.Equal(got, []string{"worker-e", "worker-f", "worker-g"}) {
		t.Errorf("rolled back for the batch before: %v; the rollout: %v", got, outcome(c, r))
	}
}

// Control planes go one at a time whatever the batch, each after every
// control plane passed its gates.
func TestControlPlanesGoAloneInABatchedRollout(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "cp", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 1, 1, 1, 1}
	r := batched(t, c, Batch{Count: 50}, nil)
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b confirmed", "cp-c confirmed", "worker-d confirmed", "worker-e confirmed")
	if c.x.most != 1 {
		t.Errorf("%d tries were active at once, want one", c.x.most)
	}
}

// The control planes are gated before each batch: one that is not healthy
// stops the workers.
func TestTheControlPlanesAreGatedBeforeEachBatch(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 1, 2, 2}
	cp := c.byHost("cp-a")
	// Unhealthy a minute after it was kept: after the gate before the
	// first worker, before the gate of the first batch.
	cp.sickAfterKeep, cp.sickKeepAfter = true, time.Minute
	r := batched(t, c, Batch{Count: 2}, nil)
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed", "worker-c skipped controlPlanesUnhealthy", "worker-d skipped controlPlanesUnhealthy",
		"worker-e skipped controlPlanesUnhealthy", "worker-f skipped controlPlanesUnhealthy")
}

// A call-off that lands as the last machine of a batch is kept: the batch
// ends confirmed, and no later batch begins.
func TestACallOffAfterABatchBeginsNoOther(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker", "worker", "worker", "worker", "worker")
	c.x = newExt()
	c.x.groups = []int{1, 3, 3}
	ctx, cancel := context.WithCancel(context.Background())
	// Applies 1 and 2 are the first worker's; 3 to 5 the tries of the
	// second batch (held together), 6 to 8 their keeps: the last keep.
	c.cancel, c.cancelAt = cancel, 8
	e := c.engineWith(t, &events{}, long)
	r := e.RunBatched(ctx, []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{Count: 3}, nil)
	if got := hosts(c, r, Skipped, ReasonCanceled); !slices.Equal(got, []string{"worker-e", "worker-f", "worker-g"}) {
		t.Errorf("skipped: %v; the rollout: %v", got, outcome(c, r))
	}
	for _, a := range c.applies {
		if h := c.nodes[strings.Fields(a)[0]].hostname; h >= "worker-e" {
			t.Errorf("a machine of a later batch was applied: %s", a)
		}
	}
}
