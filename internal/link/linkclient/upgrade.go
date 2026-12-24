package linkclient

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// UpgradeStopHeader is the header by which the hub's refusal of an upgrade
// report asks the agent to stop the run.
const UpgradeStopHeader = "Minosd-Upgrade-Stop"

// ErrUpgradeUnknown says that the hub has no such upgrade request of this
// agent's cluster offered in the session: the agent stops the run after the
// machine it is on and reports it no more.
var ErrUpgradeUnknown = errors.New("linkclient: the hub has no such upgrade request offered in this session")

// UpgradeOffer is an upgrade request the owner made through the API:
// upgrade Talos, or Kubernetes, on the cluster's machines to ToVersion. The agent checks it
// again before it changes anything, and changes no machine until a report
// of the request (ReportUpgrade, UpgradeRunning) was taken without stop: a
// cancel between the offer and that report ends the request with nothing
// done.
type UpgradeOffer struct {
	Request string
	// Kubernetes says that the request is of kind kubernetes: ToVersion is
	// a Kubernetes version. Only a client whose build runs them takes one.
	Kubernetes bool
	ToVersion  string
	// Machines, when not empty, limits the request to the machines named
	// by these addresses: every other machine is left as it is.
	Machines []string
	// BatchCount or BatchPercent, when not zero, is how many workers go at
	// once after the first worker, as for an apply request.
	BatchCount, BatchPercent int
	// Drain cordons and drains each machine's node before its reboot,
	// giving up after DrainTimeout.
	Drain        bool
	DrainTimeout time.Duration
	// PauseAfterFirstWorker stops the run after the first worker until the
	// hub gives the resume.
	PauseAfterFirstWorker bool
	// AllowTwoControlPlanes lets the run go on a cluster of two control
	// planes.
	AllowTwoControlPlanes bool
	// Last, for a takeover, is the last report the hub took of each
	// machine from an earlier session of the agent: the run goes on from
	// each machine's state. Empty for a run no session began.
	Last []UpgradeMachineStep
	// Resumed, for a takeover, says that a caller resumed the run's pause
	// after its first worker already.
	Resumed bool
	// Takeover says that the offer goes on with a run an earlier session
	// began, also when Last is empty.
	Takeover bool
	// Schematic, when not empty, is the image factory schematic the owner
	// named for every chosen machine's installer, 64 lowercase hex digits.
	Schematic string
	// SchematicOverride says that the owner acknowledged that Schematic
	// may change the extensions of machines whose own schematic differs.
	SchematicOverride bool
	// Pauses is where the run pauses, as the hub says it now; PausesUnsaid
	// from a hub that does not say it.
	Pauses UpgradePauses
	// DrainHolds is set by the agent, not read from the offer: the
	// session's Hello said upgrade_drain_holds, so a held drain pauses the
	// run with the pods named instead of ending the machine.
	DrainHolds bool
	// AcceptedFindings are the names of what the version removes and the
	// caller accepted, and LeaveManifests that the request ends without
	// the sync of the bootstrap manifests: of kind kubernetes only.
	AcceptedFindings []string
	LeaveManifests   bool
}

// PodPick names a pod by its namespace, name and UID.
type PodPick struct {
	Namespace, Name, UID string
}

// DrainHold is a pod whose eviction disruption budgets refuse: names and
// counts only.
type DrainHold struct {
	Namespace, Name, UID string
	Budgets              []string
	Allowed              int32
	CurrentHealthy       int32
	DesiredHealthy       int32
	Expected             int32
	Always               bool
	ControllerKind       string
	ControllerName       string
}

// WaitingPod is a pod a drain evicted whose volume only its node can
// mount: names only.
type WaitingPod struct {
	Namespace, Name, UID string
	Claim                string
	ControllerKind       string
	ControllerName       string
}

// waitingForm says that a waiting pod has the form this client sends.
func waitingForm(w WaitingPod) bool {
	return namespaceForm.MatchString(w.Namespace) && objectNameForm.MatchString(w.Name) && nodeUIDForm.MatchString(w.UID) &&
		objectNameForm.MatchString(w.Claim) &&
		(w.ControllerKind == "" || kindForm.MatchString(w.ControllerKind)) &&
		(w.ControllerName == "" || objectNameForm.MatchString(w.ControllerName)) &&
		(w.ControllerKind == "") == (w.ControllerName == "")
}

