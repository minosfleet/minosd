// Package apply is the agent's manage mode: it applies the owner's intent
// to the machines of the cluster the agent runs in, control planes one at a
// time, workers one at a time or in batches after the first (RunBatched),
// and reports each machine's outcome as a state and a reason from closed
// lists.
//
// It changes a machine through one call (Talos.Apply), and the only
// Kubernetes object it creates is an Event in the agent's namespace
// (KubeEvents); it also holds the agent update (selfupdate.go). Upgrade
// requests are run by package upgrade, not here. The agent builds it only
// in the manage mode, which the owner sets on the agent's Deployment.
//
// For each machine, control planes first and then workers, each machine of
// a batch on its own:
//
//  1. Build the configuration from the machine's active one, in memory,
//     with Talos's patcher (Build), and refuse what Build refuses.
//  2. Read the active configuration again and give up if it changed.
//  3. Apply it in TRY with a window of two and a half minutes or more
//     (the settling time below decides): Talos activates it
//     without keeping it, and takes it back when the window ends or the
//     machine restarts.
//  4. Wait the settling time, or, for a change of node labels,
//     annotations and taints only, until the machine's Node shows it
//     (nodemeta.go);
//     then wait for the gates: the machine answers, Talos says it is running and
//     ready (its kubelet's node Ready among it), and on a control plane
//     etcd is healthy with every member and the API server answers 200 to
//     /readyz at the machine's address.
//  5. Apply the same configuration in NO_REBOOT, which keeps it, and read it
//     back: it must equal, parsed, what was sent.
//
// A gate that does not pass lets the window run out; the engine then reads
// the machine until it holds its configuration from before, and stops the
// rollout. Every failure stops the rollout: the machines after it (after
// its batch) are not touched.
//
// Nothing of a configuration, of a dry run or of Talos's answers leaves
// this package: not in a log line, an Event, a result or an error.
package apply

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apigate"
	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
)

// State is where a machine is in a rollout.
type State string

const (
	// Pending: not reached yet.
	Pending State = "pending"
	// Applying: the configuration was sent in TRY; the gates are watched.
	Applying State = "applying"
	// Confirmed: kept by the machine and read back equal.
	Confirmed State = "confirmed"
	// RolledBack: the machine was seen holding its configuration from
	// before, after a TRY that was not confirmed.
	RolledBack State = "rolledBack"
	// Refused: nothing was sent to the machine.
	Refused State = "refused"
	// Skipped: not touched, because the rollout stopped before it.
	Skipped State = "skipped"
	// Failed: something was sent and the engine cannot say the machine is
	// where it should be: its configuration is neither the one confirmed
	// nor the one from before, or could not be read.
	Failed State = "failed"
	// NotChosen: not part of the rollout, which is limited to other
	// machines; the machine was not read for a change and nothing was sent
	// to it.
	NotChosen State = "notChosen"
)

// Bad says whether a state is one the owner should look at.
func (s State) Bad() bool {
	switch s {
	case Pending, Applying, Confirmed, NotChosen:
		return false
	}
	return true
}

// Title is the state with its first letter in capitals.
func (s State) Title() string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

// Reason says why a machine is in its state. Every reason is one of these
// fixed words.
type Reason string

const (
	// Refusals of the configuration (Build).
	ReasonLine          Reason = "lineNotManaged"
	ReasonUnreadable    Reason = "configUnreadable"
	ReasonTooLarge      Reason = "configTooLarge"
	ReasonRedaction     Reason = "redactionMarker"
	ReasonNotJudged     Reason = "notJudged"
	ReasonInvalid       Reason = "intentInvalid"
	ReasonNoChange      Reason = "noChange"
	ReasonNotLive       Reason = "fieldNotLive"
	ReasonLocksOut      Reason = "fieldLocksOut"
	ReasonDeniedByTalos Reason = "fieldDeniedByTalos"
	// A change carries a word (livelist.Words) the request did not
	// acknowledge.
	ReasonNotAcknowledged Reason = "warningNotAcknowledged"
	// A change sets or changes a taint of a worker, which Talos cannot
	// write (workerTaint).
	ReasonWorkerTaint Reason = "taintOnWorker"
	ReasonSecret      Reason = "secretField"
	ReasonNotMatched  Reason = "resultNotMatched"
	// A document would come or go that the
	// comparison did not name; a kept value is inside a list item the text
	// moves; the machine no longer differs as the comparison the request
	// was judged on said.
	ReasonDocumentNotShown Reason = "documentNotShown"
	ReasonKeptMoved        Reason = "keptValueMoved"
	ReasonChangedCompared  Reason = "changedSinceCompared"
	ReasonUnexpected       Reason = "unexpected"
	// Refusals before the write.
	ReasonUnreachable Reason = "unreachable"
	ReasonNotHealthy  Reason = "notHealthyBefore"
	ReasonChanged     Reason = "changedSincePatched"
	ReasonEvent       Reason = "eventNotWritten"
	ReasonLocked      Reason = "applyLocked"
	ReasonTalos       Reason = "talosRefused"
	ReasonPending     Reason = "tryPending"
	// The controller manager's grace or monitor period is longer than
	// MaxGrace.
	ReasonGraceTooLong Reason = "gracePeriodTooLong"
	// After the TRY.
	ReasonGates           Reason = "gatesFailed"
	ReasonWindow          Reason = "windowExpired"
	ReasonConfirm         Reason = "confirmFailed"
	ReasonAnswerLost      Reason = "answerLost"
	ReasonRollbackNotSeen Reason = "rollbackNotSeen"
	ReasonOverwritten     Reason = "overwritten"
	ReasonReadBack        Reason = "readBackFailed"
	// Machines not touched.
	ReasonHalted        Reason = "halted"
	ReasonCanceled      Reason = "canceled"
	ReasonControlPlanes Reason = "controlPlanesUnhealthy"
	ReasonPrevious      Reason = "previousUnhealthy"
	// The whole rollout.
	ReasonBusy    Reason = "busy"
	ReasonMembers Reason = "membersUnknown"
	ReasonTooMany Reason = "tooManyMachines"
	// A chosen machine is not a member of the cluster by that name.
	ReasonChosenGone Reason = "chosenMachineGone"
	// A layer selects machines by node labels and the machine's could not
	// be read before the rollout began.
	ReasonLabels Reason = "labelsUnknown"
)

// halts says whether a machine's outcome stops the rollout. A machine that
// already meets the intent does not; one with a pending try does
// (tryPending is checked before "no change").
func halts(r MachineResult) bool {
	return r.State != Confirmed && !(r.State == Refused && r.Reason == ReasonNoChange)
}

// MachineResult is one machine's outcome.
type MachineResult struct {
	Machine      string
	ControlPlane bool
	State        State
	Reason       Reason
	Started      time.Time
	Ended        time.Time
	// Steps are the machine's log, in order; StepsLeftOut how many were
	// left out of it past MaxSteps.
	Steps        []LogStep
	StepsLeftOut int
}

// Report is a rollout's outcome. Refused is set when the rollout was
// refused before any machine was read; Machines is then empty.
type Report struct {
	Refused  Reason
	Machines []MachineResult
}

// Config is what an Engine needs.
type Config struct {
	// Open returns the Talos API for one machine step, with a fresh read
	// of the credential the cluster renews.
	Open func(ctx context.Context) (Talos, error)
	// Events records every step.
	Events Events
	// Steps, when not nil, is given a machine's log each time it grows:
	// its steps in order, and how many were left out past MaxSteps. It
	// must be quick.
	Steps func(machine string, steps []LogStep, leftOut int)
	// Key returns the cluster's digest key, with which what the machines
	// held is kept between a comparison and an apply (Memory).
	Key func(ctx context.Context) (*observe.Key, error)
	// Memory, when not nil, is what the machines held at the last
	// comparisons the hub took: a machine of a request with no comparison of
	// its version is refused where it holds another value now. A machine is
	// forgotten before it is written to and when its step ends.
	Memory *compare.Memory
	// APIAnswers is one authenticated request to the Kubernetes API as the
	// agent's own account (it reads its own Lease): a gate, so that a
	// change that leaves the API server up but refusing the agent is not
	// kept.
	APIAnswers func(ctx context.Context) error
	// APIServer asks a control plane's API server whether it is ready: an
	// HTTPS GET of /readyz at the address the agent names the machine by
	// and the port of its configuration, as the agent's service account,
	// sent only to a certificate that chains to the cluster's CA and
	// carries the API server's subject. Never the cluster's endpoint, a
	// virtual IP or the kubernetes Service, which can reach another
	// machine's API server.
	APIServer apigate.Reader
	// Roles says whether a machine's Node carries the control-plane role,
	// a label its kubelet cannot set: the API server of a machine whose
	// Node does not is not asked, so the agent's token does not go to it.
	Roles Roles
	// Taints, when not nil, reads the taints of a machine's Node from
	// Kubernetes: a change of a taint waits until the Node shows it, as a
	// change of a label does (nodemeta.go). nil keeps the settle for it.
	Taints TaintReader
	// Dial, when not nil, opens a new TCP connection to a machine's port
	// and closes it: the gates ask it for the Talos API (50000) and the
	// kubelet (10250) of the machine changed, when it worked before the
	// try (freshPorts). nil skips the gate.
	Dial func(ctx context.Context, addr string, port int) error
	Log  *slog.Logger

	// Seams for tests; zero means the defaults below.
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Window time.Duration // the TRY window
	// The try of a change that restarts a control plane's static pod (its
	// API server, controller manager or scheduler): the pod's restart and
	// the gates after it need longer than the short window.
	RestartWindow time.Duration
	RestartSettle time.Duration
	RestartMargin time.Duration
	// Settle is the wait after the TRY before the first gate, past
	// Talos's and the kubelet's polls. It also bounds the gate before a
	// batch of workers: no reading of the control planes begins later
	// than Settle after its first, so that gate can end one reading
	// (ReadTimeout per call) past Settle; after a wait, the ask of the
	// run's term and one more reading come on top.
	Settle        time.Duration
	Poll          time.Duration // between two reads of the gates or the configuration
	Stable        int           // gates passed this many reads in a row
	Margin        time.Duration // no confirm later than this before the window ends
	RollbackWait  time.Duration // how long after the window the engine reads for the rollback
	ReadTimeout   time.Duration // one read
	ReadyzTimeout time.Duration // one read of an API server's /readyz, inside ReadTimeout
	ApplyTimeout  time.Duration // one apply
	LockRetries   int           // further tries of an apply that finds the machine locked
	LockBackoff   time.Duration // the first wait between them, doubled each time
	MaxMachines   int
	// NamesExtra says that the built step of the settings form names the
	// paths the change takes back to Talos's base, which only the machine
	// holds: only where the owner allows config imports, as the
	// comparison names them (compare.Pass.NamesExtra).
	NamesExtra bool
	// The node metadata class (nodemeta.go): the longest wait after the try
	// for the Node to show the change, and the time between two reads.
	NodeWait time.Duration
	NodePoll time.Duration
}

// The defaults.
const (
	DefaultWindow = 150 * time.Second
	// DefaultGrace is the controller manager's node-monitor-grace-period
	// when no control plane's configuration sets one: 50 s in Kubernetes
	// 1.35 to 1.37 (pkg/controller/nodelifecycle/config/v1alpha1/defaults.go).
	// A node's Ready condition read earlier than that after the try can
	// predate the try.
	DefaultGrace = 50 * time.Second
	// GraceMargin is the settling time past the grace period: one node
	// monitor period (5 s) and more.
	GraceMargin = 30 * time.Second
	// The settling time is past the grace period in effect (see grace); the
	// default is past the default grace period.
	DefaultSettle        = DefaultGrace + GraceMargin
	DefaultPoll          = 5 * time.Second
	DefaultStable        = 3
	DefaultMargin        = 30 * time.Second
	DefaultRestartWindow = 5 * time.Minute
	DefaultRestartSettle = 90 * time.Second
	DefaultRestartMargin = 60 * time.Second
	DefaultRollbackWait  = 90 * time.Second
	DefaultReadTimeout   = 10 * time.Second
	DefaultReadyzTimeout = apigate.DefaultTimeout
	DefaultApplyTimeout  = 30 * time.Second
	DefaultLockRetries   = 3
	DefaultLockBackoff   = 2 * time.Second
	DefaultMaxMachines   = 500
)

