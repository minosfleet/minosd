package apply

import (
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The apply log: for each machine of a rollout, the engine's own steps in
// the order they happened, each a word of a closed list with its outcome
// and its time, and where it applies: the intent's paths the change
// touched, and for a failed check the gate that failed and the machine it
// read. Every word is the engine's; nothing in a step comes from Talos,
// from Kubernetes or from a configuration, except the paths, which are the
// intent's own (Document and Path as the hub's API names them, as the
// comparison reports already send them). Talos's own text stays in the
// agent's log in the cluster.

// StepKind is one step of a machine.
type StepKind string

const (
	// StepPlanned: the machine was judged before any machine was changed:
	// what reaches it, its configuration read and the change built.
	StepPlanned StepKind = "planned"
	// StepChecksBefore: the gates read before the machine was begun.
	StepChecksBefore StepKind = "checksBefore"
	// StepReadConfig: the machine's active configuration read, with no
	// try pending on it, and its Talos version.
	StepReadConfig StepKind = "readConfig"
	// StepBuilt: the change built on that configuration; Paths are the
	// intent's paths it changes.
	StepBuilt StepKind = "built"
	// StepReadAgain: the controller manager's periods read on every
	// control plane, and the machine's configuration read again, unchanged.
	StepReadAgain StepKind = "readAgain"
	// StepSentTry: the change sent in Talos's try mode; Seconds is its
	// window.
	StepSentTry StepKind = "sentTry"
	// StepSettled: the wait after the try before the first gate; Seconds
	// is its length.
	StepSettled StepKind = "settled"
	// StepNodeShows: instead of the settling time, for a change of node
	// labels, annotations and taints only, the wait until the machine's Node shows
	// it; Seconds is how long after the try it was seen, or given up.
	StepNodeShows StepKind = "nodeShows"
	// StepChecksAfter: the gates after the try, and the worker changed
	// before read again.
	StepChecksAfter StepKind = "checksAfter"
	// StepKept: the change applied to be kept, and read back equal.
	StepKept StepKind = "kept"
	// StepRolledBack: the machine was read until it held its configuration
	// from before (done) or the engine gave up (failed).
	StepRolledBack StepKind = "rolledBack"
)

// Outcome is how a step ended.
type Outcome string

const (
	OutcomeDone    Outcome = "done"
	OutcomeFailed  Outcome = "failed"
	OutcomeSkipped Outcome = "skipped"
)

// Gate is the check of a machine that did not pass.
type Gate string

const (
	// GateUnreachable: the machine did not answer a read.
	GateUnreachable Gate = "machineUnreachable"
	// GateNotRunning: Talos says the machine is not in its running stage.
	GateNotRunning Gate = "machineNotRunning"
	// GateNotReady: Talos says the machine is not ready, for a condition
	// other than its Kubernetes node.
	GateNotReady Gate = "machineNotReady"
	// GateKubeletNotReady: Talos says the machine's Kubernetes node is not
	// Ready.
	GateKubeletNotReady Gate = "kubeletNotReady"
	// GateKubeletUnhealthy: the kubelet service is not running healthy.
	GateKubeletUnhealthy Gate = "kubeletUnhealthy"
	// GateEtcdUnhealthy: the etcd service is not running healthy.
	GateEtcdUnhealthy Gate = "etcdUnhealthy"
	// GateEtcdMembers: etcd's member list is not one member per control
	// plane, none a learner.
	GateEtcdMembers Gate = "etcdMembersWrong"
	// GateEtcdMember: a member asked for its status has an error, no
	// leader or an alarm; GateMachine is that member's machine.
	GateEtcdMember Gate = "etcdMemberUnhealthy"
	// GateAPIServer: the API server's static pod is not Ready, or the API
	// server does not answer 200 to /readyz at the machine's address (its
	// Node not a control plane's included).
	GateAPIServer Gate = "apiServerNotReady"
	// GatePodNotRestarted: a static pod the change restarts shows no
	// Ready status newer than before the try.
	GatePodNotRestarted Gate = "staticPodNotRestarted"
	// GateAPIRefused: the Kubernetes API did not answer the agent's own
	// account.
	GateAPIRefused Gate = "kubernetesApiRefused"
	// GateNodeNotShown: the machine's Node did not show the change of its
	// labels, annotations or taints within the wait.
	GateNodeNotShown Gate = "nodeNotShown"
	// GateNewConnection: a new connection to the machine's Talos API or
	// kubelet port was refused or timed out, though one opened before the
	// try: a firewall that keeps open connections and refuses new ones
	// passes every other gate (a stand saw it).
	GateNewConnection Gate = "newConnectionRefused"
	// GateMachinesNotListed: the agent no longer lists every machine it
	// listed when the rollout began, or cannot list them: a change after
	// which the agent cannot see the cluster leaves the hub blind and the
	// console unable to repair it.
	GateMachinesNotListed Gate = "machinesNotListed"
)

// kubeletCondition is the name of Talos's unmet condition for the
// machine's Kubernetes node.
const kubeletCondition = "nodeReady"

// Bounds of the log.
const (
	// MaxSteps is the most steps kept of one machine; past it, the last
	// one is replaced by the newer and counted in StepsLeftOut, so that
	// the step a machine ended with is always there.
	MaxSteps = 16
	// MaxStepPaths is the most paths a step names; the rest are counted.
	MaxStepPaths = 16
	// MaxPathBytes is the most bytes of the paths of one rollout, every
	// machine's together; past it, a step names no more and counts them.
	MaxPathBytes = 128 << 10
)

// PathName is one field path of the intent, as the hub's API names it.
type PathName struct {
	Document, Path string
}

// LogStep is one step of a machine.
type LogStep struct {
	Kind    StepKind
	Outcome Outcome
	At      time.Time
	// Reason, when set, is the engine's reason for the step's outcome.
	Reason Reason
	// Gate and GateMachine: for a failed check, the gate and the address of
	// the machine it read.
	Gate        Gate
	GateMachine string
	// Seconds: the try's window (sentTry), the wait (settled), how long
	// after the try the Node showed the change or was given up (nodeShows).
	Seconds int
	// Paths, PathsLeftOut: for built, the intent's paths the change
	// touches, and how many more there are.
	Paths        []PathName
	PathsLeftOut int
}

// stepLog is the log of one rollout.
type stepLog struct {
	mu        sync.Mutex
	machines  map[string]*machineLog
	pathBytes int
	// tell, when not nil, is given a machine's log each time it grows.
	tell func(machine string, steps []LogStep, leftOut int)
}

type machineLog struct {
	steps   []LogStep
	leftOut int
}

func newStepLog(tell func(string, []LogStep, int)) *stepLog {
	return &stepLog{machines: map[string]*machineLog{}, tell: tell}
}

// add records a step of a machine, within the bounds.
func (l *stepLog) add(machine string, s LogStep) {
	if l == nil {
		return
	}
	l.mu.Lock()
	m, ok := l.machines[machine]
	if !ok {
		m = &machineLog{}
		l.machines[machine] = m
	}
	if len(s.Paths) > MaxStepPaths {
		s.PathsLeftOut += len(s.Paths) - MaxStepPaths
		s.Paths = s.Paths[:MaxStepPaths]
	}
	kept := s.Paths[:0:0]
	for i, p := range s.Paths {
		n := len(p.Document) + len(p.Path)
		if l.pathBytes+n > MaxPathBytes {
			s.PathsLeftOut += len(s.Paths) - i
			break
		}
		l.pathBytes += n
		kept = append(kept, p)
	}
	s.Paths = kept
	if len(m.steps) < MaxSteps {
		m.steps = append(m.steps, s)
	} else {
		m.steps[len(m.steps)-1] = s
		m.leftOut++
	}
	steps, left := cloneSteps(m.steps), m.leftOut
	tell := l.tell
	l.mu.Unlock()
	if tell != nil {
		tell(machine, steps, left)
	}
}

// seed starts a machine's log with steps of an earlier run (a takeover's
// last report), within the bounds.
func (l *stepLog) seed(machine string, steps []LogStep, leftOut int) {
	if l == nil || len(steps) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := cloneSteps(steps)
	if len(kept) > MaxSteps {
		leftOut += len(kept) - MaxSteps
		kept = append(kept[:MaxSteps-1], kept[len(kept)-1])
	}
	for _, s := range kept {
		for _, p := range s.Paths {
			l.pathBytes += len(p.Document) + len(p.Path)
		}
	}
	l.machines[machine] = &machineLog{steps: kept, leftOut: leftOut}
}

// of is a machine's log.
func (l *stepLog) of(machine string) ([]LogStep, int) {
	if l == nil {
		return nil, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m, ok := l.machines[machine]
	if !ok {
		return nil, 0
	}
	return cloneSteps(m.steps), m.leftOut
}

func cloneSteps(in []LogStep) []LogStep {
	if in == nil {
		return nil
	}
	out := make([]LogStep, len(in))
	for i, s := range in {
		out[i] = s
		out[i].Paths = append([]PathName(nil), s.Paths...)
	}
	return out
}

// touched is the intent's paths, of the leaves that reach a machine, whose
// value the machine's configuration does not hold now: the paths a change
// built on it touches. The comparison decides; when it cannot, every
// leaf's path is named. Only the leaves' own paths come back, never
// anything of the configuration.
func touched(raw []byte, tag string, leaves []intent.Leaf) []PathName {
	res, err := compare.Machine(raw, tag, leaves)
	out := make([]PathName, 0, len(leaves))
	if err != nil || len(res) != len(leaves) {
		for _, l := range leaves {
			out = append(out, PathName{Document: l.Document, Path: l.Path.Path})
		}
		return out
	}
	for i, r := range res {
		if r.State != linkclient.Matches {
			out = append(out, PathName{Document: leaves[i].Document, Path: leaves[i].Path.Path})
		}
	}
	return out
}

// toLink is a machine's log in the link's terms.
func toLink(steps []LogStep) []linkclient.ApplyLogStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]linkclient.ApplyLogStep, 0, len(steps))
	for _, s := range steps {
		ls := linkclient.ApplyLogStep{Step: string(s.Kind), Outcome: string(s.Outcome), At: s.At, Reason: string(s.Reason),
			Gate: string(s.Gate), GateMachine: s.GateMachine, Seconds: s.Seconds, PathsLeftOut: s.PathsLeftOut}
		for _, p := range s.Paths {
			ls.Paths = append(ls.Paths, linkclient.ApplyLogPath{Document: p.Document, Path: p.Path})
		}
		out = append(out, ls)
	}
	return out
}
