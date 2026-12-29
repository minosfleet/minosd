// Package run is the agent's loop: it gets the agent its identity for the
// hub, opens a session, reads the cluster and sends what it read as a full
// snapshot, every period and whenever the hub asks for one.
//
// What the loop does is decided here and by the cluster's owner, never by
// the hub. In the observe mode an answer of the hub can make the agent send
// a snapshot, wait, or stop reporting, and nothing else: the loop reads the
// cluster through a function it is given and writes to no machine. In the
// manage mode, which the owner sets on the agent's Deployment, the hub may
// also offer apply requests, upgrade requests and agent updates, which the
// loop hands to the Applier, Upgrader and Updater it is given.
//
// The agent sends no deltas. With a hub that says in its session that it
// takes numbered snapshots, every read of the cluster takes the next
// sequence number of the stream, so that the hub's mark of the stream
// refuses a late copy of a snapshot older than the view; with a hub that
// does not say so, every snapshot reflects position 0 of its stream.
package run

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/report"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Link is the agent's end of the link: *linkclient.Client.
type Link interface {
	Load(ctx context.Context) (bool, error)
	Enrol(ctx context.Context, joinTokenFile string) error
	RenewalDue() bool
	// NotAfter is the end of the certificate held; zero for none.
	NotAfter() time.Time
	Renew(ctx context.Context) error
	Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error)
	SendSnapshot(ctx context.Context, epoch uint64, s linkclient.Snapshot, from int) (int, error)
	// Leave says goodbye in the session of the epoch and the stream.
	Leave(ctx context.Context, epoch uint64, stream string) error
	// HandOver ends the session of the epoch and the stream because this
	// pod gives up the Lease; not a goodbye. upgradeRequest names an
	// upgrade request handed over at a step's boundary, "" for none.
	HandOver(ctx context.Context, epoch uint64, stream, upgradeRequest string) error
	// Intent reads the cluster's intent in the session; ok is false when
	// there is none.
	Intent(ctx context.Context, epoch uint64, stream string) (in linkclient.Intent, ok bool, err error)
	// ReportIntent sends one machine's comparison in the session.
	ReportIntent(ctx context.Context, epoch uint64, stream string, r linkclient.IntentReport) error
	// Poll asks for the next apply request, agent update, upgrade request
	// or resume of one in the session; ok is false when none waits.
	// upgrades says whether the agent said in the session that it runs
	// upgrade requests: without it an upgrade request is not an answer.
	Poll(ctx context.Context, epoch uint64, stream string, upgrades, takeover bool) (offer linkclient.ApplyOffer, ok bool, err error)
	// ReportUpgrade reports the upgrade request the agent runs; stop says
	// that the run stops.
	ReportUpgrade(ctx context.Context, epoch uint64, stream string, p linkclient.UpgradeProgress) (stop bool, pauses linkclient.UpgradePauses, err error)
	// ReportUpgradeCheck sends the answer to a check of an upgrade.
	ReportUpgradeCheck(ctx context.Context, epoch uint64, stream string, a linkclient.UpgradeCheckAnswer) error
	// ReportApply reports the request the agent runs; stop says that the
	// run stops.
	ReportApply(ctx context.Context, epoch uint64, stream string, p linkclient.ApplyProgress) (stop bool, err error)
	// ApplyWait waits for the hub's word that an apply request of the
	// cluster was made or canceled; mark is the last answer's, 0 for none.
	ApplyWait(ctx context.Context, epoch uint64, stream string, mark uint64) (word bool, next uint64, err error)
	// ReportUpdate says what the agent did with an agent update offered in
	// the session: refused is "" when it changed its image.
	ReportUpdate(ctx context.Context, epoch uint64, stream, request, refused string) error
	// ConfigImportPoll asks for a config import an operator asked for;
	// ConfigImportRead sends one machine of its read, or with m nil says
	// the read is too large.
	ConfigImportPoll(ctx context.Context, epoch uint64, stream string) (linkclient.ConfigImportOffer, bool, error)
	ConfigImportRead(ctx context.Context, epoch uint64, stream, request string, m *linkclient.ConfigImportMachine, total uint32) error
	// ReadFailed says that the cluster could not be read, and why.
	ReadFailed(ctx context.Context, epoch uint64, stream string, reason linkclient.ReadFailure) error
	// IntentMatch says which machine each layer of the intent's version
	// that names its machine by keys matches.
	IntentMatch(ctx context.Context, epoch uint64, stream string, version uint64, digest string, outcomes []linkclient.MatchOutcome) error
	// Binding names the binding of the identity held; empty for none.
	Binding() string
	// Close ends the idle connections: the next call dials anew, with the
	// identity in use.
	Close()
}

// The defaults.
const (
	// DefaultPeriod is how often a snapshot is sent. The hub's view of a
	// cluster comes from snapshots, so the period is how old that view may
	// be; and the hub keeps a session for its stream only while
	// it hears of it within its session timeout of 90 seconds, so a period
	// below that keeps the session with the agent that reports. A pass
	// reads every machine once.
	DefaultPeriod = 60 * time.Second
	MinPeriod     = 10 * time.Second
	MaxPeriod     = time.Hour

	// MaxMachines is the most machines of one cluster the agent reads: the
	// hub takes no more of one view. A cluster with more is reported up to
	// here, with a problem that says so; a test holds the figure to the
	// hub's.
	MaxMachines = 256

	defaultBackoffMin = time.Second
	defaultBackoffMax = 5 * time.Minute
	defaultBusyMin    = 5 * time.Second
	// defaultBusyMax bounds the wait after a Busy answer: a pod that took
	// the Lease from one that stopped hard asks again within 10 seconds of
	// the old session's end, at the price of a Hello (one store write at
	// the hub) every 5 to 10 seconds until then.
	defaultBusyMax = 10 * time.Second
	// defaultStoppedPoll is how often a stopped agent looks whether the
	// owner put another join token into its file.
	defaultStoppedPoll = 30 * time.Second
	// defaultUnidentified is how long a term may go without an identity
	// before the pod gives the Lease up: room for six enrolment tries,
	// and less than the hub's two minutes to "stale".
	defaultUnidentified = 90 * time.Second
	// repeatStatus is how often a state that lasts is said again.
	repeatStatus = 10 * time.Minute
	// maxAtOnce is how many steps may follow each other without a pause.
	maxAtOnce = 4

	// GoodbyeTimeout bounds a goodbye from its start to its end: the read
	// of the Deployment and the Leave together. The pod's grace period is
	// far longer; the goodbye must not take it.
	GoodbyeTimeout = 2 * time.Second
	// goingTimeout bounds the read of the Deployment within it.
	goingTimeout = time.Second

	// HandOverTimeout bounds a hand-over: the one HandOver call. Like the
	// goodbye it must not take the pod's grace period, and the Lease is
	// given up only after it.
	HandOverTimeout = 2 * time.Second
)

