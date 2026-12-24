package upgrade

import (
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// RequestOf is the request an offer of the link gives: its target, its
// machines, its batches, its drain and pause, and, for a takeover, the last
// step of each machine the hub kept and whether its pause was resumed.
// A word of a step that is not of the engine's closed lists is carried as
// it is: the run refuses the request for it (requestNotValid) before any
// machine changes.
func RequestOf(o linkclient.UpgradeOffer) Request {
	r := Request{
		ID: o.Request, ToVersion: o.ToVersion, Machines: append([]string(nil), o.Machines...),
		BatchCount: o.BatchCount, BatchPercent: o.BatchPercent,
		Drain: o.Drain, DrainTimeout: o.DrainTimeout,
		PauseAfterFirstWorker: o.PauseAfterFirstWorker, AllowTwoControlPlanes: o.AllowTwoControlPlanes,
		Schematic: o.Schematic, SchematicOverride: o.SchematicOverride,
		Pauses: PausesOf(o.Pauses), DrainHolds: o.DrainHolds,
		Accepted: append([]string(nil), o.AcceptedFindings...), LeaveManifests: o.LeaveManifests,
	}
	if o.Kubernetes {
		r.Kind = KindKubernetes
	}
	// Last and resumed say something only of a takeover. A takeover whose
	// Last is empty runs as a new request: every machine pending.
	if !o.Takeover {
		return r
	}
	r.Resumed = o.Resumed
	for _, s := range o.Last {
		r.Last = append(r.Last, MachineStep{Machine: s.Machine, ControlPlane: s.ControlPlane, State: State(s.State), Reason: Reason(s.Reason),
			FromVersion: s.FromVersion, Started: s.Started, Ended: s.Ended, InstalledDigest: s.InstalledDigest, NodeUID: s.NodeUID, Holds: holdsFrom(s.Holds), Waiting: waitingFrom(s.Waiting),
			Gate: s.Gate, GateMachine: s.GateMachine, ProxyOff: s.KubeProxyOff})
	}
	return r
}

// phases are the link's phases of the engine's.
var phases = map[Phase]linkclient.UpgradePhase{
	PhaseRunning: linkclient.UpgradeRunning,
	PhasePaused:  linkclient.UpgradePaused,
	PhaseEnded:   linkclient.UpgradeEnded,
}

// ProgressOf is a report of the run in the link's form, for the request
// named. The run's end is its reason, "" when every machine runs the
// version; an end that refused the whole request before any machine
// changed carries the reason that refused it.
func ProgressOf(request string, rep Report) linkclient.UpgradeProgress {
	p := linkclient.UpgradeProgress{Request: request, Phase: phases[rep.Phase]}
	if p.Phase == 0 {
		// A report has a phase; one without is a run that ended.
		p.Phase = linkclient.UpgradeEnded
	}
	if p.Phase == linkclient.UpgradeEnded {
		p.Reason = string(rep.End)
		if rep.End.refusal() && endOf(rep.Refused) == rep.End {
			p.Refused = string(rep.Refused)
		}
	}
	if p.Phase == linkclient.UpgradePaused && rep.Next != nil {
		p.Next = &linkclient.UpgradeStep{Machine: rep.Next.Machine, Part: linkclient.UpgradeStepPart(rep.Next.Part)}
		p.PausedFor = pausedFors[rep.PausedFor]
	}
	if m := rep.Manifests; m != nil {
		p.Manifests = &linkclient.UpgradeManifestsStep{State: string(m.State), Reason: string(m.Reason), Machine: m.Machine,
			Started: m.Started, Ended: m.Ended}
	}
	for _, m := range rep.Machines {
		p.Machines = append(p.Machines, linkclient.UpgradeMachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane,
			State: string(m.State), Reason: string(m.Reason), FromVersion: m.FromVersion, Started: m.Started, Ended: m.Ended,
			InstalledDigest: m.InstalledDigest, NodeUID: m.NodeUID, Holds: holdsOf(m.Holds), Waiting: waitingOf(m.Waiting), HeldUntil: m.HeldUntil,
			Gate: m.Gate, GateMachine: m.GateMachine, KubeProxyOff: m.ProxyOff, PutOff: m.PutOff,
			// Each wait with a bound reads the picks made during it.
			TakesPicks: !m.HeldUntil.IsZero(), Deleted: slices.Clone(m.Deleted)})
	}
	return p
}

// pausedFors are the link's words of why a run paused.
var pausedFors = map[PausedFor]linkclient.UpgradePausedFor{
	PausedForFirstWorker: linkclient.PausedForFirstWorker,
	PausedForStep:        linkclient.PausedForStep,
	PausedForDrainHeld:   linkclient.PausedForDrainHeld,
}