// Roles reads a machine's role from its Node.
type Roles interface {
	// ControlPlane says whether the Node whose InternalIP is addr carries
	// node-role.kubernetes.io/control-plane. No such Node, or one that
	// cannot be read, is an error.
	ControlPlane(ctx context.Context, addr string) (bool, error)
}

// Engine applies the intent to the machines of one cluster. One rollout
// runs at a time, and one apply per machine.
type Engine struct {
	cfg     Config
	running atomic.Bool
	mu      sync.Mutex
	nodes   map[string]*sync.Mutex
	// steps is the log of the rollout that runs; a rollout at a time.
	steps atomic.Pointer[stepLog]
	// ack are the words the rollout that runs acknowledged (Batch); set
	// before its first machine is judged, read by its machines only.
	ack []livelist.Word
	// shown is what the rollout that runs was judged on (Batch.Shown); set
	// and read as ack is.
	shown map[string]string
	// values is what the running request bound its machines to
	// (Batch.Values), checked with key; nil for none.
	values map[string]string
	key    *observe.Key
	// apiSaid is the last class the log said of each control plane's API
	// server, so that a gate read every few seconds logs a change, not
	// every read.
	apiSaid apigate.Said
	// sight are the addresses of every machine the rollout that runs named
	// when it began, chosen or not, and at a takeover every machine the
	// run's last report names; set before its first machine is judged,
	// read by its gates only. sightBroken says that one of them could not
	// be held as an address: every gate of the sight then fails.
	sight       []netip.Addr
	sightBroken bool
	// keyed are the machines a layer that names its machine by keys
	// reaches in the rollout that runs; at each one's turn the keys are
	// matched again on every member (keyedTargets) before its try, with
	// keyedParts. Set with sight.
	keyed        map[string]bool
	keyedTargets []target
	keyedParts   []compare.Part
	// members are the members of the intent of the rollout that runs
	// (Batch.Members), matched again on every member of the cluster
	// (keyedTargets' kin, memberTargets) right before each machine's try;
	// nil for an intent without members. Set with sight.
	members       []linkclient.Member
	memberTargets []target
	// proceed is the term of the rollout that runs (RunBatched's proceed),
	// asked again by a control plane's gate after it waited; nil for none.
	// Set and read as ack is.
	proceed func(context.Context) error
}

// note records a step of a machine in the log of the rollout that runs,
// with the time of now.
func (e *Engine) note(machine string, s LogStep) {
	s.At = e.cfg.Now()
	e.steps.Load().add(machine, s)
}

// New checks cfg and fills its defaults.
func New(cfg Config) (*Engine, error) {
	if cfg.Open == nil || cfg.Events == nil || cfg.Log == nil || cfg.APIAnswers == nil || cfg.APIServer == nil || cfg.Roles == nil {
		return nil, errors.New("apply: an engine needs the Talos API, an Event recorder, the Kubernetes API's answer, the API servers' read, the Nodes' roles and a log")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.Window, DefaultWindow)
	def(&cfg.Settle, DefaultSettle)
	def(&cfg.Poll, DefaultPoll)
	def(&cfg.Margin, DefaultMargin)
	def(&cfg.RestartWindow, DefaultRestartWindow)
	def(&cfg.RestartSettle, DefaultRestartSettle)
	def(&cfg.RestartMargin, DefaultRestartMargin)
	def(&cfg.RollbackWait, DefaultRollbackWait)
	def(&cfg.ReadTimeout, DefaultReadTimeout)
	def(&cfg.ReadyzTimeout, DefaultReadyzTimeout)
	def(&cfg.ApplyTimeout, DefaultApplyTimeout)
	def(&cfg.LockBackoff, DefaultLockBackoff)
	def(&cfg.NodeWait, DefaultNodeWait)
	def(&cfg.NodePoll, DefaultNodePoll)
	if cfg.Stable <= 0 {
		cfg.Stable = DefaultStable
	}
	if cfg.LockRetries < 0 {
		cfg.LockRetries = 0
	} else if cfg.LockRetries == 0 {
		cfg.LockRetries = DefaultLockRetries
	}
	if cfg.MaxMachines <= 0 {
		cfg.MaxMachines = DefaultMaxMachines
	}
	for _, w := range []timing{cfg.short(), cfg.long()} {
		if w.margin >= w.window || w.settle+time.Duration(cfg.Stable)*cfg.Poll >= w.window-w.margin ||
			cfg.NodeWait+time.Duration(cfg.Stable)*cfg.Poll >= w.window-w.margin {
			return nil, errors.New("apply: the settling time, the wait for the Node, the gates and the margin must fit in each window")
		}
	}
	return &Engine{cfg: cfg, nodes: map[string]*sync.Mutex{}}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// timing is one try's window, the wait before its gates, and the margin
// its confirmation keeps before the window's end.
type timing struct{ window, settle, margin time.Duration }

func (c Config) short() timing { return timing{c.Window, c.Settle, c.Margin} }
func (c Config) long() timing {
	return timing{c.RestartWindow, c.RestartSettle, c.RestartMargin}
}

// timingFor is the try of a change: the long one when the change restarts
// a static pod of the machine (pods), the short one otherwise; its
// settling time at least settle, the window longer by as much as the
// settling time grew.
func (e *Engine) timingFor(pods map[string]uint64, settle time.Duration) timing {
	tw := e.cfg.short()
	if len(pods) > 0 {
		tw = e.cfg.long()
	}
	if settle > tw.settle {
		tw.window += settle - tw.settle
		tw.settle = settle
	}
	return tw
}

// The controller manager's flags the settling time follows, and the
// longest grace period the engine follows.
const (
	gracePeriodFlag   = "node-monitor-grace-period"
	monitorPeriodFlag = "node-monitor-period"
	// DefaultMonitorPeriod is the controller manager's node-monitor-period
	// when no control plane's configuration sets one; GraceMargin covers it.
	DefaultMonitorPeriod = 5 * time.Second
	// MaxGrace is the longest grace period or monitor period the engine
	// waits past. A longer one refuses the machine: a try window that long
	// would hold a configuration Talos does not take back by itself.
	MaxGrace = 10 * time.Minute
)

// nodeMonitor is what one machine configuration gives the controller
// manager: the longest node-monitor-grace-period and node-monitor-period,
// 0 for one it does not give or that does not parse as a duration (the
// controller manager would not start on such a value). ok is false when
// the configuration does not load, or reading it panicked: then nothing is
// known of it. Flag names are taken with "_" as "-", as the controller
// manager takes them. The configuration is not kept and nothing of it is
// logged.
func nodeMonitor(raw []byte) (grace, period time.Duration, ok bool) {
	defer func() {
		if recover() != nil {
			grace, period, ok = 0, 0, false
		}
	}()
	c, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return 0, 0, false
	}
	// An unvalidated container answers no accessor: its documents are
	// read one by one. Both places count, the controller manager's own
	// document and the machine configuration's cluster section, whichever
	// Talos takes: the longest is the safe one.
	var all []map[string][]string
	for _, d := range c.Documents() {
		switch d := d.(type) {
		case *v1alpha1.Config:
			if d.ClusterConfig != nil && d.ClusterConfig.ControllerManagerConfig != nil {
				all = append(all, d.ClusterConfig.ControllerManagerConfig.ExtraArgs())
			}
		case config.K8sControllerManagerConfig:
			all = append(all, d.ExtraArgs())
		}
	}
	for _, args := range all {
		for k, vs := range args {
			var to *time.Duration
			switch strings.ReplaceAll(strings.TrimSpace(k), "_", "-") {
			case gracePeriodFlag:
				to = &grace
			case monitorPeriodFlag:
				to = &period
			default:
				continue
			}
			for _, v := range vs {
				if d, err := time.ParseDuration(strings.TrimSpace(v)); err == nil && d > *to {
					*to = d
				}
			}
		}
	}
	return grace, period, true
}

// settle is the settling time a try of tg needs: GraceMargin past the
// longest node-monitor-grace-period, and past the longest
// node-monitor-period beyond DefaultMonitorPeriod, of what every control
// plane's configuration gives now and, when tg is a control plane, of what
// it is about to be sent (a change of a flag restarts the controller
// manager with either); never below DefaultGrace and DefaultMonitorPeriod.
// It is read again for every machine: a change by hand during the rollout
// counts. A control plane that cannot be read, a configuration that does
// not load, and a period longer than MaxGrace refuse the machine.
func (e *Engine) settle(ctx context.Context, t Talos, tg target, cps []target, sent []byte) (time.Duration, Reason) {
	g, p := DefaultGrace, DefaultMonitorPeriod
	take := func(raw []byte) Reason {
		rg, rp, ok := nodeMonitor(raw)
		if !ok {
			return ReasonUnreadable
		}
		g, p = max(g, rg), max(p, rp)
		return ""
	}
	if tg.controlPlane {
		if why := take(sent); why != "" {
			return 0, why
		}
	}
	for _, cp := range cps {
		// Only looked at: what is sent is built on tg's own read.
		raw, why := e.look(ctx, t, cp.addr)
		if why != "" {
			return 0, why
		}
		if why := take(raw); why != "" {
			return 0, why
		}
	}
	if g > MaxGrace || p > MaxGrace {
		return 0, ReasonGraceTooLong
	}
	return g + GraceMargin + (p - DefaultMonitorPeriod), ""
}

// target is one machine of the rollout: addr names it and is where it is
// read, as the agent's snapshots name it (nodeAddress).
type target struct {
	addr         string
	hostname     string
	controlPlane bool
	// guess says that nobody could be told at addr: the machine's node IP
	// was not read, and another machine may answer there. It is never
	// written to (plan, adopt).
	guess bool
	// chosen says that the rollout changes the machine: every machine of a
	// rollout of the whole cluster, the named ones of a rollout limited to
	// chosen machines.
	chosen bool
	// want is what the machine is to hold: the parts of the intent that
	// reach it over Talos's base (compare.RenderSettings).
	want want
	// last, at a takeover, is what the last report says of a machine it
	// shows applying: the machine is judged (adopt), not planned.
	last *MachineResult
	// untold, of a machine with last, is why it could not be told what the
	// machine is to hold: it cannot be judged then.
	untold Reason
	// unsaid, at a takeover, says that the last report shows the machine
	// not reached yet: its session may have ended before it could say that
	// it sent a try.
	unsaid bool
	// wentBack says that the request's try was on the machine and Talos
	// took it back: what ends it before another is sent is not a refusal,
	// for something was sent to it.
	wentBack bool
}

