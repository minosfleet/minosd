package apply

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Requests runs the apply requests the hub offers with one engine: each
// machine gets the text and the layers of the intent that reach it, and
// every step of a machine is
// told as it happens. It is the agent loop's Applier (package run), built
// only in the manage build.
type Requests struct {
	engine *Engine
	relay  *relay
	// one holds a run: a second Apply while one runs is refused before it
	// touches the relay of the first.
	one sync.Mutex
}

// refusedIntentUnreadable is why a run reaches no machine when the text's
// leaves, or a layer's, cannot be read: a word of the hub's closed list.
const refusedIntentUnreadable = "intentUnreadable"

// NewRequests makes the engine of cfg, with its Events also telling the
// run in progress of each step.
func NewRequests(cfg Config) (*Requests, error) {
	if cfg.Events == nil {
		return nil, errors.New("apply: requests need an Event recorder")
	}
	r := &relay{inner: cfg.Events, now: cfg.Now}
	if r.now == nil {
		r.now = time.Now
	}
	cfg.Events = r
	cfg.Steps = r.note
	e, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return &Requests{engine: e, relay: r}, nil
}

// Apply runs one request: the intent, its text and its layers, on the
// machines of the cluster, or on the chosen ones when chosen is not empty,
// each machine on the parts that reach it. Nothing of
// the text or of a configuration is in what it returns: machines and words
// of closed lists.
func (r *Requests) Apply(ctx context.Context, in linkclient.Intent, chosen []string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	return r.ApplyBatched(ctx, in, chosen, 0, 0, nil, nil, nil, nil, progress, proceed)
}

// ApplyBatched is Apply with the workers after the first in batches of
// count machines or of percent of the chosen workers (Batch); both 0 is one
// at a time. ack are the warnings the request acknowledged; shown, for an
// intent of the whole form, what it was judged on (Batch.Shown); reads,
// for a request bound to a config import, the reads it was made after
// (Batch.Reads); values, the values its machines were compared with
// (Batch.Values).
func (r *Requests) ApplyBatched(ctx context.Context, in linkclient.Intent, chosen []string, count, percent int, ack []livelist.Word, shown, reads, values map[string]string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	return r.ApplyTakeover(ctx, in, chosen, count, percent, ack, shown, reads, values, nil, progress, proceed)
}

// ApplyTakeover is ApplyBatched for a request taken over from an earlier
// session, which is gone: last is the last report of its machines the hub
// took. What it says ended is kept with its log, a machine it shows
// applying is judged from what it holds now (Engine.adopt), the rest runs.
// With last empty it is ApplyBatched.
func (r *Requests) ApplyTakeover(ctx context.Context, in linkclient.Intent, chosen []string, count, percent int, ack []livelist.Word, shown, reads, values map[string]string, last []linkclient.MachineStep, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	if !r.one.TryLock() {
		return last, string(ReasonBusy)
	}
	defer r.one.Unlock()
	// An intent of the whole form is the machines' configuration: each
	// machine gets the rendering of the parts that reach it (BuildWhole).
	read := compare.Parts
	switch {
	case in.Whole:
		read = compare.WholeParts
	case in.Settings:
		// An intent of the settings form: each machine gets its rendering
		// over Talos's base, built as the whole form's.
		read = compare.SettingsParts
	}
	parts, err := read(in)
	if err != nil {
		return last, refusedIntentUnreadable
	}
	r.relay.begin(progress)
	defer r.relay.finish()
	r.relay.seed(last)
	rep := r.engine.RunBatched(ctx, parts, chosen, Batch{Count: count, Percent: percent, Acknowledged: ack, Shown: shown, Reads: reads, Values: values, Last: fromLink(last), Members: in.Members}, proceed)
	if rep.Refused != "" {
		return last, string(rep.Refused)
	}
	out := make([]linkclient.MachineStep, 0, len(rep.Machines))
	for _, m := range rep.Machines {
		out = append(out, linkclient.MachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane, State: string(m.State),
			Reason: string(m.Reason), Started: m.Started, Ended: m.Ended, Steps: toLink(m.Steps), StepsLeftOut: m.StepsLeftOut})
	}
	return out, ""
}

// relay records each step with the engine's own recorder and tells the run
// in progress of it. A step is recorded whatever becomes of the telling.
type relay struct {
	inner Events
	now   func() time.Time

	mu       sync.Mutex
	progress func([]linkclient.MachineStep)
	machines []linkclient.MachineStep
	// logs are the machines' logs as the engine last gave them, also of
	// machines the run does not name yet: a machine is named from its
	// first state or from the plan (Planned).
	logs map[string]machineLog
}

