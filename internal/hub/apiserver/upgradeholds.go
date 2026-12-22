package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A drain disruption budgets hold. An agent whose Hello said
// upgrade_drain_holds pauses a request before a machine whose drain the
// budgets hold, with the pods named on that machine's step (the holds:
// object names and counts, never a specification), and deletes the pods a
// resume picks when it tries the machine again. Callers pick pods only of
// those holds; each pick is kept with who and when and audited, and is
// given only with that resume: a session that takes the request over is
// given none, and pauses again.

// The bounds of what a report and a resume name.
const (
	maxHolds        = 32
	maxHoldBudgets  = 8
	maxPicks        = 32
	maxPodDeletions = 256
)

var (
	// kubeNamespace is a Kubernetes namespace: a DNS label.
	kubeNamespace = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// kubeName is a Kubernetes object's name: a DNS subdomain.
	kubeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	// kubeKind is the kind of an owner reference.
	kubeKind = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,62}$`)
)

// upgradeHold is a pod of a machine's node whose eviction disruption
// budgets refuse, as the store keeps it (in the machine's step).
type upgradeHold struct {
	Namespace      string   `json:"namespace"`
	Pod            string   `json:"pod"`
	PodUID         string   `json:"podUid"`
	Budgets        []string `json:"budgets"`
	Allowed        *int32   `json:"disruptionsAllowed,omitempty"`
	CurrentHealthy *int32   `json:"currentHealthy,omitempty"`
	DesiredHealthy *int32   `json:"desiredHealthy,omitempty"`
	Expected       *int32   `json:"expectedPods,omitempty"`
	Always         bool     `json:"always,omitempty"`
	ControllerKind string   `json:"controllerKind,omitempty"`
	ControllerName string   `json:"controllerName,omitempty"`
}

// upgradeWaiting is a pod a drain of the machine evicted whose volume
// only the machine's node can mount, as the store keeps it (in the
// machine's step): names only.
type upgradeWaiting struct {
	Namespace      string `json:"namespace"`
	Pod            string `json:"pod"`
	PodUID         string `json:"podUid"`
	Claim          string `json:"claim"`
	ControllerKind string `json:"controllerKind,omitempty"`
	ControllerName string `json:"controllerName,omitempty"`
}

// upgradePick is a pod a resume picks, as the store keeps it.
type upgradePick struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	PodUID    string `json:"podUid"`
}

// upgradePodDeletion is a pick with its machine, who picked it and when.
type upgradePodDeletion struct {
	Machine   string `json:"machine"`
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	PodUID    string `json:"podUid"`
	ByKind    string `json:"byKind"`
	ByID      string `json:"byId,omitempty"`
	At        int64  `json:"at"`
	// Wait says that it was picked while the run waits for the pod, and is
	// given to the agent until the run pauses, another session takes the
	// request over, or the pod is no longer held.
	Wait bool `json:"wait,omitempty"`
	// DeletedAt is when the hub took the agent's word that it deleted the
	// pod; 0 before, and for a pick it did not act on.
	DeletedAt int64 `json:"deletedAt,omitempty"`
}

// upgradeHoldsOf reads a machine's holds of a report: each in its forms,
// once by UID, at most maxHolds; the counts only with one budget.
func upgradeHoldsOf(in []*linkv1alpha1.DrainHold) ([]upgradeHold, error) {
	if len(in) > maxHolds {
		return nil, upgradeRefusedReport("more holds than a machine names")
	}
	seen := map[string]bool{}
	var out []upgradeHold
	for _, h := range in {
		if !kubeNamespace.MatchString(h.GetNamespace()) || !kubeName.MatchString(h.GetName()) || !nodeUID.MatchString(h.GetUid()) || seen[h.GetUid()] {
			return nil, upgradeRefusedReport("a held pod that is not named by a namespace, a name and a UID, once")
		}
		seen[h.GetUid()] = true
		if len(h.GetBudgets()) == 0 || len(h.GetBudgets()) > maxHoldBudgets {
			return nil, upgradeRefusedReport("a held pod with no budget, or more than a hold names")
		}
		for _, b := range h.GetBudgets() {
			if !kubeName.MatchString(b) {
				return nil, upgradeRefusedReport("a budget that is not named")
			}
		}
		if (h.GetControllerKind() == "") != (h.GetControllerName() == "") ||
			(h.GetControllerKind() != "" && (!kubeKind.MatchString(h.GetControllerKind()) || !kubeName.MatchString(h.GetControllerName()))) {
			return nil, upgradeRefusedReport("a held pod's controller that is not named")
		}
		v := upgradeHold{Namespace: h.GetNamespace(), Pod: h.GetName(), PodUID: h.GetUid(), Budgets: slices.Clone(h.GetBudgets()),
			Always: h.GetAlways(), ControllerKind: h.GetControllerKind(), ControllerName: h.GetControllerName()}
		if len(h.GetBudgets()) == 1 {
			for _, n := range []int32{h.GetDisruptionsAllowed(), h.GetCurrentHealthy(), h.GetDesiredHealthy(), h.GetExpectedPods()} {
				if n < 0 {
					return nil, upgradeRefusedReport("a budget's count below zero")
				}
			}
			v.Allowed, v.CurrentHealthy, v.DesiredHealthy, v.Expected = ptr(h.GetDisruptionsAllowed()), ptr(h.GetCurrentHealthy()),
				ptr(h.GetDesiredHealthy()), ptr(h.GetExpectedPods())
		}
		out = append(out, v)
	}
	return out, nil
}

// upgradeWaitingOf reads a machine's waiting pods of a report: each in
// its forms, once by UID, at most maxHolds, and only with the reason
// drainHeld.
func upgradeWaitingOf(in []*linkv1alpha1.WaitingPod, reason string) ([]upgradeWaiting, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if reason != "drainHeld" {
		return nil, upgradeRefusedReport("pods waiting for a node of a machine whose drain was not held")
	}
	if len(in) > maxHolds {
		return nil, upgradeRefusedReport("more waiting pods than a machine names")
	}
	seen := map[string]bool{}
	var out []upgradeWaiting
	for _, w := range in {
		if !kubeNamespace.MatchString(w.GetNamespace()) || !kubeName.MatchString(w.GetName()) || !nodeUID.MatchString(w.GetUid()) || seen[w.GetUid()] ||
			!kubeName.MatchString(w.GetClaim()) {
			return nil, upgradeRefusedReport("a waiting pod that is not named by a namespace, a name, a UID and a claim, once")
		}
		seen[w.GetUid()] = true
		if (w.GetControllerKind() == "") != (w.GetControllerName() == "") ||
			(w.GetControllerKind() != "" && (!kubeKind.MatchString(w.GetControllerKind()) || !kubeName.MatchString(w.GetControllerName()))) {
			return nil, upgradeRefusedReport("a waiting pod's controller that is not named")
		}
		out = append(out, upgradeWaiting{Namespace: w.GetNamespace(), Pod: w.GetName(), PodUID: w.GetUid(), Claim: w.GetClaim(),
			ControllerKind: w.GetControllerKind(), ControllerName: w.GetControllerName()})
	}
	return out, nil
}

// upgradeWaitingProto is a machine's waiting pods as the link carries
// them, for the steps of a takeover's offer.
func upgradeWaitingProto(in []upgradeWaiting) []*linkv1alpha1.WaitingPod {
	var out []*linkv1alpha1.WaitingPod
	for _, w := range in {
		out = append(out, &linkv1alpha1.WaitingPod{Namespace: w.Namespace, Name: w.Pod, Uid: w.PodUID, Claim: w.Claim,
			ControllerKind: w.ControllerKind, ControllerName: w.ControllerName})
	}
	return out
}

// upgradeWaitingView is a machine's waiting pods as the API shows them.
func upgradeWaitingView(in []upgradeWaiting) *[]server.PinnedPod {
	if len(in) == 0 {
		return nil
	}
	out := make([]server.PinnedPod, 0, len(in))
	for _, w := range in {
		v := server.PinnedPod{Namespace: w.Namespace, Pod: w.Pod, PodUid: w.PodUID, Claim: w.Claim}
		if w.ControllerKind != "" {
			v.ControllerKind, v.ControllerName = ptr(w.ControllerKind), ptr(w.ControllerName)
		}
		out = append(out, v)
	}
	return &out
}

// upgradePausedForOf is why a paused report paused, as the store keeps it:
// drainHeld only from a session whose Hello said upgrade_drain_holds, and
// only before a machine the report says drainHeld.
func upgradePausedForOf(ctx context.Context, q store.Queries, r store.UpgradeRequest, req *linkv1alpha1.UpgradeProgressRequest, steps []upgradeMachine) (sql.NullString, error) {
	var w server.UpgradePausedFor
	switch req.GetPausedFor() {
	case linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_UNSPECIFIED:
		return sql.NullString{}, nil
	case linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_FIRST_WORKER:
		w = server.UpgradePausedForFirstWorker
	case linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_STEP:
		w = server.UpgradePausedForStep
	case linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD:
		c, err := q.GetCluster(ctx, r.ClusterID)
		if err != nil {
			return sql.NullString{}, err
		}
		if !r.SentEpoch.Valid || c.AgentUpgradeDrainHoldsEpoch != r.SentEpoch.Int64 {
			return sql.NullString{}, upgradeRefusedReport("a pause for a held drain from a session that did not say it pauses for one")
		}
		n := req.GetNext()
		if n == nil || !slices.ContainsFunc(steps, func(m upgradeMachine) bool {
			return m.Machine == n.GetMachine() && m.Reason == "drainHeld"
		}) {
			return sql.NullString{}, upgradeRefusedReport("a pause for a held drain before a machine the report does not say held")
		}
		w = server.UpgradePausedForDrainHeld
	default:
		return sql.NullString{}, upgradeRefusedReport("a pause's reason that is not one of the list")
	}
	return sql.NullString{String: string(w), Valid: true}, nil
}

// upgradeDeletionsOf is the request's pod deletions.
func upgradeDeletionsOf(r store.UpgradeRequest) ([]upgradePodDeletion, error) {
	if !r.PodDeletions.Valid {
		return nil, nil
	}
	var out []upgradePodDeletion
	if err := json.Unmarshal([]byte(r.PodDeletions.String), &out); err != nil {
		return nil, fmt.Errorf("pod deletions of upgrade request %s: %w", r.ID, err)
	}
	return out, nil
}

// upgradeResumePicksOf are the picks of the resume the agent has not taken.
func upgradeResumePicksOf(r store.UpgradeRequest) ([]*linkv1alpha1.PodPick, error) {
	if !r.ResumePicks.Valid {
		return nil, nil
	}
	var picks []upgradePick
	if err := json.Unmarshal([]byte(r.ResumePicks.String), &picks); err != nil {
		return nil, fmt.Errorf("resume picks of upgrade request %s: %w", r.ID, err)
	}
	var out []*linkv1alpha1.PodPick
	for _, p := range picks {
		out = append(out, &linkv1alpha1.PodPick{Namespace: p.Namespace, Name: p.Pod, Uid: p.PodUID})
	}
	return out, nil
}

// upgradeHoldsProto is a machine's holds as the link carries them, for
// the steps of a takeover's offer.
func upgradeHoldsProto(holds []upgradeHold) []*linkv1alpha1.DrainHold {
	var out []*linkv1alpha1.DrainHold
	for _, h := range holds {
		v := &linkv1alpha1.DrainHold{Namespace: h.Namespace, Name: h.Pod, Uid: h.PodUID, Budgets: slices.Clone(h.Budgets), Always: h.Always,
			ControllerKind: h.ControllerKind, ControllerName: h.ControllerName}
		if h.Allowed != nil && h.CurrentHealthy != nil && h.DesiredHealthy != nil && h.Expected != nil {
			v.DisruptionsAllowed, v.CurrentHealthy, v.DesiredHealthy, v.ExpectedPods = *h.Allowed, *h.CurrentHealthy, *h.DesiredHealthy, *h.Expected
		}
		out = append(out, v)
	}
	return out
}

// upgradeHoldsView is a machine's holds as the API shows them.
func upgradeHoldsView(in []upgradeHold) *[]server.DrainHold {
	if len(in) == 0 {
		return nil
	}
	out := make([]server.DrainHold, 0, len(in))
	for _, h := range in {
		v := server.DrainHold{Namespace: h.Namespace, Pod: h.Pod, PodUid: h.PodUID, Budgets: slices.Clone(h.Budgets), Always: h.Always,
			DisruptionsAllowed: h.Allowed, CurrentHealthy: h.CurrentHealthy, DesiredHealthy: h.DesiredHealthy, ExpectedPods: h.Expected}
		if h.ControllerKind != "" {
			v.ControllerKind, v.ControllerName = ptr(h.ControllerKind), ptr(h.ControllerName)
		}
		out = append(out, v)
	}
	return &out
}

// setDeletions keeps dels as the request's pod deletions, the newest
// maxPodDeletions.
func setDeletions(r *store.UpgradeRequest, dels []upgradePodDeletion) error {
	if len(dels) > maxPodDeletions {
		dels = dels[len(dels)-maxPodDeletions:]
	}
	b, err := json.Marshal(dels)
	if err != nil {
		return err
	}
	r.PodDeletions = sql.NullString{String: string(b), Valid: true}
	return nil
}

// dropWaitPicks ends what was picked during a wait: the agent is given none
// of it any more. The record of who picked stays.
func dropWaitPicks(r *store.UpgradeRequest) error {
	dels, err := upgradeDeletionsOf(*r)
	if err != nil {
		return err
	}
	changed := false
	for i := range dels {
		if dels[i].Wait {
			dels[i].Wait, changed = false, true
		}
	}
	if !changed {
		return nil
	}
	return setDeletions(r, dels)
}

// keepDeleted keeps, of the pods the agent says it deleted, those that are
// picks of the machine: the newest pick of each, at now. Any other is left
// out: the record names only pods a person picked.
func keepDeleted(r *store.UpgradeRequest, machines []*linkv1alpha1.UpgradeMachineStep, now time.Time) error {
	if !slices.ContainsFunc(machines, func(m *linkv1alpha1.UpgradeMachineStep) bool { return len(m.GetDeletedPods()) > 0 }) {
		return nil
	}
	dels, err := upgradeDeletionsOf(*r)
	if err != nil {
		return err
	}
	changed := false
	for _, m := range machines {
		for _, uid := range m.GetDeletedPods() {
			for i := len(dels) - 1; i >= 0; i-- {
				if d := &dels[i]; d.Machine == m.GetMachine() && d.PodUID == uid {
					if d.DeletedAt == 0 {
						d.DeletedAt, d.Wait, changed = store.Micros(now), false, true
					}
					break
				}
			}
		}
	}
	if !changed {
		return nil
	}
	return setDeletions(r, dels)
}

// upgradeWaitsFor is the machine the running request waits on for the pod,
// as the agent last said it; nil for none.
func upgradeWaitsFor(ms []upgradeMachine, held func(m upgradeMachine, h upgradeHold) bool) *upgradeMachine {
	for i := range ms {
		m := &ms[i]
		if m.HeldUntil == 0 || (m.State != string(server.MachineUpgradeDraining) && m.Reason != "drainHeld") {
			continue
		}
		if slices.ContainsFunc(m.Holds, func(h upgradeHold) bool { return held(*m, h) }) {
			return m
		}
	}
	return nil
}

// upgradeWaitPicksOf are the pods picked during the wait of the machines
// that still wait for them, for the agent; nil for none.
func upgradeWaitPicksOf(r store.UpgradeRequest) (*linkv1alpha1.UpgradeHeldPicks, error) {
	dels, err := upgradeDeletionsOf(r)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(dels, func(d upgradePodDeletion) bool { return d.Wait }) {
		return nil, nil
	}
	var ms []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &ms); err != nil {
		return nil, fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	out := &linkv1alpha1.UpgradeHeldPicks{Request: r.ID}
	for _, d := range dels {
		if !d.Wait {
			continue
		}
		m := upgradeWaitsFor(ms, func(m upgradeMachine, h upgradeHold) bool {
			return m.Machine == d.Machine && h.PodUID == d.PodUID && h.Namespace == d.Namespace && h.Pod == d.Pod
		})
		if m == nil || !m.TakesPicks {
			continue
		}
		out.Picks = append(out.Picks, &linkv1alpha1.HeldPodPick{Machine: d.Machine, Pod: &linkv1alpha1.PodPick{Namespace: d.Namespace, Name: d.Pod, Uid: d.PodUID}})
	}
	if len(out.Picks) == 0 {
		return nil, nil
	}
	return out, nil
}

// upgradeDeletionsView is the request's pod deletions as the API shows them.
func upgradeDeletionsView(r store.UpgradeRequest, dels []upgradePodDeletion) *[]server.UpgradePodDeletion {
	if len(dels) == 0 {
		return nil
	}
	out := make([]server.UpgradePodDeletion, 0, len(dels))
	for _, d := range dels {
		by := server.Actor{Kind: server.ActorKind(d.ByKind)}
		if d.ByID != "" {
			by.Id = ptr(d.ByID)
		}
		v := server.UpgradePodDeletion{Machine: d.Machine, Namespace: d.Namespace, Pod: d.Pod, PodUid: d.PodUID, By: by, At: store.Time(d.At)}
		if d.DeletedAt > 0 {
			v.DeletedAt = ptr(store.Time(d.DeletedAt))
		}
		if d.Wait && r.State == string(server.UpgradeRunning) && !r.CancelRequested && !r.TakeoverSent {
			v.Waits = ptr(true)
		}
		out = append(out, v)
	}
	return &out
}

// upgradePicksOn says why a resume's picks are refused for r: "" when
// none is, or they are taken, with the machine of each pick in the order of
// picks. Each pick must name, by namespace, pod and UID, a pod of the holds
// of a machine r paused on for a held drain (the machine it paused before,
// and every other machine of its batch said drainHeld: the run tries them
// all again at the resume), once; and the cluster's agent must have said,
// in its current session, that it deletes picked pods.
func upgradePicksOn(r store.UpgradeRequest, c store.Cluster, picks []server.PodPick) ([]string, string, server.UpgradeConflict) {
	if len(picks) == 0 {
		return nil, "", ""
	}
	if len(picks) > maxPicks {
		return nil, fmt.Sprintf("a resume picks at most %d pods", maxPicks), server.UpgradeConflictPodNotHeld
	}
	if !r.PausedFor.Valid || r.PausedFor.String != string(server.UpgradePausedForDrainHeld) || !r.NextMachine.Valid {
		return nil, "the request is not paused for a held drain: a resume picks no pod", server.UpgradeConflictPodNotHeld
	}
	if !r.SentEpoch.Valid || c.AgentUpgradesEpoch != r.SentEpoch.Int64 || c.AgentUpgradeDrainHoldsEpoch != r.SentEpoch.Int64 {
		return nil, "the cluster's agent has not said, in the session that runs the request, that it deletes picked pods (an agent of an earlier release, or one whose account may not delete pods): resume without picks, or delete the pods yourself", server.UpgradeConflictAgentCannotDeletePods
	}
	var ms []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &ms); err != nil {
		return nil, "the request's machines cannot be read", server.UpgradeConflictPodNotHeld
	}
	// The machines the pause holds: the one it paused before, and the
	// others the agent said held with it.
	var held []upgradeMachine
	for _, m := range ms {
		if m.Machine == r.NextMachine.String || m.Reason == "drainHeld" {
			held = append(held, m)
		}
	}
	on := make([]string, 0, len(picks))
	seen := map[string]bool{}
	for _, p := range picks {
		if seen[p.PodUid] {
			return nil, "a pod is picked twice", server.UpgradeConflictPodNotHeld
		}
		seen[p.PodUid] = true
		i := slices.IndexFunc(held, func(m upgradeMachine) bool {
			return slices.ContainsFunc(m.Holds, func(h upgradeHold) bool {
				return h.Namespace == p.Namespace && h.Pod == p.Pod && h.PodUID == p.PodUid
			})
		})
		if i < 0 {
			return nil, "pod " + quoteName(p.Namespace) + "/" + quoteName(p.Pod) + " with that UID is not among the pods the budgets hold on the machines the request paused on", server.UpgradeConflictPodNotHeld
		}
		on = append(on, held[i].Machine)
	}
	return on, "", ""
}

// upgradeWaitPicksOn says why pods picked during r's wait are refused: ""
// when they are taken, with those not picked in this wait before and the
// machine of each. Each must name, by namespace, pod and UID, once, a pod
// of the holds of a machine the agent says it waits on and takes picks for,
// in the session that runs the request.
func upgradeWaitPicksOn(r store.UpgradeRequest, c store.Cluster, picks []server.PodPick) (fresh []server.PodPick, on []string, detail string, why server.UpgradeConflict, err error) {
	no := func(detail string, why server.UpgradeConflict) ([]server.PodPick, []string, string, server.UpgradeConflict, error) {
		return nil, nil, detail, why, nil
	}
	switch {
	case upgradeFinal(r.State):
		return no("the request has ended: no pod is deleted for it", server.UpgradeConflictEnded)
	case r.CancelRequested:
		return no("a caller asked to cancel the request: no pod is deleted for it", server.UpgradeConflictCancelRequested)
	case r.State == string(server.UpgradePaused):
		return no("the request is paused: pick the pods with its resume", server.UpgradeConflictPodNotHeld)
	case len(picks) == 0 || len(picks) > maxPicks:
		return no(fmt.Sprintf("pick one to %d pods", maxPicks), server.UpgradeConflictPodNotHeld)
	case r.State != string(server.UpgradeRunning) || r.TakeoverSent:
		return no("the agent has not said yet, in the session that runs the request, what the request waits for", server.UpgradeConflictPodNotHeld)
	}
	var ms []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &ms); err != nil {
		return nil, nil, "", "", fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	dels, err := upgradeDeletionsOf(r)
	if err != nil {
		return nil, nil, "", "", err
	}
	says := r.SentEpoch.Valid && c.AgentUpgradesEpoch == r.SentEpoch.Int64 && c.AgentUpgradeDrainHoldsEpoch == r.SentEpoch.Int64
	seen := map[string]bool{}
	for _, p := range picks {
		if seen[p.PodUid] {
			return no("a pod is picked twice", server.UpgradeConflictPodNotHeld)
		}
		seen[p.PodUid] = true
		m := upgradeWaitsFor(ms, func(_ upgradeMachine, h upgradeHold) bool {
			return h.Namespace == p.Namespace && h.Pod == p.Pod && h.PodUID == p.PodUid
		})
		switch {
		case m == nil:
			return no("pod "+quoteName(p.Namespace)+"/"+quoteName(p.Pod)+" with that UID is not among the pods the request waits for now", server.UpgradeConflictPodNotHeld)
		case !says:
			return no("the agent's session that waited for the pod has ended: read the request again once another session runs it", server.UpgradeConflictPodNotHeld)
		case !m.TakesPicks:
			return no("the cluster's agent does not take picks while it waits (an agent of an earlier release, or one whose account may not delete pods): pick at the pause, or delete the pod yourself", server.UpgradeConflictAgentCannotDeletePods)
		case slices.ContainsFunc(dels, func(d upgradePodDeletion) bool { return d.Wait && d.Machine == m.Machine && d.PodUID == p.PodUid }):
			// Picked in this wait already: the same request again.
			continue
		}
		fresh, on = append(fresh, p), append(on, m.Machine)
	}
	return fresh, on, "", "", nil
}

// quoteName is a caller's name for a message, cut to its form's bound.
func quoteName(s string) string {
	if len(s) > 253 {
		s = s[:253]
	}
	return fmt.Sprintf("%q", s)
}

// auditPodDelete is the audit entry of each pod picked.
const auditPodDelete = "deleteHeldPod"

// keepPicks keeps a resume's picks for the agent and among the request's
// pod deletions (keepDeletions).
func (s *Server) keepPicks(ctx context.Context, q store.Queries, r *store.UpgradeRequest, picks []server.PodPick, on []string, now time.Time) ([]func(), error) {
	keep := make([]upgradePick, 0, len(picks))
	for _, p := range picks {
		keep = append(keep, upgradePick{Namespace: p.Namespace, Pod: p.Pod, PodUID: p.PodUid})
	}
	b, err := json.Marshal(keep)
	if err != nil {
		return nil, err
	}
	r.ResumePicks = sql.NullString{String: string(b), Valid: true}
	return s.keepDeletions(ctx, q, r, picks, on, false, now)
}

// keepDeletions keeps picks among the request's pod deletions, with who
// picked them, and adds one audit entry per pod in the same transaction;
// wait says that they were picked while the run waits for them. The
// deletions keep the newest maxPodDeletions. It returns the functions that
// announce the entries once the transaction committed.
func (s *Server) keepDeletions(ctx context.Context, q store.Queries, r *store.UpgradeRequest, picks []server.PodPick, on []string, wait bool, now time.Time) ([]func(), error) {
	dels, err := upgradeDeletionsOf(*r)
	if err != nil {
		return nil, err
	}
	if len(on) != len(picks) {
		return nil, errors.New("upgrade: a pick without its machine")
	}
	kind, id := actorOf(ctx)
	for i, p := range picks {
		dels = append(dels, upgradePodDeletion{Machine: on[i], Namespace: p.Namespace, Pod: p.Pod, PodUID: p.PodUid,
			ByKind: kind, ByID: id.String, At: store.Micros(now), Wait: wait})
	}
	if err := setDeletions(r, dels); err != nil {
		return nil, err
	}
	if s.audit == nil {
		return nil, nil
	}
	// The call's own entry has the request's client; the deletions it
	// asked for have it too.
	source, userAgent := auth.RequestClient(ctx)
	var announces []func()
	for i, p := range picks {
		why := "pod " + p.Namespace + "/" + p.Pod + " on " + on[i] + ", picked to be deleted past its disruption budget"
		if len(why) > 256 {
			why = why[:256]
		}
		a, err := s.audit.Within(ctx, q, audit.Entry{ActorKind: kind, ActorID: id.String, Action: auditPodDelete,
			ResourceType: "upgrade-requests", ResourceID: r.ID, Outcome: audit.OutcomeSuccess, Status: 200,
			SourceAddress: source, UserAgent: userAgent, RequestID: auth.RequestID(ctx), Reason: why})
		if err != nil {
			return nil, err
		}
		announces = append(announces, a)
	}
	return announces, nil
}