// RunBatched applies the intent's parts (compare.Parts: the text, then the
// layers in the order they take effect) to the machines of the cluster,
// each machine on the parts that reach it, with proceed asked before each
// machine or batch is begun: it
// blocks until the machine may begin, and an error calls the rollout off
// there, as an ended ctx does. nil asks nothing.
//
// chosen, when not empty, limits the rollout to the machines named by these
// addresses (each the name a snapshot gives a machine, its node IP): they
// are taken in the usual order with every gate, and the gates still read
// every control plane of the cluster. Every other machine is NotChosen: it
// is not read for a change and nothing is sent to it. The rollout is
// refused before any machine is read for a change when a chosen address
// names no member (ReasonChosenGone), or when a member that could be one
// of them cannot be named (ReasonMembers).
//
// Which parts reach a machine is told once, before any machine is read for
// a change: its role as the member says it, its node labels read at the
// rollout's start when a layer selects by labels, so that a layer never
// selects machines by labels the same rollout sets. A chosen machine whose
// labels cannot be read is refused (ReasonLabels) and no machine is
// changed.
//
// The workers after the first go in batches of
// batch's size. The first machine of the rollout goes alone, control
// planes one at a time, the first worker alone; then the workers go in
// batches, each machine of a batch on its own try, gates and log at the
// same time as the others, every control plane gated before each batch,
// and proceed asked before each batch. Each machine of a batch reads the
// workers confirmed in the batch before again after its own gates (as one
// worker reads the one before). A machine of a batch that ends otherwise
// than confirmed or already meeting the intent lets the rest of its batch
// end on their own paths and stops every later batch; so does a call-off,
// at the next batch.
func (e *Engine) RunBatched(ctx context.Context, parts []compare.Part, chosen []string, batch Batch, proceed func(context.Context) error) (rep Report) {
	if !e.running.CompareAndSwap(false, true) {
		e.cfg.Log.Warn("agent: an apply was asked for while another runs; refused")
		return Report{Refused: ReasonBusy}
	}
	defer e.running.Store(false)
	e.ack = slices.Clone(batch.Acknowledged)
	e.shown = maps.Clone(batch.Shown)
	e.proceed = proceed
	e.values = maps.Clone(batch.Values)
	// The key the values are checked with, read once for the
	// run: without it every machine bound to one is refused.
	if e.values != nil && e.cfg.Key != nil {
		if k, err := e.cfg.Key(ctx); err == nil {
			e.key = k
		} else {
			e.cfg.Log.Warn("agent: the digest key could not be read; every machine of the request bound to its values is refused")
		}
	}
	// What the run held ends with it: the keyed targets carry each
	// machine's want, and a want the cluster's
	// secrets bundle.
	defer func() {
		e.ack, e.shown, e.values, e.key, e.proceed = nil, nil, nil, nil, nil
		e.keyed, e.keyedTargets, e.keyedParts = nil, nil, nil
		e.members, e.memberTargets = nil, nil
	}()
	log := newStepLog(e.cfg.Steps)
	e.steps.Store(log)
	defer func() {
		// Every machine with its log, the panic's ends included.
		e.steps.Store(nil)
		for i := range rep.Machines {
			rep.Machines[i].Steps, rep.Machines[i].StepsLeftOut = log.of(rep.Machines[i].Machine)
		}
	}()
	defer func() {
		// A panic is contained; its value may quote a configuration and is
		// never printed. Every machine not ended is said to be failed.
		if recover() != nil {
			e.cfg.Log.Error("agent: apply: the rollout ended unexpectedly")
			for i := range rep.Machines {
				switch rep.Machines[i].State {
				case Pending:
					rep.Machines[i].State, rep.Machines[i].Reason = Skipped, ReasonUnexpected
				case Applying:
					rep.Machines[i].State, rep.Machines[i].Reason = Failed, ReasonUnexpected
				}
			}
			if rep.Machines == nil && rep.Refused == "" {
				rep.Refused = ReasonUnexpected
			}
		}
	}()

	targets, why := e.targets(ctx, chosen, compare.MachineAddresses(parts))
	e.keyed, e.keyedTargets, e.keyedParts = nil, nil, nil
	if why == "" && compare.HasMatch(parts) {
		why = e.holdMatches(ctx, targets, parts)
		e.keyed, e.keyedTargets, e.keyedParts = compare.KeyedMachines(parts), targets, parts
	}
	e.members, e.memberTargets = nil, nil
	if why == "" && batch.Members != nil {
		// An intent of described machines writes only a chosen machine a
		// member holds; a rollout of every machine is not one of it.
		e.members, e.memberTargets = batch.Members, targets
		var held map[string]bool
		if held, why = e.heldMembers(ctx); why == "" && len(chosen) == 0 {
			why = ReasonMembers
		}
		for _, t := range targets {
			if why == "" && t.chosen && !held[t.addr] {
				e.cfg.Log.Warn("agent: apply: no member of the described machines holds a chosen machine", "machine", t.addr)
				why = ReasonMembers
			}
		}
	}
	if why != "" {
		e.cfg.Log.Warn("agent: the apply was refused before any machine was read", "reason", string(why))
		return Report{Refused: why}
	}
	// Every control plane of the cluster is gated, chosen or not; every
	// machine must stay in the agent's sight.
	var cps []target
	e.sight, e.sightBroken = nil, false
	held := func(addr string) {
		a, err := netip.ParseAddr(addr)
		if err != nil {
			e.sightBroken = true
			return
		}
		if a = a.Unmap(); !slices.Contains(e.sight, a) {
			e.sight = append(e.sight, a)
		}
	}
	for _, t := range targets {
		if t.controlPlane {
			cps = append(cps, t)
		}
		held(t.addr)
	}
	// A takeover holds the cluster to what the run saw when it began, not
	// to what is listed now, under a try that may already have blinded it.
	for _, m := range batch.Last {
		held(m.Machine)
	}
	rep = Report{Machines: make([]MachineResult, len(targets))}
	for i, t := range targets {
		rep.Machines[i] = MachineResult{Machine: t.addr, ControlPlane: t.controlPlane, State: Pending}
		if !t.chosen {
			rep.Machines[i].State = NotChosen
		}
	}
	// A takeover keeps what its last report says ended, and judges what it
	// shows applying.
	halted := e.takeOver(targets, rep.Machines, batch.Last, log)
	// halt ends the rollout before its end: no other machine begins, and
	// one a takeover found under a try is judged first, never said to be
	// skipped.
	halt := func(why Reason) {
		e.judgeLeft(ctx, targets, rep.Machines, cps, why)
		e.stop(ctx, rep.Machines, 0, why)
	}

	// What reaches each machine, before anything is judged.
	if !e.reach(ctx, targets, parts, rep.Machines) {
		halt(ReasonHalted)
		return rep
	}
	// Every machine is judged before any is changed: a rollout the intent
	// cannot finish does not begin.
	if !e.plan(ctx, targets, rep.Machines) {
		halt(ReasonHalted)
		return rep
	}
	e.announce(targets, rep.Machines)
	if halted {
		// The run taken over had stopped at a machine: only the machines it
		// left under a try are judged, and nothing else begins.
		halt(ReasonHalted)
		return rep
	}
	// Control planes, one at a time.
	for i, t := range targets {
		if !t.controlPlane || rep.Machines[i].State != Pending {
			continue
		}
		if !e.begin(ctx, halt, proceed) {
			return rep
		}
		if t.last != nil {
			rep.Machines[i] = e.adopt(ctx, t, cps, t.want, nil, *t.last, true, "")
		} else {
			rep.Machines[i] = e.machine(ctx, t, cps, t.want, nil)
		}
		if halts(rep.Machines[i]) {
			if ctx.Err() == nil && rep.Machines[i].State == Refused && rep.Machines[i].Reason == ReasonCanceled {
				// The term was lost at the machine's gate, after a wait:
				// the rest stop as at a term lost before the machine.
				halt(ReasonCanceled)
				return rep
			}
			halt(ReasonHalted)
			return rep
		}
	}
	// Then the workers: the first alone, then in batches. Before each
	// batch, every control plane is gated again, chosen or not, also when
	// no control plane was changed.
	var workers []int
	chosenWorkers := 0
	for i, t := range targets {
		if !t.controlPlane && t.chosen {
			chosenWorkers++
			if rep.Machines[i].State == Pending {
				workers = append(workers, i)
			}
		}
	}
	size := batch.size(chosenWorkers)
	if !batch.valid() {
		e.cfg.Log.Warn("agent: apply: a batch size out of bounds was asked for; the workers go one at a time")
	}
	var prev *prevCheck // the workers confirmed in the batch before
	for at, n := 0, 1; at < len(workers); at, n = at+n, size {
		group := workers[at:min(at+n, len(workers))]
		if !e.begin(ctx, halt, proceed) {
			return rep
		}
		healthy, _, waited := e.controlPlanesSettled(ctx, cps, "workers")
		if waited && healthy {
			// The wait may have outlasted the run's term: it is asked
			// again, and that ask can take minutes itself, so every
			// control plane is read once more after it, right before the
			// batch.
			if !e.begin(ctx, halt, proceed) {
				return rep
			}
			healthy = e.controlPlanesCheck(ctx, cps).gate == ""
		}
		if !healthy {
			e.cfg.Log.Warn("agent: apply: the control planes are not healthy; no further worker is touched")
			halt(ReasonControlPlanes)
			return rep
		}
		ended := make([]MachineResult, len(group))
		var wg sync.WaitGroup
		for k, i := range group {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					// machine contains its own panics; this one cannot vouch
					// for the machine either.
					if recover() != nil {
						ended[k] = MachineResult{Machine: targets[i].addr, State: Failed, Reason: ReasonUnexpected, Started: e.cfg.Now(), Ended: e.cfg.Now()}
					}
				}()
				if targets[i].last != nil {
					ended[k] = e.adopt(ctx, targets[i], cps, targets[i].want, prev, *targets[i].last, true, "")
				} else {
					ended[k] = e.machine(ctx, targets[i], cps, targets[i].want, prev)
				}
			}()
		}
		wg.Wait()
		stop := false
		var confirmed []target
		for k, i := range group {
			rep.Machines[i] = ended[k]
			if halts(ended[k]) {
				stop = true
			}
			if ended[k].State == Confirmed {
				confirmed = append(confirmed, targets[i])
			}
		}
		if stop {
			halt(ReasonHalted)
			return rep
		}
		if len(confirmed) > 0 {
			prev = &prevCheck{workers: confirmed}
		}
	}
	return rep
}

// begin says whether the next machine, or batch, may begin: the rollout is
// not called off and proceed lets it. Otherwise the rollout is halted as
// canceled.
func (e *Engine) begin(ctx context.Context, halt func(Reason), proceed func(context.Context) error) bool {
	if ctx.Err() != nil {
		halt(ReasonCanceled)
		return false
	}
	if proceed != nil {
		if err := proceed(ctx); err != nil {
			halt(ReasonCanceled)
			return false
		}
	}
	return true
}

// stop marks every pending machine from i on as skipped.
func (e *Engine) stop(ctx context.Context, ms []MachineResult, i int, why Reason) {
	if ctx.Err() != nil {
		why = ReasonCanceled
	}
	for ; i < len(ms); i++ {
		if ms[i].State == Pending {
			ms[i].State, ms[i].Reason = Skipped, why
			e.step(ctx, ms[i].Machine, ms[i].ControlPlane, Skipped, why)
		}
	}
}

// namingSlow is how long the pass that names the members may take before
// it is said in the log.
const namingSlow = 30 * time.Second

// memberAddresses is how many of a member's addresses can name it: the
// bound of the agent's snapshots, which send no more.
const memberAddresses = 32