func (r *relay) begin(progress func([]linkclient.MachineStep)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress, r.machines, r.logs = progress, nil, map[string]machineLog{}
}

func (r *relay) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress, r.machines, r.logs = nil, nil, nil
}

// note takes a machine's log and tells the run, when the run names the
// machine already.
func (r *relay) note(machine string, steps []LogStep, leftOut int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progress == nil {
		return
	}
	r.logs[machine] = machineLog{steps: steps, leftOut: leftOut}
	for i := range r.machines {
		if r.machines[i].Machine == machine {
			r.machines[i].Steps, r.machines[i].StepsLeftOut = toLink(steps), leftOut
			r.send()
			return
		}
	}
}

// seed starts the run's machines with a takeover's last report, so that
// every report of the run carries what the earlier session did.
func (r *relay) seed(last []linkclient.MachineStep) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range last {
		m.Steps = slices.Clone(m.Steps)
		r.machines = append(r.machines, m)
		r.logs[m.Machine] = machineLog{steps: fromLinkSteps(m.Steps), leftOut: m.StepsLeftOut}
	}
}

// fromLink is a takeover's last report in the engine's terms.
func fromLink(last []linkclient.MachineStep) []MachineResult {
	if len(last) == 0 {
		return nil
	}
	out := make([]MachineResult, 0, len(last))
	for _, m := range last {
		out = append(out, MachineResult{Machine: m.Machine, ControlPlane: m.ControlPlane, State: State(m.State), Reason: Reason(m.Reason),
			Started: m.Started, Ended: m.Ended, Steps: fromLinkSteps(m.Steps), StepsLeftOut: m.StepsLeftOut})
	}
	return out
}

// fromLinkSteps is a machine's log in the engine's terms.
func fromLinkSteps(in []linkclient.ApplyLogStep) []LogStep {
	if len(in) == 0 {
		return nil
	}
	out := make([]LogStep, 0, len(in))
	for _, s := range in {
		ls := LogStep{Kind: StepKind(s.Step), Outcome: Outcome(s.Outcome), At: s.At, Reason: Reason(s.Reason), Gate: Gate(s.Gate),
			GateMachine: s.GateMachine, Seconds: s.Seconds, PathsLeftOut: s.PathsLeftOut}
		for _, p := range s.Paths {
			ls.Paths = append(ls.Paths, PathName{Document: p.Document, Path: p.Path})
		}
		out = append(out, ls)
	}
	return out
}

// send gives the run a copy of the machines. r.mu is held.
func (r *relay) send() {
	out := make([]linkclient.MachineStep, len(r.machines))
	copy(out, r.machines)
	r.progress(out)
}

// Record writes the step's Event and then tells the run: the engine reads
// a failed Event before a try as a reason not to try.
func (r *relay) Record(ctx context.Context, s Step) error {
	err := r.inner.Record(ctx, s)
	// The run is told of the step also when its Event was not written; not
	// of a try that the failed Event keeps from being sent.
	if err == nil || s.State != Applying {
		r.tell(s)
	}
	return err
}

// Planned lists the rollout's machines, Pending, before any is changed,
// and tells the run. A machine is listed once: one already told keeps its
// place and state. Its start is not set here: it is the time of its first
// step.
func (r *relay) Planned(machines []Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progress == nil {
		return
	}
	for _, s := range machines {
		if !slices.ContainsFunc(r.machines, func(m linkclient.MachineStep) bool { return m.Machine == s.Machine }) {
			r.machines = append(r.machines, linkclient.MachineStep{Machine: s.Machine, ControlPlane: s.ControlPlane, State: string(Pending)})
		}
	}
	r.send()
}

// tell gives the run in progress the step.
func (r *relay) tell(s Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progress == nil {
		return
	}
	now := r.now()
	i := -1
	for j := range r.machines {
		if r.machines[j].Machine == s.Machine {
			i = j
		}
	}
	if i < 0 {
		r.machines = append(r.machines, linkclient.MachineStep{Machine: s.Machine, ControlPlane: s.ControlPlane, Started: now})
		i = len(r.machines) - 1
	}
	m := &r.machines[i]
	if m.Started.IsZero() {
		m.Started = now // a machine listed by the plan starts at its first step
	}
	m.State, m.Reason = string(s.State), string(s.Reason)
	if s.State != Pending && s.State != Applying {
		m.Ended = now
	}
	if l, ok := r.logs[s.Machine]; ok {
		m.Steps, m.StepsLeftOut = toLink(l.steps), l.leftOut
	}
	r.send()
}
