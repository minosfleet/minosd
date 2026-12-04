package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
// apply hooks, in the same transaction, before this.
func (u *UpgradeLink) Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, upgrades bool, now time.Time) (func(), error) {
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
	if c.AgentUpgradesEpoch != said || c.AgentUpgrades != upgrades {
		if _, err := q.SetClusterAgentUpgrades(ctx, clusterID, said); err != nil {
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

// Offer gives the cluster's agent its open upgrade request: a pending one,
// marked sent, or the one sent to this session before, whose answer may
// have been lost; or the resume of the request it paused, when a caller
// resumed it. Only to a manage agent that said in its Hello that it runs
// upgrade requests, under the setting onRequest, and only while no apply
// request or agent update of the cluster is open.
func (u *UpgradeLink) Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.UpgradeOffer, *linkv1alpha1.UpgradeResume, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, nil, err
	}
	e := u.ender()
	// A request that waited too long ends here, before any offer.
	open, err := expireOpenUpgrades(ctx, q, e, clusterID, now, u.notTaken(), u.lost())
	if err != nil {
		return nil, nil, nil, err
	}
	if len(open) == 0 || c.AgentMode != store.AgentManage || c.AgentUpgradesEpoch != epoch {
		return nil, nil, u.announce(e), nil
	}
	r := &open[0]
	if r.State != string(server.UpgradePending) && (!r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch) {
		// Given to another session: the run it was given to may go on in
		// the cluster unheard, and a second one must not begin. One that
		// was not yet taken ends at once; one that runs ends when the agent
		// stops speaking of it.
		if r.State == string(server.UpgradeSent) {
			if err := e.end(ctx, q, r, string(server.UpgradeFailed), string(server.UpgradeReasonAgentLost), now); err != nil {
				return nil, nil, nil, err
			}
		}
		return nil, nil, u.announce(e), nil
	}
	switch server.UpgradeRequestState(r.State) {
	case server.UpgradeRunning:
		// The agent runs it, or waits paused: the resume a caller asked
		// for, until the agent says that it went on.
		// Only to the session it was given to (held above), and never once
		// a caller asked to cancel it.
		if r.ResumeAsked && !r.CancelRequested {
			return nil, &linkv1alpha1.UpgradeResume{Request: r.ID}, u.announce(e), nil
		}
		return nil, nil, u.announce(e), nil
	case server.UpgradePaused:
		return nil, nil, u.announce(e), nil
	case server.UpgradeSent:
		if r.CancelRequested {
			// The agent asks in the session it was given the request in and
			// has not said that it runs it: the cancel ends it, and it is
			// never given again. The agent changes no machine before a report
			// of the request was taken without stop, so nothing was done;
			// what it reports afterwards is kept until its own end.
			if err := e.end(ctx, q, r, string(server.UpgradeCanceled), string(server.UpgradeReasonCanceled), now); err != nil {
				return nil, nil, nil, err
			}
			return nil, nil, u.announce(e), nil
		}
	}
	if c.ApplySetting != store.ApplyOnRequest {
		// The setting is written with the cancel of the open requests; a
		// request that is open under report is not given.
		return nil, nil, u.announce(e), nil
	}
	// One request of a cluster at a time: an apply request or an agent
	// update that is open holds the cluster, and the upgrade waits.
	applies, err := q.ListOpenApplyRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, a := range applies {
		if state, _, _, _ := applyDue(a, now, u.lost()); !applyFinal(state) {
			return nil, nil, u.announce(e), nil
		}
	}
	if updating, err := openAgentUpdate(ctx, q, clusterID, now, u.updateLost()); err != nil || updating {
		return nil, nil, u.announce(e), err
	}
	chosen, err := upgradeChosenOf(*r)
	if err != nil {
		return nil, nil, nil, err
	}
	var stored *string
	if r.WorkersAtOnce.Valid {
		stored = &r.WorkersAtOnce.String
	}
	batch, ok := parseBatch(stored)
	if !ok {
		// The store holds only the texts parseBatch reads.
		return nil, nil, nil, fmt.Errorf("upgrade request %s: workersAtOnce is not one of the texts the store takes", r.ID)
	}
	if r.Kind != string(server.UpgradeKindTalos) {
		// The store takes no other kind.
		return nil, nil, nil, fmt.Errorf("upgrade request %s: a kind this hub does not offer", r.ID)
	}
	if r.State == string(server.UpgradePending) {
		r.State, r.UpdatedAt = string(server.UpgradeSent), store.Micros(now)
		r.SentAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
		r.SentEpoch = sql.NullInt64{Int64: epoch, Valid: true}
		if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
			return nil, nil, nil, err
		}
		e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
	}
	return &linkv1alpha1.UpgradeOffer{
		Request: r.ID, Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS, ToVersion: r.ToVersion, Machines: chosen,
		BatchCount: batch.count, BatchPercent: batch.percent, Drain: r.Drain, DrainTimeoutSeconds: uint32(r.DrainTimeoutSeconds),
		PauseAfterFirstWorker: r.PauseAfterFirstWorker, AllowTwoControlPlanes: r.AllowTwoControlPlanes,
	}, nil, u.announce(e), nil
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

// The reasons an agent ends a run with, of the contract's closed list; ""
// is a run that upgraded every machine it was to.
var agentUpgradeEnds = map[string]bool{
	"": true,
	string(server.UpgradeReasonMachineFailed):     true,
	string(server.UpgradeReasonRolledBackByTalos): true,
	string(server.UpgradeReasonDrainBlocked):      true,
	string(server.UpgradeReasonGateFailed):        true,
	string(server.UpgradeReasonPathRefused):       true,
	string(server.UpgradeReasonSignatureRefused):  true,
	string(server.UpgradeReasonRefused):           true,
	string(server.UpgradeReasonCanceled):          true,
}

// upgradeRefusalBefore are the ends of a run that changed no machine.
var upgradeRefusalBefore = map[string]bool{
	string(server.UpgradeReasonPathRefused):      true,
	string(server.UpgradeReasonSignatureRefused): true,
	string(server.UpgradeReasonRefused):          true,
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
		if v := m.GetFromVersion(); v != "" && !talosRelease.MatchString(v) {
			return nil, upgradeRefusedReport("a version that is not one")
		}
		if d := m.GetInstalledDigest(); d != "" && !installerDigest.MatchString(d) {
			return nil, upgradeRefusedReport("a digest that is not one")
		}
		out = append(out, upgradeMachine{Machine: m.GetMachine(), ControlPlane: m.GetControlPlane(), State: m.GetState(), Reason: m.GetReason(),
			FromVersion: m.GetFromVersion(), StartedAt: keep(m.GetStartedMicros()), EndedAt: keep(m.GetEndedMicros()), InstalledDigest: m.GetInstalledDigest()})
	}
	if !agentUpgradeEnds[r.GetReason()] {
		return nil, upgradeRefusedReport("an end of the run that is not one of the list")
	}
	return out, nil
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
// a machine of the cluster's view, or one the request's reports named
// before (a machine that reboots may be missing from a snapshot).
func upgradeOfCluster(r store.UpgradeRequest, ids map[string]bool, steps []upgradeMachine) error {
	if len(steps) == 0 {
		return nil
	}
	var before []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &before); err != nil {
		return fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	for _, st := range steps {
		if ids[MachineID(r.ClusterID, st.Machine)] || slices.ContainsFunc(before, func(b upgradeMachine) bool { return b.Machine == st.Machine }) {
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
func upgradeEndOf(clusterID string, steps []upgradeMachine, chosen []string, ids map[string]bool, reason string, cancelRequested bool) (state, why string, err error) {
	switch {
	case reason == "":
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
		return string(server.UpgradeDone), "", nil
	case reason == string(server.UpgradeReasonCanceled):
		if !cancelRequested {
			return "", "", upgradeRefusedReport("a run that ended canceled, which nobody canceled")
		}
		return string(server.UpgradeCanceled), reason, nil
	case upgradeRefusalBefore[reason]:
		for _, st := range steps {
			switch server.MachineUpgradeState(st.State) {
			case server.MachineUpgradePending, server.MachineUpgradeSkipped, server.MachineUpgradeNotChosen, server.MachineUpgradeAlreadyAt:
			default:
				return "", "", upgradeRefusedReport("a run refused before any machine, with a machine that was changed")
			}
		}
	}
	return string(server.UpgradeFailed), reason, nil
}

// Progress keeps a report of the cluster's agent.
func (u *UpgradeLink) Progress(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.UpgradeProgressRequest, now time.Time) (known, stop bool, announce func(), err error) {
	steps, err := upgradeSteps(req, now)
	if err != nil {
		return false, false, nil, err
	}
	e := u.ender()
	if _, err := expireOpenUpgrades(ctx, q, e, clusterID, now, u.notTaken(), u.lost()); err != nil {
		return false, false, nil, err
	}
	r, err := upgradeOf(ctx, q, clusterID, req.GetRequest())
	if err != nil {
		return false, false, nil, err
	}
	if r == nil {
		return false, false, u.announce(e), nil
	}
	if r.State == string(server.UpgradePending) || !r.SentEpoch.Valid {
		// Never given to an agent: no run of it can be reported.
		return false, false, nil, upgradeRefusedReport("a report of a request that was not given")
	}
	if r.SentEpoch.Int64 != int64(req.GetEpoch()) {
		// Given to another session: this one does not run it.
		return false, false, u.announce(e), nil
	}
	chosen, err := upgradeChosenOf(*r)
	if err != nil {
		return false, false, nil, err
	}
	ended := req.GetPhase() == linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	if err := upgradeChosen(steps, chosen); err != nil {
		return false, false, nil, err
	}
	ids, err := machineIDs(ctx, q, r.ClusterID)
	if err != nil {
		return false, false, nil, err
	}
	if err := upgradeOfCluster(*r, ids, steps); err != nil {
		return false, false, nil, err
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return false, false, nil, err
	}
	machines := string(b)
	heard := sql.NullInt64{Int64: store.Micros(now), Valid: true}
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
			r.HeardAt, r.UpdatedAt, r.AgentEnded = heard, store.Micros(now), ended
			if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
				return false, false, nil, err
			}
			e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
		}
		return true, true, u.announce(e), nil
	}
	if r.State == string(server.UpgradeSent) {
		r.StartedAt = heard
	}
	// The agent speaks of the request: it is heard, also after a cancel,
	// since the machine it is on may take as long as its drain.
	r.Machines, r.UpdatedAt, r.HeardAt = machines, store.Micros(now), heard
	switch req.GetPhase() {
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED:
		state, why, err := upgradeEndOf(r.ClusterID, steps, chosen, ids, req.GetReason(), r.CancelRequested)
		if err != nil {
			return false, false, nil, err
		}
		r.AgentEnded = true
		if err := e.end(ctx, q, r, state, why, now); err != nil {
			return false, false, nil, err
		}
		return true, true, u.announce(e), nil
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED:
		switch {
		case !r.PauseAfterFirstWorker:
			return false, false, nil, upgradeRefusedReport("a pause of a request that asked for none")
		case r.State == string(server.UpgradeRunning) && r.ResumeAsked:
			// A caller resumed it and the agent has not taken the resume
			// yet: it stays running, and the next poll gives the resume.
		default:
			r.State = string(server.UpgradePaused)
		}
	default:
		if r.State == string(server.UpgradePaused) {
			// Only the resume, which the hub gives, lets a paused run go on.
			return false, false, nil, upgradeRefusedReport("a run that went on from its pause without a resume")
		}
		// The agent went on: the resume is taken. A late copy of a report
		// of before the pause clears it too; that fails toward waiting: the
		// paused agent says paused again, and a caller resumes once more.
		r.State, r.ResumeAsked = string(server.UpgradeRunning), false
	}
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return false, false, nil, err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, clusterID)
	return true, r.CancelRequested, u.announce(e), nil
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