// targets reads the cluster's members: control planes first, then workers,
// each named as the agent's snapshots name it (nodeAddress). With chosen,
// a member is chosen when its name is one of them; every chosen address
// must name exactly one member. With layered (the addresses the intent's
// machine layers name), a member with several addresses whose node IP
// could not be read refuses the rollout (ReasonMembers), as for chosen
// machines, and so does a layered address that is empty or names no
// member read now: a machine layer is never left out of a rollout.
func (e *Engine) targets(ctx context.Context, chosen []string, layered []string) ([]target, Reason) {
	byAddress := len(layered) > 0
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return nil, ReasonUnreachable
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	members, err := t.Members(rctx)
	if err != nil || len(members) == 0 {
		return nil, ReasonMembers
	}
	if len(members) > e.cfg.MaxMachines {
		return nil, ReasonTooMany
	}
	want := map[string]bool{}
	for _, a := range chosen {
		want[a] = true
	}
	var out []target
	seen := map[string]bool{}
	// The node IPs are read one member at a time, each within the read
	// timeout: a pass over many members that do not answer can take long,
	// and is said in one line.
	began, unread := e.cfg.Now(), 0
	defer func() {
		if took := e.cfg.Now().Sub(began); unread > 0 || took > namingSlow {
			e.cfg.Log.Warn("agent: apply: naming the machines by their node IP", "members", len(members), "notRead", unread, "took", took.Round(time.Second).String())
		}
	}()
	for _, m := range members {
		addr, decided, own := e.nodeAddress(ctx, t, m)
		if !decided && len(own) > 0 {
			unread++
		}
		// A machine the engine cannot name cannot be held to the order.
		if addr == "" || seen[addr] {
			return nil, ReasonMembers
		}
		seen[addr] = true
		if byAddress && !decided && len(own) > 1 {
			// A layer for one machine names it by its node IP, which was
			// not read: the member may be that machine under another of
			// its addresses, and a layer that misses its machine is not
			// a choice the engine makes.
			return nil, ReasonMembers
		}
		tg := target{addr: addr, hostname: m.Hostname, controlPlane: m.ControlPlane, guess: !decided, chosen: len(chosen) == 0 || want[addr]}
		if len(chosen) > 0 && !decided && !tg.chosen {
			// Its node IP was not read: the member might be a chosen machine
			// under another of its addresses, and it is not told apart.
			for _, a := range own {
				if want[a.String()] {
					return nil, ReasonMembers
				}
			}
		}
		out = append(out, tg)
	}
	for _, a := range chosen {
		if !seen[a] {
			return nil, ReasonChosenGone
		}
	}
	// A layer for one machine must name a member read now: a layer whose
	// machine is not among them (an empty address, or one the hub's view
	// gave before the machine's address changed) would be left out of the
	// rollout, and the machine written without it.
	for _, a := range layered {
		if a == "" || !seen[a] {
			return nil, ReasonMembers
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].controlPlane != out[j].controlPlane {
			return out[i].controlPlane
		}
		if out[i].hostname != out[j].hostname {
			return out[i].hostname < out[j].hostname
		}
		a, _ := netip.ParseAddr(out[i].addr)
		b, _ := netip.ParseAddr(out[j].addr)
		return a.Less(b)
	})
	return out, ""
}

// holdMatches refuses the rollout (ReasonMembers) when a layer that names
// its machine by keys no longer gives, matched on every member read now,
// the machine the hub resolved it to alone: the request was made on that
// machine, and a layer is never moved to another one, nor left out.
func (e *Engine) holdMatches(ctx context.Context, targets []target, parts []compare.Part) Reason {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return ReasonUnreachable
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	names := make([]string, len(targets))
	for i, tg := range targets {
		names[i] = tg.addr
	}
	held, _ := compare.HoldMatches(parts, compare.ReadKeys(ctx, t, names, e.cfg.ReadTimeout))
	if compare.HeldAway(parts, held) {
		e.cfg.Log.Warn("agent: apply: a layer that names its machine by keys does not match the machine the request was made on alone")
		return ReasonMembers
	}
	return ""
}

// holdMember refuses a machine (ReasonMembers) of an intent of described
// machines unless a member's keys, matched on every member of the cluster
// read now, give it alone and the hub resolved the member to it. A member
// whose keys cannot be read holds nothing: the machine is refused.
func (e *Engine) holdMember(ctx context.Context, addr string) Reason {
	held, why := e.heldMembers(ctx)
	if why != "" {
		return why
	}
	if !held[addr] {
		e.cfg.Log.Warn("agent: apply: no member of the described machines holds a chosen machine now", "machine", addr)
		return ReasonMembers
	}
	return ""
}

// heldMembers are the machines the run's members hold now
// (compare.HoldMembers), read on every member of the cluster.
func (e *Engine) heldMembers(ctx context.Context) (map[string]bool, Reason) {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return nil, ReasonUnreachable
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	names := make([]string, len(e.memberTargets))
	for i, tg := range e.memberTargets {
		names[i] = tg.addr
	}
	held, _ := compare.HoldMembers(e.members, compare.ReadKeys(ctx, t, names, e.cfg.ReadTimeout))
	return held, ""
}

// nodeAddress names a member as the agent's snapshots do: by the first
// address of its node IP (the address Talos gives the kubelet, the node's
// InternalIP in Kubernetes) that is one of the member's own addresses,
// asked at its addresses in turn until the machine that answers is not
// another one (observe.AskNodeIP). A member of discovery whose machine
// answers with none of them is named by the address that answered; one
// that does not answer, by the address that did not: decided is then false
// and the name a guess. A member that another machine answers for at every
// address is named by nothing, which the caller refuses: what is applied
// there would reach that machine. A member listed without discovery
// (FromNode) is named only by its node IP, else by nothing. own are the
// member's addresses that may name it. The answer of the read names
// machines only and is not kept.
func (e *Engine) nodeAddress(ctx context.Context, t Talos, m observe.Member) (addr string, decided bool, own []netip.Addr) {
	for _, a := range m.Addresses {
		if a.IsValid() && a.Zone() == "" {
			own = append(own, a)
			if len(own) == memberAddresses {
				break
			}
		}
	}
	if len(own) == 0 {
		return "", false, nil
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	at, ip, err := observe.AskNodeIP(rctx, t.NodeIP, own, m.Addresses)
	switch {
	case ip.IsValid():
		return ip.String(), true, own
	case m.FromNode, errors.Is(err, observe.ErrAnotherMachine):
		return "", false, own
	}
	return at.String(), err == nil, own
}

// plan builds every chosen machine's configuration once and keeps only the
// outcome. It returns false at the first machine that refuses for any
// reason but "no change": nothing is changed then. A machine named by a
// guess refuses as one that does not answer. A machine not chosen is not
// read.
func (e *Engine) plan(ctx context.Context, targets []target, ms []MachineResult) bool {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		for i := range ms {
			if targets[i].chosen && ms[i].State == Pending && targets[i].last == nil {
				ms[i] = e.planRefused(ctx, ms[i], ReasonUnreachable)
				break
			}
		}
		return false
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for i, tg := range targets {
		if !tg.chosen || ms[i].State != Pending || tg.last != nil {
			continue
		}
		if tg.guess {
			ms[i] = e.planRefused(ctx, ms[i], ReasonUnreachable)
			return false
		}
		why := e.judge(ctx, t, &targets[i])
		if why == ReasonPending && tg.unsaid && e.requestsTry(ctx, t, tg) {
			e.cfg.Log.Info("agent: apply: at a takeover the machine is under a try of the request the last report does not tell of", "machine", tg.addr)
			// Counted as a try sent (tryTimes), its time not known (lastTry).
			e.note(tg.addr, LogStep{Kind: StepReadAgain, Outcome: OutcomeDone})
			left := ms[i]
			left.State, left.Started = Applying, e.cfg.Now()
			left.Steps, left.StepsLeftOut = e.steps.Load().of(tg.addr)
			targets[i].last = &left
			if err := e.record(ctx, tg.addr, tg.controlPlane, Applying, ""); err != nil {
				e.cfg.Log.Warn("agent: apply: the Event of a step was not written", "machine", tg.addr, "state", string(Applying))
			}
			continue
		}
		switch why {
		case "":
			e.note(tg.addr, LogStep{Kind: StepPlanned, Outcome: OutcomeDone})
		case ReasonNoChange:
			ms[i] = e.planRefused(ctx, ms[i], ReasonNoChange)
		default:
			ms[i] = e.planRefused(ctx, ms[i], why)
			return false
		}
	}
	return true
}

// planRefused ends a machine refused while the rollout was judged, with its
// planned step: done for a machine that already holds the intent (no
// change), failed otherwise.
func (e *Engine) planRefused(ctx context.Context, m MachineResult, why Reason) MachineResult {
	out := OutcomeFailed
	if why == ReasonNoChange {
		out = OutcomeDone
	}
	e.note(m.Machine, LogStep{Kind: StepPlanned, Outcome: out, Reason: why})
	return e.end(ctx, m, Refused, why)
}

// reach tells, for each chosen machine that has not ended, what it is to
// hold (targets[i].want). It returns false when it cannot be told
// for one, with the first such machine refused: nothing is changed then.
// One that a takeover found under a try is not refused, its try was sent:
// it is marked (untold), and the others under a try are still told, so that
// each can be judged.
func (e *Engine) reach(ctx context.Context, targets []target, parts []compare.Part, ms []MachineResult) bool {
	open := func(i int) bool { return targets[i].chosen && ms[i].State == Pending }
	told := true
	if ctx.Err() != nil && !abandoned(ctx) && slices.ContainsFunc(targets, func(tg target) bool { return tg.last != nil }) {
		// Called off: a machine the last report left under a try is still
		// read until Talos took the try back (adopt), and what it is to
		// hold is told from these reads.
		ctx = context.WithoutCancel(ctx)
	}
	refuse := func(i int, why Reason) {
		switch {
		case targets[i].last != nil:
			targets[i].untold = why
		case told:
			ms[i] = e.planRefused(ctx, ms[i], why)
		}
		told = false
	}
	labels := compare.NeedsLabels(parts)
	var lr observe.LabelReader
	if labels {
		if t, err := e.cfg.Open(ctx); err == nil {
			defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
			lr, _ = t.(observe.LabelReader)
		}
	}
	// The labels of every chosen machine are read before any is judged.
	facts := make([]compare.Facts, len(targets))
	for i, tg := range targets {
		facts[i] = compare.Facts{Address: tg.addr, ControlPlane: tg.controlPlane, RoleKnown: true}
		if !labels || !open(i) || (!told && tg.last == nil) {
			continue
		}
		if lr == nil {
			refuse(i, ReasonLabels)
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		l, err := lr.NodeLabels(rctx, tg.addr)
		cancel()
		if err != nil {
			refuse(i, ReasonLabels)
			continue
		}
		facts[i].Labels, facts[i].LabelsKnown = l, true
	}
	// Every machine is rendered from the cluster's secrets bundle, read
	// from a control plane of the cluster.
	if !told && !slices.ContainsFunc(targets, func(tg target) bool { return tg.last != nil }) {
		return false
	}
	cluster, noCluster := e.clusterOf(ctx, targets, parts)
	for i, tg := range targets {
		if !open(i) || tg.untold != "" || (!told && tg.last == nil) {
			continue
		}
		w, err := wantOf(parts, facts[i], cluster)
		switch {
		case errors.Is(err, compare.ErrNoCluster):
			refuse(i, noCluster)
			continue
		case errors.Is(err, compare.ErrUnknownFacts):
			refuse(i, ReasonLabels)
			continue
		case err != nil:
			refuse(i, ReasonNotJudged)
			continue
		}
		// Bound to what the request was judged on for this machine: ""
		// (no entry) matches no digest.
		w.bound, w.shown = true, e.shown[tg.addr]
		if d, ok := e.values[tg.addr]; ok {
			w.values = &valuesBound{addr: tg.addr, digest: d, key: e.key}
		}
		targets[i].want = w
	}
	return told
}

// clusterOf reads the cluster's secrets bundle from the first control plane
// among targets whose configuration gives one; nil, and why the last one
// gave none, when none does. The configurations read are not kept. The
// bundle is held by the run's wants (targets[i].want, and keyedTargets,
// which RunBatched clears when the run ends) and by nothing after the run.
func (e *Engine) clusterOf(ctx context.Context, targets []target, parts []compare.Part) (_ *compare.Cluster, why Reason) {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return nil, ReasonUnreachable
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	why = ReasonNotJudged
	for _, tg := range targets {
		if !tg.controlPlane {
			continue
		}
		raw, unread := e.look(ctx, t, tg.addr)
		if unread != "" {
			why = unread
			continue
		}
		c, err := compare.ClusterOf(parts, raw)
		if err == nil {
			return c, ""
		}
		why = ReasonUnreadable
	}
	return nil, why
}

// judge is the plan of one machine: what its build would say, after the
// machine was seen to keep what it runs. The configuration is not kept.
//
// A machine the request did not bind to its values is bound here to those
// it holds now: one changed while it waits its turn is refused then.
func (e *Engine) judge(ctx context.Context, t Talos, tg *target) (why Reason) {
	node, w := tg.addr, tg.want
	defer func() {
		if recover() != nil {
			why = ReasonUnexpected
		}
	}()
	raw, why := e.read(ctx, t, node)
	if why != "" {
		return why
	}
	if why := e.pending(ctx, t, node, raw); why != "" {
		return why
	}
	tag, why := e.version(ctx, t, node)
	if why != "" {
		return why
	}
	_, why = w.build(raw, tag, e.ack)
	if why == "" && w.values == nil {
		b, err := bindValues(node, raw, w)
		if err != nil {
			return ReasonNotJudged
		}
		tg.want.values = b
	}
	return why
}

// pending refuses a machine that may run a configuration it does not keep:
// a try of the owner's, or of an earlier rollout. A try writes only the
// active configuration, and after a boot the kept one has no resource at
// all until an apply that keeps: a missing kept configuration proves
// nothing. The machine is taken as keeping what it runs only when the kept
// configuration is there and equal, or, when it is not there, when the
// active resource is at the version a boot gives it, so that nothing was
// applied since the boot.
func (e *Engine) pending(ctx context.Context, t Talos, node string, active []byte) Reason {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	read, found, err := t.StoredConfig(rctx, node)
	if err != nil {
		return readReason(err)
	}
	if found {
		stored, why := ownerOf(read)
		switch {
		case why != "":
			return why
		case !sameConfig(active, stored):
			return ReasonPending
		}
		return ""
	}
	v, err := t.ActiveVersion(rctx, node)
	switch {
	case err != nil:
		return ReasonUnreachable
	case v != bootVersion:
		return ReasonPending
	}
	return ""
}

// keepRunning gives a machine that kept nothing since its boot a kept
// configuration, right before the first try after the boot: exactly the one
// it runs, which is the one it keeps on its disk, so no value changes.
// Without it a try that Talos takes back leaves the machine with no kept
// configuration and an active one past bootVersion, which nothing tells
// from a try still pending: every later rollout would be refused until a
// boot or an apply by hand (pending).
//
// It is sent only where pending proves that no try is pending, read again
// before each send: an apply that keeps ends a try of the owner's for good.
// A machine that refused it is tried all the same, as one that did not need
// it: the try decides. An answer that did not come is not a refusal: what
// was sent may still land, and after the try it would take the change back
// unseen. So the machine is watched for an apply's time first.
func (e *Engine) keepRunning(ctx context.Context, t Talos, node string, before []byte) Reason {
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		if kept, why := e.keeps(ctx, t, node, before); why != "" || kept {
			return why
		}
		if why := e.pending(ctx, t, node, before); why != "" {
			return why
		}
		if why := e.stillRuns(ctx, t, node, before); why != "" {
			return why
		}
		err := e.send(ctx, t, node, before, ModeNoReboot, timing{})
		switch {
		case err == nil:
			e.cfg.Log.Info("agent: apply: the machine kept nothing since its boot; it now keeps the configuration it runs", "machine", node)
		case !errors.Is(err, ErrLocked):
			why := e.keptLate(ctx, t, node, before)
			if why != "" {
				return why
			}
		case try >= e.cfg.LockRetries:
			return ReasonLocked
		default:
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return ReasonCanceled
			}
			wait *= 2
			continue
		}
		return e.stillRuns(ctx, t, node, before)
	}
}

