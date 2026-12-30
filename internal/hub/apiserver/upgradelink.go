package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// UpgradeLink is the hub's side of upgrade requests on the agent link
// (link.UpgradeHooks). It writes inside the link's transactions.
//
// A request is given to one session only: the one whose poll was first
// answered with it (sent_epoch). Its reports are taken from that session
// only; a report from another session is answered "unknown" and changes
// nothing, and a sent request asked for from another session fails
// agentLost, as an apply request does.
type UpgradeLink struct {
	// Audit records the end of a request; nil records nothing.
	Audit *audit.Recorder
	// Events gives where the events go; nil for none.
	Events func() events.Publisher
	// Lost overrides ApplyLost: how long a sent, running or paused request
	// may go without a word of the agent.
	Lost time.Duration
	// NotTaken overrides UpgradeNotTaken: how long a request may stay
	// pending.
	NotTaken time.Duration
	// UpdateLost overrides AgentUpdateLost, as UpdateLink counts it.
	UpdateLost time.Duration
}

func (u *UpgradeLink) lost() time.Duration {
	if u.Lost > 0 {
		return u.Lost
	}
	return ApplyLost
}

func (u *UpgradeLink) notTaken() time.Duration {
	if u.NotTaken > 0 {
		return u.NotTaken
	}
	return UpgradeNotTaken
}

func (u *UpgradeLink) updateLost() time.Duration {
	if u.UpdateLost > 0 {
		return u.UpdateLost
	}
	return AgentUpdateLost
}

func (u *UpgradeLink) ender() *upgradeEnder {
	return &upgradeEnder{audit: u.Audit, batch: &events.Batch{}}
}

func (u *UpgradeLink) announce(e *upgradeEnder) func() {
	if len(e.announces) == 0 && e.batch.Empty() {
		return nil
	}
	return func() {
		var p events.Publisher
		if u.Events != nil {
			p = u.Events()
		}
		e.flush(p)
	}
}

// Hello records whether the agent runs upgrade requests, as the Hello of
// the session of epoch said it. When it does not, the cluster's open
// request ends: a pending one notTaken (nothing was done), one the agent
// was given agentLost (the agent that had it does not run them now). An
// agent that observes had its open requests failed agentObserves by the
// apply hooks, in the same transaction, before this. schematic, kubernetes
// and steps are the agent's words that come with upgrades, each bound to
// this session.
func (u *UpgradeLink) Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, upgrades, schematic, kubernetes, steps, drainHolds, checks bool, now time.Time) (func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	// The word is bound to this session: a later Hello through a hub that
	// does not record it leaves another epoch active, and the word no
	// longer counts.
	said := int64(0)
	if upgrades {
		said = epoch
	}
	schematic, kubernetes, steps = upgrades && schematic, upgrades && kubernetes, upgrades && steps
	drainHolds, checks = steps && drainHolds, upgrades && checks
	saidSchematic, saidKubernetes, saidSteps, saidHolds, saidChecks := int64(0), int64(0), int64(0), int64(0), int64(0)
	if checks {
		saidChecks = epoch
	}
	if drainHolds {
		saidHolds = epoch
	}
	if schematic {
		saidSchematic = epoch
	}
	if kubernetes {
		saidKubernetes = epoch
	}
	if steps {
		saidSteps = epoch
	}
	if c.AgentUpgradesEpoch != said || c.AgentUpgrades != upgrades || c.AgentUpgradeSchematicEpoch != saidSchematic ||
		c.AgentUpgradeKubernetesEpoch != saidKubernetes || c.AgentUpgradeStepsEpoch != saidSteps || c.AgentUpgradeDrainHoldsEpoch != saidHolds || c.AgentUpgradeChecksEpoch != saidChecks {
		if _, err := q.SetClusterAgentUpgrades(ctx, clusterID, said, schematic, kubernetes, steps, drainHolds, checks); err != nil {
			return nil, err
		}
	}
	e := u.ender()
	open, err := expireOpenUpgrades(ctx, q, e, clusterID, now, u.notTaken(), u.lost())
	if err != nil {
		return nil, err
	}
	if !upgrades {
		for i := range open {
			reason := server.UpgradeReasonAgentLost
			if open[i].State == string(server.UpgradePending) {
				reason = server.UpgradeReasonNotTaken
			}
			if err := e.end(ctx, q, &open[i], string(server.UpgradeFailed), string(reason), now); err != nil {
				return nil, err
			}
		}
	}
	return u.announce(e), nil
}

// maxOfferMachines is how many machines an offer may name: the link's
// bound of a request's machines.
const maxOfferMachines = 256