// Config is what an Agent is made from.
type Config struct {
	Link Link
	// Collect reads the cluster once: (*observe.Collector).Collect.
	Collect func(ctx context.Context) (observe.Snapshot, error)
	// KeyGeneration names the digest key in use, for Hello.
	KeyGeneration func(ctx context.Context) (string, error)
	// Version is the version of the agent's program, told to the hub in
	// every Hello. One without the form of a version (a development build,
	// "(devel)", a Go pseudo-version) is not sent: the hub would take it
	// as none, and free text is not what it shows.
	Version string
	// JoinTokenFile is the path of the file with the join token. The loop
	// never reads it: it hands the path to the link and looks at the
	// file's time and size to see that the owner replaced it.
	JoinTokenFile string
	// CanKeepIdentity, when set, is asked before a join token is spent:
	// whether a new identity can be kept. A token spent for an identity
	// that cannot be kept is lost.
	CanKeepIdentity func(ctx context.Context) error
	// Going, when set, reads whether the agent's own Deployment is going
	// for good: kube.Going. Only Goodbye asks it.
	Going func(ctx context.Context) (bool, error)
	// Period is how often a snapshot is sent; zero for DefaultPeriod.
	Period time.Duration
	Log    *slog.Logger

	// What tests shorten; zero for the defaults.
	BackoffMin, BackoffMax time.Duration
	BusyMin, BusyMax       time.Duration
	StoppedPoll            time.Duration
	// Unidentified is how long a term may go without an identity for the
	// hub before this pod gives the Lease up (giveWay); zero for
	// defaultUnidentified.
	Unidentified time.Duration
	// Now is the clock; nil for time.Now.
	Now func() time.Time
	// Compare, when set, compares the machines named by their addresses
	// with the intent and returns a report for each machine it could
	// decide. It reads and never writes. Without it the agent never asks
	// for the intent.
	// all are every machine of the snapshot, machines those to compare.
	Compare func(ctx context.Context, in linkclient.Intent, machines, all []string) []linkclient.IntentReport
	// Memory, when set, is what the machines held at the comparisons the
	// hub took (compare.Memory): Taken after each, Clear when a session
	// begins.
	Memory interface {
		Taken(machine string)
		Clear()
	}
	// Match, when set, says which machine each layer of the intent that
	// names its machine by keys matches among the machines named, as
	// compare.Pass.Match does; it reads and never writes. Its answer goes
	// to a hub whose session said intent_match, before the comparison.
	Match func(ctx context.Context, in linkclient.Intent, machines []string) []linkclient.MatchOutcome
	// KubernetesCA, when set, names the cluster by the CA certificates of
	// the agent's pod (clusterca.OfPod), as the link says it in Hello: the
	// agent asks for a new session when the owner replaced them.
	KubernetesCA func() []string
	// ConfigImport is the owner's setting of config imports, from the
	// agent's Deployment: linkclient.ConfigImportAllowed or
	// ConfigImportForbidden; "" says nothing. Only an allowed agent asks
	// for an import.
	ConfigImport string
	// ReadImport, when set, reads the machines of a config import, as
	// compare.Pass.ReadImport does, rendering each from in when there is
	// one; it reads and never writes.
	ReadImport func(ctx context.Context, machines []string, contract string, in *linkclient.Intent) ([]linkclient.ConfigImportMachine, bool)
	// ApplyPoll and ApplyBeat override how often a request is asked for
	// and how often a run is reported when nothing changed; tests shorten
	// them.
	ApplyPoll, ApplyBeat time.Duration
	// CheckBound overrides how long a check of an upgrade may take, for
	// tests; the zero value is checkBound.
	CheckBound time.Duration
	// ApplySilence overrides how long a run goes on without a report the
	// hub took; ApplyLastWord how long the end of a term waits for a run.
	ApplySilence, ApplyLastWord time.Duration
	// Apply, when set, runs apply requests: the agent is in the manage
	// mode, which the owner set on its Deployment, and says so in every
	// Hello. Only the manage build sets it. Without it the agent says
	// observe and never asks for a request.
	Apply Applier
	// Update, when set with Apply, is the agent update of the manage
	// build: it reads the agent's own image for every Hello and changes it
	// when the hub offers an update. Only the manage build sets it.
	Update Updater
	// Template, when set with Apply, reads the agent's own Deployment and
	// says whether it still runs the manage mode (its container is told
	// --mode=manage). Once it says no, this process acts as the manage
	// mode no more: it takes no offer, its term ends as at a lost Lease,
	// and it gives the Lease up (Retired), so that a pod of the
	// Deployment's current template serves, until Template says manage
	// again (Rejoin). An error decides nothing: no
	// offer is taken until it is read. Only the manage build sets it.
	Template func(ctx context.Context) (manage bool, err error)
	// OwnTemplate, when set with Update, reads the agent's own Deployment
	// and says whether it runs the manage mode with the image this
	// process runs: a process that took an agent update serves again only
	// then (Rejoin). An error decides nothing. Without it such a process
	// never serves again. Only the manage build sets it.
	OwnTemplate func(ctx context.Context) (own bool, err error)
	// TemplateEvery overrides how often Template is read while nothing
	// is asked of the hub (templateEvery); tests shorten it.
	TemplateEvery time.Duration
	// Upgrade, when set with Apply, runs upgrade requests: the agent says
	// so in a Hello when it is ready (Upgrader.Ready). Only the manage
	// build sets it.
	Upgrade Upgrader
	// UpgradeFence overrides UpgradeFence; tests shorten it.
	UpgradeFence time.Duration
	// RightsPause overrides how long a Hello waits before the rights that
	// got no answer are asked again (10 s); tests shorten it.
	RightsPause time.Duration
}

// The states an agent says it is in.
const (
	StateStarting   = "starting"
	StateEnrolling  = "enrolling"
	StateConnecting = "connecting"
	StateWaiting    = "waiting"
	StateReporting  = "reporting"
	StateStopped    = "stopped"
)

// Status is what the agent says of itself.
type Status struct {
	State string
	// Why names the reason of a state that is not reporting.
	Why string
	// Published counts the snapshots the hub published since the start.
	Published int
}

// tokenStamp tells one content of the join token file from the next
// without reading it.
type tokenStamp struct {
	mod  time.Time
	size int64
	ok   bool
}

// Agent is the loop and its state. It is used by one goroutine at a time.
type Agent struct {
	cfg Config
	log *slog.Logger
	now func() time.Time
	// version is cfg.Version when it has the form of a version, else "".
	version string

	// identity: the link holds an identity that was loaded or enrolled in
	// this term.
	identity bool
	// stopped is why the agent does not report, when the hub's answer was
	// final for its certificate; empty otherwise.
	stopped string
	// tried is the join token file as it was when the hub last answered an
	// enrolment with it, taken or refused: that token is spent.
	tried tokenStamp

	// binding is the binding of the identity the stream was begun under;
	// deadBinding the one the link held when the agent stopped, "" when
	// only this node's clock said that its certificate had ended.
	binding     string
	deadBinding string
	// refusedOnce is the certificate (its binding and end) under which the
	// agent made its one renewal after a refusal of its certificate
	// (refusedRenewer): another refusal under it is final.
	refusedOnce string
	stream      string
	highestSent uint64
	session     bool
	saidCA      []string // Config.KubernetesCA at the last Hello
	epoch       uint64
	// numbered says that the hub of the session takes numbered snapshots:
	// each read then takes the next sequence number of the stream.
	numbered bool
	// components says that the hub of the session takes the system
	// components; another hub is sent snapshots without them.
	components bool
	// settings says that the hub of the session takes the cluster's
	// settings; another hub is sent snapshots without them.
	settings bool
	// hostNames says that the hub of the session takes host names in
	// clear; another hub is sent their digests.
	hostNames bool
	// etcdMembers says that the hub of the session takes etcd's member id,
	// error count and leader flag; another hub is sent etcd's version only.
	etcdMembers bool
	// kernelAndBoot says that the hub of the session takes a machine's
	// kernel release and boot time; another hub is sent neither.
	kernelAndBoot bool
	// configNames says that the hub of the session takes kernel parameter
	// names and registry hosts in clear in the configuration; another hub
	// is sent their digests.
	configNames bool
	// holdsTaken says that it takes the pods disruption budgets hold in a
	// snapshot.
	holdsTaken bool
	// pinnedTaken says that it takes the pods a drain cannot move in a
	// snapshot.
	pinnedTaken bool
	// noIntent says that the hub of the session has no intent calls: the
	// agent asks no more until its next session. intent is the last intent
	// read, in memory only; nil for none.
	noIntent bool
	// intentTooLarge: the last read of the intent was larger than the
	// agent reads; it is said once until a read is taken again.
	intentTooLarge bool
	intent         *linkclient.Intent
	// configImports says that the hub of the session takes config imports.
	configImports bool
	// importRefused is the last import whose read the hub refused for what
	// it carries, and how often.
	importRefused struct {
		request string
		times   int
	}
	// apiServerAddressesProblem says that the hub of the session takes the
	// member list's problem code "no-api-server-addresses".
	apiServerAddressesProblem bool
	// membersPartialProblem says that the hub of the session takes the
	// member list's problem code "members-partial".
	membersPartialProblem bool
	// readFailures says that the hub of the session takes the word that
	// the cluster could not be read; failSaid is when it was last taken in
	// this session (zero for never), failWord which reason it was.
	readFailures bool
	// intentMatch says that the hub of the session takes IntentMatch.
	intentMatch bool
	failSaid    time.Time
	failWord    linkclient.ReadFailure

	// applyRequests says that the hub of the session takes apply requests;
	// noApply that it answered them "unimplemented" in this session.
	// nextPoll is when the next request is asked for; run is the request
	// being run, until the hub took the report of its end.
	applyRequests bool
	// applyTakeover says that the session's hub takes a running apply
	// request over in the next session: a run its term leaves is
	// abandoned, never reported (endRun).
	applyTakeover bool
	// abandoned is a run left to a takeover whose goroutine has not ended
	// yet: no request is asked for until it has, so that the engine is free.
	abandoned *applyRun
	noApply   bool
	// agentUpdates says that the hub of the session takes agent update
	// reports; updateReport is a report not yet taken.
	agentUpdates bool
	updateReport *pendingUpdate
	// updated says that this process took an agent update (or may have):
	// it says no image and asks for no apply request or update until its
	// Deployment names the image it runs again (Rejoin). Not reset by a
	// new session.
	updated bool
	// retired is why this process gave up acting as the manage mode, ""
	// while it acts (Rejoin clears it); nextTemplate is when Template is read next.
	// retired is read by the Lease's holder (Retired) after Run returned.
	retired string
	// yielding is the upgrade request this process handed over at a
	// step's boundary in its term, "" for none: Run returns, the HandOver
	// names it, and the Lease's holder waits before it takes the Lease
	// again (Yielded), so that the standby takes it. Reset by Run.
	yielding string
	// unidentified is why this process gave the Lease up in the term that
	// ended without an identity for the hub (giveWay), "" for no such
	// end; read by Yielded. Reset by Run.
	unidentified string
	// changing counts the engines at work on a request; read by Changing
	// from the Lease's holder.
	changing     atomic.Int32
	nextTemplate time.Time
	// rejoinFails counts the reads of Rejoin that failed in a row;
	// nextRejoin is when it reads again after them.
	rejoinFails int
	nextRejoin  time.Time
	nextPoll    time.Time
	run         *applyRun
	// endedFor is the apply request whose machines endedSeen holds: those
	// whose end the hub took; each such end owes a snapshot and comparison
	// (ends taken together share one).
	endedFor  string
	endedSeen map[string]bool
	// upgradeRequests says that this agent said in the session's Hello that
	// it runs upgrade requests and the hub takes them; upgradeWhy is why it
	// did not say so, as last logged. up is the upgrade request being run,
	// until its goroutine ended and the hub took its end (or it was
	// fenced); unread is when the first poll of the session whose answer
	// was not read began, zero when none.
	upgradeRequests bool
	upgradeWhy      string
	// drainHolds says that the session's Hello said that a held drain
	// pauses the run with the pods named (Upgrader's DrainHolds).
	drainHolds bool
	// drainHoldsSaid is what drainHoldsNow logged last: "", "yes", "no".
	drainHoldsSaid string
	// rightsUnread counts the reviews of the rights in a row that got no
	// answer before this Hello.
	rightsUnread int
	up           *upgradeRun
	// check is the check of an upgrade that runs, or ran last.
	check  *upgradeCheck
	unread time.Time
	// upRevisions numbers the reports of upgrade requests: the counter of
	// the request and session of the last run, which a run of the same
	// request in the same session goes on with.
	upRevisions *revisions
	// applyWaits says that the hub of the session takes ApplyWait. words
	// receives the epoch of a word the waiter heard, at most one held;
	// woken says that a word of this session came and the next apply step
	// asks at once. waiter is the goroutine that waits in this session,
	// also after it ended by itself.
	applyWaits bool
	words      chan uint64
	woken      bool
	waiter     *wordWaiter

	// pending is the snapshot being sent, next the number of its first
	// chunk that was not acknowledged, collectedAt when it was read.
	pending     *linkclient.Snapshot
	next        int
	collectedAt time.Time
	// nextAt is when the next pass is due; owed says that a snapshot is to
	// be sent before that.
	nextAt time.Time
	owed   bool
	again  int

	renewAfter time.Time
	renewWait  time.Duration
	backoff    time.Duration
	busy       time.Duration
	// failingSince is when the first of the failures tried again since the
	// hub last took a snapshot (or an enrolment) happened; failures counts
	// them (retrying).
	failingSince time.Time
	failures     int
	// retry is the failure the loop logs next; retryLogged is when it
	// last logged one (retried).
	retry       *retryNote
	retryLogged time.Time
	retryKey    string

	// status is read by other goroutines; statusAt is when it was logged.
	mu       sync.Mutex
	status   Status
	statusAt time.Time
}