// keptLate watches a machine whose answer to keepRunning was an error, for
// an apply's time: until it keeps what was sent, or the time is over and
// Talos refused it.
func (e *Engine) keptLate(ctx context.Context, t Talos, node string, before []byte) Reason {
	until := e.cfg.Now().Add(e.cfg.ApplyTimeout)
	for {
		kept, why := e.keeps(ctx, t, node, before)
		if kept || why == ReasonPending {
			return why
		}
		if !e.cfg.Now().Before(until) {
			if why == "" {
				e.cfg.Log.Warn("agent: apply: the machine did not take the configuration it runs as the one it keeps; it is tried all the same", "machine", node)
			}
			return why
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return ReasonCanceled
		}
	}
}

// keeps says whether a machine keeps before: false while it kept nothing
// since its boot, ReasonPending when it keeps another configuration.
func (e *Engine) keeps(ctx context.Context, t Talos, node string, before []byte) (bool, Reason) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	read, found, err := t.StoredConfig(rctx, node)
	switch {
	case err != nil:
		return false, readReason(err)
	case !found:
		return false, ""
	}
	stored, why := ownerOf(read)
	switch {
	case why != "":
		return false, why
	case !sameConfig(stored, before):
		return false, ReasonPending
	}
	return true, ""
}

// stillRuns says ReasonChanged of a machine that runs another
// configuration than before.
func (e *Engine) stillRuns(ctx context.Context, t Talos, node string, before []byte) Reason {
	now, why := e.read(ctx, t, node)
	if why == "" && !sameConfig(now, before) {
		return ReasonChanged
	}
	return why
}

// bootVersion is the version a machine's active MachineConfig resource has
// after a boot, before any apply.
const bootVersion = 1

func (e *Engine) version(ctx context.Context, t Talos, node string) (string, Reason) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	v, err := t.Version(rctx, node)
	if err != nil || v.Tag == "" {
		return "", ReasonUnreachable
	}
	return v.Tag, ""
}

// read is the active configuration of a machine the engine is to write, or
// is writing: the owner's part, and the machine refused when anything was
// left out of it (ownerOf).
func (e *Engine) read(ctx context.Context, t Talos, node string) ([]byte, Reason) {
	return e.readActive(ctx, t, node, ownerOf)
}

// look is the active configuration of a machine the engine only looks at,
// such as a control plane whose settings decide another machine's settling
// time: the owner's part, whatever was left out of it. Nothing built on it
// is sent to that machine.
func (e *Engine) look(ctx context.Context, t Talos, node string) ([]byte, Reason) {
	return e.readActive(ctx, t, node, partOf)
}

func (e *Engine) readActive(ctx context.Context, t Talos, node string, part func(agentdocs.Machine) ([]byte, Reason)) ([]byte, Reason) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	m, err := t.MachineConfig(rctx, node)
	if err != nil {
		return nil, readReason(err)
	}
	raw, why := part(m)
	switch {
	case why != "":
		return nil, why
	case len(raw) > observe.MaxConfigBytes:
		return nil, ReasonTooLarge
	}
	return raw, ""
}

// readReason is the reason of a failed read of a configuration: too large
// or unreadable as the readers say (observe.ReadConfig), else unreachable.
func readReason(err error) Reason {
	switch {
	case errors.Is(err, observe.ErrConfigTooLarge):
		return ReasonTooLarge
	case errors.Is(err, agentdocs.ErrUnreadable):
		return ReasonUnreadable
	}
	return ReasonUnreachable
}

// ownerOf is the owner's part of a read, as text. A machine that holds a
// document of a name kept for the agent (agentdocs), its own or another, is
// refused with ReasonDocumentNotShown: the engine builds from the owner's
// part and sends the whole, so an apply would remove those documents, which
// no comparison shows. The engine does not yet put them back into what it
// sends; until it does, such a machine is not written to at all.
func ownerOf(m agentdocs.Machine) ([]byte, Reason) {
	left, err := m.Left()
	if err != nil {
		return nil, ReasonUnreadable
	}
	if left.Total() > 0 {
		return nil, ReasonDocumentNotShown
	}
	return partOf(m)
}

// partOf is the owner's part of a read, as text, for a read that only looks.
func partOf(m agentdocs.Machine) ([]byte, Reason) {
	raw, err := m.Bytes()
	if err != nil {
		return nil, ReasonUnreadable
	}
	return raw, ""
}