// Offer gives the cluster's agent its open upgrade request: a pending one,
// marked sent, or the one sent to this session before, whose answer may
// have been lost; or the resume of the request it paused, when a caller
// resumed it; or, as a takeover, a request that runs or waits paused from
// an earlier session of the agent that ended. Only to a manage agent that
// said in its Hello that it runs upgrade requests; a new request only under
// the setting onRequest, and only while no apply request or agent update
// of the cluster is open and no request the hub ended may still run
// unheard (upgradeHolds).
func (u *UpgradeLink) Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.UpgradeOffer, *linkv1alpha1.UpgradeResume, *linkv1alpha1.UpgradeHeldPicks, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	e := u.ender()
	// A request that waited too long ends here, before any offer.
	open, err := expireOpenUpgrades(ctx, q, e, clusterID, now, u.notTaken(), u.lost())
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if len(open) == 0 || c.AgentMode != store.AgentManage || c.AgentUpgradesEpoch != epoch {
		return nil, nil, nil, u.announce(e), nil
	}
	r := &open[0]
	// A request of kind talos to the line of the agent Talos runs, or later,
	// is never given to an agent in a Kubernetes Deployment: the create
	// refuses it, and one made on an earlier hub, which took such a create,
	// is held here, whatever its state. One the agent has not taken
	// (pending, or sent and not reported: the agent changes no machine
	// before a report of the request was taken) ends at once, refused for
	// the form in the agent's word, so that it does not hold the cluster
	// until its bound. One that runs or waits paused is given nothing, no
	// resume, re-offer or takeover, and ends at its bound: machines may have
	// changed, so it is not said refused. The agent's engine refuses such a
	// request by itself too.
	container, err := containerForm(ctx, q, clusterID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if upgradetargets.FormMoveRule(server.UpgradeKind(r.Kind), r.ToVersion, container) != "" {
		if r.State == string(server.UpgradePending) || r.State == string(server.UpgradeSent) {
			r.RefusedBecause = sql.NullString{String: formMoveWord, Valid: true}
			if err := e.end(ctx, q, r, string(server.UpgradeFailed), string(server.UpgradeReasonPathRefused), now); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		return nil, nil, nil, u.announce(e), nil
	}
	// A request that names a schematic is given only to a session whose
	// Hello said that it takes one: an agent that does not know the field
	// would install each machine's own schematic. Withheld, it stays open
	// and ends notTaken or agentLost at its bound, as for an agent that
	// does not run upgrade requests. So is a request of kind kubernetes,
	// to a session whose Hello said that it runs them: an agent that does
	// not know the kind would refuse it. And a request in steps, to a
	// session whose Hello said that it runs them: an agent that does not know
	// the word would run every step without a pause. And one that accepts
	// findings or leaves the manifests, to a session whose Hello said that
	// it takes them.
	named := (!r.Schematic.Valid || c.AgentUpgradeSchematicEpoch == epoch) &&
		(r.Kind != string(server.UpgradeKindKubernetes) || c.AgentUpgradeKubernetesEpoch == epoch) &&
		(!r.PauseAfterEachStep || c.AgentUpgradeStepsEpoch == epoch) &&
		((!r.LeaveManifests && (r.AcceptedFindings == noneAccepted || r.AcceptedFindings == "")) || c.AgentUpgradeChecksEpoch == epoch)
	if r.State != string(server.UpgradePending) && (!r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch) {
		switch server.UpgradeRequestState(r.State) {
		case server.UpgradeSent:
			// Not yet taken by the session it was given to: that session
			// changed no machine (none before a report of the request was
			// taken), and it may still run it unheard. It ends at once, and
			// is never given to a second session.
			if err := e.end(ctx, q, r, string(server.UpgradeFailed), string(server.UpgradeReasonAgentLost), now); err != nil {
				return nil, nil, nil, nil, err
			}
		case server.UpgradeRunning, server.UpgradePaused:
			if r.SentEpoch.Valid && epoch > r.SentEpoch.Int64 && (upgradeQuiet(*r, now) || upgradeHandedOver(*r)) && named {
				// The session the run was given to ended, and this is the
				// cluster's newest (its poll was held to the active session):
				// it takes the run over, once the run was not heard of for two
				// report periods (upgradeQuiet), or at once when that session
				// handed it over at a step's boundary (upgradeHandedOver), and
				// before its bound ran out (it would have ended above).
				// Reports of the earlier session are refused from now on.
				// Until then nothing is given to the new session: the request
				// is open.
				offer, err := u.takeover(ctx, q, e, r, epoch, now)
				if err != nil {
					return nil, nil, nil, nil, err
				}
				return offer, nil, nil, u.announce(e), nil
			}
		}
		return nil, nil, nil, u.announce(e), nil
	}
	switch server.UpgradeRequestState(r.State) {
	case server.UpgradeRunning, server.UpgradePaused:
		if r.TakeoverSent {
			// Taken over by this session, which has not reported it yet:
			// the answer may have been lost.
			offer, err := upgradeOfferOf(*r, true)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			return offer, nil, nil, u.announce(e), nil
		}
		// The agent runs it, or waits paused: the resume a caller asked
		// for, until the agent says that it went on.
		// Only to the session it was given to (held above), and never once
		// a caller asked to cancel it. It names the step the agent said it
		// waits before, so that the agent never lets another step run on it.
		if r.State == string(server.UpgradeRunning) && r.ResumeAsked && !r.CancelRequested {
			resume := &linkv1alpha1.UpgradeResume{Request: r.ID, Next: upgradeNextOf(*r)}
			if c.AgentUpgradeDrainHoldsEpoch == epoch {
				picks, err := upgradeResumePicksOf(*r)
				if err != nil {
					return nil, nil, nil, nil, err
				}
				resume.DeletePods = picks
			}
			return nil, resume, nil, u.announce(e), nil
		}
		if r.State == string(server.UpgradeRunning) && !r.CancelRequested && c.AgentUpgradeDrainHoldsEpoch == epoch {
			// The pods picked while the run waits for them, until the agent
			// no longer says them held.
			picks, err := upgradeWaitPicksOf(*r)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			return nil, nil, picks, u.announce(e), nil
		}
		return nil, nil, nil, u.announce(e), nil
	case server.UpgradeSent:
		if r.CancelRequested {
			// The agent asks in the session it was given the request in and
			// has not said that it runs it: the cancel ends it, and it is
			// never given again. The agent changes no machine before a report
			// of the request was taken without stop, so nothing was done;
			// what it reports afterwards is kept until its own end.
			if err := e.end(ctx, q, r, string(server.UpgradeCanceled), string(server.UpgradeReasonCanceled), now); err != nil {
				return nil, nil, nil, nil, err
			}
			return nil, nil, nil, u.announce(e), nil
		}
		// Given to this session before: the answer may have been lost.
		offer, err := upgradeOfferOf(*r, false)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		return offer, nil, nil, u.announce(e), nil
	}
	// Pending.
	if !named {
		return nil, nil, nil, u.announce(e), nil
	}
	if c.ApplySetting != store.ApplyOnRequest {
		// The setting is written with the cancel of the open requests; a
		// request that is open under report is not given.
		return nil, nil, nil, u.announce(e), nil
	}
	// One request of a cluster at a time: an apply request or an agent
	// update that is open holds the cluster, and the upgrade waits.
	applies, err := q.ListOpenApplyRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for _, a := range applies {
		if state, _, _, _ := applyDue(a, now, u.lost()); !applyFinal(state) {
			return nil, nil, nil, u.announce(e), nil
		}
	}
	if updating, err := openAgentUpdate(ctx, q, clusterID, now, u.updateLost()); err != nil || updating {
		return nil, nil, nil, u.announce(e), err
	}
	// So does an upgrade request the hub ended while its run may go on
	// unheard.
	if held, err := upgradeHeld(ctx, q, clusterID, now, u.lost()); err != nil || held {
		return nil, nil, nil, u.announce(e), err
	}
	if !r.ChosenMachines.Valid {
		// A request of every machine is given as a request of the machines
		// of the cluster's view now: a machine that joins later is not
		// part of it, and the end is judged over this list.
		addrs, out, err := upgradeFreeze(ctx, q, clusterID)
		switch {
		case err != nil:
			return nil, nil, nil, nil, err
		case out == freezeWait:
			// It waits for a view that names the machines, or ends notTaken.
			return nil, nil, nil, u.announce(e), nil
		case out == freezeRefused:
			// It can never be given as asked: it ends now, nothing done,
			// so that it does not hold the cluster for thirty minutes.
			if err := e.end(ctx, q, r, string(server.UpgradeFailed), string(server.UpgradeReasonRefused), now); err != nil {
				return nil, nil, nil, nil, err
			}
			return nil, nil, nil, u.announce(e), nil
		}
		b, err := json.Marshal(addrs)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		r.FrozenMachines = sql.NullString{String: string(b), Valid: true}
	}
	offer, err := upgradeOfferOf(*r, false)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	r.State, r.UpdatedAt = string(server.UpgradeSent), store.Micros(now)
	r.SentAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	r.SentEpoch, r.Revision = sql.NullInt64{Int64: epoch, Valid: true}, 0
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return nil, nil, nil, nil, err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
	if err := supersedeUpgradeChecks(ctx, q, e.batch, clusterID, now); err != nil {
		return nil, nil, nil, nil, err
	}
	return offer, nil, nil, u.announce(e), nil
}

// takeover gives r, which runs or waits paused from an earlier session,
// to the session of epoch: the request's session moves to it, and its
// polls are given the takeover until it reports. The bound of a quiet agent
// counts again from now, once for each session that reported the request:
// a session given it that never reported does not give the next one more
// time, unless the request is paused or a caller resumed it since: a pause
// has no bound, so a cancel asked of it counts the bound from the newest
// takeover, and a resume counts it from the caller's action, which this
// takeover carries to the new session.
func (u *UpgradeLink) takeover(ctx context.Context, q store.Queries, e *upgradeEnder, r *store.UpgradeRequest, epoch int64, now time.Time) (*linkv1alpha1.UpgradeOffer, error) {
	if !r.TakeoverSent || r.ResumeAsked || r.State == string(server.UpgradePaused) {
		r.SentAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	}
	if !r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch {
		// The new session numbers its reports from 1.
		r.Revision = 0
	}
	r.SentEpoch = sql.NullInt64{Int64: epoch, Valid: true}
	r.TakeoverSent, r.UpdatedAt = true, store.Micros(now)
	// A resume a caller asked for travels in the takeover (resumed), and
	// a pause already resumed is not waited for again: the run goes on,
	// as the earlier session was told.
	// A resume of a pause on a held drain is not the first worker's.
	resumed := r.Resumed || (r.ResumeAsked && r.PausedFor.String != string(server.UpgradePausedForDrainHeld))
	r.Resumed, r.ResumeAsked = resumed, false
	if r.State == string(server.UpgradePaused) {
		// Paused and nobody resumed it: it stays paused across the
		// takeover. The new session's run reports before it comes to its
		// pause; until a caller resumes, a report that shows any machine
		// moved, control planes included, is refused (upgradePauseHeld).
		r.PauseHeld = true
	}
	// The picks of a resume the session taken over did not take are
	// dropped: the new session pauses on the held drain again, and a
	// person picks again there.
	r.ResumePicks = sql.NullString{}
	// So are those made while that session waited: the new one waits anew,
	// and a person picks again.
	if err := dropWaitPicks(r); err != nil {
		return nil, err
	}
	offer, err := upgradeOfferOf(*r, true)
	if err != nil {
		return nil, err
	}
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return nil, err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
	return offer, nil
}

// upgradeKinds are the kinds of the contract as the link names them.
var upgradeKinds = map[server.UpgradeKind]linkv1alpha1.UpgradeKind{
	server.UpgradeKindTalos:      linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS,
	server.UpgradeKindKubernetes: linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES,
}

// upgradeOfferOf is the offer of r: the request as the API recorded it,
// with the machines it runs on (upgradeMachinesOf), and, for a takeover,
// the last reported step of each machine and whether its pause was resumed.
func upgradeOfferOf(r store.UpgradeRequest, takeover bool) (*linkv1alpha1.UpgradeOffer, error) {
	machines, err := upgradeMachinesOf(r)
	if err != nil {
		return nil, err
	}
	var stored *string
	if r.WorkersAtOnce.Valid {
		stored = &r.WorkersAtOnce.String
	}
	batch, ok := parseBatch(stored)
	if !ok {
		// The store holds only the texts parseBatch reads.
		return nil, fmt.Errorf("upgrade request %s: workersAtOnce is not one of the texts the store takes", r.ID)
	}
	accepted, err := upgradeAcceptedOf(r)
	if err != nil {
		return nil, err
	}
	kind, ok := upgradeKinds[server.UpgradeKind(r.Kind)]
	if !ok {
		// The store takes no other kind.
		return nil, fmt.Errorf("upgrade request %s: a kind this hub does not offer", r.ID)
	}
	offer := &linkv1alpha1.UpgradeOffer{
		Request: r.ID, Kind: kind, ToVersion: r.ToVersion, Machines: machines,
		BatchCount: batch.count, BatchPercent: batch.percent, Drain: r.Drain, DrainTimeoutSeconds: uint32(r.DrainTimeoutSeconds),
		PauseAfterFirstWorker: r.PauseAfterFirstWorker, AllowTwoControlPlanes: r.AllowTwoControlPlanes,
		AcceptedFindings: accepted, LeaveManifests: r.LeaveManifests,
		Schematic: r.Schematic.String, SchematicOverride: r.Schematic.Valid && r.SchematicOverride,
		Pauses: upgradePausesOf(r),
	}
	if !takeover {
		return offer, nil
	}
	var last []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &last); err != nil {
		return nil, fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	for _, m := range last {
		offer.Last = append(offer.Last, &linkv1alpha1.UpgradeMachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane, State: m.State,
			Reason: m.Reason, FromVersion: m.FromVersion, StartedMicros: m.StartedAt, EndedMicros: m.EndedAt, InstalledDigest: m.InstalledDigest,
			NodeUid: m.NodeUID, Holds: upgradeHoldsProto(m.Holds), Waiting: upgradeWaitingProto(m.Waiting), Gate: m.Gate, GateMachine: m.GateMachine,
			KubeProxyOff: m.KubeProxyOff})
	}
	// A resume of a pause on a held drain is not the resume of the pause
	// after the first worker. No pick goes with a takeover: the session
	// that takes the request over pauses on a held drain again, and only a
	// person's resume of that pause picks.
	offer.Resumed = r.Resumed || (r.ResumeAsked && r.PausedFor.String != string(server.UpgradePausedForDrainHeld))
	offer.Takeover = true
	return offer, nil
}

