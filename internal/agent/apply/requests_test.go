package apply

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A second Apply while one runs is refused busy before it touches the
// relay: the first run's progress still reaches its own caller.
func TestASecondApplyDoesNotTakeTheFirstsProgress(t *testing.T) {
	r := &Requests{relay: &relay{inner: &events{}, now: time.Now}}
	first := 0
	r.relay.begin(func([]linkclient.MachineStep) { first++ })
	r.one.Lock()
	machines, refused := r.Apply(context.Background(), linkclient.Intent{Patches: "machine: {}"}, nil, func([]linkclient.MachineStep) { t.Error("the second run's progress was told") }, nil)
	r.one.Unlock()
	if refused != string(ReasonBusy) || machines != nil {
		t.Errorf("a second Apply: %v %q", machines, refused)
	}
	if err := r.relay.Record(context.Background(), Step{Machine: "10.0.0.2", State: Applying}); err != nil {
		t.Fatal(err)
	}
	if first != 1 {
		t.Errorf("the first run's progress was told %d times", first)
	}
}

// A step whose Event was not written is told to the run all the same, so
// that a machine's end reaches the hub; a try the failed Event keeps from
// being sent is not told.
func TestTheRunIsToldAStepWhoseEventFailed(t *testing.T) {
	r := &relay{inner: &events{fail: true}, now: time.Now}
	var told []linkclient.MachineStep
	r.begin(func(ms []linkclient.MachineStep) { told = ms })
	if err := r.Record(context.Background(), Step{Machine: "10.0.0.2", State: Applying}); err == nil {
		t.Fatal("the failed Event was not said")
	}
	if told != nil {
		t.Errorf("a try that is not sent was told: %+v", told)
	}
	if err := r.Record(context.Background(), Step{Machine: "10.0.0.2", State: Confirmed}); err == nil {
		t.Fatal("the failed Event was not said")
	}
	if len(told) != 1 || told[0].State != string(Confirmed) {
		t.Errorf("the end of a machine whose Event failed was not told: %+v", told)
	}
}

// planning is events that is also a Planner: it keeps each list it is
// told, and how many steps had been recorded when it was told.
type planning struct {
	events
	planned [][]Step
	after   []int
}

func (p *planning) Planned(ms []Step) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.planned = append(p.planned, ms)
	p.after = append(p.after, len(p.steps))
}

// The rollout's machines are told once, before any is changed: the
// control planes first, then the workers, in the order the engine takes
// them, each pending.
func TestTheRolloutIsToldWholeBeforeItBegins(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "cp", "worker", "cp", "worker")
	ev := &planning{}
	e := c.engineWith(t, ev, long)
	// One at a time, so that the order taken is the order of the steps.
	r := e.rollout(context.Background(), parts(t, "1.13", sysctl), nil, Batch{}, nil)
	if got := hosts(c, r, Confirmed, ""); len(got) != 5 {
		t.Fatalf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if len(ev.planned) != 1 {
		t.Fatalf("told the plan %d times", len(ev.planned))
	}
	for _, s := range ev.steps[:ev.after[0]] {
		if s.State != Pending {
			t.Errorf("a machine was %s before the plan was told: %+v", s.State, s)
		}
	}
	var order []string
	for _, s := range ev.planned[0] {
		if s.State != Pending {
			t.Errorf("a planned machine is %s", s.State)
		}
		order = append(order, c.nodes[s.Machine].hostname)
	}
	var taken []string
	for _, s := range ev.steps {
		if s.State == Applying {
			taken = append(taken, c.nodes[s.Machine].hostname)
		}
	}
	if !slices.Equal(order, taken) {
		t.Errorf("planned %v, taken %v", order, taken)
	}
	for i, s := range ev.planned[0] {
		if s.ControlPlane != (i < 2) {
			t.Errorf("the plan %v does not put the two control planes first", order)
		}
	}
}