// holdsOf are a machine's holds in the link's form.
func holdsOf(in []Hold) []linkclient.DrainHold {
	var out []linkclient.DrainHold
	for _, h := range in {
		out = append(out, linkclient.DrainHold{Namespace: h.Namespace, Name: h.Name, UID: h.UID, Budgets: slices.Clone(h.Budgets),
			Allowed: h.Allowed, CurrentHealthy: h.CurrentHealthy, DesiredHealthy: h.DesiredHealthy, Expected: h.Expected,
			Always: h.Always, ControllerKind: h.ControllerKind, ControllerName: h.ControllerName})
	}
	return out
}

// holdsFrom are a takeover's last holds in the engine's form.
func holdsFrom(in []linkclient.DrainHold) []Hold {
	var out []Hold
	for _, h := range in {
		out = append(out, Hold{Namespace: h.Namespace, Name: h.Name, UID: h.UID, Budgets: slices.Clone(h.Budgets),
			Allowed: h.Allowed, CurrentHealthy: h.CurrentHealthy, DesiredHealthy: h.DesiredHealthy, Expected: h.Expected,
			Always: h.Always, ControllerKind: h.ControllerKind, ControllerName: h.ControllerName})
	}
	return out
}

// waitingOf are a machine's waiting pods in the link's form.
func waitingOf(in []Pin) []linkclient.WaitingPod {
	var out []linkclient.WaitingPod
	for _, p := range in {
		out = append(out, linkclient.WaitingPod{Namespace: p.Namespace, Name: p.Name, UID: p.UID, Claim: p.Claim,
			ControllerKind: p.ControllerKind, ControllerName: p.ControllerName})
	}
	return out
}

// waitingFrom are a takeover's last waiting pods in the engine's form.
func waitingFrom(in []linkclient.WaitingPod) []Pin {
	var out []Pin
	for _, w := range in {
		out = append(out, Pin{Namespace: w.Namespace, Name: w.Name, UID: w.UID, Claim: w.Claim,
			ControllerKind: w.ControllerKind, ControllerName: w.ControllerName})
	}
	return out
}

// PicksOf are the link's picks in the engine's form.
func PicksOf(in []linkclient.PodPick) []PodPick {
	var out []PodPick
	for _, p := range in {
		out = append(out, PodPick{Namespace: p.Namespace, Name: p.Name, UID: p.UID})
	}
	return out
}

// PausesOf is the engine's word for where the hub says the run pauses: a
// hub that does not say it gives the request's own pauses.
func PausesOf(p linkclient.UpgradePauses) Pauses {
	switch p {
	case linkclient.PausesEachStep:
		return PausesEachStep
	case linkclient.PausesNone:
		return PausesNone
	}
	return PausesAsAsked
}

// CheckOf is the request a check's offer asks about: with no option of a
// request, so that what comes back is of the version and the machines
// alone. Two control planes are the hub's to say, from the same view its
// other rows are of.
func CheckOf(o linkclient.UpgradeCheckOffer) Request {
	r := Request{ID: o.Request, ToVersion: o.ToVersion, Machines: append([]string(nil), o.Machines...), DrainTimeout: 10 * time.Minute, AllowTwoControlPlanes: !o.Kubernetes}
	if o.Kubernetes {
		r.Kind = KindKubernetes
	}
	return r
}

// CheckAnswer is a check's report in the link's form, cut to what one
// answer carries.
func CheckAnswer(request string, rep CheckReport) linkclient.UpgradeCheckAnswer {
	a := linkclient.UpgradeCheckAnswer{Request: request, Refused: string(rep.Refused), Machine: rep.Machine, ManifestsRead: rep.ManifestsRead}
	for i, f := range rep.Findings {
		if i == linkclient.MaxCheckFindings {
			a.FindingsMore = true
			break
		}
		a.Findings = append(a.Findings, linkclient.UpgradeCheckFinding{Kind: string(f.Kind), Component: f.Component, Value: f.Value,
			Machines: append([]string(nil), f.Machines...), Objects: f.Objects})
	}
	for i, m := range rep.Manifests {
		if i == linkclient.MaxCheckManifests {
			a.ManifestsMore = true
			break
		}
		a.Manifests = append(a.Manifests, linkclient.UpgradeCheckManifest{Action: string(m.Action), Group: m.Group, Kind: m.Kind, Namespace: m.Namespace, Name: m.Name})
	}
	return a
}