// noneAccepted is AcceptedFindings of a request that accepts nothing.
const noneAccepted = "[]"

// manifestsLeft is the agent's word for the sync a request asked to leave.
const manifestsLeft = "manifestsLeft"

// upgradeAcceptedOf is the names of the findings r accepts.
func upgradeAcceptedOf(r store.UpgradeRequest) ([]string, error) {
	if r.AcceptedFindings == "" || r.AcceptedFindings == noneAccepted {
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(r.AcceptedFindings), &names); err != nil {
		return nil, fmt.Errorf("accepted findings of upgrade request %s: %w", r.ID, err)
	}
	return names, nil
}

// upgradePausesOf is the word for the pauses r runs with, as the agent is
// told it: none after a caller ran the rest without pauses, one after each
// step in step mode, otherwise those the request asked for when it was made.
func upgradePausesOf(r store.UpgradeRequest) linkv1alpha1.UpgradePauses {
	switch {
	case r.WithoutPauses:
		return linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_NONE
	case r.PauseAfterEachStep:
		return linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP
	}
	return linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED
}

// upgradeStepParts are the parts of a step as the link names them.
var upgradeStepParts = map[server.UpgradeStepPart]linkv1alpha1.UpgradeStepPart{
	server.UpgradeStepMachine:            linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE,
	server.UpgradeStepControlPlaneImages: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES,
	server.UpgradeStepKubelet:            linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET,
	server.UpgradeStepManifests:          linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MANIFESTS,
}

// upgradeNextOf is the step r's pause waits before, as the agent named it;
// nil when it named none.
func upgradeNextOf(r store.UpgradeRequest) *linkv1alpha1.UpgradeStep {
	if !r.NextMachine.Valid || !r.NextPart.Valid {
		return nil
	}
	part, ok := upgradeStepParts[server.UpgradeStepPart(r.NextPart.String)]
	if !ok {
		// The store takes no other part.
		return nil
	}
	return &linkv1alpha1.UpgradeStep{Machine: r.NextMachine.String, Part: part}
}