// New returns an agent. It dials nothing and reads nothing.
func New(cfg Config) (*Agent, error) {
	if cfg.Link == nil || cfg.Collect == nil || cfg.KeyGeneration == nil || cfg.JoinTokenFile == "" || cfg.Log == nil {
		return nil, errors.New("run: the agent needs a link, a collector, the digest key's generation, the join token file and a log")
	}
	if cfg.Period == 0 {
		cfg.Period = DefaultPeriod
	}
	if cfg.Period < 0 {
		return nil, errors.New("run: the period must be positive")
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.BackoffMin, defaultBackoffMin)
	def(&cfg.BackoffMax, defaultBackoffMax)
	def(&cfg.BusyMin, defaultBusyMin)
	def(&cfg.BusyMax, defaultBusyMax)
	def(&cfg.StoppedPoll, defaultStoppedPoll)
	def(&cfg.Unidentified, defaultUnidentified)
	def(&cfg.ApplyPoll, applyPoll)
	def(&cfg.ApplyBeat, applyBeat)
	def(&cfg.CheckBound, checkBound)
	def(&cfg.ApplySilence, applySilence)
	def(&cfg.ApplyLastWord, applyLastWord)
	def(&cfg.UpgradeFence, UpgradeFence)
	def(&cfg.RightsPause, 10*time.Second)
	def(&cfg.TemplateEvery, templateEvery)
	a := &Agent{cfg: cfg, log: cfg.Log, now: cfg.Now, words: make(chan uint64, 1)}
	if allowlist.HasForm(allowlist.FormatVersion, cfg.Version) {
		a.version = cfg.Version
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.status = Status{State: StateStarting}
	a.newStream()
	return a, nil
}

// Status returns what the agent last said of itself. It may be called from
// another goroutine than the loop's.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// say records the state, and logs it when it changed or lasted.
func (a *Agent) say(level slog.Level, state, why string, attrs ...any) {
	a.mu.Lock()
	changed := a.status.State != state || a.status.Why != why
	a.status.State, a.status.Why = state, why
	if !changed && a.now().Sub(a.statusAt) < repeatStatus {
		a.mu.Unlock()
		return
	}
	a.statusAt = a.now()
	a.mu.Unlock()
	msg := "agent: " + state
	if why != "" {
		msg += ": " + why
	}
	a.log.Log(context.Background(), level, msg, append([]any{"state", state}, attrs...)...)
}

// retrying records a failure that is tried again, and returns wait, the
// back-off. The line is logged by the loop (retried), once it knows the
// wait it really takes: a followed request or a due poll shortens it.
func (a *Agent) retrying(state, why string, wait time.Duration, attrs ...any) time.Duration {
	now := a.now()
	if a.failures == 0 {
		a.failingSince = now
	}
	a.failures++
	a.mu.Lock()
	a.status.State, a.status.Why = state, why
	a.statusAt = now
	a.mu.Unlock()
	a.retry = &retryNote{state: state, why: why, backoff: wait, attrs: attrs}
	return wait
}

// retryNote is a failure retrying recorded and the loop has not logged.
type retryNote struct {
	state, why string
	backoff    time.Duration
	attrs      []any
}

// retried logs the failure retrying recorded, with the wait the loop takes
// before the next try. Unlike say, a failure that lasts is logged again. A
// line comes at every try whose wait is the back-off; at once when the
// failure differs from the last line (its state, why, error or hint); and,
// while a shortened wait brings the tries sooner, once a back-off has
// passed since the last line. So an owner reading the log during an outage
// sees that the agent keeps trying, since when, how often and when next.
// The last failure of a term that ends before the loop's wait is counted
// in tries and not logged: the next term starts without it.
func (a *Agent) retried(wait time.Duration) {
	n := a.retry
	if n == nil {
		return
	}
	a.retry = nil
	now := a.now()
	// A failure unlike the last one logged is logged at once.
	key := fmt.Sprint(n.state, "\x00", n.why, "\x00", n.attrs)
	if wait < n.backoff && now.Sub(a.retryLogged) < n.backoff && key == a.retryKey {
		return
	}
	a.retryLogged, a.retryKey = now, key
	a.log.Warn("agent: "+n.state+": "+n.why, append([]any{"state", n.state,
		"failingSince", a.failingSince.UTC().Format(time.RFC3339), "tries", a.failures,
		"nextTryIn", roughly(wait)}, n.attrs...)...)
}

// roughly is d in words: to the second, or to the millisecond below one.
func roughly(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// reached ends what retrying counts, saying once how long it lasted: what
// failed is done now (the hub took a snapshot, or an enrolment).
func (a *Agent) reached(what string) {
	if a.failures == 0 {
		return
	}
	a.log.Info("agent: "+what+" again after failures that were tried again",
		"failingSince", a.failingSince.UTC().Format(time.RFC3339), "tries", a.failures,
		"after", a.now().Sub(a.failingSince).Round(time.Second).String())
	a.failures, a.failingSince, a.retry, a.retryLogged = 0, time.Time{}, nil, time.Time{}
}

// name returns a random name in the form the link takes for a stream and a
// snapshot.
func name() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// The system's random source does not fail on a supported
		// platform; without it nothing here can be done safely.
		panic("run: no random bytes from the system")
	}
	return hex.EncodeToString(b[:])
}