// waitingOf is a machine's waiting pods on the link; ok is false for one
// this client does not send.
func waitingOf(in []WaitingPod) ([]*linkv1alpha1.WaitingPod, bool) {
	if len(in) > MaxHolds {
		return nil, false
	}
	var out []*linkv1alpha1.WaitingPod
	for _, w := range in {
		if !waitingForm(w) {
			return nil, false
		}
		out = append(out, &linkv1alpha1.WaitingPod{Namespace: w.Namespace, Name: w.Name, Uid: w.UID, Claim: w.Claim,
			ControllerKind: w.ControllerKind, ControllerName: w.ControllerName})
	}
	return out, true
}

// waitingFrom are a takeover's last waiting pods of a machine; ok is false
// for any not in the form this client sends.
func waitingFrom(in []*linkv1alpha1.WaitingPod) ([]WaitingPod, bool) {
	if len(in) > MaxHolds {
		return nil, false
	}
	var out []WaitingPod
	for _, p := range in {
		w := WaitingPod{Namespace: p.GetNamespace(), Name: p.GetName(), UID: p.GetUid(), Claim: p.GetClaim(),
			ControllerKind: p.GetControllerKind(), ControllerName: p.GetControllerName()}
		if !waitingForm(w) {
			return nil, false
		}
		out = append(out, w)
	}
	return out, true
}

// UpgradePausedFor is why a paused run paused.
type UpgradePausedFor int

const (
	// PausedForUnsaid: not said (a run that is not paused).
	PausedForUnsaid UpgradePausedFor = iota
	// PausedForFirstWorker: after the first worker, as the request asked.
	PausedForFirstWorker
	// PausedForStep: after a step, in step mode.
	PausedForStep
	// PausedForDrainHeld: before a machine whose drain disruption budgets
	// hold; its step names the pods.
	PausedForDrainHeld
)

var pausedFors = map[UpgradePausedFor]linkv1alpha1.UpgradePausedFor{
	PausedForFirstWorker: linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_FIRST_WORKER,
	PausedForStep:        linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_STEP,
	PausedForDrainHeld:   linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD,
}

// The bounds of pods named on the link.
const (
	// MaxPicks is the most pods a resume picks.
	MaxPicks   = 32
	MaxHolds   = 32
	maxBudgets = 8
)