// upgradeNextStep holds the step a paused report names to the request: one
// of the machines of the report (or, when it names none, of the request's
// last report), and a part of the request's kind for that machine's role. A
// request of kind talos takes each machine whole; one of kind kubernetes
// changes a control plane whole, or its images first, and a worker's
// kubelet. It returns the step as the store keeps it.
func upgradeNextStep(r store.UpgradeRequest, n *linkv1alpha1.UpgradeStep, steps, stored []upgradeMachine) (machine, part sql.NullString, err error) {
	if n == nil {
		return sql.NullString{}, sql.NullString{}, nil
	}
	of := steps
	if len(of) == 0 {
		of = stored
	}
	i := slices.IndexFunc(of, func(m upgradeMachine) bool { return m.Machine == n.GetMachine() })
	if i < 0 {
		return machine, part, upgradeRefusedReport("a pause before a machine the report does not name")
	}
	cp := of[i].ControlPlane
	var p server.UpgradeStepPart
	for k, v := range upgradeStepParts {
		if v == n.GetPart() {
			p = k
		}
	}
	kube := r.Kind == string(server.UpgradeKindKubernetes)
	switch {
	case p == "":
		return machine, part, upgradeRefusedReport("a step's part that is not one of the list")
	case !kube && p != server.UpgradeStepMachine:
		return machine, part, upgradeRefusedReport("a step of a Talos upgrade that is not a whole machine")
	case kube && p != server.UpgradeStepKubelet && !cp:
		return machine, part, upgradeRefusedReport("a step of a worker that is not its kubelet")
	case p == server.UpgradeStepManifests && slices.ContainsFunc(of, func(m upgradeMachine) bool {
		switch server.MachineUpgradeState(m.State) {
		case server.MachineUpgradeDone, server.MachineUpgradeAlreadyAt, server.MachineUpgradeNotChosen:
			return false
		}
		return true
	}):
		// The sync runs only once every machine is done.
		return machine, part, upgradeRefusedReport("a pause before the manifests while a machine is not done")
	}
	return sql.NullString{String: n.GetMachine(), Valid: true}, sql.NullString{String: string(p), Valid: true}, nil
}

// ErrUpgradeReportRefused is wrapped, with content.ErrRefused, by every
// refusal of an upgrade report. Its words name a rule, never what the agent
// sent.
var ErrUpgradeReportRefused = errors.New("the upgrade report is refused")

func upgradeRefusedReport(rule string) error {
	return fmt.Errorf("%w: %w: %s", content.ErrRefused, ErrUpgradeReportRefused, rule)
}

// talosRelease is the version a machine reports in the form Talos releases
// it: "v" and three numbers, and only an alpha, beta or rc pre-release.
var talosRelease = regexp.MustCompile(`^v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,2}))?$`)

// installerDigest is the form of the digest of an installer image.
var installerDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// nodeUID is the form of the UID Kubernetes gives a Node.
var nodeUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// The reasons an agent ends a run with, of the contract's closed list; ""
// is a run that upgraded every machine it was to.
var agentUpgradeEnds = map[string]bool{
	"": true,
	string(server.UpgradeReasonMachineFailed):       true,
	string(server.UpgradeReasonRolledBackByTalos):   true,
	string(server.UpgradeReasonDrainBlocked):        true,
	string(server.UpgradeReasonGateFailed):          true,
	string(server.UpgradeReasonPathRefused):         true,
	string(server.UpgradeReasonSignatureRefused):    true,
	string(server.UpgradeReasonRefused):             true,
	string(server.UpgradeReasonCanceled):            true,
	string(server.UpgradeReasonManifestsSyncFailed): true,
}

// upgradeRefusalBefore are the ends of a run that changed no machine.
var upgradeRefusalBefore = map[string]bool{
	string(server.UpgradeReasonPathRefused):      true,
	string(server.UpgradeReasonSignatureRefused): true,
	string(server.UpgradeReasonRefused):          true,
}

// upgradeGate is the health gate a report names for a machine. It only
// explains the machine's reason: one of a machine without a reason, a gate this hub does not know, or a
// machine of it that is not an address, is left out and the report is kept,
// so that an agent with a gate more than this hub still ends its run here.
func upgradeGate(m *linkv1alpha1.UpgradeMachineStep) (gate, machine string) {
	if m.GetReason() == "" || !server.ApplyGate(m.GetGate()).Valid() {
		return "", ""
	}
	addr, err := netip.ParseAddr(m.GetGateMachine())
	if err != nil || addr.Zone() != "" || addr.String() != m.GetGateMachine() {
		return m.GetGate(), ""
	}
	return m.GetGate(), m.GetGateMachine()
}

// upgradeProxyOff is what a report says of a control plane's kube-proxy that
// is off. It only explains the steps: a word this hub does not know is left
// out and the report is kept, as a gate's. So is one of a Talos request,
// which moves no such field (Progress).
func upgradeProxyOff(m *linkv1alpha1.UpgradeMachineStep) string {
	if !m.GetControlPlane() || !server.KubeProxyOff(m.GetKubeProxyOff()).Valid() {
		return ""
	}
	return m.GetKubeProxyOff()
}

// upgradeSteps holds a report's machines to their closed lists and forms.
func upgradeSteps(r *linkv1alpha1.UpgradeProgressRequest, now time.Time) ([]upgradeMachine, error) {
	keep := func(us int64) int64 {
		if us <= 0 {
			return 0
		}
		t := store.Time(us)
		if t.Before(now.Add(-timeBound)) || t.After(now.Add(timeBound)) {
			return 0
		}
		return us
	}
	seen := map[string]bool{}
	out := make([]upgradeMachine, 0, len(r.GetMachines()))
	for _, m := range r.GetMachines() {
		addr, err := netip.ParseAddr(m.GetMachine())
		if err != nil || addr.Zone() != "" || addr.String() != m.GetMachine() {
			return nil, upgradeRefusedReport("a machine that is not an address")
		}
		if seen[m.GetMachine()] {
			return nil, upgradeRefusedReport("a machine named twice")
		}
		seen[m.GetMachine()] = true
		if !server.MachineUpgradeState(m.GetState()).Valid() {
			return nil, upgradeRefusedReport("a state that is not one of the list")
		}
		if r := m.GetReason(); r != "" && !machineUpgradeReasons[r] {
			return nil, upgradeRefusedReport("a machine's reason that is not one of the agent's list")
		}
		if v := m.GetFromVersion(); v != "" && !talosRelease.MatchString(v) {
			return nil, upgradeRefusedReport("a version that is not one")
		}
		if d := m.GetInstalledDigest(); d != "" && !installerDigest.MatchString(d) {
			return nil, upgradeRefusedReport("a digest that is not one")
		}
		if u := m.GetNodeUid(); u != "" && !nodeUID.MatchString(u) {
			return nil, upgradeRefusedReport("a Node UID that is not one")
		}
		holds, err := upgradeHoldsOf(m.GetHolds())
		if err != nil {
			return nil, err
		}
		waiting, err := upgradeWaitingOf(m.GetWaiting(), m.GetReason())
		if err != nil {
			return nil, err
		}
		gate, gateMachine := upgradeGate(m)
		out = append(out, upgradeMachine{Machine: m.GetMachine(), ControlPlane: m.GetControlPlane(), State: m.GetState(), Reason: m.GetReason(),
			FromVersion: m.GetFromVersion(), StartedAt: keep(m.GetStartedMicros()), EndedAt: keep(m.GetEndedMicros()), InstalledDigest: m.GetInstalledDigest(),
			NodeUID: m.GetNodeUid(), Holds: holds, Waiting: waiting, HeldUntil: keep(m.GetHeldUntilMicros()),
			Gate: gate, GateMachine: gateMachine, TakesPicks: m.GetTakesPicks() && m.GetHeldUntilMicros() > 0, KubeProxyOff: upgradeProxyOff(m), PutOff: m.GetPutOff()})
	}
	if !agentUpgradeEnds[r.GetReason()] {
		return nil, upgradeRefusedReport("an end of the run that is not one of the list")
	}
	if w := r.GetRefused(); w != "" {
		// The word of a refusal is said only with its end, and is of the
		// agent's list of the refusals of that end.
		if r.GetPhase() != linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED || upgradeRefusalWords[w] == "" || upgradeRefusalWords[w] != r.GetReason() {
			return nil, upgradeRefusedReport("a refusal's word that is not one of the agent's list for the run's end")
		}
	}
	return out, nil
}