// newStream gives the stream up and starts another: no session, nothing
// sent, a snapshot owed (A1, A7).
func (a *Agent) newStream() {
	a.stream, a.highestSent = name(), 0
	a.session, a.epoch, a.numbered, a.components, a.settings, a.hostNames, a.etcdMembers, a.kernelAndBoot, a.configNames, a.applyRequests, a.applyWaits, a.agentUpdates, a.upgradeRequests, a.applyTakeover = false, 0, false, false, false, false, false, false, false, false, false, false, false, false
	a.apiServerAddressesProblem, a.membersPartialProblem = false, false
	a.drainHolds, a.holdsTaken, a.pinnedTaken = false, false, false
	a.pending, a.owed = nil, true
}

// jitter returns a time between half of d and d.
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(d/2)+1))
	if err != nil {
		return d
	}
	return d/2 + time.Duration(n.Int64())
}

// fail returns how long to wait after something failed: twice as long as
// the time before, between the bounds, with jitter.
func (a *Agent) fail() time.Duration {
	a.backoff = grow(a.backoff, a.cfg.BackoffMin, a.cfg.BackoffMax)
	return jitter(a.backoff)
}

func grow(d, lo, hi time.Duration) time.Duration {
	switch {
	case d < lo:
		return lo
	case d*2 > hi:
		return hi
	}
	return d * 2
}

// Run is the loop. It is called while this process is the one agent of the
// cluster (it holds the Lease), and returns when ctx ends. Called again, it
// starts from what the Secret holds: another pod may have renewed the
// identity meanwhile.
func (a *Agent) Run(ctx context.Context) {
	a.identity, a.session, a.stopped = false, false, ""
	// A failure of the term before is not logged in this one.
	a.retry = nil
	a.owed = true
	a.mu.Lock()
	a.yielding, a.unidentified = "", ""
	a.mu.Unlock()
	// A term that never reads or enrols an identity gives the Lease up
	// after a while (giveWay); one that had an identity never does here.
	// The while is time waited, read from the process's own clock: never
	// from the agent's configurable clock (a.now), which judges
	// certificates and whose readings a test may move, so that a step of
	// that clock cannot end a term or put its end off.
	began, identified := time.Now(), false
	// A run of this term ends with it: its context is this one. So does
	// the wait for the hub's words, and an upgrade request's run, which
	// changes no machine once the term is over.
	defer a.endRun(ctx)
	defer a.endUpgrade()
	defer a.endCheck()
	defer a.unfollow()
	atOnce := 0
	for ctx.Err() == nil {
		wait := a.step(ctx)
		identified = identified || a.identity
		counting := !identified && a.unserved()
		if counting && time.Since(began) >= a.cfg.Unidentified {
			a.giveWay(time.Since(began))
		}
		if ctx.Err() != nil || a.Retired() || a.Yielded() {
			return
		}
		a.follow(ctx)
		// Never a tight loop, whatever the steps answer.
		if wait <= 0 {
			if atOnce++; atOnce < maxAtOnce {
				a.retried(0)
				continue
			}
			wait = a.cfg.BackoffMin
		}
		// The give-way is not put off by a long backoff.
		if left := a.cfg.Unidentified - time.Since(began); counting && wait > left {
			wait = max(left, time.Millisecond)
		}
		atOnce = 0
		a.retried(wait)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case epoch := <-a.words:
			t.Stop()
			a.heard(epoch)
		}
	}
}

// step does the one next thing and returns how long to wait before the
// step after it.
func (a *Agent) step(ctx context.Context) time.Duration {
	// An upgrade request's run outside its session changes nothing more.
	a.upgradeHeld()
	// A process whose Deployment no longer runs the manage mode, or that
	// took an agent update, ends its term and serves no more.
	if a.retireDue(ctx) {
		return 0
	}
	switch {
	case a.stopped != "":
		// A stopped agent reports to nobody: its run is called off.
		if a.run != nil {
			a.log.Warn("agent: the agent stopped reporting; the apply request it runs is called off", "request", a.run.request)
			a.drop(a.run)
		}
		return a.whileStopped(ctx)
	case !a.identity:
		// A run is not kept alive by a step that has no session.
		a.applySilent()
		return a.applyWait(a.identify(ctx))
	}
	// A renewal that ends the step leaves the identity unread (the next
	// step is the one above) or stops the agent: the silence is judged
	// there.
	if a.cfg.Link.RenewalDue() && !a.held() {
		if wait, ended := a.renew(ctx); ended {
			return a.applyWait(wait)
		}
	}
	if a.session && a.caReplaced() {
		// The hub hears it in Hello only.
		a.log.Info("agent: the cluster's Kubernetes CA certificate is another than the hub was told; asking for a session to say it")
		a.session = false
	}
	if !a.session {
		a.applySilent()
		return a.applyWait(a.hello(ctx))
	}
	// The run is reported first, and its silence judged after: a report
	// the hub takes now counts.
	wait, ended := a.applyStep(ctx)
	a.applySilent()
	if ended {
		return wait
	}
	return a.applyWait(a.snapshot(ctx))
}

// final reports whether the hub's answer is final for the certificate the
// agent holds: it stops reporting (A2).
func final(err error) bool {
	return errors.Is(err, linkclient.ErrRevoked) || errors.Is(err, linkclient.ErrUnknown) ||
		errors.Is(err, linkclient.ErrCertificate) || errors.Is(err, linkclient.ErrExpired)
}

// call makes a call of the link. An answer that would be final is asked
// for once more on a fresh connection before it is taken: a connection that
// was made before a renewal or a new enrolment still shows the certificate
// of before, and the hub's refusal of that one says nothing about the
// certificate in use.
func (a *Agent) call(fn func() error) error {
	err := fn()
	if errors.Is(err, linkclient.ErrRevoked) || errors.Is(err, linkclient.ErrUnknown) || errors.Is(err, linkclient.ErrCertificate) {
		a.cfg.Link.Close()
		a.log.Info("agent: the hub refused this agent's certificate; asking once more on a fresh connection", "answer", err.Error())
		err = fn()
	}
	return err
}

// refusedRenewer is a link whose key the hub pins: a refusal of its
// certificate may mean that another holder of the agent's identity renewed
// twice (linkclient.Client.RenewRefused).
type refusedRenewer interface {
	RenewRefused(ctx context.Context) error
}

// renewRefused makes the one renewal of an agent whose key the hub pins
// after the hub refused its certificate, once for each certificate. taken
// is true when the agent's directory held a newer identity, which the link
// now uses, or when the renewal got no answer: the agent goes on, and a
// renewal that got none is made again. Otherwise it returns the answer to
// take as final: ErrRevoked when the renewal revoked the binding (a copy
// of the agent's directory renewed), else the refusal it was given.
func (a *Agent) renewRefused(ctx context.Context, refusal error) (taken bool, final error) {
	r, ok := a.cfg.Link.(refusedRenewer)
	if !ok {
		return false, refusal
	}
	once := a.cfg.Link.Binding() + " " + a.cfg.Link.NotAfter().String()
	if a.refusedOnce == once {
		return false, refusal
	}
	a.refusedOnce = once
	err := r.RenewRefused(ctx)
	switch {
	case err == nil:
		a.log.Warn("agent: the hub refused this agent's certificate, and the agent's directory holds a newer one, which another process of this agent kept; the agent goes on with it")
		a.session = false
		return true, nil
	case errors.Is(err, linkclient.ErrRevoked):
		a.log.Warn("agent: the hub refused this agent's certificate, and revoked its binding at the renewal that followed: another holder of this agent's identity (a copy of its directory) renewed it")
		return false, err
	case errors.Is(err, linkclient.ErrCertificate):
		// Not a pinned key, or a certificate the hub refuses for its dates.
		return false, refusal
	case errors.Is(err, linkclient.ErrUnknown), ctx.Err() != nil:
		return false, refusal
	default:
		// Not an answer (the hub could not be reached, or the directory
		// could not be written): the renewal is made again at the next
		// refusal, and the agent is not stopped on a guess.
		a.refusedOnce = ""
		a.log.Warn("agent: the hub refused this agent's certificate, and the renewal that followed got no answer; it is made again at the next refusal", "error", err.Error())
		a.session = false
		return true, nil
	}
}

// stop ends the reporting after an answer that is final for the
// certificate. The process stays: it waits for the owner's next join
// token.
func (a *Agent) stop(ctx context.Context, err error) time.Duration {
	if errors.Is(err, linkclient.ErrCertificate) {
		var taken bool
		if taken, err = a.renewRefused(ctx, err); taken {
			return a.cfg.BackoffMin
		}
	}
	// Nobody will follow a run of this agent's certificate.
	if a.run != nil {
		a.log.Warn("agent: the hub's answer is final for this agent's certificate; the apply request it runs is called off", "request", a.run.request)
		a.drop(a.run)
	}
	a.fenceUp(errFenceStopped)
	a.session, a.pending = false, nil
	a.deadBinding = a.cfg.Link.Binding()
	switch {
	case errors.Is(err, linkclient.ErrRevoked):
		a.stopped = "the hub has revoked this agent's binding: the cluster was enrolled again, by another agent or with another join token"
	case errors.Is(err, linkclient.ErrUnknown):
		a.stopped = "the hub does not know this agent's binding: it lost its records, or the cluster was detached there"
	case errors.Is(err, linkclient.ErrCertificate):
		a.stopped = "the hub did not accept this agent's certificate: it has ended by the hub's clock, or another process of this agent has renewed it twice since (a copy of the agent's directory)"
	default:
		a.stopped = "this agent's certificate has ended"
		// Only this node's clock said so, and it may be put right: Load
		// gives the identity again only within the certificate's dates.
		a.deadBinding = ""
	}
	return a.whileStopped(ctx)
}