var (
	// namespaceForm is a Kubernetes namespace: a DNS label.
	namespaceForm = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// objectNameForm is a Kubernetes object's name: a DNS subdomain.
	objectNameForm = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	// kindForm is the kind of an owner reference.
	kindForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,62}$`)
)

// picksOf reads pods named on the link: each in its forms, once by UID, at
// most limit; ok is false for any other.
func picksOf(in []*linkv1alpha1.PodPick, limit int) ([]PodPick, bool) {
	if len(in) > limit {
		return nil, false
	}
	seen := map[string]bool{}
	var out []PodPick
	for _, p := range in {
		if !namespaceForm.MatchString(p.GetNamespace()) || !objectNameForm.MatchString(p.GetName()) ||
			!nodeUIDForm.MatchString(p.GetUid()) || seen[p.GetUid()] {
			return nil, false
		}
		seen[p.GetUid()] = true
		out = append(out, PodPick{Namespace: p.GetNamespace(), Name: p.GetName(), UID: p.GetUid()})
	}
	return out, true
}

// holdForm says whether a hold is in the form this client sends and takes.
func holdForm(h DrainHold) bool {
	if !namespaceForm.MatchString(h.Namespace) || !objectNameForm.MatchString(h.Name) || !nodeUIDForm.MatchString(h.UID) ||
		len(h.Budgets) == 0 || len(h.Budgets) > maxBudgets ||
		(h.ControllerKind != "" && !kindForm.MatchString(h.ControllerKind)) ||
		(h.ControllerName != "" && !objectNameForm.MatchString(h.ControllerName)) ||
		(h.ControllerKind == "") != (h.ControllerName == "") {
		return false
	}
	for _, b := range h.Budgets {
		if !objectNameForm.MatchString(b) {
			return false
		}
	}
	return true
}

// holdsOf is a machine's holds on the link; ok is false for one this
// client does not send.
func holdsOf(in []DrainHold) ([]*linkv1alpha1.DrainHold, bool) {
	if len(in) > MaxHolds {
		return nil, false
	}
	var out []*linkv1alpha1.DrainHold
	for _, h := range in {
		if !holdForm(h) {
			return nil, false
		}
		out = append(out, &linkv1alpha1.DrainHold{Namespace: h.Namespace, Name: h.Name, Uid: h.UID,
			Budgets: append([]string(nil), h.Budgets...), DisruptionsAllowed: h.Allowed, CurrentHealthy: h.CurrentHealthy,
			DesiredHealthy: h.DesiredHealthy, ExpectedPods: h.Expected, Always: h.Always,
			ControllerKind: h.ControllerKind, ControllerName: h.ControllerName})
	}
	return out, true
}

// holdsFrom are a takeover's last holds of a machine; ok is false for
// any not in the form this client sends.
func holdsFrom(in []*linkv1alpha1.DrainHold) ([]DrainHold, bool) {
	if len(in) > MaxHolds {
		return nil, false
	}
	var out []DrainHold
	for _, p := range in {
		h := DrainHold{Namespace: p.GetNamespace(), Name: p.GetName(), UID: p.GetUid(), Budgets: append([]string(nil), p.GetBudgets()...),
			Allowed: p.GetDisruptionsAllowed(), CurrentHealthy: p.GetCurrentHealthy(), DesiredHealthy: p.GetDesiredHealthy(),
			Expected: p.GetExpectedPods(), Always: p.GetAlways(), ControllerKind: p.GetControllerKind(), ControllerName: p.GetControllerName()}
		if !holdForm(h) {
			return nil, false
		}
		out = append(out, h)
	}
	return out, true
}

// UpgradePauses is where an upgrade run pauses, as the hub tells it in the
// offer and in the answer to each report.
type UpgradePauses int

const (
	// PausesUnsaid: the hub did not say (an earlier hub, or a word this
	// client does not know): the run keeps the pauses it was told last.
	PausesUnsaid UpgradePauses = iota
	// PausesAsAsked: as the request was made (PauseAfterFirstWorker).
	PausesAsAsked
	// PausesEachStep: after each step, from the next step on.
	PausesEachStep
	// PausesNone: no more pauses, the one after the first worker included.
	PausesNone
)

func pausesOf(p linkv1alpha1.UpgradePauses) UpgradePauses {
	switch p {
	case linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED:
		return PausesAsAsked
	case linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP:
		return PausesEachStep
	case linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_NONE:
		return PausesNone
	}
	return PausesUnsaid
}

// UpgradeStepPart is what a step of an upgrade run changes.
type UpgradeStepPart string

// The parts of a step.
const (
	// StepMachine: one machine taken whole (Talos; a control plane's
	// images with its kubelet).
	StepMachine UpgradeStepPart = "machine"
	// StepImages: a control plane's static pods and kube-proxy, before any
	// kubelet.
	StepImages UpgradeStepPart = "controlPlaneImages"
	// StepKubelet: one machine's kubelet, with its drain and uncordon.
	StepKubelet UpgradeStepPart = "kubelet"
	// StepManifests: a Kubernetes request's bootstrap manifests sync, read
	// from the control plane named first.
	StepManifests UpgradeStepPart = "manifests"
)

var stepParts = map[UpgradeStepPart]linkv1alpha1.UpgradeStepPart{
	StepMachine:   linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE,
	StepImages:    linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES,
	StepKubelet:   linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET,
	StepManifests: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MANIFESTS,
}

// UpgradeStep names one step of a run: the machine by its address and what
// changes there.
type UpgradeStep struct {
	Machine string
	Part    UpgradeStepPart
}

// stepOf reads a step the hub named; ok is false for one of another form.
func stepOf(n *linkv1alpha1.UpgradeStep) (*UpgradeStep, bool) {
	if n == nil {
		return nil, true
	}
	a, err := netip.ParseAddr(n.GetMachine())
	if err != nil || a.Zone() != "" || a.String() != n.GetMachine() {
		return nil, false
	}
	for p, w := range stepParts {
		if w == n.GetPart() {
			return &UpgradeStep{Machine: n.GetMachine(), Part: p}, true
		}
	}
	return nil, false
}

// UpgradeResume is the resume of the upgrade request the agent paused.
// Next is the step the hub resumed the pause before, as the agent named it;
// nil from a hub that does not name it.
type UpgradeResume struct {
	Request string
	Next    *UpgradeStep
	// DeletePods, only for a pause on a held drain, are the pods of Next's
	// machine a caller picked to delete past their budgets.
	DeletePods []PodPick
}

// HeldPodPick is a pod a caller picked to delete while the run waits for it,
// with its machine.
type HeldPodPick struct {
	Machine string
	Pod     PodPick
}

// UpgradeHeldPicks are the pods callers picked while the run waits for
// them.
type UpgradeHeldPicks struct {
	Request string
	Picks   []HeldPodPick
}

// MaxHeldPicks is the most picks one answer gives a waiting run.
const MaxHeldPicks = 256

// upgradeHeldPicks reads the picks of a waiting run: at least one, each in
// its forms with a machine's address, once by UID.
func upgradeHeldPicks(r *linkv1alpha1.UpgradeHeldPicks) (ApplyOffer, bool, error) {
	pods := make([]*linkv1alpha1.PodPick, 0, len(r.GetPicks()))
	for _, p := range r.GetPicks() {
		a, err := netip.ParseAddr(p.GetMachine())
		if err != nil || a.Zone() != "" || a.String() != p.GetMachine() {
			return ApplyOffer{}, false, ErrBadAnswer
		}
		pods = append(pods, p.GetPod())
	}
	picks, ok := picksOf(pods, MaxHeldPicks)
	if !upgradeForm.MatchString(r.GetRequest()) || !ok || len(picks) == 0 {
		return ApplyOffer{}, false, ErrBadAnswer
	}
	out := &UpgradeHeldPicks{Request: r.GetRequest()}
	for i, p := range picks {
		out.Picks = append(out.Picks, HeldPodPick{Machine: r.GetPicks()[i].GetMachine(), Pod: p})
	}
	return ApplyOffer{HeldPicks: out}, true, nil
}

var (
	upgradeForm = regexp.MustCompile(`^up-[0-9a-f]{24}$`)
	// versionForm is a Talos version as an upgrade request names it.
	versionForm = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	// schematicForm is an image factory schematic's id as an offer names it.
	schematicForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// upgradeWordForm is the form of a state or a reason; that it is of
	// its closed list is the hub's to hold.
	upgradeWordForm = regexp.MustCompile(`^[A-Za-z]{1,32}$`)
	// nodeUIDForm is the UID Kubernetes gives a Node.
	nodeUIDForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// releaseForm is a version a machine ran, as a report carries it.
	releaseForm = regexp.MustCompile(`^v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,2}))?$`)
)

// lastSteps reads the steps of a takeover: each machine by its address,
// once, at most maxChosen, its words, version and digest in their forms
// and its times not before the epoch. ok is false for any other.
func lastSteps(in []*linkv1alpha1.UpgradeMachineStep) ([]UpgradeMachineStep, bool) {
	if len(in) > maxChosen {
		return nil, false
	}
	seen := map[string]bool{}
	var out []UpgradeMachineStep
	for _, m := range in {
		a, err := netip.ParseAddr(m.GetMachine())
		if err != nil || a.Zone() != "" || a.String() != m.GetMachine() || seen[m.GetMachine()] ||
			!upgradeWordForm.MatchString(m.GetState()) || (m.GetReason() != "" && !upgradeWordForm.MatchString(m.GetReason())) ||
			(m.GetFromVersion() != "" && !releaseForm.MatchString(m.GetFromVersion())) ||
			(m.GetInstalledDigest() != "" && !digestForm.MatchString(m.GetInstalledDigest())) ||
			(m.GetNodeUid() != "" && !nodeUIDForm.MatchString(m.GetNodeUid())) ||
			m.GetStartedMicros() < 0 || m.GetEndedMicros() < 0 {
			return nil, false
		}
		holds, ok := holdsFrom(m.GetHolds())
		if !ok {
			return nil, false
		}
		waiting, ok := waitingFrom(m.GetWaiting())
		if !ok {
			return nil, false
		}
		seen[m.GetMachine()] = true
		st := UpgradeMachineStep{Machine: m.GetMachine(), ControlPlane: m.GetControlPlane(), State: m.GetState(), Reason: m.GetReason(),
			FromVersion: m.GetFromVersion(), InstalledDigest: m.GetInstalledDigest(), NodeUID: m.GetNodeUid(), Holds: holds, Waiting: waiting}
		// The gate only explains the reason: one of another form is left out.
		if upgradeWordForm.MatchString(m.GetGate()) {
			st.Gate = m.GetGate()
			if g, err := netip.ParseAddr(m.GetGateMachine()); err == nil && g.Zone() == "" && g.String() == m.GetGateMachine() {
				st.GateMachine = m.GetGateMachine()
			}
		}
		// So does the word of a kube-proxy that is off.
		if upgradeWordForm.MatchString(m.GetKubeProxyOff()) {
			st.KubeProxyOff = m.GetKubeProxyOff()
		}
		if us := m.GetStartedMicros(); us > 0 {
			st.Started = time.UnixMicro(us).UTC()
		}
		if us := m.GetEndedMicros(); us > 0 {
			st.Ended = time.UnixMicro(us).UTC()
		}
		out = append(out, st)
	}
	return out, true
}

// The bounds of an offer's drain timeout, in seconds: the API's.
const (
	minDrainSeconds = 60
	maxDrainSeconds = 3600
	maxVersion      = 64
)

// upgradeOffer reads the upgrade reply of ApplyPoll: an offer of another
// form, or of a kind this agent does not run (kubernetes only when
// kubernetes says this build runs them), is not an answer of the protocol
// and is not run.
func upgradeOffer(o *linkv1alpha1.UpgradeOffer, kubernetes bool) (ApplyOffer, bool, error) {
	c, p := o.GetBatchCount(), o.GetBatchPercent()
	kind := o.GetKind()
	switch {
	case !upgradeForm.MatchString(o.GetRequest()),
		kind != linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS && !(kubernetes && kind == linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES),
		// A Kubernetes request names no installer.
		kind == linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES && (o.GetSchematic() != "" || o.GetSchematicOverride()),
		len(o.GetToVersion()) > maxVersion || !versionForm.MatchString(o.GetToVersion()),
		len(o.GetMachines()) > 0 && !chosenForm(o.GetMachines()),
		(c != 0 && p != 0) || c > MaxBatch || p > MaxBatch,
		o.GetDrainTimeoutSeconds() < minDrainSeconds || o.GetDrainTimeoutSeconds() > maxDrainSeconds,
		// Last and resumed say something only of a takeover.
		!o.GetTakeover() && (o.GetResumed() || len(o.GetLast()) > 0),
		// A schematic is the factory's id, and acknowledged only when named.
		o.GetSchematic() != "" && !schematicForm.MatchString(o.GetSchematic()),
		o.GetSchematic() == "" && o.GetSchematicOverride(),
		// A Talos request finds nothing removed and syncs no manifest.
		kind != linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES && (len(o.GetAcceptedFindings()) > 0 || o.GetLeaveManifests()),
		!acceptedForm(o.GetAcceptedFindings()):
		return ApplyOffer{}, false, ErrBadAnswer
	}
	last, ok := lastSteps(o.GetLast())
	if !ok {
		return ApplyOffer{}, false, ErrBadAnswer
	}
	return ApplyOffer{Upgrade: &UpgradeOffer{Request: o.GetRequest(), Kubernetes: kind == linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES, ToVersion: o.GetToVersion(), Machines: append([]string(nil), o.GetMachines()...),
		BatchCount: int(c), BatchPercent: int(p), Drain: o.GetDrain(), DrainTimeout: time.Duration(o.GetDrainTimeoutSeconds()) * time.Second,
		PauseAfterFirstWorker: o.GetPauseAfterFirstWorker(), AllowTwoControlPlanes: o.GetAllowTwoControlPlanes(),
		Last: last, Resumed: o.GetResumed(), Takeover: o.GetTakeover(), Schematic: o.GetSchematic(), SchematicOverride: o.GetSchematicOverride(),
		Pauses: pausesOf(o.GetPauses()), AcceptedFindings: append([]string(nil), o.GetAcceptedFindings()...), LeaveManifests: o.GetLeaveManifests()}}, true, nil
}

func upgradeResume(r *linkv1alpha1.UpgradeResume) (ApplyOffer, bool, error) {
	next, ok := stepOf(r.GetNext())
	picks, picksOK := picksOf(r.GetDeletePods(), MaxPicks)
	// Picks are of a named machine's pause.
	if !upgradeForm.MatchString(r.GetRequest()) || !ok || !picksOK || (len(picks) > 0 && next == nil) {
		return ApplyOffer{}, false, ErrBadAnswer
	}
	return ApplyOffer{Resume: &UpgradeResume{Request: r.GetRequest(), Next: next, DeletePods: picks}}, true, nil
}

// UpgradePhase is where an upgrade run is.
type UpgradePhase int

const (
	// UpgradeRunning: the machines so far.
	UpgradeRunning UpgradePhase = iota + 1
	// UpgradePaused: stopped between two steps (after the first worker,
	// after a step in step mode, or before a machine whose drain is held),
	// waiting for the resume.
	UpgradePaused
	// UpgradeEnded: every machine as it ended, and Reason why.
	UpgradeEnded
)

// UpgradeMachineStep is one machine of an upgrade run: its state and
// reason are words of closed lists.
type UpgradeMachineStep struct {
	Machine         string
	ControlPlane    bool
	State, Reason   string
	FromVersion     string
	Started, Ended  time.Time
	InstalledDigest string
	// NodeUID is the UID of the Kubernetes Node the run cordoned; "" for
	// none.
	NodeUID string
	// Holds are the pods of the machine's node disruption budgets hold,
	// when the run paused before it for them or foresaw them.
	Holds []DrainHold
	// Waiting are, with the reason drainHeld after a drain, the pods it
	// evicted whose volume only the node can mount.
	Waiting []WaitingPod
	// HeldUntil is, while the run waits for the holds it names, when it
	// stops waiting and pauses on them; zero otherwise.
	HeldUntil time.Time
	// Gate is, for a machine a gate stopped, the gate's word, and
	// GateMachine the address of the machine it read, when it read one.
	Gate, GateMachine string
	// KubeProxyOff is, on a control plane of a Kubernetes run that has
	// kube-proxy off, what the run does with its image field:
	// "versionOnly" or "noImage"; "" otherwise.
	KubeProxyOff string
	// PutOff says that the agent runs on this machine and its steps go after
	// every other machine's.
	PutOff bool
	// TakesPicks, only with HeldUntil, says that the run reads the pods a
	// caller picks while this wait lasts.
	TakesPicks bool
	// Deleted are the UIDs of the pods the run deleted on the machine
	// because a caller picked them, at most MaxHolds.
	Deleted []string
}

// UpgradeManifestsStep is a Kubernetes request's bootstrap manifests
// sync: its state and reason are words of closed lists; Machine is the
// control plane read, "" before one was.
type UpgradeManifestsStep struct {
	State, Reason  string
	Machine        string
	Started, Ended time.Time
}

// UpgradeProgress is a report of the upgrade request the agent runs.
// Reason, only when Phase is UpgradeEnded, is "" when every machine runs the
// version, or a word of the closed list. Refused, only with the ends
// pathRefused, signatureRefused and refused, is the reason's word that
// refused the whole request; "" when not said. Revision is the report's
// number in its session, set by the sender: 1 for the first report of the
// request in the session, one higher for each report sent after it.
type UpgradeProgress struct {
	Request  string
	Phase    UpgradePhase
	Machines []UpgradeMachineStep
	Reason   string
	Refused  string
	Revision uint64
	// Next, only with UpgradePaused, is the step the pause waits before;
	// nil for none named.
	Next *UpgradeStep
	// Manifests, only for a request of kind kubernetes, is its manifests
	// sync; nil for none.
	Manifests *UpgradeManifestsStep
	// PausedFor, only with UpgradePaused, is why; PausedForUnsaid is sent
	// as not said.
	PausedFor UpgradePausedFor
}

var upgradePhases = map[UpgradePhase]linkv1alpha1.UpgradePhase{
	UpgradeRunning: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
	UpgradePaused:  linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
	UpgradeEnded:   linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED,
}

// ReportUpgrade sends a report of the upgrade request the agent runs. stop
// says that the agent begins no further machine and ends the run: it was
// canceled, or the hub no longer follows it; a refusal of the report says
// it too. pauses is where the run pauses, as the hub says it now
// (PausesUnsaid when not said). ErrUpgradeUnknown: the hub has no such
// request offered in this session. ErrFenced and ErrUnimplemented as for
// ApplyPoll; ErrBadAnswer for a report this client does not send.
func (c *Client) ReportUpgrade(ctx context.Context, epoch uint64, stream string, p UpgradeProgress) (stop bool, pauses UpgradePauses, err error) {
	if _, err := c.ready(); err != nil {
		return false, PausesUnsaid, err
	}
	phase, ok := upgradePhases[p.Phase]
	if !ok || !upgradeForm.MatchString(p.Request) || (p.Reason != "" && (p.Phase != UpgradeEnded || !upgradeWordForm.MatchString(p.Reason))) ||
		(p.Refused != "" && (p.Reason == "" || !upgradeWordForm.MatchString(p.Refused))) || p.Revision == 0 || p.Revision > math.MaxInt64 {
		return false, PausesUnsaid, ErrBadAnswer
	}
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: epoch, Stream: stream, Request: p.Request, Phase: phase, Reason: p.Reason,
		Refused: p.Refused, Revision: p.Revision}
	if p.PausedFor != PausedForUnsaid {
		w, ok := pausedFors[p.PausedFor]
		if p.Phase != UpgradePaused || !ok {
			return false, PausesUnsaid, ErrBadAnswer
		}
		req.PausedFor = w
	}
	if p.Next != nil {
		part, ok := stepParts[p.Next.Part]
		if p.Phase != UpgradePaused || !ok {
			return false, PausesUnsaid, ErrBadAnswer
		}
		req.Next = &linkv1alpha1.UpgradeStep{Machine: p.Next.Machine, Part: part}
	}
	if m := p.Manifests; m != nil {
		if !upgradeWordForm.MatchString(m.State) || (m.Reason != "" && !upgradeWordForm.MatchString(m.Reason)) {
			return false, PausesUnsaid, ErrBadAnswer
		}
		if m.Machine != "" {
			if a, err := netip.ParseAddr(m.Machine); err != nil || a.Zone() != "" || a.String() != m.Machine {
				return false, PausesUnsaid, ErrBadAnswer
			}
		}
		req.Manifests = &linkv1alpha1.UpgradeManifestsStep{State: m.State, Reason: m.Reason, Machine: m.Machine,
			StartedMicros: micros(m.Started), EndedMicros: micros(m.Ended)}
	}
	for _, m := range p.Machines {
		holds, ok := holdsOf(m.Holds)
		waiting, wok := waitingOf(m.Waiting)
		if (m.NodeUID != "" && !nodeUIDForm.MatchString(m.NodeUID)) || !ok || !wok || len(m.Deleted) > MaxHolds ||
			slices.ContainsFunc(m.Deleted, func(u string) bool { return !nodeUIDForm.MatchString(u) }) {
			return false, PausesUnsaid, ErrBadAnswer
		}
		req.Machines = append(req.Machines, &linkv1alpha1.UpgradeMachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane,
			State: m.State, Reason: m.Reason, FromVersion: m.FromVersion, StartedMicros: micros(m.Started), EndedMicros: micros(m.Ended),
			InstalledDigest: m.InstalledDigest, NodeUid: m.NodeUID, Holds: holds, Waiting: waiting, HeldUntilMicros: micros(m.HeldUntil),
			Gate: m.Gate, GateMachine: m.GateMachine, TakesPicks: m.TakesPicks && !m.HeldUntil.IsZero(), DeletedPods: slices.Clone(m.Deleted),
			KubeProxyOff: m.KubeProxyOff, PutOff: m.PutOff})
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.UpgradeProgress(ctx, connect.NewRequest(req))
	if err != nil {
		var cerr *connect.Error
		stop := errors.As(err, &cerr) && cerr.Meta().Get(UpgradeStopHeader) == "1"
		return stop, PausesUnsaid, unimplemented(try, "upgrade report", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.UpgradeProgressResponse_Taken:
		return r.Taken.GetStop(), pausesOf(r.Taken.GetPauses()), nil
	case *linkv1alpha1.UpgradeProgressResponse_Unknown:
		return true, PausesUnsaid, ErrUpgradeUnknown
	case *linkv1alpha1.UpgradeProgressResponse_Fenced:
		return false, PausesUnsaid, ErrFenced
	}
	return false, PausesUnsaid, ErrBadAnswer
}