// manifestsReasons is the agent's closed list of the reasons of the sync of
// the bootstrap manifests (its upgrade engine's ManifestsReasons): a
// report naming another word is refused. A test holds the two lists equal.
var manifestsReasons = map[string]bool{
	"canceled": true, "halted": true, "unexpected": true, "rightsMissing": true, "requestNotValid": true,
	"noControlPlaneOnTarget": true, "manifestsUnread": true, "manifestsOutsideSync": true, "manifestsDiffer": true, "proxyNotOnTarget": true,
	"manifestsNotApplied": true, "manifestsNotOwned": true, "manifestsNotReady": true, "imageRepositoryNotChecked": true,
	"manifestsLeft": true,
}

// ManifestsReasons is the agent's closed list of the reasons of the sync
// of the bootstrap manifests, as the hub holds a report to it, sorted.
func ManifestsReasons() []string {
	return slices.Sorted(maps.Keys(manifestsReasons))
}

// upgradeManifestsOf holds the sync step of a report to its closed lists
// and forms: only a request of kind kubernetes has one. It returns the step
// as the store keeps it; nil when the report says none.
func upgradeManifestsOf(r store.UpgradeRequest, req *linkv1alpha1.UpgradeProgressRequest, now time.Time) (*upgradeManifests, error) {
	m := req.GetManifests()
	if m == nil {
		return nil, nil
	}
	if r.Kind != string(server.UpgradeKindKubernetes) {
		return nil, upgradeRefusedReport("a manifests step of a request that is not of kind kubernetes")
	}
	if !server.ManifestsSyncState(m.GetState()).Valid() {
		return nil, upgradeRefusedReport("a manifests state that is not one of the list")
	}
	if w := m.GetReason(); w != "" && !manifestsReasons[w] {
		return nil, upgradeRefusedReport("a manifests reason that is not one of the agent's list")
	}
	if a := m.GetMachine(); a != "" {
		addr, err := netip.ParseAddr(a)
		if err != nil || addr.Zone() != "" || addr.String() != a {
			return nil, upgradeRefusedReport("a manifests machine that is not an address")
		}
	}
	keep := func(us int64) int64 {
		if us <= 0 {
			return 0
		}
		t := store.Time(us)
		if t.Before(now.Add(-timeBound)) || t.After(now.Add(timeBound)) {
			return 0
		}
		return us
	}
	return &upgradeManifests{State: m.GetState(), Reason: m.GetReason(), Machine: m.GetMachine(),
		StartedAt: keep(m.GetStartedMicros()), EndedAt: keep(m.GetEndedMicros())}, nil
}

// upgradeRefusalWords is the agent's closed list of the reasons that refuse
// a whole request before any machine changes, each with the end of the run
// it gives (its upgrade engine's endOf): a report's refusal word is one of
// them, said with its end. A test holds the two equal.
var upgradeRefusalWords = map[string]string{
	"notNewer": "pathRefused", "pathRefused": "pathRefused", "kubernetesNotSupported": "pathRefused", "talosTooOld": "pathRefused",
	"agentFormMove":    "pathRefused",
	"signatureMissing": "signatureRefused", "signatureInvalid": "signatureRefused", "signerNotFactory": "signatureRefused",
	"otherDigest": "signatureRefused", "notSignature": "signatureRefused", "otherInstaller": "signatureRefused",
	"busy": "refused", "unreachable": "refused", "membersUnknown": "refused", "tooManyMachines": "refused", "chosenMachineGone": "refused",
	"ownMachineUnknown": "refused", "twoControlPlanes": "refused", "requestNotValid": "refused", "versionUnknown": "refused",
	"kubernetesUnknown": "refused", "schematicUnknown": "refused", "extensionsNoSchematic": "refused", "schematicNotAcknowledged": "refused",
	"schematicNotExtensionsOnly": "refused", "ownSchematicNotExtensionsOnly": "refused", "stockOtherArch": "refused", "kernelArgsConflict": "refused", "installerRefusesConfig": "refused", "volumesNotReady": "refused", "notFactory": "refused",
	"secureBoot": "refused", "platformUnknown": "refused", "registryUnreachable": "refused", "installerNotFound": "refused", "rightsMissing": "refused",
	// A Kubernetes request's.
	"controlPlanesFirst": "refused", "configUnread": "refused", "imageNotSet": "refused", "imagePinned": "refused",
	"imageNotBuilt": "refused", "tryPending": "refused",
	// The checks of a Kubernetes minor step, before any machine.
	"removedFlagsInUse": "refused", "removedKubeletFlagsInUse": "refused", "removedApisInUse": "refused", "preCheckUnread": "refused",
	"manifestsOutsideSync": "refused", "manifestsUnread": "refused", "manifestsDiffer": "refused",
	// The checks of the images a Kubernetes request sets, before any machine.
	"imageRepositoryNotChecked": "refused", "imageNotFound": "refused", "imageRegistryUnreachable": "refused",
	"imageSignatureMissing": "signatureRefused", "imageSignatureInvalid": "signatureRefused", "imageSignerOther": "signatureRefused",
	"imageSignatureOtherImage": "signatureRefused",
}

// machineUpgradeReasons is the agent's closed list of a machine's reasons
// (its upgrade engine's Reasons): a report naming another word is refused.
// A test holds the two lists equal.
var machineUpgradeReasons = map[string]bool{
	// Refusals of the whole request, before any machine changes.
	"busy": true, "unreachable": true, "membersUnknown": true, "tooManyMachines": true, "chosenMachineGone": true,
	"ownMachineUnknown": true, "twoControlPlanes": true, "requestNotValid": true, "versionUnknown": true, "notNewer": true,
	"pathRefused": true, "talosTooOld": true, "kubernetesUnknown": true, "kubernetesNotSupported": true, "schematicUnknown": true,
	"agentFormMove":         true,
	"extensionsNoSchematic": true, "schematicNotAcknowledged": true, "schematicNotExtensionsOnly": true, "ownSchematicNotExtensionsOnly": true, "stockOtherArch": true, "kernelArgsConflict": true, "installerRefusesConfig": true, "volumesNotReady": true, "notFactory": true, "secureBoot": true, "platformUnknown": true, "registryUnreachable": true, "installerNotFound": true,
	// The signature check's words.
	"signatureMissing": true, "signatureInvalid": true, "signerNotFactory": true, "otherDigest": true, "notSignature": true,
	"otherInstaller": true,
	// A machine's own steps.
	"notHealthyBefore": true, "versionChanged": true, "etcdUnhealthy": true, "pullFailed": true, "installFailed": true,
	"installNotAnswered": true, "cordonFailed": true, "cordoning": true, "cordonedByRun": true, "cordonedBefore": true, "drainBlocked": true, "drainFailed": true, "bootIDUnread": true,
	"rebootNotSeen": true, "machineNotBack": true, "rolledBackByTalos": true, "versionUnexpected": true, "gatesFailed": true,
	"uncordonFailed": true, "canceled": true, "halted": true, "unexpected": true, "endedBefore": true, "notDrainedOnlyNode": true, "rightsMissing": true,
	"nodeReplaced": true, "cordonKept": true, "drainHeld": true,
	// A Kubernetes request's.
	"controlPlanesFirst": true, "configUnread": true, "imageNotSet": true, "imagePinned": true, "imageNotBuilt": true,
	"tryPending": true, "configChanged": true, "configLocked": true, "applyRefused": true, "tryRolledBack": true,
	"rollbackNotSeen": true, "apiServerBehind": true, "rolledBackEarly": true, "rollbackUnconfirmed": true,
	"removedFlagsInUse": true, "removedKubeletFlagsInUse": true, "removedApisInUse": true, "preCheckUnread": true,
	"manifestsOutsideSync": true, "manifestsUnread": true, "manifestsDiffer": true,
	"imageRepositoryNotChecked": true, "imageNotFound": true, "imageRegistryUnreachable": true, "imageSignatureMissing": true,
	"imageSignatureInvalid": true, "imageSignerOther": true, "imageSignatureOtherImage": true,
}