const stoppedHint = "the agent does not report and reads nothing; the pod stays up. To report again: attach the cluster again, or issue a join token for it and put it into the Secret minosd-agent-join-token; the agent enrols with it by itself. If the hub did not know the agent only because it ran for a while on another store, and it has its own again, restart the agent's pods, which takes no token: kubectl -n minosd-system rollout restart deployment/minosd-agent. To remove the agent: minosctl detach"

// whileStopped says that the agent is stopped, and enrols again when the
// owner has put another join token into the file.
func (a *Agent) whileStopped(ctx context.Context) time.Duration {
	// The Secret is read again at every look: another pod may have put an
	// identity there, also after this one had begun to wait (a pod that
	// lost the Lease while the hub's answer to its enrolment was on its
	// way writes it late). An identity of another binding than the one
	// this agent stopped with is taken, and no token is spent.
	if ok, err := a.cfg.Link.Load(ctx); err == nil && ok {
		if b := a.cfg.Link.Binding(); b != "" && b != a.deadBinding {
			a.stopped, a.identity, a.backoff = "", true, 0
			if b == a.binding {
				a.log.Info("agent: the agent's Secret holds this agent's certificate for the hub, within its dates by this node's clock; reporting again with it")
				return 0
			}
			a.newStream()
			a.binding = b
			a.log.Info("agent: the agent's Secret holds another identity for the hub than the one this agent stopped with; reporting again with it")
			return 0
		}
	}
	if stamp := a.stamp(); stamp.ok && stamp != a.tried && ctx.Err() == nil {
		a.identity = false
		return a.enrol(ctx)
	}
	a.say(slog.LevelError, StateStopped, a.stopped, "hint", stoppedHint)
	return a.cfg.StoppedPoll
}

// stamp looks at the join token file without reading it.
func (a *Agent) stamp() tokenStamp {
	fi, err := os.Stat(a.cfg.JoinTokenFile)
	if err != nil {
		return tokenStamp{}
	}
	return tokenStamp{mod: fi.ModTime(), size: fi.Size(), ok: true}
}

// identify takes the identity the Secret holds, or enrols when it holds
// none, or one that has ended.
func (a *Agent) identify(ctx context.Context) time.Duration {
	ok, err := a.cfg.Link.Load(ctx)
	switch {
	case err == nil && ok:
		a.identity = true
		// A stream belongs to one binding: when another pod enrolled anew
		// while this one did not hold the Lease, the stream of before is
		// given up.
		if b := a.cfg.Link.Binding(); b != a.binding {
			if a.binding != "" {
				a.newStream()
			}
			a.binding = b
		}
		a.log.Info("agent: the identity for the hub was read from the agent's Secret")
		return 0
	case err == nil, errors.Is(err, linkclient.ErrExpired):
		return a.enrol(ctx)
	}
	// Anything else is not overwritten: the Secret cannot be read, or holds
	// what is not this cluster's identity of the pinned CA.
	a.say(slog.LevelError, StateEnrolling, "the identity kept for the hub cannot be used, and nothing is enrolled over it", "error", err.Error())
	return a.fail()
}

// enrol spends the join token in the file for a new identity, which the
// link keeps in the Secret before it uses it.
func (a *Agent) enrol(ctx context.Context) time.Duration {
	stamp := a.stamp()
	if !stamp.ok {
		a.say(slog.LevelError, StateEnrolling, "the join token file cannot be seen; the agent has no identity for the hub")
		return a.fail()
	}
	if stamp == a.tried {
		// That token is spent. Wait for another.
		if a.stopped == "" {
			a.stopped = "the join token in the agent's file was already used or refused, and the agent has no identity for the hub"
			a.deadBinding = a.cfg.Link.Binding()
		}
		a.say(slog.LevelError, StateStopped, a.stopped, "hint", stoppedHint)
		return a.cfg.StoppedPoll
	}
	if a.cfg.CanKeepIdentity != nil {
		if err := a.cfg.CanKeepIdentity(ctx); err != nil {
			a.say(slog.LevelError, StateEnrolling, "a new identity could not be kept, so the join token is not spent", "error", err.Error())
			return a.fail()
		}
	}
	err := a.cfg.Link.Enrol(ctx, a.cfg.JoinTokenFile)
	switch {
	case err == nil:
		a.tried = stamp
		a.identity, a.stopped = true, ""
		// A stream belongs to one binding.
		a.newStream()
		a.binding = a.cfg.Link.Binding()
		a.backoff = 0
		a.reached("enrolled")
		a.log.Info("agent: enrolled with the join token; the new identity is kept in the agent's Secret")
		return 0
	case errors.Is(err, linkclient.ErrJoinRefused), errors.Is(err, linkclient.ErrJoinTokenForm), errors.Is(err, linkclient.ErrOtherCluster):
		a.tried = stamp
		// Why the agent stopped before stays in what it says.
		refused := "the hub refused the join token in the agent's file: it is unknown, used, expired or revoked, or an attach link issued it and another agent of the cluster is bound to the hub"
		if errors.Is(err, linkclient.ErrJoinTokenForm) {
			refused = "the agent's join token file does not hold a join token as the hub gives it, so it was not sent"
		}
		if errors.Is(err, linkclient.ErrOtherCluster) {
			refused = "the hub's record is of another Kubernetes cluster: this agent was attached to it by mistake, or this cluster replaced that one or got another CA while it was detached. The join token is not spent. Remove the agent here (minosctl detach) and attach this cluster under a record of its own"
		}
		if a.stopped != "" {
			refused = a.stopped + "; and " + refused
		} else {
			a.deadBinding = a.cfg.Link.Binding()
		}
		a.stopped = refused
		a.say(slog.LevelError, StateStopped, a.stopped, "hint", stoppedHint)
		return a.cfg.StoppedPoll
	}
	return a.retrying(StateEnrolling, "the enrolment failed; trying again", a.fail(), "error", err.Error(), "hint", enrolHint(err))
}

// enrolHint is hint for an enrolment. The hub refuses the request of an
// enrolment whose token counts when the certificate request is not for
// the token's cluster: in practice, the cluster id the agent was given is
// not the one the token was issued for. A request of another form (an
// agent and a hub of different versions) gets the same answer, so the
// hint says "most often" and ends with the versions.
func enrolHint(err error) string {
	if errors.Is(err, linkclient.ErrRequest) {
		return "the hub refused the enrolment request. Most often the cluster id the agent was given is not the one the join token was issued for. Attach the cluster again with the id the hub gave the cluster (minosctl attach --cluster-id) and a join token issued for it. If both are right, compare the agent's version with the hub's"
	}
	return hint(err)
}

// hint is what the owner can do about an answer that is not final.
func hint(err error) string {
	switch {
	case errors.Is(err, linkclient.ErrHubNotPinned):
		return "what answers at the hub's address did not show a certificate of the pinned CA for the hub's name, inside its dates by this node's clock. Check the node's clock. If the hub's CA was replaced, attach the cluster again and then restart the agent's pod: a running agent reads the CA once, at its start. If neither, something else answers at that address"
	case errors.Is(err, linkclient.ErrHandshakeRefused):
		return "the hub refused this agent's certificate at the handshake. If this lasts, attach the cluster again and then restart the agent's pod: a running agent takes another join token only after the hub has answered that its certificate no longer counts"
	case errors.Is(err, linkclient.ErrReportRefused):
		return "the hub does not take what the snapshot carries: the agent's version and the hub's disagree about what may be sent. Compare the two versions"
	case errors.Is(err, linkclient.ErrSnapshotTooLarge):
		return "the cluster's snapshot is larger than the hub takes"
	case errors.Is(err, linkclient.ErrRequest), errors.Is(err, linkclient.ErrBadAnswer):
		return "the agent's version and the hub's may not speak the same protocol. Compare the two versions"
	}
	return ""
}

// clockAheadHint is what the owner can do about a node's clock ahead of the
// hub's.
const clockAheadHint = "check the clock of the node the agent runs on, and the hub's: one of them is off by days. Until they agree, the agent renews its certificate more often than usual, at half of what is left of each certificate by this node's clock. A clock ahead by the certificate's whole life (seven days) or more makes every certificate ended on arrival, and the agent stops"