func (e *Engine) lock(node string) func() {
	e.mu.Lock()
	m, ok := e.nodes[node]
	if !ok {
		m = &sync.Mutex{}
		e.nodes[node] = m
	}
	e.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// forget drops what the comparisons remember of a machine whose step ended
// as anything but refused: one read under a try holds what Talos may have
// taken back. A machine refused was not written to, and what is remembered
// of it stands.
func (e *Engine) forget(r MachineResult) {
	if e.cfg.Memory != nil && r.State != Refused && r.State != Pending {
		e.cfg.Memory.Forget(r.Machine)
	}
}

// machine is one machine's step.
func (e *Engine) machine(ctx context.Context, tg target, cps []target, w want, prev *prevCheck) (r MachineResult) {
	defer e.lock(tg.addr)()
	defer func() { e.forget(r) }()
	r = MachineResult{Machine: tg.addr, ControlPlane: tg.controlPlane, State: Pending, Started: e.cfg.Now()}
	defer func() {
		// Contained; the value is never printed. Once a try was sent the
		// machine is left to its window and the engine cannot vouch for it.
		if recover() != nil {
			if r.State == Applying {
				r = e.end(ctx, r, Failed, ReasonUnexpected)
			} else {
				r = e.refused(ctx, r, tg, ReasonUnexpected)
			}
		}
	}()

	// refuse ends the machine refused, with the step that refused it; a
	// refusal after the rollout was called off is said as the call-off (a
	// machine of a batch that had not sent its try yet).
	refuse := func(k StepKind, why Reason) MachineResult {
		if ctx.Err() != nil {
			why = ReasonCanceled
		}
		e.note(tg.addr, LogStep{Kind: k, Outcome: OutcomeFailed, Reason: why})
		return e.refused(ctx, r, tg, why)
	}
	t, err := e.cfg.Open(ctx)
	if err != nil {
		e.note(tg.addr, LogStep{Kind: StepChecksBefore, Outcome: OutcomeFailed, Reason: ReasonUnreachable, Gate: GateUnreachable, GateMachine: tg.addr})
		return e.refused(ctx, r, tg, ReasonUnreachable)
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	// Before a control plane, every control plane must be healthy, also
	// the ones changed before it.
	notHealthy := func(f failedGate) MachineResult {
		if ctx.Err() != nil {
			e.note(tg.addr, LogStep{Kind: StepChecksBefore, Outcome: OutcomeFailed, Reason: ReasonCanceled})
			return e.refused(ctx, r, tg, ReasonCanceled)
		}
		e.note(tg.addr, LogStep{Kind: StepChecksBefore, Outcome: OutcomeFailed, Reason: ReasonNotHealthy, Gate: f.gate, GateMachine: f.machine})
		return e.refused(ctx, r, tg, ReasonNotHealthy)
	}
	waited := false
	if tg.controlPlane {
		ok, f, again := e.controlPlanesSettled(ctx, cps, tg.addr)
		if !ok {
			return notHealthy(f)
		}
		waited = again
	}
	// The machine itself, the same way: one look that fails is no reason to
	// stop a rollout half-way, a machine still sick at the end of the
	// settling time is.
	ok, f, again := e.settled(ctx, tg.addr, func() failedGate { return e.machineCheck(ctx, tg, cps) })
	if !ok {
		return notHealthy(f)
	}
	if waited || again {
		// The wait may have outlasted the run's term: it is asked again,
		// as before a batch, and every control plane and the machine are
		// read once more after it.
		if e.proceed != nil {
			if err := e.proceed(ctx); err != nil {
				return refuse(StepChecksBefore, ReasonCanceled)
			}
		}
		if f = e.controlPlanesCheck(ctx, cps); f.gate == "" {
			f = e.machineCheck(ctx, tg, cps)
		}
		if f.gate != "" {
			return notHealthy(f)
		}
	}
	// A layer by keys reaches this machine: the keys must still give it
	// alone now, at its turn, not only when the rollout began.
	if e.keyed[tg.addr] {
		if why := e.holdMatches(ctx, e.keyedTargets, e.keyedParts); why != "" {
			return refuse(StepChecksBefore, why)
		}
	}
	// So must a member's keys, in an intent of described machines.
	if e.members != nil {
		if why := e.holdMember(ctx, tg.addr); why != "" {
			return refuse(StepChecksBefore, why)
		}
	}
	e.note(tg.addr, LogStep{Kind: StepChecksBefore, Outcome: OutcomeDone})
	tag, why := e.version(ctx, t, tg.addr)
	if why != "" {
		return refuse(StepReadConfig, why)
	}

	var before, sent []byte
	var tried time.Time
	var pods map[string]uint64
	var tw timing
	// nw is set for a change of the node metadata class: the gates then
	// wait for the Node to show it instead of the settling time.
	var nw *metaWait
	// fresh are the ports a new connection reached before the try: the
	// gates hold them to it after.
	var fresh []int
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		// A lock answer comes back here: the configuration is read and
		// built again, never sent as it was built before.
		if before, why = e.read(ctx, t, tg.addr); why != "" {
			return refuse(StepReadConfig, why)
		}
		if why := e.pending(ctx, t, tg.addr, before); why != "" {
			return refuse(StepReadConfig, why)
		}
		e.note(tg.addr, LogStep{Kind: StepReadConfig, Outcome: OutcomeDone})
		if sent, why = w.build(before, tag, e.ack); why != "" {
			return refuse(StepBuilt, why)
		}
		e.note(tg.addr, LogStep{Kind: StepBuilt, Outcome: OutcomeDone, Paths: w.touched(before, e.cfg.NamesExtra)})
		// A change of node labels, annotations and taints alone waits for the
		// Node; any other waits the settling time, which is read before the
		// last read of the machine, so that its reads do not lengthen the
		// time between that read and the apply.
		var settle time.Duration
		nw = e.metaWaitOf(t, before, sent)
		if nw == nil {
			if settle, why = e.settle(ctx, t, tg, cps, sent); why != "" {
				return refuse(StepReadAgain, why)
			}
		}
		// Read again right before the apply: a configuration changed
		// since it was patched would be overwritten by the apply.
		again, why := e.read(ctx, t, tg.addr)
		if why != "" {
			return refuse(StepReadAgain, why)
		}
		if !sameConfig(before, again) {
			return refuse(StepReadAgain, ReasonChanged)
		}
		if try == 0 {
			// The owner's record of the step comes before the step.
			if err := e.record(ctx, tg.addr, tg.controlPlane, Applying, ""); err != nil {
				return refuse(StepReadAgain, ReasonEvent)
			}
			e.cfg.Log.Info("agent: apply: trying a configuration on a machine", "machine", tg.addr, "state", string(Applying))
		}
		// The ports a new connection reaches now, before the read right
		// before the try. With none, the gate after the try could tell
		// nothing: a change that may cut the network is not tried then.
		fresh = e.freshPorts(ctx, tg.addr)
		if e.cfg.Dial != nil && len(fresh) == 0 && slices.Contains(e.ack, livelist.MayCutNetwork) {
			e.cfg.Log.Warn("agent: apply: no new connection reaches the machine's Talos or kubelet before the try; a change that may cut the network is not tried",
				"machine", tg.addr)
			return refuse(StepChecksBefore, ReasonNotHealthy)
		}
		if why := e.keepRunning(ctx, t, tg.addr, before); why != "" {
			return refuse(StepReadAgain, why)
		}
		// The static pods the change restarts are counted only once their
		// status changed after the try.
		if pods, why = e.restarting(ctx, t, tg, before, sent); why != "" {
			return refuse(StepReadAgain, why)
		}
		// Noted right before the try is sent: a takeover counts the try's
		// window from this step's time (lastTry), so nothing may move it
		// past the send.
		e.note(tg.addr, LogStep{Kind: StepReadAgain, Outcome: OutcomeDone})
		tw = e.timingFor(pods, settle)
		if try == 0 && settle > DefaultSettle {
			e.cfg.Log.Info("agent: apply: the settling time follows the controller manager's node monitor", "machine", tg.addr, "settle", tw.settle, "window", tw.window)
		}
		r.State = Applying
		tried = e.cfg.Now()
		err := e.send(ctx, t, tg.addr, sent, ModeTry, tw)
		tryStep := LogStep{Kind: StepSentTry, Outcome: OutcomeFailed, Seconds: seconds(tw.window)}
		switch {
		case errors.Is(err, ErrLocked) && try < e.cfg.LockRetries:
			r.State = Pending
			tryStep.Reason = ReasonLocked
			e.note(tg.addr, tryStep)
			e.cfg.Log.Info("agent: apply: the machine is applying another configuration; reading it again", "machine", tg.addr)
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return e.refused(ctx, r, tg, ReasonCanceled)
			}
			wait *= 2
			continue
		case errors.Is(err, ErrLocked):
			r.State = Pending
			tryStep.Reason = ReasonLocked
			e.note(tg.addr, tryStep)
			return e.refused(ctx, r, tg, ReasonLocked)
		case err != nil && ctx.Err() != nil:
			tryStep.Reason = ReasonCanceled
			e.note(tg.addr, tryStep)
			return e.calledOffUnknown(ctx, t, r, tg, before, sent, tried, tw)
		case err != nil:
			return e.refusedOrLost(ctx, t, r, tg, before, sent, tried, tw)
		}
		tryStep.Outcome = OutcomeDone
		e.note(tg.addr, tryStep)
		break
	}

	if !e.gates(ctx, t, tg, cps, tried, pods, tw, nw, fresh) {
		return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonGates)
	}
	// The workers confirmed before (the batch before) pass their gates
	// again, now, after this one's settling time and gates: their harm may
	// show only some time after their own confirmation. If they do not,
	// this one is not kept.
	if prev != nil {
		if f := prev.check(ctx, e, cps); f.gate != "" {
			e.cfg.Log.Warn("agent: apply: a worker changed before is not healthy; this one is not kept", "machine", f.machine)
			e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeFailed, Reason: ReasonPrevious, Gate: f.gate, GateMachine: f.machine})
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonPrevious)
		}
	}
	e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeDone})
	return e.keep(ctx, t, r, tg, before, sent, tried, tw)
}

// keep confirms a try that passed its gates: the machine is read right
// before, the configuration is applied again to be kept, and both what runs
// and what is kept are read back.
func (e *Engine) keep(ctx context.Context, t Talos, r MachineResult, tg target, before, sent []byte, tried time.Time, tw timing) MachineResult {
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		// Before every confirmation: the machine still runs exactly what
		// was tried, and the window has its margin left.
		now, why := e.read(ctx, t, tg.addr)
		keptStep := func(why Reason) { e.note(tg.addr, LogStep{Kind: StepKept, Outcome: OutcomeFailed, Reason: why}) }
		switch {
		case why == ReasonDocumentNotShown:
			// A document of the agent's names came during the try: the
			// confirmation, sent whole, would remove it.
			keptStep(why)
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonGates)
		case why != "":
			keptStep(ReasonUnreachable)
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonGates)
		case !sameConfig(now, sent):
			back, known := e.wentBack(ctx, t, tg.addr, now, before)
			if !known {
				keptStep(ReasonUnreachable)
				return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonWindow)
			}
			if back {
				keptStep(ReasonWindow)
				e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: ReasonWindow})
				return e.end(ctx, r, RolledBack, ReasonWindow)
			}
			keptStep(ReasonOverwritten)
			return e.end(ctx, r, Failed, ReasonOverwritten)
		case e.cfg.Now().After(tried.Add(tw.window - tw.margin)):
			keptStep(ReasonWindow)
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonWindow)
		}
		err := e.send(ctx, t, tg.addr, sent, ModeNoReboot, tw)
		if errors.Is(err, ErrLocked) && try < e.cfg.LockRetries {
			keptStep(ReasonLocked)
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonCanceled)
			}
			wait *= 2
			continue
		}
		if err != nil {
			keptStep(ReasonConfirm)
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonConfirm)
		}
		break
	}
	// Read back: what runs and what is kept must both be what was sent.
	// The configuration is kept already: a rollout called off now still
	// reads it back, so that the machine's state is what it holds.
	ctx = context.WithoutCancel(ctx)
	failKept := func(why Reason) MachineResult {
		e.note(tg.addr, LogStep{Kind: StepKept, Outcome: OutcomeFailed, Reason: why})
		return e.end(ctx, r, Failed, why)
	}
	back, why := e.read(ctx, t, tg.addr)
	switch why {
	case "":
	case ReasonDocumentNotShown:
		// It runs a document of the agent's names, which was not sent.
		return failKept(ReasonOverwritten)
	default:
		return failKept(ReasonReadBack)
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	read, found, err := t.StoredConfig(rctx, tg.addr)
	cancel()
	if err != nil || !found {
		return failKept(ReasonReadBack)
	}
	// Kept with a document the owner's part leaves out: not what was sent.
	if stored, why := ownerOf(read); why != "" || !sameConfig(back, sent) || !sameConfig(stored, sent) {
		return failKept(ReasonOverwritten)
	}
	e.note(tg.addr, LogStep{Kind: StepKept, Outcome: OutcomeDone})
	return e.end(ctx, r, Confirmed, "")
}

// refusedOrLost decides a try that did not answer well. Talos refused it
// when the machine is seen holding its old configuration for the whole of
// an apply's time; seen holding what was sent, or not seen at all, the
// answer was lost and the window decides.
func (e *Engine) refusedOrLost(ctx context.Context, t Talos, r MachineResult, tg target, before, sent []byte, tried time.Time, tw timing) MachineResult {
	until := e.cfg.Now().Add(e.cfg.ApplyTimeout)
	for {
		// Only looked at, as in calledOffUnknown and afterWindow: whether
		// the try took is a question of the owner's part, the one sent.
		now, why := e.look(ctx, t, tg.addr)
		if why != "" || !sameConfig(now, before) {
			e.note(tg.addr, LogStep{Kind: StepSentTry, Outcome: OutcomeFailed, Reason: ReasonAnswerLost, Seconds: seconds(tw.window)})
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonAnswerLost)
		}
		if !e.cfg.Now().Before(until) {
			r.State = Pending
			e.note(tg.addr, LogStep{Kind: StepSentTry, Outcome: OutcomeFailed, Reason: ReasonTalos, Seconds: seconds(tw.window)})
			return e.refused(ctx, r, tg, ReasonTalos)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			e.note(tg.addr, LogStep{Kind: StepSentTry, Outcome: OutcomeFailed, Reason: ReasonCanceled, Seconds: seconds(tw.window)})
			return e.calledOffUnknown(ctx, t, r, tg, before, sent, tried, tw)
		}
	}
}