// MachineUpgradeReasons is the agent's closed list of a machine's reasons,
// as the hub holds a report to it, sorted.
func MachineUpgradeReasons() []string {
	return slices.Sorted(maps.Keys(machineUpgradeReasons))
}

// UpgradeTakeoverQuiet is how long a running or paused request must go
// unheard before a later session may take it over: two periods of the
// agent's reports (at least one a minute). A rule on what the store holds,
// so that it holds across hub processes on one database; the earlier
// agent process stops changing machines when it loses its Lease or its
// session, and its engine begins no machine before a report of this
// session was taken.
const UpgradeTakeoverQuiet = 2 * time.Minute

// upgradeQuiet says that the request was not heard of (nor given) for
// UpgradeTakeoverQuiet at now.
func upgradeQuiet(r store.UpgradeRequest, now time.Time) bool {
	last := store.Time(r.CreatedAt)
	for _, v := range []sql.NullInt64{r.HeardAt, r.SentAt} {
		if v.Valid && store.Time(v.Int64).After(last) {
			last = store.Time(v.Int64)
		}
	}
	return !now.Before(last.Add(UpgradeTakeoverQuiet))
}

// upgradeHandedOver says that the agent of the session the request was
// given to handed it over at a step's boundary (HandedOver): nothing of it
// is in flight, and the last report taken says where it stands, so the
// next session need not wait for it to go quiet.
func upgradeHandedOver(r store.UpgradeRequest) bool {
	return r.HandedOverEpoch.Valid && r.SentEpoch.Valid && r.HandedOverEpoch.Int64 == r.SentEpoch.Int64
}

// HandedOver marks the cluster's request, when it runs or waits paused in
// the session of epoch, as handed over by that session's agent at a step's
// boundary (link.UpgradeHooks). Nothing the API shows changes: the mark
// only lets the next session be given the request at once. A request of
// another cluster or session, not open, or not found, changes nothing.
func (u *UpgradeLink) HandedOver(ctx context.Context, q store.Queries, clusterID, request string, epoch int64, _ time.Time) error {
	r, err := q.GetUpgradeRequest(ctx, request)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.ClusterID != clusterID || !r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch {
		return nil
	}
	switch server.UpgradeRequestState(r.State) {
	case server.UpgradeRunning, server.UpgradePaused:
	default:
		return nil
	}
	r.HandedOverEpoch = sql.NullInt64{Int64: epoch, Valid: true}
	_, err = q.UpdateUpgradeRequest(ctx, r)
	return err
}

// upgradePauseHeld holds a report of a request taken over while paused,
// whose pause no caller resumed since (PauseHeld), to that pause: no
// machine, control planes included, leaves the state the hub kept for it.
// A pending machine, or one the kept report did not name, may be found at
// the version already (alreadyAt), be passed over by the run's end
// (skipped), or, unnamed, be pending or not chosen: none of it changes it.
// A machine the kept report said held (drainHeld) may end drainBlocked
// where it stands: a session that does not pause on held drains ends it
// so, untouched.
func upgradePauseHeld(stored, steps []upgradeMachine) error {
	for _, st := range steps {
		was, wasWhy, named := string(server.MachineUpgradePending), "", false
		if i := slices.IndexFunc(stored, func(m upgradeMachine) bool { return m.Machine == st.Machine }); i >= 0 {
			was, wasWhy, named = stored[i].State, stored[i].Reason, true
		}
		switch {
		case st.State == was:
		case !named && st.State == string(server.MachineUpgradeNotChosen):
		case was == string(server.MachineUpgradePending) &&
			(st.State == string(server.MachineUpgradeAlreadyAt) || st.State == string(server.MachineUpgradeSkipped)):
		case wasWhy == "drainHeld" && st.Reason == "drainBlocked" &&
			(st.State == string(server.MachineUpgradeInstalledNotRebooted) || st.State == string(server.MachineUpgradeFailed)):
		default:
			return upgradeRefusedReport("a machine that moved while the run is paused and nobody resumed it")
		}
	}
	return nil
}

// upgradeChosen holds the machines of a report to the request's choice: a
// request of every machine has no notChosen machine; one limited to chosen
// machines names the others only as notChosen and its chosen machines never
// so.
func upgradeChosen(steps []upgradeMachine, chosen []string) error {
	for _, st := range steps {
		notChosen := st.State == string(server.MachineUpgradeNotChosen)
		switch {
		case chosen == nil && notChosen:
			return upgradeRefusedReport("a machine not chosen in a request of every machine")
		case chosen != nil && slices.Contains(chosen, st.Machine) && notChosen:
			return upgradeRefusedReport("a chosen machine reported as not chosen")
		case chosen != nil && !slices.Contains(chosen, st.Machine) && !notChosen:
			return upgradeRefusedReport("a machine the request does not name, reported as part of it")
		}
	}
	return nil
}

// upgradeOfCluster holds the machines of a report to the cluster's: each is
// a machine of the cluster's view, one the request runs on (chosen), or one
// the request's reports named before (a machine that reboots may be
// missing from a snapshot).
func upgradeOfCluster(r store.UpgradeRequest, ids map[string]bool, chosen []string, steps []upgradeMachine) error {
	if len(steps) == 0 {
		return nil
	}
	var before []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &before); err != nil {
		return fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	for _, st := range steps {
		if ids[MachineID(r.ClusterID, st.Machine)] || slices.Contains(chosen, st.Machine) ||
			slices.ContainsFunc(before, func(b upgradeMachine) bool { return b.Machine == st.Machine }) {
			continue
		}
		return upgradeRefusedReport("a machine that is not one of the cluster's")
	}
	return nil
}