// held reports whether a renewal is held: the time set for it has not come
// by the monotonic reading, nor by the wall clock. Either one ends the
// hold: a clock set back ends it by the first, a clock set forward, which
// brings the certificate's end nearer by this node's clock, by the second.
func (a *Agent) held() bool {
	now := a.now()
	return now.Before(a.renewAfter) && now.Round(0).Before(a.renewAfter.Round(0))
}

// skewHold is how long a renewal waits after a certificate that was due on
// arrival: half of what is left of it by this node's clock, so that it is
// renewed before this node's clock calls it ended, and never below floor,
// so that a certificate about to end is not asked for in a loop. While a
// certificate is due on arrival, what is left of it by this node's clock is
// at most two thirds of its life, so half of that is at most the third
// after which a right clock renews.
func skewHold(left, floor time.Duration) time.Duration {
	return max(left/2, floor)
}

// renew asks for a new certificate when a third of the life of the one in
// use has passed. ended says that the step is over. A certificate that is
// due again as soon as it arrives means a clock ahead of the hub's: the
// next renewal is held for half of what is left of it by this node's clock.
func (a *Agent) renew(ctx context.Context) (wait time.Duration, ended bool) {
	// A certificate that could not be kept is not asked for: the hub
	// would sign one at every try.
	if a.cfg.CanKeepIdentity != nil {
		if err := a.cfg.CanKeepIdentity(ctx); err != nil {
			if ctx.Err() != nil {
				return 0, true
			}
			a.renewWait = grow(a.renewWait, a.cfg.BackoffMin, a.cfg.BackoffMax)
			a.renewAfter = a.now().Add(jitter(a.renewWait))
			a.log.Warn("agent: a renewed certificate could not be kept, so none is asked for; the agent goes on with the one it has and looks again", "error", err.Error())
			// The Secret may hold another identity than this agent read:
			// it is read again at the next step.
			a.identity = false
			return 0, true
		}
	}
	err := a.call(func() error { return a.cfg.Link.Renew(ctx) })
	switch {
	case err == nil:
		a.renewAfter, a.renewWait = time.Time{}, 0
		a.log.Info("agent: the certificate for the hub was renewed and is kept in the agent's Secret")
		if a.cfg.Link.RenewalDue() {
			// The hub dated the certificate by its own clock, just now: it
			// is due already only by a clock ahead of the hub's by more than
			// a third of its life. By this node's clock the certificate ends
			// sooner than by the hub's, so the hold is half of what is left
			// by this node's clock: renewed after that, it is renewed before
			// this node's clock calls it ended (which would stop the agent),
			// and before the hub's does.
			hold := skewHold(a.cfg.Link.NotAfter().Sub(a.now()), a.cfg.BackoffMin)
			a.renewAfter = a.now().Add(hold)
			a.log.Warn("agent: the certificate the hub has just signed is already due for renewal by this node's clock, so the node's clock is ahead of the hub's; the next renewal waits half of what is left of the certificate by this clock",
				"wait", hold.String(), "hint", clockAheadHint)
		}
		return 0, false
	case ctx.Err() != nil:
		return 0, true
	case final(err):
		return a.stop(ctx, err), true
	}
	// The agent goes on with the certificate it has, and asks again later.
	a.renewWait = grow(a.renewWait, a.cfg.BackoffMin, a.cfg.BackoffMax)
	a.renewAfter = a.now().Add(jitter(a.renewWait))
	a.log.Warn("agent: the certificate for the hub was not renewed; the agent goes on with the one it has and asks again", "error", err.Error(), "hint", hint(err))
	return 0, false
}

// caReplaced reports whether the pod's CA certificates are others than at
// the session's Hello. Ones that cannot be read say nothing. While a request
// runs, or an update's report is not taken yet, the session is left as it
// is: this is asked again at the next step.
func (a *Agent) caReplaced() bool {
	if a.cfg.KubernetesCA == nil || a.run != nil || a.up != nil || a.updateReport != nil {
		return false
	}
	ca := a.cfg.KubernetesCA()
	return len(ca) > 0 && !slices.Equal(ca, a.saidCA)
}

// hello asks for a session.
func (a *Agent) hello(ctx context.Context) time.Duration {
	gen, err := a.cfg.KeyGeneration(ctx)
	if err != nil {
		a.say(slog.LevelError, StateConnecting, "the digest key cannot be read; without it nothing is sent", "error", err.Error())
		return a.fail()
	}
	// In the manage mode the agent says the image it runs, read from its
	// own pod; one it cannot read is said as none.
	image := a.ownImage(ctx)
	upgrades, decided := a.upgradesNow(ctx)
	if !decided {
		// Whether to say it could not be read: asked again after a pause,
		// at most rightsTries times, then the Hello goes out without it.
		return max(a.fail(), a.cfg.RightsPause)
	}
	holds := upgrades && a.drainHoldsNow(ctx)
	if a.cfg.KubernetesCA != nil {
		// Read before the call: a CA replaced while it goes out is said
		// again, never missed.
		a.saidCA = a.cfg.KubernetesCA()
	}
	var sess linkclient.Session
	err = a.call(func() (err error) {
		// The buffer is empty: this agent buffers nothing. An empty
		// buffer is one above the highest position sent.
		sess, err = a.cfg.Link.Hello(ctx, linkclient.Hello{Stream: a.stream, KeyGeneration: gen,
			BufferedLow: a.highestSent + 1, BufferedHigh: a.highestSent, AgentVersion: a.version, Manage: a.manage(),
			Image: image, Updates: a.updates(), Upgrades: upgrades, DrainHolds: holds, UpgradeChecks: upgrades && a.upgradeChecks(), ConfigImport: a.cfg.ConfigImport})
		return err
	})
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, linkclient.ErrBusy):
		// A2. Another stream holds the session: another pod of the agent,
		// or this one before it started again, until the hub's session
		// timeout.
		a.busy = grow(a.busy, a.cfg.BusyMin, a.cfg.BusyMax)
		a.say(slog.LevelInfo, StateWaiting, "another stream holds the cluster's session at the hub; waiting for it to end")
		return jitter(a.busy)
	case final(err):
		return a.stop(ctx, err)
	default:
		if errors.Is(err, linkclient.ErrNoIdentity) {
			a.identity = false
		}
		return a.retrying(StateConnecting, "no session with the hub; trying again", a.fail(), "error", err.Error(), "hint", hint(err))
	}
	a.busy = 0
	// A4: a position the hub tells is held against what this agent sent,
	// before anything else is done with the answer.
	if sess.HasPosition && sess.Position > a.highestSent {
		a.taken("in the answer to Hello")
		return a.fail()
	}
	if !sess.Numbered && a.highestSent > 0 {
		// This stream was numbered for a hub that took numbered snapshots,
		// and this hub does not (an older version of it answers now). Its
		// view of the stream may stand below what this agent numbered, and
		// it refuses a jump it is not told the reason of: a new stream
		// starts at 0. It waits for the session just granted to end.
		a.log.Warn("agent: the hub no longer takes numbered snapshots; starting a new stream", "stream", a.stream)
		a.newStream()
		return a.fail()
	}
	// The hub may say that deltas can go on; this agent has none, and a
	// snapshot is what follows either way.
	a.session, a.epoch, a.owed, a.numbered, a.components, a.settings, a.hostNames, a.etcdMembers, a.kernelAndBoot, a.configNames = true, sess.Epoch, true, sess.Numbered, sess.Components, sess.Settings, sess.HostNames, sess.EtcdMemberStatus, sess.KernelAndBoot, sess.ConfigNames
	if a.cfg.Memory != nil {
		// Another agent may have compared, or applied, since this one's last.
		a.cfg.Memory.Clear()
	}
	a.holdsTaken = sess.DrainHolds
	a.pinnedTaken = sess.PinnedPods
	// A hub of the new session may have the intent calls that the last
	// one had not, and may take apply requests.
	a.noIntent = false
	a.configImports = sess.ConfigImports
	// The word that the cluster cannot be read is said anew in each
	// session.
	a.readFailures, a.failSaid, a.failWord = sess.ReadFailures, time.Time{}, 0
	a.apiServerAddressesProblem = sess.APIServerAddressesProblem
	a.membersPartialProblem = sess.MembersPartialProblem
	a.intentMatch = sess.IntentMatch
	a.applyRequests, a.noApply = sess.ApplyRequests, false
	a.applyTakeover = sess.ApplyTakeover
	// A report of an update is sent in the session it was offered in only.
	a.agentUpdates, a.updateReport = sess.AgentUpdates, nil
	a.applyWaits, a.woken = sess.ApplyWait, false
	// Upgrade requests, when this agent said it runs them and the hub
	// takes them. A run given in an earlier session changes nothing more.
	a.upgradeRequests, a.unread = upgrades && sess.UpgradeRequests, time.Time{}
	a.drainHolds = holds && a.upgradeRequests
	a.upgradeHeld()
	// A snapshot read before this session is not sent in it: it is read
	// anew. Another process of the agent may have published a newer one
	// while this one did not hold the session, and a snapshot of another
	// stream is not ordered against it.
	a.pending, a.next = nil, 1
	a.log.Info("agent: the hub granted a session", "epoch", sess.Epoch, "stream", a.stream, "numbered", sess.Numbered, "components", sess.Components, "settings", sess.Settings,
		"manage", a.manage(), "applyRequests", sess.ApplyRequests, "applyWait", sess.ApplyWait, "agentUpdates", sess.AgentUpdates, "upgradeRequests", a.upgradeRequests)
	return 0
}