// calledOffUnknown is a rollout called off while it was not known whether
// the try took: nothing more is sent, and the machine is read, with reads
// only, as refusedOrLost reads it. Seen holding its old configuration for
// the whole of an apply's time, it is rolled back (the try did not take, or
// was taken back); seen otherwise, its window decides.
func (e *Engine) calledOffUnknown(ctx context.Context, t Talos, r MachineResult, tg target, before, sent []byte, tried time.Time, tw timing) MachineResult {
	if abandoned(ctx) {
		return e.left(r)
	}
	ctx = context.WithoutCancel(ctx)
	until := e.cfg.Now().Add(e.cfg.ApplyTimeout)
	for {
		now, why := e.look(ctx, t, tg.addr)
		if why != "" || !sameConfig(now, before) {
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonCanceled)
		}
		if !e.cfg.Now().Before(until) {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: ReasonCanceled})
			return e.end(ctx, r, RolledBack, ReasonCanceled)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeFailed, Reason: ReasonCanceled})
			return e.end(ctx, r, Failed, ReasonCanceled)
		}
	}
}

// afterWindow waits past the TRY window for the machine to hold its
// configuration from before. Seen: rolled back, for the reason given.
// Still the one tried after a lost answer of the confirmation: the engine
// cannot say it is kept. Anything else, or nothing read: failed.
//
// A rollout called off after the try was sent (canceled, the Lease lost,
// the process ending) sends nothing more, and still reads the machine,
// with reads only, until its window has taken the try back: the reason is
// then canceled. The process may be ended before; the window acts without
// it.
func (e *Engine) afterWindow(ctx context.Context, t Talos, r MachineResult, tg target, before, sent []byte, tried time.Time, tw timing, why Reason) MachineResult {
	until := tried.Add(tw.window + e.cfg.RollbackWait)
	seen := ReasonRollbackNotSeen
	said := false
	for {
		if abandoned(ctx) {
			// Left to the session that takes the request over: it judges
			// the machine; this run says nothing more of it, not even in
			// an Event.
			return e.left(r)
		}
		if ctx.Err() != nil {
			ctx, why = context.WithoutCancel(ctx), ReasonCanceled
			e.calledOffUnderTry(&said, tg.addr, tried.Add(tw.window))
		}
		if now, rwhy := e.look(ctx, t, tg.addr); rwhy == "" {
			if sameConfig(now, sent) && (before == nil || !sameConfig(now, before)) {
				seen = ReasonRollbackNotSeen
			} else if back, known := e.wentBack(ctx, t, tg.addr, now, before); back {
				e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: why})
				return e.end(ctx, r, RolledBack, why)
			} else if known {
				seen = ReasonOverwritten
			}
		}
		if !e.cfg.Now().Before(until) {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeFailed, Reason: seen})
			return e.end(ctx, r, Failed, seen)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			if ctx.Err() == nil {
				// A sleep that failed without its context ending.
				e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeFailed, Reason: ReasonCanceled})
				return e.end(ctx, r, Failed, ReasonCanceled)
			}
			ctx, why = context.WithoutCancel(ctx), ReasonCanceled
			e.calledOffUnderTry(&said, tg.addr, tried.Add(tw.window))
		}
	}
}

// calledOffUnderTry logs, once per machine (said), what a call-off means
// for the machine under its try: the agent sends it nothing more, and
// watches whether Talos's own window takes the change back (a confirmation
// sent before may have taken). The agent does not end the try early: a
// write after a call-off may come from a process that no longer holds the
// request, and a refused restoring apply ends Talos's timer on some lines.
func (e *Engine) calledOffUnderTry(said *bool, addr string, windowEnds time.Time) {
	if *said {
		return
	}
	*said = true
	e.cfg.Log.Info("agent: apply: the rollout was called off with a machine under its try; the agent sends it nothing more and watches whether Talos takes the change back when its window ends",
		"machine", addr, "windowEnds", windowEnds.UTC().Format(time.RFC3339))
}

// send is one apply, bounded in time; only its class comes back.
func (e *Engine) send(ctx context.Context, t Talos, node string, cfg []byte, mode Mode, tw timing) error {
	actx, cancel := context.WithTimeout(ctx, e.cfg.ApplyTimeout)
	defer cancel()
	if e.cfg.Memory != nil {
		e.cfg.Memory.Forget(node)
	}
	err := t.Apply(actx, node, cfg, mode, tw.window)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrLocked):
		return ErrLocked
	}
	return ErrApply
}

// restarting is, for each static pod of the machine the change restarts,
// the version of its status before the try.
func (e *Engine) restarting(ctx context.Context, t Talos, tg target, before, sent []byte) (map[string]uint64, Reason) {
	prefixes := restarts(before, sent)
	if len(prefixes) == 0 {
		return nil, ""
	}
	if !tg.controlPlane {
		// A worker runs none of the control plane's pods.
		return nil, ""
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	pods, err := t.StaticPods(rctx, tg.addr)
	if err != nil {
		return nil, ReasonUnreachable
	}
	out := map[string]uint64{}
	for _, p := range prefixes {
		out[p] = 0
		for _, pod := range pods {
			if strings.HasPrefix(pod.ID, p) {
				out[p] = pod.Version
			}
		}
	}
	return out, ""
}

// gates waits for the machine to pass every gate Stable reads in a row,
// after the settling time, and before the window less its margin ends. A
// static pod the change restarts counts only with a status changed since
// the try (pods).
//
// For a change of the node metadata class (nw), the wait until the Node
// shows the change replaces the settling time; a Node that does not show it
// within NodeWait fails the gates.
//
// The settling time, or the wait for the Node, is a step of the machine's
// log; so is the outcome of the gates, with the last gate that did not
// pass.
func (e *Engine) gates(ctx context.Context, t Talos, tg target, cps []target, tried time.Time, pods map[string]uint64, tw timing, nw *metaWait, fresh []int) bool {
	if nw != nil {
		shown, took := e.nodeShows(ctx, nw, tg.addr, tried)
		if !shown {
			why := ReasonGates
			if ctx.Err() != nil {
				why = ReasonCanceled
			}
			e.note(tg.addr, LogStep{Kind: StepNodeShows, Outcome: OutcomeFailed, Reason: why, Gate: GateNodeNotShown, GateMachine: tg.addr, Seconds: seconds(took)})
			return false
		}
		e.note(tg.addr, LogStep{Kind: StepNodeShows, Outcome: OutcomeDone, Seconds: seconds(took)})
	} else {
		if err := e.cfg.Sleep(ctx, tw.settle); err != nil {
			e.note(tg.addr, LogStep{Kind: StepSettled, Outcome: OutcomeFailed, Reason: ReasonCanceled, Seconds: seconds(tw.settle)})
			return false
		}
		e.note(tg.addr, LogStep{Kind: StepSettled, Outcome: OutcomeDone, Seconds: seconds(tw.settle)})
	}
	deadline := tried.Add(tw.window - tw.margin)
	passed := 0
	var last failedGate
	failed := func(why Reason) bool {
		e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeFailed, Reason: why, Gate: last.gate, GateMachine: last.machine})
		return false
	}
	for {
		if ctx.Err() != nil {
			return failed(ReasonCanceled)
		}
		g, at := e.check(ctx, t, tg, cps)
		switch {
		case g != "":
			last = failedGate{g, at}
		case !e.restarted(ctx, t, tg, pods):
			last = failedGate{GatePodNotRestarted, tg.addr}
		case !e.apiAnswers(ctx):
			last = failedGate{GateAPIRefused, ""}
		case len(fresh) > 0 && len(e.freshPorts(ctx, tg.addr, fresh...)) != len(fresh):
			last = failedGate{GateNewConnection, tg.addr}
		default:
			// Last, once the rest held: the agent still lists the cluster
			// as it did when the rollout began.
			last = e.sees(ctx, t)
		}
		if last.gate == "" {
			passed++
			if passed >= e.cfg.Stable {
				return true
			}
		} else {
			passed = 0
		}
		if !e.cfg.Now().Add(e.cfg.Poll).Before(deadline) {
			return failed(ReasonGates)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return failed(ReasonCanceled)
		}
	}
}