// upgradeEndOf is the state a run the agent reported ended comes to. An end
// without a reason is done only when it is true: every machine it is to
// upgrade is named, and each is done or ran the version already. Those
// are the chosen machines, or every machine of the cluster's view (ids).
func upgradeEndOf(clusterID string, steps, stored []upgradeMachine, chosen []string, ids map[string]bool, reason string, cancelRequested bool) (state, why string, err error) {
	switch {
	case reason == "" || reason == string(server.UpgradeReasonManifestsSyncFailed):
		if len(steps) == 0 {
			return "", "", upgradeRefusedReport("the end of a run that names no machine")
		}
		for _, st := range steps {
			switch server.MachineUpgradeState(st.State) {
			case server.MachineUpgradeDone, server.MachineUpgradeAlreadyAt, server.MachineUpgradeNotChosen:
			default:
				return "", "", upgradeRefusedReport("the end of a run that upgraded every machine, with a machine that is not done")
			}
		}
		named := func(a string) bool {
			return slices.ContainsFunc(steps, func(st upgradeMachine) bool { return st.Machine == a })
		}
		if chosen != nil {
			for _, a := range chosen {
				if !named(a) {
					return "", "", upgradeRefusedReport("the end of a run that does not name every chosen machine")
				}
			}
		} else {
			reported := map[string]bool{}
			for _, st := range steps {
				reported[MachineID(clusterID, st.Machine)] = true
			}
			for id := range ids {
				if !reported[id] {
					return "", "", upgradeRefusedReport("the end of a run of every machine that does not name every machine of the cluster")
				}
			}
		}
		if reason != "" {
			// Every machine was upgraded, and the sync that ends the run
			// was not.
			return string(server.UpgradeFailed), reason, nil
		}
		return string(server.UpgradeDone), "", nil
	case reason == string(server.UpgradeReasonCanceled):
		if !cancelRequested {
			return "", "", upgradeRefusedReport("a run that ended canceled, which nobody canceled")
		}
		return string(server.UpgradeCanceled), reason, nil
	case upgradeRefusalBefore[reason]:
		// Over what the agent reported before too: a run that changed a
		// machine never ends as refused before any machine.
		for _, st := range append(slices.Clone(steps), stored...) {
			switch server.MachineUpgradeState(st.State) {
			case server.MachineUpgradePending, server.MachineUpgradeSkipped, server.MachineUpgradeNotChosen, server.MachineUpgradeAlreadyAt:
			default:
				return "", "", upgradeRefusedReport("a run refused before any machine, with a machine that was changed")
			}
		}
	}
	return string(server.UpgradeFailed), reason, nil
}

// upgradeManifestsEnd holds the end of a run, why, to its sync of the
// bootstrap manifests: the step this report says, or the one the hub kept
// when it says none (r.Manifests, as the report leaves it). A request of
// kind kubernetes ends done only with its sync done; an end with the sync
// failed names a sync that failed or was skipped; any other end names no
// sync that is done or running.
func upgradeManifestsEnd(r store.UpgradeRequest, why string) error {
	var mf *upgradeManifests
	if r.Manifests.Valid {
		mf = &upgradeManifests{}
		if err := json.Unmarshal([]byte(r.Manifests.String), mf); err != nil {
			return fmt.Errorf("manifests of upgrade request %s: %w", r.ID, err)
		}
	}
	kube := r.Kind == string(server.UpgradeKindKubernetes)
	state := ""
	if mf != nil {
		state = mf.State
		if left := mf.Reason == manifestsLeft; left && (!r.LeaveManifests || state != string(server.ManifestsSyncSkipped)) {
			return upgradeRefusedReport("manifests left as they are, of a request that did not ask for it")
		}
	}
	switch why {
	case string(server.UpgradeReasonManifestsSyncFailed):
		if !kube || (state != string(server.ManifestsSyncFailed) && state != string(server.ManifestsSyncSkipped)) {
			return upgradeRefusedReport("a run that ended with the manifests sync failed, whose sync did not fail")
		}
	case "":
		if kube && state != string(server.ManifestsSyncDone) && (mf == nil || mf.Reason != manifestsLeft) {
			return upgradeRefusedReport("the end of a run that upgraded every machine, with a manifests sync that is not done")
		}
	default:
		if state == string(server.ManifestsSyncDone) || state == string(server.ManifestsSyncSyncing) {
			return upgradeRefusedReport("an end of a run that stopped on a machine, with a manifests sync done or running")
		}
	}
	return nil
}

// upgradeNewer says whether a report of revision rev, from the session the
// request was given to, is newer than every report the hub took of it in
// that session (r.Revision): a higher number, or 0 from an agent that does
// not number its reports while none was numbered. A report that is not
// newer changes nothing.
func upgradeNewer(r store.UpgradeRequest, rev uint64) bool {
	if rev == 0 {
		return r.Revision == 0
	}
	return rev > uint64(max(r.Revision, 0))
}