// taken is A4: someone else wrote on the agent's stream. The agent raises
// an alert and starts a new stream with a snapshot.
func (a *Agent) taken(where string) {
	a.log.Error("agent: ALERT: the hub holds this agent's stream at a position beyond everything this agent sent on it, "+where+
		": someone else wrote on the stream with this agent's certificate. The agent starts a new stream with a snapshot. "+
		"If no second agent of this cluster is known to you, detach the cluster and attach it again: that ends the certificate", "stream", a.stream)
	a.newStream()
}

// snapshot reads the cluster when a pass is due and sends what it read.
func (a *Agent) snapshot(ctx context.Context) time.Duration {
	now := a.now()
	// A snapshot that could not be sent is tried again as it is while it
	// is younger than a period; after that the cluster is read anew.
	if a.pending != nil && now.Sub(a.collectedAt) >= a.cfg.Period {
		a.pending, a.owed = nil, true
	}
	if a.pending == nil {
		if !a.owed && now.Before(a.nextAt) {
			return a.nextAt.Sub(now)
		}
		cctx := ctx
		if a.configNames {
			// Kernel parameter names and registry hosts in clear only to a
			// hub that said it takes them; any other gets their digests.
			cctx = observe.TakeConfigNames(cctx)
		}
		if !a.holdsTaken || !a.drainHolds {
			// Holds that would not be sent are not read.
			cctx = observe.SkipDrainHolds(cctx)
		}
		if !a.pinnedTaken || !a.upgradeRequests {
			// Nor pinned pods: only a session that runs upgrades sends
			// them, and only to a hub that takes them.
			cctx = observe.SkipPinnedPods(cctx)
		}
		observed, err := a.cfg.Collect(cctx)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			a.say(slog.LevelError, StateReporting, "the cluster could not be read; nothing is sent", "error", err.Error())
			return a.readFailed(ctx, err)
		}
		if !a.components {
			// A hub that does not take the system components refuses a
			// chunk that holds one: it is sent the rest.
			observed = observe.WithoutComponents(observed)
		}
		if !a.settings {
			// Nor does a hub that does not take the settings.
			observed = observe.WithoutSettings(observed)
		}
		if !a.hostNames {
			// Nor a host name in clear: it is sent as its digest.
			observed = observe.WithoutHostNames(observed)
		}
		if !a.etcdMembers {
			observed = observe.WithoutEtcdMemberStatus(observed)
		}
		if !a.apiServerAddressesProblem {
			observed = observe.WithoutAPIServerAddressesProblem(observed)
		}
		if !a.membersPartialProblem {
			observed = observe.WithoutMembersPartialProblem(observed)
		}
		if !a.kernelAndBoot {
			observed = observe.WithoutKernelAndBoot(observed)
		}
		if !a.holdsTaken || !a.drainHolds {
			// Only a session whose Hello said that a held drain pauses
			// (its account may list the budgets) sends them: the hub reads
			// them only of such a session.
			observed = observe.WithoutDrainHolds(observed)
		}
		if !a.pinnedTaken || !a.upgradeRequests {
			observed = observe.WithoutPinnedPods(observed)
		}
		chunks, err := report.Chunks(observed)
		if err != nil {
			// One object is larger than a chunk: the hub shows nothing of
			// the cluster, and is told so as for a read that failed.
			a.say(slog.LevelError, StateReporting, "what was read cannot be put into chunks; nothing is sent", "error", err.Error())
			return a.readFailed(ctx, err)
		}
		// For a hub that takes numbered snapshots, each read is the next
		// position of the stream, declared a whole re-read: a late copy of
		// an older one is then below the hub's mark. For another hub the
		// snapshot reflects the position the stream is at.
		snap := &linkclient.Snapshot{Stream: a.stream, ID: name(), KeyGeneration: observed.KeyGen}
		if a.numbered {
			a.highestSent++
			snap.Reason = linkclient.ReasonReRead
		}
		snap.AsOf, snap.HighestSent = a.highestSent, a.highestSent
		for _, c := range chunks {
			snap.Chunks = append(snap.Chunks, linkclient.SnapshotChunk{Objects: c.Objects, Problems: c.Problems})
		}
		// The snapshot's age counts from the end of the read: a pass that
		// takes longer than a period is not thrown away at its first
		// failure. The next pass is due a period after this one began.
		a.pending, a.next, a.collectedAt = snap, 1, a.now()
		a.owed, a.nextAt = false, now.Add(a.cfg.Period)
		for _, p := range observed.Problems {
			if p.Code == observe.ProblemTooMany && p.What == observe.KindMember {
				a.log.Warn("agent: the cluster has more machines than one snapshot holds; the rest is not read and not reported", "most", MaxMachines)
				break
			}
		}
	}

	var next int
	err := a.call(func() (err error) {
		next, err = a.cfg.Link.SendSnapshot(ctx, a.epoch, *a.pending, a.next)
		if next >= 1 && next <= len(a.pending.Chunks) {
			a.next = next
		}
		return err
	})
	var stale *linkclient.StaleError
	switch {
	case err == nil:
		chunks := len(a.pending.Chunks)
		machines := machinesOf(a.pending)
		a.pending, a.again, a.backoff = nil, 0, 0
		// A snapshot the hub took ends the failure: the next one is said
		// at once.
		a.failSaid, a.failWord = time.Time{}, 0
		a.reached("the hub took a snapshot")
		a.mu.Lock()
		a.status.Published++
		a.mu.Unlock()
		a.say(slog.LevelInfo, StateReporting, "", "chunks", chunks)
		a.log.Debug("agent: the hub published a snapshot", "chunks", chunks)
		// Once a period, after the snapshot that put the machines into
		// the hub's view: the intent is read and compared.
		if wait, ended := a.compareIntent(ctx, machines); ended {
			return wait
		}
		// Then a config import an operator asked for, if any.
		if wait, ended := a.configImport(ctx, machines); ended {
			return wait
		}
		if wait := a.nextAt.Sub(a.now()); wait > a.cfg.BackoffMin {
			return wait
		}
		// A pass that took longer than the period is not followed by the
		// next at once.
		return a.cfg.BackoffMin
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, linkclient.ErrFenced):
		// A2: disconnect, back off, say Hello again. The snapshot is kept
		// for the next session. An upgrade run of the session changes
		// nothing more, at once.
		a.session = false
		a.fenceUp(errFenceSession)
		a.cfg.Link.Close()
		a.say(slog.LevelInfo, StateConnecting, "the hub answered Fenced: the session is no longer this agent's; asking for a new one")
		return a.fail()
	case errors.Is(err, linkclient.ErrSnapshotAgain):
		// The hub asks for the snapshot from its first chunk: once at
		// once, then with pauses.
		a.next = 1
		if a.again++; a.again == 1 {
			return 0
		}
		a.say(slog.LevelInfo, StateReporting, "the hub asks for the snapshot from its first chunk again")
		return a.fail()
	case errors.As(err, &stale) && a.numbered:
		// The hub's mark of the stream is above the snapshot and within
		// what this agent sent (the link held it against that, A4): the
		// next read is numbered above everything sent, so it follows on
		// this stream.
		a.pending, a.owed = nil, true
		a.log.Info("agent: the hub holds this agent's stream above the snapshot; reading the cluster again", "stream", a.stream)
		return a.fail()
	case errors.As(err, &stale):
		// The hub's mark of the stream is above the snapshot and within
		// what this agent sent (the link held it against that, A4): a
		// snapshot of where the agent is now follows. This agent is never
		// above the snapshot it just sent, so it cannot follow on this
		// stream and starts another.
		a.log.Warn("agent: the hub holds this agent's stream above the snapshot; starting a new stream with a snapshot", "stream", a.stream)
		a.newStream()
		return a.fail()
	case errors.Is(err, linkclient.ErrStreamTaken):
		a.taken("in the answer to a snapshot")
		return a.fail()
	case errors.Is(err, linkclient.ErrReportRefused), errors.Is(err, linkclient.ErrSnapshotTooLarge):
		// Sending the same again does not help: the cluster is read anew
		// after a pause. The hub is told that it shows nothing new of the
		// cluster: without a word it would age the agent into offline.
		a.pending, a.owed = nil, true
		a.say(slog.LevelError, StateReporting, "the hub refused the snapshot; the cluster is read again later", "error", err.Error(), "hint", hint(err))
		return a.readFailed(ctx, err)
	case final(err):
		return a.stop(ctx, err)
	case errors.Is(err, linkclient.ErrRequest) && a.pending.Reason == linkclient.ReasonReRead:
		// A hub that refuses a numbered snapshot for its form may be an
		// older version than the one that granted the session: it kept the
		// session in its store and does not know the reason. A new stream
		// asks for a session, and its answer says whether to number.
		a.say(slog.LevelWarn, StateReporting, "the hub refused a numbered snapshot; starting a new stream", "error", err.Error(), "hint", hint(err))
		a.newStream()
		return a.fail()
	}
	if errors.Is(err, linkclient.ErrNoIdentity) {
		a.identity = false
	}
	// The hub could not answer, or the network failed: the chunk whose
	// answer did not come is sent again (A3).
	return a.retrying(StateReporting, "a snapshot was not taken; sending again", a.fail(), "error", err.Error(), "hint", hint(err))
}