// The relay lists a planned machine once, pending, with no start; its
// first step keeps its place and gives it a start.
func TestThePlanIsListedAndThenFilledIn(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	r := &relay{inner: &events{}, now: func() time.Time { return now }}
	var told []linkclient.MachineStep
	r.begin(func(ms []linkclient.MachineStep) { told = ms })
	r.Planned([]Step{{Machine: "10.0.0.1", ControlPlane: true, State: Pending}, {Machine: "10.0.0.2", State: Pending}, {Machine: "10.0.0.3", State: Pending}})
	if len(told) != 3 || told[0].Machine != "10.0.0.1" || told[2].State != string(Pending) || !told[1].Started.IsZero() {
		t.Fatalf("the plan: %+v", told)
	}
	if err := r.Record(context.Background(), Step{Machine: "10.0.0.2", State: Applying}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 3 || told[1].State != string(Applying) || !told[1].Started.Equal(now) || !told[2].Started.IsZero() {
		t.Errorf("after the second machine's first step: %+v", told)
	}
	r.Planned([]Step{{Machine: "10.0.0.2", State: Pending}})
	if len(told) != 3 || told[1].State != string(Applying) {
		t.Errorf("a machine told again by a plan lost its state or was listed twice: %+v", told)
	}
}

// Through the requests' own wiring (NewRequests, as the manage agent builds
// it): the first progress the run is told is the whole rollout, pending.
// A wrapper of the Events that is no Planner would turn this red.
func TestARequestTellsItsWholeRolloutFirst(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	cfg := Config{
		Open: c.open, Events: &events{}, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		APIAnswers: c.apiAnswers, APIServer: c, Roles: c,
		Now: c.clock.Now, Sleep: c.clock.Sleep,
	}
	long(&cfg)
	r, err := NewRequests(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var first []linkclient.MachineStep
	progress := func(ms []linkclient.MachineStep) {
		if first == nil {
			first = ms
		}
	}
	ms, refused := r.ApplyBatched(context.Background(), linkclient.Intent{Contract: "1.13", Patches: sysctl}, nil, 0, 0, nil, c.shown(parts(t, "1.13", sysctl)), nil, progress, nil)
	if refused != "" || len(ms) != 3 {
		t.Fatalf("the run: %q %+v", refused, ms)
	}
	if len(first) != 3 || !first[0].ControlPlane {
		t.Fatalf("the first progress: %+v", first)
	}
	for _, m := range first {
		if m.State != string(Pending) || !m.Started.IsZero() {
			t.Errorf("a machine of the first progress is %s, started %v", m.State, m.Started)
		}
	}
}

// An intent this agent cannot take reaches no machine: of a contract it
// makes no base for, or with a text its own checks refuse.
func TestAnIntentRefusedReachesNoMachine(t *testing.T) {
	r := &Requests{relay: &relay{inner: &events{}, now: time.Now}}
	for name, in := range map[string]linkclient.Intent{
		"no contract":           {Version: 1, Patches: sysctl},
		"a later contract":      {Version: 1, Contract: "1.99", Patches: sysctl},
		"a secret in the text":  {Version: 1, Contract: "1.13", Patches: "machine:\n  token: abcdef.0123456789abcdef\n"},
		"a secret in its layer": {Version: 1, Contract: "1.13", Layers: []linkclient.Layer{{ID: "l1", Rank: linkclient.RankRole, Role: "worker", Patches: "machine:\n  token: abcdef.0123456789abcdef\n"}}},
	} {
		machines, refused := r.Apply(context.Background(), in, nil, func([]linkclient.MachineStep) { t.Errorf("%s: progress of a refused intent was told", name) }, nil)
		if refused != refusedIntentUnreadable || machines != nil {
			t.Errorf("%s: %v %q", name, machines, refused)
		}
	}
}

// Without what the request was judged on no machine is changed; one
// changed since its comparison is refused and the rollout stops there;
// bound to what each holds, the machines the layer reaches run the text,
// and nothing else of them changes.
func TestARolloutIsBoundToWhatEachMachineWasJudgedOn(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	worker := c.byHost("worker-b")
	parts, err := compare.Parts(linkclient.Intent{Contract: "1.13", Version: 3, Digest: "sha256:" + strings.Repeat("0", 64),
		Layers: []linkclient.Layer{{ID: "workers", Rank: linkclient.RankRole, Role: "worker", Patches: sysctl}}})
	if err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for a, n := range c.nodes {
		before[a] = n.stored
	}
	shown := c.shown(parts)
	e := c.engineWith(t, &events{}, long)
	r := e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words}, nil)
	if got := hosts(c, r, Confirmed, ""); len(got) != 0 {
		t.Fatalf("confirmed without what the request was judged on: %v", got)
	}
	stale := maps.Clone(shown)
	stale[worker.addr] = intent.ShownDigest(nil)
	r = e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words, Shown: stale}, nil)
	if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-b"}) {
		t.Fatalf("refused as changed since compared: %v; the rollout: %v", got, outcome(c, r))
	}
	if !bytes.Equal(worker.stored, before[worker.addr]) {
		t.Fatal("a machine changed since its comparison was changed")
	}
	r = e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words, Shown: shown}, nil)
	wantOutcome(t, c, r, "cp-a refused noChange", "worker-b confirmed", "worker-c confirmed")
	for _, h := range []string{"worker-b", "worker-c"} {
		n := c.byHost(h)
		if ch := changedKeys(t, before[n.addr], n.stored); len(ch) != 1 || !strings.Contains(ch[0], "somaxconn") {
			t.Errorf("%s: the apply changed %q, want the one sysctl", h, ch)
		}
	}
	if cp := c.byHost("cp-a"); !bytes.Equal(cp.stored, before[cp.addr]) {
		t.Error("the control plane, which the layer does not reach, was changed")
	}
}