// sees is one read of the agent's own sight: the machines it lists now
// (observe's list, which its snapshots take too, there also with a
// partial or unchecked list) must hold every machine the rollout named
// when it began (Engine.sight), and the list must come without an error. A
// change after which the agent sees less of the cluster (a machine's
// Talos API that stops answering the agent, which leaves its role
// unconfirmed; a list that loses a machine) is not kept: the hub would
// show the cluster offline, or part of it, and could not repair it. Read
// with every pass of the other gates, as they are. The machine it
// names is the first one missing; none when the list failed. With no
// machine to hold the list to, it fails: nothing could be told.
func (e *Engine) sees(ctx context.Context, t Talos) failedGate {
	if len(e.sight) == 0 || e.sightBroken {
		return failedGate{gate: GateMachinesNotListed}
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	members, err := t.Members(rctx)
	if err != nil {
		return failedGate{gate: GateMachinesNotListed}
	}
	listed := map[netip.Addr]bool{}
	for _, m := range members {
		for _, a := range m.Addresses {
			listed[a.Unmap()] = true
		}
	}
	for _, a := range e.sight {
		if !listed[a] {
			return failedGate{GateMachinesNotListed, a.String()}
		}
	}
	return failedGate{}
}

// The ports a new connection is opened to: the Talos API and the kubelet.
const (
	talosPort   = 50000
	kubeletPort = 10250
)

// freshPorts are the ports of only (all of talosPort and kubeletPort when
// none is named) that a new connection to addr reached now. None without
// cfg.Dial.
func (e *Engine) freshPorts(ctx context.Context, addr string, only ...int) []int {
	if e.cfg.Dial == nil {
		return nil
	}
	if len(only) == 0 {
		only = []int{talosPort, kubeletPort}
	}
	var out []int
	for _, port := range only {
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		err := e.cfg.Dial(rctx, addr, port)
		cancel()
		if err == nil {
			out = append(out, port)
		}
	}
	return out
}

// metaWait is what the gates of a change of the node metadata class wait
// for: the Node, read through r, showing exp.
type metaWait struct {
	r      observe.NodeMetaReader
	taints TaintReader // when exp names a taint
	exp    nodeExpect
}

// failedGate is a gate that did not pass and the address of the machine it
// read ("" when it read none: the Kubernetes API, or no Talos API).
type failedGate struct {
	gate    Gate
	machine string
}

// seconds is a duration in whole seconds, rounded up.
func seconds(d time.Duration) int {
	return int((d + time.Second - 1) / time.Second)
}

// apiAnswers is the Kubernetes API answering the agent's own account.
func (e *Engine) apiAnswers(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	return e.cfg.APIAnswers(rctx) == nil
}

// restarted says whether every static pod the change restarts shows a
// status newer than before the try, and Ready.
func (e *Engine) restarted(ctx context.Context, t Talos, tg target, pods map[string]uint64) bool {
	if len(pods) == 0 {
		return true
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	now, err := t.StaticPods(rctx, tg.addr)
	if err != nil {
		return false
	}
	for prefix, was := range pods {
		fresh := false
		for _, p := range now {
			if strings.HasPrefix(p.ID, prefix) && p.Ready && p.Version > was {
				fresh = true
			}
		}
		if !fresh {
			return false
		}
	}
	return true
}

// prevCheck is the reading again of the workers confirmed in the batch
// before, shared by the machines of a batch: a machine takes a reading
// made after its own gates passed, or makes one, while the others of its
// batch wait for it. One reading reads every worker of the batch before and
// stops at the first that does not pass.
type prevCheck struct {
	workers []target
	mu      sync.Mutex
	at      time.Time // when the last reading began; zero for none
	last    failedGate
}

func (p *prevCheck) check(ctx context.Context, e *Engine, cps []target) failedGate {
	passed := e.cfg.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.at.IsZero() && !p.at.Before(passed) {
		return p.last
	}
	// A reading that does not end (a panic, which the machine's own
	// recovery contains) stays a failure for whoever takes it after.
	p.at, p.last = e.cfg.Now(), failedGate{gate: GateUnreachable}
	got := failedGate{}
	for _, w := range p.workers {
		if f := e.stillHealthy(ctx, w, cps); f.gate != "" {
			got = f
			break
		}
	}
	p.last = got
	return p.last
}

// stillHealthy is one read of the gates of a machine changed before: the
// gate that did not pass, or none.
func (e *Engine) stillHealthy(ctx context.Context, tg target, cps []target) failedGate {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return failedGate{GateUnreachable, tg.addr}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	g, at := e.check(ctx, t, tg, cps)
	return failedGate{g, at}
}

// controlPlanesSettled is the gate of every control plane before a batch
// of workers and before each control plane's own gates (settled).
func (e *Engine) controlPlanesSettled(ctx context.Context, cps []target, before string) (healthy bool, failed failedGate, waited bool) {
	return e.settled(ctx, before, func() failedGate { return e.controlPlanesCheck(ctx, cps) })
}

// settled is a gate read before a change: read is one look at it, before
// names what is waited for ("workers" or a machine's address), for the
// log. A first look that passes passes. A look that does not is not final:
// a machine can miss one read, a control plane just confirmed most of all.
// The gate is then read afresh each Poll, as a machine's gates are after
// its try, and passes only after Stable reads in a row, each read
// begun within the settling time (Settle) from its first read; past it, or
// when the run is called off, it does not pass, and failed is the last
// gate that did not pass. waited says that it read more than once: the
// caller then asks the run's term again and reads the gate once more after
// it.
func (e *Engine) settled(ctx context.Context, before string, read func() failedGate) (healthy bool, failed failedGate, waited bool) {
	deadline := e.cfg.Now().Add(e.cfg.Settle)
	need, passed := 1, 0
	for {
		if ctx.Err() != nil {
			return false, failed, waited
		}
		f := read()
		if f.gate == "" {
			passed++
			if passed >= need {
				return true, failedGate{}, waited
			}
		} else {
			if need == 1 {
				e.cfg.Log.Info("agent: apply: a machine did not pass the gate; reading again within the settling time",
					"before", before, "gate", f.gate, "machine", f.machine, "settle", e.cfg.Settle)
			}
			need, passed, failed = e.cfg.Stable, 0, f
		}
		if !e.cfg.Now().Add(e.cfg.Poll).Before(deadline) {
			return false, failed, waited
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return false, failed, waited
		}
		waited = true
	}
}

// controlPlanesCheck is one read of the gates of every control plane: the
// first gate that did not pass, or none.
func (e *Engine) controlPlanesCheck(ctx context.Context, cps []target) failedGate {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return failedGate{gate: GateUnreachable}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for _, cp := range cps {
		if g, at := e.check(ctx, t, cp, cps); g != "" {
			return failedGate{g, at}
		}
	}
	return failedGate{}
}

// machineCheck is one read of the gates of a machine, over a connection
// of its own.
func (e *Engine) machineCheck(ctx context.Context, tg target, cps []target) failedGate {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return failedGate{GateUnreachable, tg.addr}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	g, at := e.check(ctx, t, tg, cps)
	return failedGate{g, at}
}

// healthy is one read of the gates of a machine.
func (e *Engine) healthy(ctx context.Context, t Talos, tg target, cps []target) bool {
	g, _ := e.check(ctx, t, tg, cps)
	return g == ""
}

// check is one read of the gates of a machine: the gate that did not pass
// and the address of the machine it read, or "" when every gate passed.
// Only the gate's word comes back, never what Talos or the API server said.
//
// A control plane's API server passes only when Talos's status of its
// static pod says Ready and the server answers 200 to /readyz, asked now
// at the machine's address and the port its configuration gives
// (apiServerReady). The status alone is no proof that it runs: Talos keeps
// the last status it read when its read through the kubelet fails, and
// that read fails while the API server is down, so a status can stay Ready
// over an API server that is gone. It is kept as a condition that can only
// refuse.
func (e *Engine) check(ctx context.Context, t Talos, tg target, cps []target) (Gate, string) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	// The machine answers.
	if _, err := t.Version(rctx, tg.addr); err != nil {
		return GateUnreachable, tg.addr
	}
	// Talos says it is running and ready: its time, network, services,
	// static pods and its Kubernetes node's Ready condition.
	st, err := t.MachineStatus(rctx, tg.addr)
	switch {
	case err != nil:
		return GateUnreachable, tg.addr
	case st.Stage != "running":
		return GateNotRunning, tg.addr
	case !st.Ready || len(st.Unmet) > 0:
		for _, u := range st.Unmet {
			if u.Name == kubeletCondition {
				return GateKubeletNotReady, tg.addr
			}
		}
		return GateNotReady, tg.addr
	}
	services, err := t.Services(rctx, tg.addr)
	if err != nil {
		return GateUnreachable, tg.addr
	}
	up := func(id string) bool {
		for _, s := range services {
			if s.ID == id {
				return s.State == "Running" && s.Healthy && !s.HealthUnknown
			}
		}
		return false
	}
	if !up("kubelet") {
		return GateKubeletUnhealthy, tg.addr
	}
	if !tg.controlPlane {
		return "", ""
	}
	// A control plane: etcd running here and a member list of every
	// control plane, none a learner; every member asked now for its own
	// status, which must hold no error, a leader and no alarm; the API
	// server's pod Ready and the API server ready when asked.
	if !up("etcd") {
		return GateEtcdUnhealthy, tg.addr
	}
	members, err := t.EtcdMembers(rctx, tg.addr)
	if err != nil {
		return GateUnreachable, tg.addr
	}
	if len(members) != len(cps) {
		return GateEtcdMembers, tg.addr
	}
	for _, m := range members {
		if m.Learner {
			return GateEtcdMembers, tg.addr
		}
	}
	for _, cp := range cps {
		if ok, err := t.EtcdMemberHealthy(rctx, cp.addr); err != nil || !ok {
			return GateEtcdMember, cp.addr
		}
	}
	pods, err := t.StaticPods(rctx, tg.addr)
	if err != nil {
		return GateUnreachable, tg.addr
	}
	ready := false
	for _, p := range pods {
		if strings.HasPrefix(p.ID, "kube-system/kube-apiserver-") && p.Ready {
			ready = true
		}
	}
	if !ready || !e.apiServerReady(rctx, t, tg) {
		return GateAPIServer, tg.addr
	}
	return "", ""
}

// apiServerReady asks the control plane's API server at the address the
// agent names the machine by (tg.addr, its node IP) and the port of its
// configuration whether it is ready: true only for an answer 200. The
// machine's Node must carry the control-plane role first
// (notControlPlaneNode): the machine says itself that it is a control
// plane (discovery), and its token goes to no machine whose Node does not
// say so too; the reader sends the request only to a certificate with the
// API server's subject, the check that holds against anyone who may write
// Nodes. A Node or a port that cannot be read fails, as does every answer
// that is not 200. The log says the class of a failure when it changes,
// never the answer's body.
func (e *Engine) apiServerReady(ctx context.Context, t Talos, tg target) bool {
	if cp, err := e.cfg.Roles.ControlPlane(ctx, tg.addr); err != nil || !cp {
		e.saidAPIServer(tg.addr, apigate.ClassNotControlPlaneNode)
		return false
	}
	port, err := t.APIServerPort(ctx, tg.addr)
	if err != nil {
		e.saidAPIServer(tg.addr, apigate.ClassPortUnread)
		return false
	}
	class := apigate.Ask(ctx, e.cfg.APIServer, tg.addr, port, e.cfg.ReadyzTimeout)
	e.saidAPIServer(tg.addr, class)
	return class == ""
}

// saidAPIServer logs the class of a control plane's API server's answer
// ("" for ready) when it differs from the last one logged for that
// address. A first ready is not logged.
func (e *Engine) saidAPIServer(addr, class string) {
	if !e.apiSaid.Changed(addr, class) {
		return
	}
	if class == "" {
		e.cfg.Log.Info("apply: a control plane's API server answers ready again", "machine", addr)
		return
	}
	e.cfg.Log.Info("apply: a control plane's API server does not answer ready", "machine", addr, "class", class)
}

// left ends a machine of a run left to a takeover: nothing is recorded or
// told, since the run is reported no more.
func (e *Engine) left(r MachineResult) MachineResult {
	r.State, r.Reason, r.Ended = Failed, ReasonCanceled, e.cfg.Now()
	return r
}

// end gives a machine its last state, records it and logs it.
func (e *Engine) end(ctx context.Context, r MachineResult, s State, why Reason) MachineResult {
	r.State, r.Reason, r.Ended = s, why, e.cfg.Now()
	if r.Started.IsZero() {
		r.Started = r.Ended
	}
	e.step(ctx, r.Machine, r.ControlPlane, s, why)
	return r
}

// refused ends a machine that is not tried: refused, or rolled back when a
// takeover saw that the request's own try had been on it and went back.
func (e *Engine) refused(ctx context.Context, r MachineResult, tg target, why Reason) MachineResult {
	if tg.wentBack && why != ReasonNoChange {
		return e.end(ctx, r, RolledBack, why)
	}
	return e.end(ctx, r, Refused, why)
}

// step logs a machine's state and writes its Event, unless the run was
// left to a takeover.
func (e *Engine) step(ctx context.Context, machine string, controlPlane bool, s State, why Reason) {
	level := slog.LevelInfo
	if s.Bad() {
		level = slog.LevelWarn
	}
	e.cfg.Log.Log(context.Background(), level, "agent: apply: a machine's step ended", "machine", machine, "state", string(s), "reason", string(why))
	if abandoned(ctx) {
		// The session that takes the request over writes what ends.
		return
	}
	if err := e.record(ctx, machine, controlPlane, s, why); err != nil {
		e.cfg.Log.Warn("agent: apply: the Event of a step was not written", "machine", machine, "state", string(s))
	}
}

// record writes a step's Event, also when the rollout was called off.
func (e *Engine) record(ctx context.Context, machine string, controlPlane bool, s State, why Reason) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return e.cfg.Events.Record(rctx, Step{Machine: machine, ControlPlane: controlPlane, State: s, Reason: why})
}

// sameConfig says whether two configurations are equal, parsed: the same
// documents with the same leaves. One that cannot be read equals nothing,
// and so does one the machinery panics on.
func sameConfig(a, b []byte) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	if a == nil || b == nil {
		return false
	}
	pa, err := loadQuiet(a)
	if err != nil {
		return false
	}
	pb, err := loadQuiet(b)
	if err != nil {
		return false
	}
	fa, err := flatten(pa)
	if err != nil {
		return false
	}
	fb, err := flatten(pb)
	if err != nil {
		return false
	}
	return len(changes(fa, fb)) == 0
}

// announce tells a Planner every machine the rollout will take, in its
// order: the control planes, then the workers, each still Pending. A
// machine the plan already ended (one no part reaches) was told by its own
// step before, and stands before them in the relay's list; one not chosen
// is told only by the final report.
func (e *Engine) announce(targets []target, ms []MachineResult) {
	p, ok := e.cfg.Events.(Planner)
	if !ok {
		return
	}
	var planned []Step
	for _, cp := range []bool{true, false} {
		for i, t := range targets {
			if t.controlPlane == cp && t.chosen && ms[i].State == Pending {
				planned = append(planned, Step{Machine: t.addr, ControlPlane: t.controlPlane, State: Pending})
			}
		}
	}
	p.Planned(planned)
}