// Goodbye is said once, when the process ends while it holds the Lease: if
// the agent's own Deployment is going for good (Config.Going), the agent
// ends its session with one Leave, so that the hub shows the cluster as
// detached at once and not only after its silence. Anything else, and any
// error, says nothing: a restart, a rollout and a drain leave the
// Deployment as it was, and an answer that cannot be read is no answer.
//
// It is a courtesy and never a mechanism: it is sent once, not retried,
// and the whole of it, the read included, ends within GoodbyeTimeout
// whatever ctx says, which may have ended already. It reports whether the
// hub took the goodbye. Called after Run has returned, by the goroutine
// that ran it.
func (a *Agent) Goodbye(ctx context.Context) bool {
	if a.cfg.Going == nil || !a.session || a.stopped != "" || a.epoch == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), GoodbyeTimeout)
	defer cancel()
	readCtx, readCancel := context.WithTimeout(ctx, goingTimeout)
	going, err := a.cfg.Going(readCtx)
	readCancel()
	switch {
	case err != nil:
		a.log.Info("agent: no goodbye to the hub: whether the agent's Deployment is being deleted could not be read", "why", err.Error())
		return false
	case !going:
		a.log.Info("agent: no goodbye to the hub: the agent's Deployment stays, so this is a restart")
		return false
	}
	epoch, stream := a.epoch, a.stream
	a.session = false
	if err := a.cfg.Link.Leave(ctx, epoch, stream); err != nil {
		a.log.Info("agent: the agent's Deployment is being deleted; the goodbye to the hub was not taken, and the hub will see the agent silent instead", "why", err.Error())
		return false
	}
	a.log.Info("agent: the agent's Deployment is being deleted; the hub took the goodbye and shows the cluster as detached")
	return true
}

// HandOver is said once, when this process gives up the Lease and said no
// goodbye: the pod is stopping while its Deployment stays (a restart, a
// rollout, a drain), or another pod took the Lease, or the Lease could not
// be renewed. The agent ends its session with one HandOver, so that the
// hub grants the next pod's Hello at once instead of answering it Busy
// until the session timeout. Nothing changes in what the hub shows.
//
// It is a courtesy and never a mechanism: it is sent once, not retried,
// and ends within HandOverTimeout whatever ctx says, which may have ended
// already. An older hub, without the call, leaves the session to its
// timeout. It reports whether the hub ended the session. Called after Run
// has returned, by the goroutine that ran it, before the Lease is given
// up. Run starts no call of the session after it returns, but it does not
// wait for every call already sent: the wait for apply words and the
// upgrade request's reports are cancelled, not awaited, and a last apply
// report may be given up after ApplyLastWord. Such a call can reach the
// hub after the hand-over; the hub answers it Fenced and keeps nothing of
// it.
func (a *Agent) HandOver(ctx context.Context) bool {
	if !a.session || a.stopped != "" || a.epoch == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), HandOverTimeout)
	defer cancel()
	epoch, stream := a.epoch, a.stream
	a.mu.Lock()
	request := a.yielding
	a.mu.Unlock()
	// The session is not this process's any more, whatever the answer: a
	// next term says Hello again.
	a.session = false
	switch err := a.cfg.Link.HandOver(ctx, epoch, stream, request); {
	case errors.Is(err, linkclient.ErrUnimplemented):
		a.log.Info("agent: this pod gives up the agent's Lease; the hub does not take a hand-over, so the next pod waits for the hub's session timeout")
		return false
	case err != nil:
		a.log.Info("agent: this pod gives up the agent's Lease; the hand-over was not taken, so the next pod may wait for the hub's session timeout", "why", err.Error())
		return false
	}
	if request != "" {
		a.log.Info("agent: this pod gives up the agent's Lease and ended its session at the hub, handing the upgrade request over at a step's boundary; a standby pod may take it at once", "epoch", epoch, "request", request)
		return true
	}
	a.log.Info("agent: this pod gives up the agent's Lease and ended its session at the hub; the next pod may take it at once", "epoch", epoch)
	return true
}

// readFailure is the reason a failed read is told to the hub by: the
// protocol's closed list, never the error's text.
func readFailure(err error) linkclient.ReadFailure {
	switch {
	case errors.Is(err, observe.ErrTalosUnreachable):
		return linkclient.ReadFailureTalosUnreachable
	case errors.Is(err, observe.ErrNoMachines) && errors.Is(err, observe.ErrNoAPIServerAddresses):
		return linkclient.ReadFailureNoAPIServerAddresses
	case errors.Is(err, observe.ErrNoMachines):
		return linkclient.ReadFailureNoMachinesListed
	case errors.Is(err, observe.ErrNoDigestKey):
		return linkclient.ReadFailureNoDigestKey
	}
	return linkclient.ReadFailureReadFailed
}

// readFailed tells the hub of the session that the cluster could not be
// read, or that what was read cannot be sent or was refused, when the hub
// takes the word: at the first failure, then once a period until the hub
// takes a snapshot, and at once when the reason changes. It returns
// how long to wait before the next read. The word is a courtesy to the
// people looking at the hub: one that is not taken is not sent again before
// its time, and only an answer that ends the session or the certificate
// changes what the agent does.
func (a *Agent) readFailed(ctx context.Context, cause error) time.Duration {
	wait := a.fail()
	if !a.readFailures || !a.session {
		return wait
	}
	word, now := readFailure(cause), a.now()
	if word == a.failWord && !a.failSaid.IsZero() && now.Sub(a.failSaid) < a.cfg.Period {
		return a.untilWord(wait, now)
	}
	a.failSaid, a.failWord = now, word
	err := a.call(func() error { return a.cfg.Link.ReadFailed(ctx, a.epoch, a.stream, word) })
	if errors.Is(err, linkclient.ErrRequest) && word == linkclient.ReadFailureNoAPIServerAddresses {
		// A hub older than the word refuses it: it is told the word it
		// knows for no machine listed.
		word = linkclient.ReadFailureNoMachinesListed
		err = a.call(func() error { return a.cfg.Link.ReadFailed(ctx, a.epoch, a.stream, word) })
	}
	switch {
	case err == nil:
		a.log.Info("agent: the hub was told that the cluster cannot be read or shown", "reason", word.String())
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, linkclient.ErrUnimplemented):
		a.readFailures = false
	case errors.Is(err, linkclient.ErrFenced):
		// As for a snapshot (A2): disconnect, back off, say Hello again.
		a.session = false
		a.fenceUp(errFenceSession)
		a.cfg.Link.Close()
		a.say(slog.LevelInfo, StateConnecting, "the hub answered Fenced: the session is no longer this agent's; asking for a new one")
	case final(err):
		return a.stop(ctx, err)
	default:
		if errors.Is(err, linkclient.ErrNoIdentity) {
			a.identity = false
		}
		a.log.Warn("agent: the hub could not be told that the cluster cannot be read or shown; told again in a period", "error", err.Error())
	}
	return a.untilWord(wait, a.now())
}

// untilWord bounds the wait before the next read by the time left to the
// next word: the backoff of failed reads grows to BackoffMax, past the
// hub's silence, and a hub that hears nothing for that long shows the
// agent offline. A word is due a period after the last.
func (a *Agent) untilWord(wait time.Duration, now time.Time) time.Duration {
	if !a.readFailures || !a.session || a.failSaid.IsZero() {
		return wait
	}
	return min(wait, max(a.cfg.Period-now.Sub(a.failSaid), 0))
}