// Progress keeps a report of the cluster's agent.
func (u *UpgradeLink) Progress(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.UpgradeProgressRequest, now time.Time) (known, stop bool, pauses linkv1alpha1.UpgradePauses, announce func(), err error) {
	const unsaid = linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_UNSPECIFIED
	steps, err := upgradeSteps(req, now)
	if err != nil {
		return false, false, unsaid, nil, err
	}
	if m := req.GetManifests(); m != nil && req.GetReason() == string(server.UpgradeReasonManifestsSyncFailed) &&
		m.GetState() != string(server.ManifestsSyncFailed) && m.GetState() != string(server.ManifestsSyncSkipped) {
		return false, false, unsaid, nil, upgradeRefusedReport("a run that ended with the manifests sync failed, whose sync did not fail")
	}
	e := u.ender()
	if _, err := expireOpenUpgrades(ctx, q, e, clusterID, now, u.notTaken(), u.lost()); err != nil {
		return false, false, unsaid, nil, err
	}
	r, err := upgradeOf(ctx, q, clusterID, req.GetRequest())
	if err != nil {
		return false, false, unsaid, nil, err
	}
	if r == nil {
		return false, false, unsaid, u.announce(e), nil
	}
	if r.State == string(server.UpgradePending) || !r.SentEpoch.Valid {
		// Never given to an agent: no run of it can be reported.
		return false, false, unsaid, nil, upgradeRefusedReport("a report of a request that was not given")
	}
	if r.SentEpoch.Int64 != int64(req.GetEpoch()) {
		// Given to another session: this one does not run it. A session
		// whose request a later one took over is told so here, when its
		// report reaches a hub that still holds it active.
		return false, false, unsaid, u.announce(e), nil
	}
	if !upgradeNewer(*r, req.GetRevision()) {
		// A late copy of a report older than one taken already, or one sent
		// again: answered as taken, so that the agent goes on, and nothing
		// the hub keeps changes. Its stop is the request's as it stands.
		return true, r.CancelRequested || upgradeFinal(r.State), upgradePausesOf(*r), u.announce(e), nil
	}
	// The machines the request runs on: the chosen ones, or those of the
	// view when a request of every machine was first given.
	chosen, err := upgradeMachinesOf(*r)
	if err != nil {
		return false, false, unsaid, nil, err
	}
	ended := req.GetPhase() == linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	if err := upgradeChosen(steps, chosen); err != nil {
		return false, false, unsaid, nil, err
	}
	ids, err := machineIDs(ctx, q, r.ClusterID)
	if err != nil {
		return false, false, unsaid, nil, err
	}
	if err := upgradeOfCluster(*r, ids, chosen, steps); err != nil {
		return false, false, unsaid, nil, err
	}
	if r.Kind != string(server.UpgradeKindKubernetes) {
		for i := range steps {
			steps[i].KubeProxyOff = ""
		}
	}
	var stored []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &stored); err != nil {
		return false, false, unsaid, nil, fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	mf, err := upgradeManifestsOf(*r, req, now)
	if err != nil {
		return false, false, unsaid, nil, err
	}
	manifests := r.Manifests
	if mf != nil {
		b, err := json.Marshal(mf)
		if err != nil {
			return false, false, unsaid, nil, err
		}
		manifests = sql.NullString{String: string(b), Valid: true}
	}
	if r.PauseHeld && !upgradeFinal(r.State) {
		if err := upgradePauseHeld(stored, steps); err != nil {
			return false, false, unsaid, nil, err
		}
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return false, false, unsaid, nil, err
	}
	machines := string(b)
	if len(steps) == 0 {
		// A report that names no machine (also an end the agent decided
		// before it read the members) says nothing of them: what the agent
		// said of them before stays.
		machines = r.Machines
	}
	if err := keepDeleted(r, req.GetMachines(), now); err != nil {
		return false, false, unsaid, nil, err
	}
	heard := sql.NullInt64{Int64: store.Micros(now), Valid: true}
	// The session reported the request: a takeover is no longer given.
	r.TakeoverSent = false
	if upgradeFinal(r.State) {
		// The request is final: the agent stops. Nothing of a final request
		// changes, except one the hub ended without the agent (agentLost, or
		// a cancel before the agent said it runs it): what the agent says of
		// its machines is kept until its own report of the end, so that the
		// record says what was done.
		if !r.AgentEnded && (len(steps) > 0 || ended) {
			if len(steps) > 0 {
				r.Machines = machines
			}
			r.Manifests = manifests
			r.HeardAt, r.UpdatedAt, r.AgentEnded = heard, store.Micros(now), ended
			r.TakeoverSent, r.Revision = false, int64(req.GetRevision())
			if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
				return false, false, unsaid, nil, err
			}
			e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
		}
		return true, true, unsaid, u.announce(e), nil
	}
	if r.State == string(server.UpgradeSent) {
		r.StartedAt = heard
	}
	// The agent speaks of the request: it is heard, also after a cancel,
	// since the machine it is on may take as long as its drain.
	r.Machines, r.UpdatedAt, r.HeardAt, r.Manifests = machines, store.Micros(now), heard, manifests
	r.Revision = int64(req.GetRevision())
	switch req.GetPhase() {
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED:
		state, why, err := upgradeEndOf(r.ClusterID, steps, stored, chosen, ids, req.GetReason(), r.CancelRequested)
		if err == nil {
			err = upgradeManifestsEnd(*r, why)
		}
		if err != nil {
			return false, false, unsaid, nil, err
		}
		r.AgentEnded = true
		r.RefusedBecause = sql.NullString{}
		if w := req.GetRefused(); w != "" && upgradeRefusalBefore[why] {
			// The word that refused the whole request, also when the agent
			// decided it on no machine.
			r.RefusedBecause = sql.NullString{String: w, Valid: true}
		}
		if err := e.end(ctx, q, r, state, why, now); err != nil {
			return false, false, unsaid, nil, err
		}
		return true, true, unsaid, u.announce(e), nil
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED:
		pausedFor, err := upgradePausedForOf(ctx, q, *r, req, steps)
		if err != nil {
			return false, false, unsaid, nil, err
		}
		held := pausedFor.String == string(server.UpgradePausedForDrainHeld)
		if !held && !r.PauseAfterFirstWorker && !r.PauseAfterEachStep && !r.WithoutPauses {
			return false, false, unsaid, nil, upgradeRefusedReport("a pause of a request that asked for none")
		}
		nextMachine, nextPart, err := upgradeNextStep(*r, req.GetNext(), steps, stored)
		if err != nil {
			return false, false, unsaid, nil, err
		}
		// A pick made during a wait does not outlive it: the pause's own
		// picks come with its resume.
		if err := dropWaitPicks(r); err != nil {
			return false, false, unsaid, nil, err
		}
		// The same pause goes on: its time and its notification stay.
		stillPaused := r.State == string(server.UpgradePaused) && r.PausedFor == pausedFor && r.NextMachine == nextMachine && r.NextPart == nextPart
		r.PausedFor = pausedFor
		samePause := (!r.NextMachine.Valid && !r.NextPart.Valid) || (r.NextMachine == nextMachine && r.NextPart == nextPart)
		switch {
		case r.State == string(server.UpgradeRunning) && r.ResumeAsked && samePause:
			// A caller resumed it and the agent has not taken the resume
			// yet: it stays running, and the next poll gives the resume.
			r.NextMachine, r.NextPart = nextMachine, nextPart
		case r.WithoutPauses && !held && r.State != string(server.UpgradePaused):
			// A caller ran the rest without pauses after the agent was last
			// told its pauses: the pause is resumed at once, for the step it
			// names, and the next poll gives the resume.
			r.State, r.ResumeAsked, r.Resumed, r.PauseHeld = string(server.UpgradeRunning), true, true, false
			r.NextMachine, r.NextPart = nextMachine, nextPart
		default:
			// Paused: a resume taken before (a late copy of a report from
			// before the pause cleared ResumeAsked), or one given for another
			// pause, no longer counts, and a takeover's pause is the agent's
			// own again. A pause on a held drain is not the first worker's:
			// a resume of that one still counts after it.
			r.State, r.ResumeAsked, r.Resumed, r.PauseHeld = string(server.UpgradePaused), false, held && r.Resumed, false
			r.NextMachine, r.NextPart, r.ResumePicks = nextMachine, nextPart, sql.NullString{}
			if !stillPaused || !r.PausedAt.Valid {
				r.PausedAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
				if held {
					// A pause nobody asked for, with no time bound: the bell
					// says it, once per pause.
					if err := notify(ctx, q, e.batch, upgradeHeldNotification(*r, now)); err != nil {
						return false, false, unsaid, nil, err
					}
				}
			}
		}
	default:
		if r.State == string(server.UpgradePaused) {
			if !r.PauseHeld {
				// Only the resume, which the hub gives, lets a paused run go on.
				return false, false, unsaid, nil, upgradeRefusedReport("a run that went on from its pause without a resume")
			}
			// Taken over while paused: the run reports before it comes to its
			// pause. Nothing moved (held above): it stays paused.
			break
		}
		// The agent went on: the resume is taken. A late copy of a report
		// of before the pause clears it too; that fails toward waiting: the
		// paused agent says paused again, and a caller resumes once more.
		r.State, r.ResumeAsked = string(server.UpgradeRunning), false
		r.NextMachine, r.NextPart = sql.NullString{}, sql.NullString{}
		r.PausedFor, r.ResumePicks, r.PausedAt = sql.NullString{}, sql.NullString{}, sql.NullInt64{}
	}
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return false, false, unsaid, nil, err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
	return true, r.CancelRequested, upgradePausesOf(*r), u.announce(e), nil
}

// SweepUpgradeRequests records the end of every open upgrade request that
// waited too long, with its audit entry: the hub's jobs call it, so that a
// request whose cluster nobody touches still ends. Zero bounds take
// UpgradeNotTaken and ApplyLost.
func SweepUpgradeRequests(ctx context.Context, st store.Store, rec *audit.Recorder, p events.Publisher, notTaken, lost time.Duration, now time.Time) error {
	if notTaken <= 0 {
		notTaken = UpgradeNotTaken
	}
	if lost <= 0 {
		lost = ApplyLost
	}
	e := &upgradeEnder{audit: rec, batch: &events.Batch{}}
	err := st.Write(ctx, func(q store.Queries) error {
		e.batch, e.announces = &events.Batch{}, nil
		rows, err := q.ListOpenUpgradeRequests(ctx)
		if err != nil {
			return err
		}
		for i := range rows {
			if state, reason, at, changed := upgradeDue(rows[i], now, notTaken, lost); changed {
				if err := e.endAt(ctx, q, &rows[i], state, reason, now, at); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		e.flush(p)
	}
	return err
}
