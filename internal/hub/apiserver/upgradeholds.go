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

// upgradeDeletionsView is the request's pod deletions as the API shows them.
func upgradeDeletionsView(dels []upgradePodDeletion) *[]server.UpgradePodDeletion {
	if len(dels) == 0 {
		return nil
	}
	out := make([]server.UpgradePodDeletion, 0, len(dels))
	for _, d := range dels {
		by := server.Actor{Kind: server.ActorKind(d.ByKind)}
		if d.ByID != "" {
			by.Id = ptr(d.ByID)
		}
		out = append(out, server.UpgradePodDeletion{Machine: d.Machine, Namespace: d.Namespace, Pod: d.Pod, PodUid: d.PodUID, By: by, At: store.Time(d.At)})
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

// quoteName is a caller's name for a message, cut to its form's bound.
func quoteName(s string) string {
	if len(s) > 253 {
		s = s[:253]
	}
	return fmt.Sprintf("%q", s)
}

const auditPodDelete = "deleteHeldPod"

// keepPicks keeps a resume's picks for the agent and among the request's
// pod deletions, with who picked them, and adds one audit entry per pod in
// the same transaction. The deletions keep the newest maxPodDeletions. It
// returns the functions that announce the entries once the transaction
// committed.
func (s *Server) keepPicks(ctx context.Context, q store.Queries, r *store.UpgradeRequest, picks []server.PodPick, on []string, now time.Time) ([]func(), error) {
	dels, err := upgradeDeletionsOf(*r)
	if err != nil {
		return nil, err
	}
	if len(on) != len(picks) {
		return nil, errors.New("upgrade: a pick without its machine")
	}
	kind, id := actorOf(ctx)
	keep := make([]upgradePick, 0, len(picks))
	for i, p := range picks {
		keep = append(keep, upgradePick{Namespace: p.Namespace, Pod: p.Pod, PodUID: p.PodUid})
		dels = append(dels, upgradePodDeletion{Machine: on[i], Namespace: p.Namespace, Pod: p.Pod, PodUID: p.PodUid,
			ByKind: kind, ByID: id.String, At: store.Micros(now)})
	}
	if len(dels) > maxPodDeletions {
		dels = dels[len(dels)-maxPodDeletions:]
	}
	b, err := json.Marshal(keep)
	if err != nil {
		return nil, err
	}
	d, err := json.Marshal(dels)
	if err != nil {
		return nil, err
	}
	r.ResumePicks = sql.NullString{String: string(b), Valid: true}
	r.PodDeletions = sql.NullString{String: string(d), Valid: true}
	if s.audit == nil {
		return nil, nil
	}
	// The resume's own entry has the request's client; the deletions it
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
