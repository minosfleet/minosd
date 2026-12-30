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
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Upgrade requests: the owner asks the agent of a cluster in the manage
// mode to upgrade Talos on its machines to a version. This is the hub's side:
// the request is recorded, read, canceled and resumed through the API,
// and holds the cluster's one place beside apply requests and agent updates.
// The agent link (UpgradeLink) records whether the agent says in its Hello
// that it runs upgrade requests (store.Cluster.AgentUpgrades), offers a
// request to it and keeps its reports. Until the agent says so, the hub
// refuses a create with agentCannotUpgrade.
//
// A request nobody takes, or that the agent stops speaking of, is not left
// open: pending for UpgradeNotTaken, it fails notTaken, before any offer;
// sent, running or paused for ApplyLost without a word of the agent, it
// fails agentLost. Reads show that at once; the writes of the API and of
// the link, and the hub's sweep, record it with an audit entry.

const upgradePrefix = "up"

// UpgradeNotTaken is how long a request may stay pending before it ends
// notTaken: a request made long ago is never run by surprise.
const UpgradeNotTaken = 30 * time.Minute

// The action of the audit entries the hub writes itself.
const auditUpgradeEnd = "endUpgradeRequest"

// talosVersion is a version as an upgrade request names it: "v", three
// numbers without leading zeros, and an optional pre-release of dot-separated
// identifiers (semantic versioning's, without build metadata).
var talosVersion = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// maxVersion is the longest toVersion the contract takes.
const maxVersion = 64

// versionRule says why toVersion is refused, "" when it is taken.
func versionRule(v string, allowPreRelease bool) server.UpgradeCreateRule {
	m := talosVersion.FindStringSubmatch(v)
	switch {
	case len(v) > maxVersion || m == nil:
		return server.UpgradeRuleNotAVersion
	case m[4] != "" && !allowPreRelease:
		return server.UpgradeRulePreRelease
	}
	return ""
}

func upgradeFinal(state string) bool {
	switch server.UpgradeRequestState(state) {
	case server.UpgradeDone, server.UpgradeFailed, server.UpgradeCanceled:
		return true
	}
	return false
}

// upgradeDue returns the state a request is in at now: an open one that
// waited too long is failed, at the moment its bound ran out (at): pending
// for notTaken, notTaken; sent, running or paused for lost since the agent
// last spoke of it (or since it was sent, or a caller resumed or canceled a
// pause), agentLost. changed says that it differs from the row.
func upgradeDue(r store.UpgradeRequest, now time.Time, notTaken, lost time.Duration) (state, reason string, at time.Time, changed bool) {
	switch server.UpgradeRequestState(r.State) {
	case server.UpgradePending:
		if end := store.Time(r.CreatedAt).Add(notTaken); !now.Before(end) {
			return string(server.UpgradeFailed), string(server.UpgradeReasonNotTaken), end, true
		}
	case server.UpgradeSent, server.UpgradeRunning, server.UpgradePaused:
		if r.State == string(server.UpgradePaused) && !r.CancelRequested {
			// A pause holds nothing in the cluster (the agent pauses only
			// between steps, with no node cordoned and no try pending) and
			// waits for a caller: nothing ends it but a resume, a run without
			// pauses or a cancel. An agent that went away is taken over,
			// still paused, by its next session.
			break
		}
		heard := store.Time(r.CreatedAt)
		if r.HeardAt.Valid {
			heard = store.Time(r.HeardAt.Int64)
		}
		if r.SentAt.Valid && store.Time(r.SentAt.Int64).After(heard) {
			heard = store.Time(r.SentAt.Int64)
		}
		// A paused request resumed (or run without pauses) is waited for
		// from the caller's action, whose time is the row's last change
		// while the resume waits for the agent: a pause, however long its
		// agent was away, is not counted as the agent's silence.
		if r.ResumeAsked && store.Time(r.UpdatedAt).After(heard) {
			heard = store.Time(r.UpdatedAt)
		}
		// Nor is it once the request is canceled: that is waited for from
		// the cancel.
		if r.State == string(server.UpgradePaused) && r.CancelAt.Valid && store.Time(r.CancelAt.Int64).After(heard) {
			heard = store.Time(r.CancelAt.Int64)
		}
		end := heard.Add(lost)
		// A canceled request the agent keeps running is followed for its
		// drain and the bound of a quiet agent, not for ever.
		if r.CancelRequested && r.CancelAt.Valid {
			if c := store.Time(r.CancelAt.Int64).Add(time.Duration(r.DrainTimeoutSeconds)*time.Second + lost); c.Before(end) {
				end = c
			}
		}
		if !now.Before(end) {
			return string(server.UpgradeFailed), string(server.UpgradeReasonAgentLost), end, true
		}
	}
	return r.State, r.Reason.String, time.Time{}, false
}

// openUpgrade says that the cluster has an upgrade request that has not
// ended at now, as a read shows it.
func openUpgrade(ctx context.Context, q store.Queries, clusterID string, now time.Time, notTaken, lost time.Duration) (bool, error) {
	rows, err := q.ListOpenUpgradeRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(r store.UpgradeRequest) bool {
		state, _, _, _ := upgradeDue(r, now, notTaken, lost)
		return !upgradeFinal(state)
	}), nil
}

// maxDrainTimeout is the longest drain a request may ask for: the bound of
// drainTimeoutSeconds in the contract.
const maxDrainTimeout = 3600 * time.Second

// upgradeHolds says that r, a request the hub ended, still holds its
// cluster at now: the agent began it (a report was taken), the hub ended
// it without the agent's own end (agentLost, or a cancel past its bound),
// and its drain timeout and the bound of a quiet agent have not passed
// since its end. The run may still go on in the cluster unheard: nothing
// else is given to the agent until then.
func upgradeHolds(r store.UpgradeRequest, now time.Time, lost time.Duration) bool {
	if !upgradeFinal(r.State) || r.AgentEnded || !r.StartedAt.Valid || !r.EndedAt.Valid {
		return false
	}
	return now.Before(store.Time(r.EndedAt.Int64).Add(time.Duration(r.DrainTimeoutSeconds)*time.Second + lost))
}

// heldSince is the earliest end of a request that may still hold its
// cluster at now (upgradeHolds), in microseconds.
func heldSince(now time.Time, lost time.Duration) int64 {
	return store.Micros(now.Add(-(maxDrainTimeout + lost)))
}

// upgradeHeld says that a request of the cluster the hub ended still holds
// it at now (upgradeHolds).
func upgradeHeld(ctx context.Context, q store.Queries, clusterID string, now time.Time, lost time.Duration) (bool, error) {
	rows, err := q.ListHeldUpgradeRequestsOfCluster(ctx, clusterID, heldSince(now, lost))
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(r store.UpgradeRequest) bool { return upgradeHolds(r, now, lost) }), nil
}

// upgradeBusy says that an upgrade request holds the cluster at now: one
// that has not ended (openUpgrade), or one the hub ended that may still run
// unheard (upgradeHeld). An offer of an apply request, an agent update or
// another upgrade request waits while it does.
func upgradeBusy(ctx context.Context, q store.Queries, clusterID string, now time.Time, notTaken, lost time.Duration) (bool, error) {
	if open, err := openUpgrade(ctx, q, clusterID, now, notTaken, lost); err != nil || open {
		return open, err
	}
	return upgradeHeld(ctx, q, clusterID, now, lost)
}

// expireOpenUpgrades records the end of the cluster's open upgrade requests
// that waited too long, and returns those still open.
func expireOpenUpgrades(ctx context.Context, q store.Queries, e *upgradeEnder, clusterID string, now time.Time, notTaken, lost time.Duration) ([]store.UpgradeRequest, error) {
	rows, err := q.ListOpenUpgradeRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	var open []store.UpgradeRequest
	for i := range rows {
		if state, reason, at, changed := upgradeDue(rows[i], now, notTaken, lost); changed {
			if err := e.endAt(ctx, q, &rows[i], state, reason, now, at); err != nil {
				return nil, err
			}
			continue
		}
		if !upgradeFinal(rows[i].State) {
			open = append(open, rows[i])
		}
	}
	return open, nil
}

func (s *Server) upgradeNotTaken() time.Duration { return UpgradeNotTaken }

// runsUpgrades says that the cluster's agent said, in the Hello of its
// current session, that it runs upgrade requests.
func runsUpgrades(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentUpgradesEpoch == 0 || c.AgentMode != store.AgentManage {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentUpgradesEpoch, nil
}

// upgradeEnder writes the end of upgrade requests with their audit entries
// and events, inside a transaction of the caller.
type upgradeEnder struct {
	audit     *audit.Recorder
	batch     *events.Batch
	announces []func()
}

func (e *upgradeEnder) end(ctx context.Context, q store.Queries, r *store.UpgradeRequest, state, reason string, now time.Time) error {
	return e.endAt(ctx, q, r, state, reason, now, now)
}

// endAt is end with the time the request ended, which may be before now.
func (e *upgradeEnder) endAt(ctx context.Context, q store.Queries, r *store.UpgradeRequest, state, reason string, now, ended time.Time) error {
	r.State, r.UpdatedAt = state, store.Micros(now)
	r.Reason = sql.NullString{String: reason, Valid: reason != ""}
	r.EndedAt = sql.NullInt64{Int64: store.Micros(ended), Valid: true}
	r.ResumeAsked = false
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
	if e.audit == nil {
		return nil
	}
	outcome := audit.OutcomeSuccess
	if state == string(server.UpgradeFailed) {
		outcome = audit.OutcomeFailed
	}
	why := state
	if reason != "" {
		why += " " + reason
	}
	announce, err := e.audit.Within(ctx, q, audit.Entry{ActorKind: audit.ActorSystem, Action: auditUpgradeEnd, ResourceType: "upgrade-requests",
		ResourceID: r.ID, Outcome: outcome, Status: 200, Reason: why})
	if err != nil {
		return err
	}
	e.announces = append(e.announces, announce)
	return nil
}

func (e *upgradeEnder) flush(p events.Publisher) {
	if p != nil {
		e.batch.Flush(p)
	}
	for _, a := range e.announces {
		a()
	}
}

// cancelUpgrade cancels an open request for the caller: one the agent was
// not given ends canceled; one it was given is marked for the agent to stop.
// A final one, or one already marked, is left as it is. woken says that the
// agent should be told.
func cancelUpgrade(ctx context.Context, q store.Queries, e *upgradeEnder, r *store.UpgradeRequest, now time.Time) (woken bool, err error) {
	if upgradeFinal(r.State) || r.CancelRequested {
		return false, nil
	}
	kind, id := actorOf(ctx)
	r.CanceledByKind, r.CanceledByID = sql.NullString{String: kind, Valid: true}, id
	r.CancelRequested = true
	r.CancelAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	if server.UpgradeRequestState(r.State) == server.UpgradePending {
		return false, e.end(ctx, q, r, string(server.UpgradeCanceled), string(server.UpgradeReasonCanceled), now)
	}
	r.UpdatedAt = store.Micros(now)
	if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
		return false, err
	}
	e.batch.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
	return true, nil
}

// cancelUpgrades cancels the cluster's open upgrade requests for the
// caller: the cluster's setting went to report.
func cancelUpgrades(ctx context.Context, q store.Queries, e *upgradeEnder, clusterID string, now time.Time) error {
	rows, err := q.ListOpenUpgradeRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	for i := range rows {
		if _, err := cancelUpgrade(ctx, q, e, &rows[i], now); err != nil {
			return err
		}
	}
	return nil
}

// failUpgrades ends the cluster's open upgrade requests failed with reason:
// its agent said that it observes.
func failUpgrades(ctx context.Context, q store.Queries, e *upgradeEnder, clusterID, reason string, now time.Time) error {
	rows, err := q.ListOpenUpgradeRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	for i := range rows {
		if !upgradeFinal(rows[i].State) {
			if err := e.end(ctx, q, &rows[i], string(server.UpgradeFailed), reason, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// upgradeMachine is a machine of an upgrade as the store keeps it: words of
// closed lists, an address, a version and times only.
type upgradeMachine struct {
	Machine      string `json:"machine"`
	ControlPlane bool   `json:"controlPlane"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	FromVersion  string `json:"fromVersion,omitempty"`
	StartedAt    int64  `json:"startedAt,omitempty"`
	EndedAt      int64  `json:"endedAt,omitempty"`
	// InstalledDigest is the digest of the installer the agent installed:
	// public, as the image is.
	InstalledDigest string `json:"installedDigest,omitempty"`
	// NodeUID is the UID of the Kubernetes Node the run cordoned, said
	// with the word cordonedByRun: given back in a takeover, so that the
	// next session uncordons only that Node. Never shown by the API.
	NodeUID string `json:"nodeUid,omitempty"`
	// Holds are the pods of the machine's node disruption budgets hold,
	// as the agent said them with the word drainHeld: names and counts.
	Holds []upgradeHold `json:"holds,omitempty"`
	// Waiting are, with the word drainHeld, the pods the drain evicted
	// whose volume only the machine's node can mount: names only.
	Waiting []upgradeWaiting `json:"waiting,omitempty"`
	// HeldUntil is, while the run waits for the holds it names, when it
	// stops waiting, by the agent's clock (microseconds).
	HeldUntil int64 `json:"heldUntil,omitempty"`
	// TakesPicks says, with HeldUntil, that the agent takes picks of the
	// holds while this wait lasts.
	TakesPicks bool `json:"takesPicks,omitempty"`
	// Gate is the health gate that stopped the machine, and GateMachine
	// the address of the machine it read.
	Gate        string `json:"gate,omitempty"`
	GateMachine string `json:"gateMachine,omitempty"`
	// KubeProxyOff is what a Kubernetes request does with the kube-proxy
	// field of a control plane that has kube-proxy off.
	KubeProxyOff string `json:"kubeProxyOff,omitempty"`
	// PutOff says that the agent runs on the machine, and that its steps go
	// after every other machine's.
	PutOff bool `json:"putOff,omitempty"`
}

// upgradeManifests is the sync of the bootstrap manifests of a request of
// kind kubernetes, as the store keeps it (its manifests column): words of
// closed lists, a control plane's address and times. Nothing of a
// manifest.
type upgradeManifests struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Machine   string `json:"machine,omitempty"`
	StartedAt int64  `json:"startedAt,omitempty"`
	EndedAt   int64  `json:"endedAt,omitempty"`
}

// upgradeChosenOf is the addresses a request is limited to, in the order
// they were named; nil for every machine of the cluster.
func upgradeChosenOf(r store.UpgradeRequest) ([]string, error) {
	if !r.ChosenMachines.Valid {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(r.ChosenMachines.String), &out); err != nil || len(out) == 0 {
		return nil, fmt.Errorf("chosen machines of upgrade request %s: not a list of machines", r.ID)
	}
	return out, nil
}

// upgradeMachinesOf is the addresses a request runs on, as it was given:
// the chosen ones, or, for a request of every machine, the machines of the
// cluster's view when it was first given (FrozenMachines). nil only for a
// request of every machine not given yet, or given by a hub that did not
// freeze it.
func upgradeMachinesOf(r store.UpgradeRequest) ([]string, error) {
	if r.ChosenMachines.Valid {
		return upgradeChosenOf(r)
	}
	if !r.FrozenMachines.Valid {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(r.FrozenMachines.String), &out); err != nil || len(out) == 0 {
		return nil, fmt.Errorf("frozen machines of upgrade request %s: not a list of machines", r.ID)
	}
	return out, nil
}

// The outcomes of freezing a request of every machine (upgradeFreeze).
type freezeOutcome int

const (
	// frozen: the list was made.
	frozen freezeOutcome = iota
	// freezeWait: the view names no machine yet (a hub that has not read
	// the cluster): the request waits, and ends notTaken past its bound.
	freezeWait
	// freezeRefused: the view names more machines than an offer carries,
	// or a machine by no address the agent names machines by: the request
	// can never be given as asked, and ends at once.
	freezeRefused
)

// upgradeFreeze is the addresses of the cluster's machines, as its view
// names them, for a request of every machine given now. Given as it is, an
// empty list would read as every machine, and a machine left out would not
// be upgraded: when the view cannot give the list, the outcome says what
// becomes of the request.
func upgradeFreeze(ctx context.Context, q store.Queries, clusterID string) (addrs []string, out freezeOutcome, err error) {
	machines, err := clusterMachines(ctx, q, clusterID)
	switch {
	case err != nil:
		return nil, freezeWait, err
	case len(machines) == 0:
		return nil, freezeWait, nil
	case len(machines) > maxOfferMachines:
		return nil, freezeRefused, nil
	}
	for _, m := range machines {
		a, ok := addressOf(clusterID, m)
		if !ok {
			return nil, freezeRefused, nil
		}
		addrs = append(addrs, a)
	}
	slices.Sort(addrs)
	return addrs, frozen, nil
}

// upgradeView renders a request as the API shows it at now: one that
// waited too long shows the end the hub records for it (upgradeDue).
// machines are the ids of the cluster's machines in its view.
func upgradeView(r store.UpgradeRequest, now time.Time, notTaken, lost time.Duration, machines map[string]bool) (server.UpgradeRequest, error) {
	if state, reason, at, changed := upgradeDue(r, now, notTaken, lost); changed {
		r.State, r.Reason = state, sql.NullString{String: reason, Valid: true}
		r.EndedAt, r.UpdatedAt = sql.NullInt64{Int64: store.Micros(at), Valid: true}, store.Micros(at)
	}
	out := server.UpgradeRequest{
		Id:                    r.ID,
		ClusterId:             r.ClusterID,
		Kind:                  server.UpgradeKind(r.Kind),
		ToVersion:             r.ToVersion,
		AllowPreRelease:       r.AllowPreRelease,
		Drain:                 r.Drain,
		DrainTimeoutSeconds:   int32(r.DrainTimeoutSeconds),
		PauseAfterFirstWorker: r.PauseAfterFirstWorker,
		AllowTwoControlPlanes: r.AllowTwoControlPlanes,
		Schematic:             store.StringPtr(r.Schematic),
		SchematicOverride:     r.Schematic.Valid && r.SchematicOverride,
		PauseAfterEachStep:    r.PauseAfterEachStep,
		RunsWithoutPauses:     r.WithoutPauses,
		AcceptedFindings:      []string{},
		BootstrapManifests:    server.BootstrapManifestsSync,
		State:                 server.UpgradeRequestState(r.State),
		CancelRequested:       r.CancelRequested,
		RequestedBy:           server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)},
		CreatedAt:             store.Time(r.CreatedAt),
		UpdatedAt:             store.Time(r.UpdatedAt),
		StartedAt:             store.NullTime(r.StartedAt),
		EndedAt:               store.NullTime(r.EndedAt),
		Machines:              []server.MachineUpgradeProgress{},
	}
	chosen, err := upgradeChosenOf(r)
	if err != nil {
		return out, err
	}
	if chosen != nil {
		ids := make([]string, 0, len(chosen))
		for _, a := range chosen {
			ids = append(ids, MachineID(r.ClusterID, a))
		}
		out.MachineIds = &ids
	}
	if accepted, err := upgradeAcceptedOf(r); err != nil {
		return out, err
	} else if accepted != nil {
		out.AcceptedFindings = accepted
	}
	if r.LeaveManifests {
		out.BootstrapManifests = server.BootstrapManifestsLeave
	}
	if r.WorkersAtOnce.Valid {
		out.WorkersAtOnce = ptr(r.WorkersAtOnce.String)
	}
	if r.Reason.Valid {
		out.Reason = ptr(server.UpgradeRequestReason(r.Reason.String))
		if r.RefusedBecause.Valid && upgradeRefusalBefore[r.Reason.String] {
			out.RefusedBecause = ptr(r.RefusedBecause.String)
		}
	}
	if r.State == string(server.UpgradePaused) && r.NextMachine.Valid && r.NextPart.Valid {
		out.NextStep = &server.UpgradeStep{Machine: r.NextMachine.String, Part: server.UpgradeStepPart(r.NextPart.String)}
		if id := MachineID(r.ClusterID, r.NextMachine.String); machines[id] {
			out.NextStep.MachineId = ptr(id)
		}
	}
	if r.State == string(server.UpgradePaused) && r.PausedAt.Valid {
		out.PausedAt = ptr(store.Time(r.PausedAt.Int64))
	}
	if r.State == string(server.UpgradePaused) && r.PausedFor.Valid {
		out.PausedFor = ptr(server.UpgradePausedFor(r.PausedFor.String))
	}
	dels, err := upgradeDeletionsOf(r)
	if err != nil {
		return out, err
	}
	out.PodDeletions = upgradeDeletionsView(r, dels)
	if r.CanceledByKind.Valid {
		out.CanceledBy = &server.Actor{Kind: server.ActorKind(r.CanceledByKind.String), Id: store.StringPtr(r.CanceledByID)}
	}
	var ms []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &ms); err != nil {
		return out, fmt.Errorf("machines of upgrade request %s: %w", r.ID, err)
	}
	for _, m := range ms {
		v := server.MachineUpgradeProgress{Machine: m.Machine, ControlPlane: m.ControlPlane, State: server.MachineUpgradeState(m.State)}
		if id := MachineID(r.ClusterID, m.Machine); machines[id] {
			v.MachineId = ptr(id)
		}
		if m.Reason != "" {
			v.Reason = ptr(m.Reason)
		}
		if m.FromVersion != "" {
			v.FromVersion = ptr(m.FromVersion)
		}
		if m.StartedAt > 0 {
			v.StartedAt = ptr(store.Time(m.StartedAt))
		}
		if m.EndedAt > 0 {
			v.EndedAt = ptr(store.Time(m.EndedAt))
		}
		if m.InstalledDigest != "" {
			v.InstalledDigest = ptr(m.InstalledDigest)
		}
		v.Holds = upgradeHoldsView(m.Holds)
		v.Waiting = upgradeWaitingView(m.Waiting)
		if m.HeldUntil > 0 && r.State == string(server.UpgradeRunning) && (m.State == string(server.MachineUpgradeDraining) || m.Reason == "drainHeld") {
			// Only while the request runs and the machine waits: a bound
			// a stopped agent left is not a wait.
			v.HeldUntil = ptr(store.Time(m.HeldUntil))
			v.TakesPicks = ptr(m.TakesPicks && !r.CancelRequested && !r.TakeoverSent)
		}
		if m.Gate != "" {
			v.Gate = ptr(server.ApplyGate(m.Gate))
		}
		if m.GateMachine != "" {
			v.GateMachine = ptr(m.GateMachine)
		}
		if m.KubeProxyOff != "" {
			v.KubeProxyOff = ptr(server.KubeProxyOff(m.KubeProxyOff))
		}
		if m.PutOff {
			v.PutOff = ptr(true)
		}
		out.Machines = append(out.Machines, v)
	}
	if r.Manifests.Valid {
		var mf upgradeManifests
		if err := json.Unmarshal([]byte(r.Manifests.String), &mf); err != nil {
			return out, fmt.Errorf("manifests of upgrade request %s: %w", r.ID, err)
		}
		v := &server.UpgradeManifestsStep{State: server.ManifestsSyncState(mf.State)}
		if mf.Reason != "" {
			v.Reason = ptr(mf.Reason)
		}
		if mf.Machine != "" {
			v.Machine = ptr(mf.Machine)
			if id := MachineID(r.ClusterID, mf.Machine); machines[id] {
				v.MachineId = ptr(id)
			}
		}
		if mf.StartedAt > 0 {
			v.StartedAt = ptr(store.Time(mf.StartedAt))
		}
		if mf.EndedAt > 0 {
			v.EndedAt = ptr(store.Time(mf.EndedAt))
		}
		out.Manifests = v
	}
	return out, nil
}

func nameUpgrade(ctx context.Context, q store.Queries, v *server.UpgradeRequest) error {
	return nameActors(ctx, q, upgradeActors(v)...)
}

// upgradeActors are the people an upgrade request names: who asked, who
// canceled, and who picked each pod.
func upgradeActors(v *server.UpgradeRequest) []*server.Actor {
	as := []*server.Actor{&v.RequestedBy, v.CanceledBy}
	if v.PodDeletions != nil {
		for i := range *v.PodDeletions {
			as = append(as, &(*v.PodDeletions)[i].By)
		}
	}
	return as
}

func upgradeLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/upgrade-requests/" + id
}

func upgradeProblem(detail string, why server.UpgradeConflict) server.UpgradeProblem {
	p := problem(409, detail)
	return server.UpgradeProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func upgradeRefused(detail string, rule server.UpgradeCreateRule) server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse {
	p := problem(422, detail)
	out := server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
	if rule != "" {
		out.Rule = &rule
	}
	return out
}

// schematicForm is an image factory schematic's id as a request names it.
var schematicForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// schematicRule is the rule a request's schematic and its acknowledgement
// break, "" for none.
func schematicRule(schematic *string, override bool) server.UpgradeCreateRule {
	switch {
	case schematic != nil && !schematicForm.MatchString(*schematic):
		return server.UpgradeRuleNotASchematic
	case schematic == nil && override:
		return server.UpgradeRuleOverrideWithoutSchematic
	}
	return ""
}

// The machine rules of an apply request, as rules of an upgrade request.
var upgradeMachineRules = map[server.ApplyMachinesRule]server.UpgradeCreateRule{
	server.ApplyMachinesUnknown: server.UpgradeRuleUnknownMachine,
	server.ApplyMachinesTwice:   server.UpgradeRuleMachineTwice,
	server.ApplyMachinesNone:    server.UpgradeRuleNoMachine,
}

// upgradeDefaults is the body with every default of the contract filled.
type upgradeDefaults struct {
	allowPreRelease, drain, pause, twoControlPlanes, schematicOverride, eachStep bool
	drainTimeout                                                                 int32
	// accepted are the findings the request accepts by name; leave says
	// that it leaves the bootstrap manifests.
	accepted []string
	leave    bool
}

func defaultsOf(b server.UpgradeRequestCreate) upgradeDefaults {
	or := func(p *bool, d bool) bool {
		if p == nil {
			return d
		}
		return *p
	}
	d := upgradeDefaults{allowPreRelease: or(b.AllowPreRelease, false), drain: or(b.Drain, true), pause: or(b.PauseAfterFirstWorker, false),
		twoControlPlanes: or(b.AllowTwoControlPlanes, false), schematicOverride: or(b.SchematicOverride, false), eachStep: or(b.PauseAfterEachStep, false),
		drainTimeout: 600}
	if b.DrainTimeoutSeconds != nil {
		d.drainTimeout = *b.DrainTimeoutSeconds
	}
	if b.AcceptedFindings != nil {
		d.accepted = *b.AcceptedFindings
	}
	d.leave = b.BootstrapManifests != nil && *b.BootstrapManifests == server.BootstrapManifestsLeave
	return d
}

// upgradeVersionProblem is what a request's version and kind break, "" for
// nothing: the rules a check of the upgrade shares.
func upgradeVersionProblem(kind server.UpgradeKind, toVersion string, allowPreRelease bool) (detail string, rule server.UpgradeCreateRule) {
	switch rule := versionRule(toVersion, allowPreRelease); rule {
	case server.UpgradeRuleNotAVersion:
		return "toVersion is not a version: write v and three numbers (v1.14.7 of Talos, v1.37.2 of Kubernetes), with a pre-release only when allowPreRelease is true", rule
	case server.UpgradeRulePreRelease:
		return "toVersion is a pre-release: set allowPreRelease to upgrade to it", rule
	}
	if kind != server.UpgradeKindTalos && kind != server.UpgradeKindKubernetes {
		return "kind is not one this hub knows: talos or kubernetes", ""
	}
	return "", ""
}

// upgradeMachinesChosen is the addresses of the machines ids names, or what
// the list breaks.
func upgradeMachinesChosen(ctx context.Context, q store.Queries, clusterID string, ids *[]string) (chosen []string, detail string, rule server.UpgradeCreateRule, err error) {
	if ids == nil {
		return nil, "", "", nil
	}
	chosen, broken, err := chooseMachines(ctx, q, clusterID, *ids)
	if err != nil || broken == "" {
		return chosen, "", "", err
	}
	detail = "a machine is named twice: name each machine once"
	switch broken {
	case server.ApplyMachinesUnknown:
		detail = "a machine id is not one of the cluster's machines now: read the cluster's machines again"
	case server.ApplyMachinesNone:
		detail = "the list of machines is empty: leave it out for a request of every machine"
	}
	return nil, detail, upgradeMachineRules[broken], nil
}

// upgradeAgentProblem is why the cluster's agent takes no upgrade request
// of the kind now, "" for nothing.
func upgradeAgentProblem(ctx context.Context, q store.Queries, c store.Cluster, kube bool) (detail string, why server.UpgradeConflict, err error) {
	runs, err := runsUpgrades(ctx, q, c)
	switch {
	case err != nil:
		return "", "", err
	case c.ApplySetting != store.ApplyOnRequest:
		return "applying is paused; resume it first", server.UpgradeConflictApplyOff, nil
	case c.AgentMode != store.AgentManage:
		return "management is off; turn it on in the cluster with minosctl manage on", server.UpgradeConflictAgentObserves, nil
	case !runs:
		// The agent has not said so (store.Cluster.AgentUpgrades): a
		// request nothing runs would hold the cluster's one place for
		// applies.
		return "the agent can't run upgrades: it is too old, or its rights are from an older minosctl. Run minosctl manage on again, or upgrade Talos with talosctl", server.UpgradeConflictAgentCannotUpgrade, nil
	case kube && c.AgentUpgradeKubernetesEpoch != c.AgentUpgradesEpoch:
		// runs holds AgentUpgradesEpoch to the cluster's session; a word
		// that comes with it counts only when it was said in that same
		// session. An agent that does not know the kind would refuse the
		// offer. The manage agent of this release says it.
		return "the agent is too old to upgrade Kubernetes; update the agent, or upgrade Kubernetes with talosctl upgrade-k8s", server.UpgradeConflictAgentCannotUpgradeKubernetes, nil
	}
	return "", "", nil
}

// answersChecks says whether the agent that runs upgrade requests in the
// cluster's session answers checks, and takes accepted findings.
func answersChecks(c store.Cluster) bool {
	return c.AgentUpgradesEpoch != 0 && c.AgentUpgradeChecksEpoch == c.AgentUpgradesEpoch
}

// openWork is the work of a cluster that has not ended, as a refusal of a
// new request says it; the ends it finds due are written by its enders.
type openWork struct {
	applies  *applyEnder
	updates  *updateEnder
	upgrades *upgradeEnder
}

func (s *Server) newOpenWork() *openWork {
	return &openWork{applies: &applyEnder{audit: s.audit, batch: &events.Batch{}}, updates: &updateEnder{audit: s.audit, batch: &events.Batch{}},
		upgrades: &upgradeEnder{audit: s.audit, batch: &events.Batch{}}}
}

// begin is called first in each try of the write.
func (w *openWork) begin(ev *events.Batch) {
	w.applies.batch, w.applies.announces, w.applies.woken = ev, nil, nil
	w.updates.batch, w.updates.announces = ev, nil
	w.upgrades.batch, w.upgrades.announces = ev, nil
}

func (w *openWork) flush() {
	w.applies.flush(nil)
	w.updates.flush(nil)
	w.upgrades.flush(nil)
}

// problem ends what waited too long and says what of the cluster is still
// open, "" for nothing.
func (w *openWork) problem(ctx context.Context, q store.Queries, s *Server, clusterID string, now time.Time) (detail string, why server.UpgradeConflict, err error) {
	open, err := expireOpenUpgrades(ctx, q, w.upgrades, clusterID, now, s.upgradeNotTaken(), s.applyLostAfter())
	if err != nil {
		return "", "", err
	}
	applying, err := expireOpen(ctx, q, w.applies, clusterID, now, s.applyLostAfter())
	if err != nil {
		return "", "", err
	}
	updating, err := expireOpenUpdates(ctx, q, w.updates, clusterID, now, s.agentUpdateLost())
	switch {
	case err != nil:
		return "", "", err
	case len(open) > 0:
		return "another upgrade request of the cluster is not finished", server.UpgradeConflictRequestOpen, nil
	case openOf(applying) != nil:
		return "an apply request of the cluster is not finished", server.UpgradeConflictApplyOpen, nil
	case len(updating) > 0:
		return "an agent update of the cluster is not finished: its agent's pod is about to be replaced", server.UpgradeConflictAgentUpdateOpen, nil
	}
	return "", "", nil
}

const (
	agentCannotCheckDetail  = "the cluster's agent doesn't support upgrade checks; update the agent"
	agentCannotAcceptDetail = "the cluster's agent doesn't support acceptedFindings and bootstrapManifests; update the agent, or leave them out"
)

// CreateUpgradeRequest records an upgrade request, pending.
func (s *Server) CreateUpgradeRequest(ctx context.Context, req server.CreateUpgradeRequestRequestObject) (resp server.CreateUpgradeRequestResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createUpgradeRequest/"+req.ClusterId)
	now := s.now()
	work := s.newOpenWork()
	created := false
	var announce func()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		work.begin(ev)
		created, announce = false, nil
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.CreateUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = upgradeRefused(idempotencyMismatch, "")
			return nil
		}
		if prev != nil {
			var first server.UpgradeRequest
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			// The record keeps no name: it is read now, as on every read.
			if err := nameUpgrade(ctx, q, &first); err != nil {
				return err
			}
			resp = server.CreateUpgradeRequest201JSONResponse{Body: first, Headers: server.CreateUpgradeRequest201ResponseHeaders{Location: upgradeLocation(first.ClusterId, first.Id)}}
			return nil
		}
		d := defaultsOf(body)
		if detail, rule := upgradeVersionProblem(body.Kind, body.ToVersion, d.allowPreRelease); detail != "" {
			resp = upgradeRefused(detail, rule)
			return nil
		}
		// A cluster whose agent runs in a Deployment is never taken to the
		// line of the agent Talos runs; the agent's engine refuses it too,
		// by itself.
		form, err := agentForm(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		container := form == store.LinkFormTalosContainer
		if rule := upgradetargets.FormMoveRule(body.Kind, body.ToVersion, container); rule != "" {
			resp = upgradeRefused(formMoveDetail(form), rule)
			return nil
		}
		kube := body.Kind == server.UpgradeKindKubernetes
		if _, ok := parseBatch(body.WorkersAtOnce); !ok {
			resp = upgradeRefused("workersAtOnce is a number of machines from 1 to 50 (\"5\") or a percentage of the chosen workers from 1 to 50 (\"10%\")", "")
			return nil
		}
		if d.drainTimeout < 60 || d.drainTimeout > 3600 {
			resp = upgradeRefused("drainTimeoutSeconds is from 60 to 3600", "")
			return nil
		}
		if kube && (body.Schematic != nil || d.schematicOverride || d.twoControlPlanes) {
			// An upgrade of Kubernetes installs nothing and reboots no
			// machine: these options would mean nothing, and are refused
			// rather than kept unread.
			resp = upgradeRefused("schematic, schematicOverride and allowTwoControlPlanes are options of kind talos: leave them out for kind kubernetes", server.UpgradeRuleTalosOnly)
			return nil
		}
		if rule := schematicRule(body.Schematic, d.schematicOverride); rule != "" {
			detail := "schematic is the image factory's id of a schematic: 64 lowercase hex digits"
			if rule == server.UpgradeRuleOverrideWithoutSchematic {
				detail = "schematicOverride acknowledges a named schematic: name one in schematic, or leave schematicOverride out"
			}
			resp = upgradeRefused(detail, rule)
			return nil
		}
		if rule, detail := upgradetargets.AcceptedRule(body.Kind, d.accepted, d.leave); rule != "" {
			resp = upgradeRefused(detail, rule)
			return nil
		}
		chosen, detail, rule, err := upgradeMachinesChosen(ctx, q, req.ClusterId, body.MachineIds)
		if err != nil {
			return err
		}
		if detail != "" {
			resp = upgradeRefused(detail, rule)
			return nil
		}
		openDetail, open, err := work.problem(ctx, q, s, req.ClusterId, now)
		if err != nil {
			return err
		}
		detail, why, err := upgradeAgentProblem(ctx, q, c, kube)
		if err != nil {
			return err
		}
		switch {
		case detail != "":
		case body.Schematic != nil && c.AgentUpgradeSchematicEpoch != c.AgentUpgradesEpoch:
			// An agent that does not know the field would install each
			// machine's own schematic: the request is never given to it.
			detail, why = "the cluster's agent doesn't support a schematic in an upgrade; update the agent, or leave schematic out", server.UpgradeConflictAgentCannotNameSchematic
		case d.eachStep && !runsSteps(c):
			// As for a named schematic: an agent that does not know the word
			// would run every step without a pause.
			detail, why = agentCannotStepDetail, server.UpgradeConflictAgentCannotStep
		case (len(d.accepted) > 0 || d.leave) && !answersChecks(c):
			// An agent that does not know the fields would refuse what was
			// accepted, and sync what was to be left.
			detail, why = agentCannotAcceptDetail, server.UpgradeConflictAgentCannotCheck
		default:
			detail, why = openDetail, open
		}
		if detail != "" {
			resp = server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
			return nil
		}
		var tc upgradetargets.Cluster
		if kube || !d.twoControlPlanes {
			if tc, _, err = s.targetsCluster(ctx, q, req.ClusterId, now); err != nil {
				return err
			}
		}
		if !kube && !d.twoControlPlanes {
			if rule := upgradetargets.TwoControlPlanesRule(tc); rule != "" {
				resp = upgradeRefused(upgradetargets.TwoControlPlanesDetail, rule)
				return nil
			}
		}
		if kube {
			var ids []string
			if body.MachineIds != nil {
				ids = *body.MachineIds
			}
			if rule := upgradetargets.KubernetesRule(body.ToVersion, tc, ids); rule != "" {
				resp = upgradeRefused(upgradetargets.KubernetesRuleDetail[rule], rule)
				return nil
			}
		}
		kind, id := actorOf(ctx)
		row := store.UpgradeRequest{
			ID: newID(upgradePrefix), ClusterID: req.ClusterId, Kind: string(body.Kind), ToVersion: body.ToVersion,
			AllowPreRelease: d.allowPreRelease, Drain: d.drain, DrainTimeoutSeconds: int64(d.drainTimeout),
			PauseAfterFirstWorker: d.pause, AllowTwoControlPlanes: d.twoControlPlanes, PauseAfterEachStep: d.eachStep,
			State: string(server.UpgradePending), RequestedByKind: kind, RequestedByID: id,
			CreatedAt: store.Micros(now), UpdatedAt: store.Micros(now), Machines: "[]", AcceptedFindings: noneAccepted, LeaveManifests: d.leave,
		}
		if len(d.accepted) > 0 {
			b, err := json.Marshal(d.accepted)
			if err != nil {
				return err
			}
			row.AcceptedFindings = string(b)
		}
		if chosen != nil {
			b, err := json.Marshal(chosen)
			if err != nil {
				return err
			}
			row.ChosenMachines = sql.NullString{String: string(b), Valid: true}
		}
		if body.WorkersAtOnce != nil {
			row.WorkersAtOnce = sql.NullString{String: *body.WorkersAtOnce, Valid: true}
		}
		if body.Schematic != nil {
			row.Schematic, row.SchematicOverride = sql.NullString{String: *body.Schematic, Valid: true}, d.schematicOverride
		}
		if err := q.InsertUpgradeRequest(ctx, row); err != nil {
			return err
		}
		if announce, err = s.auditAccepted(ctx, q, row, d.accepted); err != nil {
			return err
		}
		gone, err := q.DeleteUpgradeRequestsBeyond(ctx, req.ClusterId, store.UpgradeRequestsKept, heldSince(now, s.applyLostAfter()))
		if err != nil {
			return err
		}
		for _, g := range gone {
			ev.Publish(server.ResourceKindUpgradeRequest, g, server.Deleted, req.ClusterId)
		}
		view, err := upgradeView(row, now, s.upgradeNotTaken(), s.applyLostAfter(), nil)
		if err != nil {
			return err
		}
		// The idempotency record keeps the view without names.
		kept := view
		if err := nameUpgrade(ctx, q, &view); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindUpgradeRequest, row.ID, server.Created, row.ClusterID)
		created = true
		resp = server.CreateUpgradeRequest201JSONResponse{Body: view, Headers: server.CreateUpgradeRequest201ResponseHeaders{Location: upgradeLocation(row.ClusterID, row.ID)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if err == nil {
		work.flush()
		if announce != nil {
			announce()
		}
		// The agent is told at once, so that it polls now.
		if created && s.applyWord != nil {
			s.applyWord(req.ClusterId)
		}
	}
	return resp, err
}

// upgradeRows reads a cluster's upgrade requests with the ids of its
// machines and the names of who asked, canceled or picked a pod; found is false when
// there is no such cluster.
func (s *Server) upgradeRows(ctx context.Context, clusterID string) (rows []store.UpgradeRequest, machines map[string]bool, names userNames, found bool, err error) {
	names = userNames{}
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		if rows, err = q.ListUpgradeRequests(ctx, clusterID); err != nil {
			return err
		}
		for _, r := range rows {
			if err := names.read(ctx, q, &server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)}); err != nil {
				return err
			}
			if r.CanceledByKind.Valid {
				if err := names.read(ctx, q, &server.Actor{Kind: server.ActorKind(r.CanceledByKind.String), Id: store.StringPtr(r.CanceledByID)}); err != nil {
					return err
				}
			}
			dels, err := upgradeDeletionsOf(r)
			if err != nil {
				return err
			}
			for _, d := range dels {
				if err := names.read(ctx, q, &server.Actor{Kind: server.ActorKind(d.ByKind), Id: ptr(d.ByID)}); err != nil {
					return err
				}
			}
		}
		machines, err = machineIDs(ctx, q, clusterID)
		return err
	})
	return rows, machines, names, found, err
}

// upgradePage cuts the page of a list of upgrade requests from their heads,
// as applyPage: only the page's requests are read whole.
func (s *Server) upgradePage(ctx context.Context, q store.Queries, heads []store.UpgradeRequestHead, states *[]server.UpgradeRequestState, now time.Time,
	spec sortSpec[store.UpgradeRequestHead], sig string, after *string, size *int32) (items []server.UpgradeRequest, next *string, bad, err error) {
	if states != nil {
		heads = slices.DeleteFunc(heads, func(h store.UpgradeRequestHead) bool {
			state, _, _, _ := upgradeDue(store.UpgradeRequest{
				State: h.State, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt, SentAt: h.SentAt, HeardAt: h.HeardAt,
				ResumeAsked: h.ResumeAsked, CancelRequested: h.CancelRequested, CancelAt: h.CancelAt, DrainTimeoutSeconds: h.DrainTimeoutSeconds,
			}, now, s.upgradeNotTaken(), s.applyLostAfter())
			return !contains(*states, server.UpgradeRequestState(state))
		})
	}
	page, next, bad := paginate(heads, func(h store.UpgradeRequestHead) string { return h.ID }, spec, sig, after, size)
	if bad != nil {
		return nil, nil, bad, nil
	}
	machines := map[string]map[string]bool{}
	names := userNames{}
	for _, h := range page {
		if machines[h.ClusterID] == nil {
			if machines[h.ClusterID], err = machineIDs(ctx, q, h.ClusterID); err != nil {
				return nil, nil, nil, err
			}
		}
		r, err := q.GetUpgradeRequest(ctx, h.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		v, err := upgradeView(r, now, s.upgradeNotTaken(), s.applyLostAfter(), machines[h.ClusterID])
		if err != nil {
			return nil, nil, nil, err
		}
		for _, a := range upgradeActors(&v) {
			if err := names.read(ctx, q, a); err != nil {
				return nil, nil, nil, err
			}
			names.fill(a)
		}
		items = append(items, v)
	}
	return items, next, nil, nil
}

var upgradeSorts = map[server.UpgradeRequestSort]sortSpec[store.UpgradeRequestHead]{
	server.UpgradeRequestSortCreatedAt:      {key: upgradeCreated},
	server.UpgradeRequestSortMinusCreatedAt: {key: upgradeCreated, desc: true},
}

func upgradeCreated(h store.UpgradeRequestHead) string {
	return store.Time(h.CreatedAt).UTC().Format(sortableTime)
}

// ListUpgradeRequests lists a cluster's upgrade requests.
func (s *Server) ListUpgradeRequests(ctx context.Context, req server.ListUpgradeRequestsRequestObject) (server.ListUpgradeRequestsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeRequestSortMinusCreatedAt)
	}
	spec, ok := upgradeSorts[*p.Sort]
	if !ok {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var (
		found bool
		page  []server.UpgradeRequest
		next  *string
		bad   error
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		var err error
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		heads, err := q.ListUpgradeRequestHeads(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		page, next, bad, err = s.upgradePage(ctx, q, heads, p.State, s.now(), spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListUpgradeRequests404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	if bad != nil {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListUpgradeRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// onlyOpenUpgrades says that a filter names open states alone: the open
// requests are read then, not every one. A request past its bound is failed
// in what is shown, and open in the store: a filter that names failed reads
// them all.
func onlyOpenUpgrades(states *[]server.UpgradeRequestState) bool {
	return states != nil && len(*states) > 0 && !slices.ContainsFunc(*states, func(st server.UpgradeRequestState) bool { return upgradeFinal(string(st)) })
}

// ListFleetUpgradeRequests lists the upgrade requests of every cluster the
// caller may read, by the rule of the list of clusters (canSee).
func (s *Server) ListFleetUpgradeRequests(ctx context.Context, req server.ListFleetUpgradeRequestsRequestObject) (server.ListFleetUpgradeRequestsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeRequestSortMinusCreatedAt)
	}
	spec, ok := upgradeSorts[*p.Sort]
	if !ok {
		return server.ListFleetUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var (
		page []server.UpgradeRequest
		next *string
		bad  error
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		var heads []store.UpgradeRequestHead
		if onlyOpenUpgrades(p.State) {
			open, err := q.ListOpenUpgradeRequests(ctx)
			if err != nil {
				return err
			}
			for _, r := range open {
				if canSee(ctx, r.ClusterID) {
					heads = append(heads, r.Head())
				}
			}
		} else {
			clusters, err := q.ListClusters(ctx)
			if err != nil {
				return err
			}
			for _, c := range clusters {
				if !canSee(ctx, c.ID) {
					continue
				}
				of, err := q.ListUpgradeRequestHeads(ctx, c.ID)
				if err != nil {
					return err
				}
				heads = append(heads, of...)
			}
		}
		var err error
		page, next, bad, err = s.upgradePage(ctx, q, heads, p.State, s.now(), spec, signature(p), p.Cursor, p.PageSize)
		return err
	})
	if err != nil {
		return nil, err
	}
	if bad != nil {
		return server.ListFleetUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListFleetUpgradeRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUpgradeRequest reads one upgrade request of a cluster.
func (s *Server) GetUpgradeRequest(ctx context.Context, req server.GetUpgradeRequestRequestObject) (server.GetUpgradeRequestResponseObject, error) {
	rows, machines, names, found, err := s.upgradeRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if found {
		for _, r := range rows {
			if r.ID == req.Id {
				v, err := upgradeView(r, s.now(), s.upgradeNotTaken(), s.applyLostAfter(), machines)
				if err != nil {
					return nil, err
				}
				for _, a := range upgradeActors(&v) {
					names.fill(a)
				}
				return server.GetUpgradeRequest200JSONResponse(v), nil
			}
		}
	}
	return server.GetUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
}

// upgradeOf reads an upgrade request of the cluster; nil when the cluster
// has none of that id.
func upgradeOf(ctx context.Context, q store.Queries, clusterID, id string) (*store.UpgradeRequest, error) {
	r, err := q.GetUpgradeRequest(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case r.ClusterID != clusterID:
		return nil, nil
	}
	return &r, nil
}

// upgradeAnswer renders r for the caller, with the names of its actors.
// r is as the caller's write left it: its due end was recorded first.
func (s *Server) upgradeAnswer(ctx context.Context, q store.Queries, r store.UpgradeRequest, now time.Time) (server.UpgradeRequest, error) {
	machines, err := machineIDs(ctx, q, r.ClusterID)
	if err != nil {
		return server.UpgradeRequest{}, err
	}
	v, err := upgradeView(r, now, s.upgradeNotTaken(), s.applyLostAfter(), machines)
	if err != nil {
		return v, err
	}
	return v, nameUpgrade(ctx, q, &v)
}

// CancelUpgradeRequest cancels an upgrade request: at once when the agent
// has not taken it, by asking the agent to stop when it has.
func (s *Server) CancelUpgradeRequest(ctx context.Context, req server.CancelUpgradeRequestRequestObject) (resp server.CancelUpgradeRequestResponseObject, err error) {
	ender := &upgradeEnder{audit: s.audit, batch: &events.Batch{}}
	woken := false
	now := s.now()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces, woken = ev, nil, false
		if _, err := expireOpenUpgrades(ctx, q, ender, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		r, err := upgradeOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.CancelUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request"))
			return nil
		}
		if woken, err = cancelUpgrade(ctx, q, ender, r, now); err != nil {
			return err
		}
		if upgradeFinal(r.State) && r.State != string(server.UpgradeCanceled) {
			resp = server.CancelUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the request has ended: it can no longer be canceled", server.UpgradeConflictEnded))
			return nil
		}
		v, err := s.upgradeAnswer(ctx, q, *r, now)
		if err != nil {
			return err
		}
		resp = server.CancelUpgradeRequest200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
		if woken && s.applyWord != nil {
			s.applyWord(req.ClusterId)
		}
	}
	return resp, err
}

// ResumeUpgradeRequest takes a paused request back to running.
func (s *Server) ResumeUpgradeRequest(ctx context.Context, req server.ResumeUpgradeRequestRequestObject) (resp server.ResumeUpgradeRequestResponseObject, err error) {
	resumed := false
	now := s.now()
	ender := &upgradeEnder{audit: s.audit, batch: &events.Batch{}}
	var announces []func()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		resumed, announces = false, nil
		ender.batch, ender.announces = ev, nil
		if _, err := expireOpenUpgrades(ctx, q, ender, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		r, err := upgradeOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.ResumeUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request"))
			return nil
		}
		if server.UpgradeRequestState(r.State) != server.UpgradePaused || r.CancelRequested {
			detail := "the request is " + r.State + ", not paused: only a paused request is resumed"
			if r.CancelRequested && !upgradeFinal(r.State) {
				detail = "a caller asked to cancel the request: it is not resumed"
			}
			resp = server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, server.UpgradeConflictNotPaused))
			return nil
		}
		var picks []server.PodPick
		if req.Body != nil && req.Body.DeletePods != nil {
			picks = *req.Body.DeletePods
		}
		if len(picks) > 0 {
			c, err := q.GetCluster(ctx, req.ClusterId)
			if err != nil {
				return err
			}
			on, detail, why := upgradePicksOn(*r, c, picks)
			if detail != "" {
				resp = server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
				return nil
			}
			if announces, err = s.keepPicks(ctx, q, r, picks, on, now); err != nil {
				return err
			}
		}
		// The agent is given the resume in the reply of its next poll,
		// until it says that it went on.
		// The resume of a pause on a held drain is not the resume of the
		// pause after the first worker: that pause stays due.
		pastFirst := r.Resumed || r.PausedFor.String != string(server.UpgradePausedForDrainHeld)
		r.State, r.UpdatedAt, r.ResumeAsked, r.Resumed, r.PauseHeld = string(server.UpgradeRunning), store.Micros(now), true, pastFirst, false
		r.PausedAt = sql.NullInt64{}
		if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
		resumed = true
		v, err := s.upgradeAnswer(ctx, q, *r, now)
		if err != nil {
			return err
		}
		resp = server.ResumeUpgradeRequest200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
		for _, a := range announces {
			a()
		}
	}
	if err == nil && resumed && s.applyWord != nil {
		s.applyWord(req.ClusterId)
	}
	return resp, err
}

// DeleteHeldPods picks pods to delete past their budgets while a running
// request waits for them: the agent deletes them at its next look, on the
// machine that waits, without a pause.
func (s *Server) DeleteHeldPods(ctx context.Context, req server.DeleteHeldPodsRequestObject) (resp server.DeleteHeldPodsResponseObject, err error) {
	picked := false
	now := s.now()
	ender := &upgradeEnder{audit: s.audit, batch: &events.Batch{}}
	var announces []func()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		picked, announces = false, nil
		ender.batch, ender.announces = ev, nil
		if _, err := expireOpenUpgrades(ctx, q, ender, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		r, err := upgradeOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.DeleteHeldPods404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request"))
			return nil
		}
		c, err := q.GetCluster(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		picks, on, detail, why, err := upgradeWaitPicksOn(*r, c, req.Body.Pods)
		if err != nil {
			return err
		}
		if detail != "" {
			resp = server.DeleteHeldPods409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
			return nil
		}
		if len(picks) > 0 {
			if announces, err = s.keepDeletions(ctx, q, r, picks, on, true, now); err != nil {
				return err
			}
			r.UpdatedAt = store.Micros(now)
			if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
			picked = true
		}
		v, err := s.upgradeAnswer(ctx, q, *r, now)
		if err != nil {
			return err
		}
		resp = server.DeleteHeldPods200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
		for _, a := range announces {
			a()
		}
	}
	if err == nil && picked && s.applyWord != nil {
		// The agent asks now, not at its next poll.
		s.applyWord(req.ClusterId)
	}
	return resp, err
}

// runsSteps says that the cluster's agent said, in the same session as that
// it runs upgrade requests, that it runs them in steps. The caller holds
// AgentUpgradesEpoch to the cluster's session (runsUpgrades).
func runsSteps(c store.Cluster) bool {
	return c.AgentUpgradesEpoch != 0 && c.AgentUpgradeStepsEpoch == c.AgentUpgradesEpoch
}

const agentCannotStepDetail = "the cluster's agent doesn't support pauses in an upgrade; update the agent, or leave the pauses as they are"

// stepsOf reads whether the cluster's agent runs upgrades in steps in its
// current session.
func stepsOf(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	runs, err := runsUpgrades(ctx, q, c)
	if err != nil {
		return false, err
	}
	return runs && runsSteps(c), nil
}

// upgradeStepConflict is why a request cannot change its pauses: it ended,
// or a caller asked to cancel it; "" when it can.
func upgradeStepConflict(r store.UpgradeRequest) (string, server.UpgradeConflict) {
	switch {
	case upgradeFinal(r.State):
		return "the request has ended: its pauses no longer change", server.UpgradeConflictEnded
	case r.CancelRequested:
		return "a caller asked to cancel the request: its pauses no longer change", server.UpgradeConflictCancelRequested
	}
	return "", ""
}

// PauseUpgradeRequest has a request pause after the step in flight, and run
// in steps from then on: the step the agent runs finishes, with its node's
// cordon given back, before it pauses. The agent is told in the reply to its
// next report, which it makes before each step.
func (s *Server) PauseUpgradeRequest(ctx context.Context, req server.PauseUpgradeRequestRequestObject) (resp server.PauseUpgradeRequestResponseObject, err error) {
	now := s.now()
	ender := &upgradeEnder{audit: s.audit, batch: &events.Batch{}}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces = ev, nil
		if _, err := expireOpenUpgrades(ctx, q, ender, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		r, err := upgradeOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.PauseUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request"))
			return nil
		}
		if detail, why := upgradeStepConflict(*r); detail != "" {
			resp = server.PauseUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
			return nil
		}
		if !r.PauseAfterEachStep || r.WithoutPauses {
			// Only an agent that said so pauses when asked while it runs.
			steps, err := stepsOf(ctx, q, req.ClusterId)
			if err != nil {
				return err
			}
			if !steps {
				resp = server.PauseUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(agentCannotStepDetail, server.UpgradeConflictAgentCannotStep))
				return nil
			}
			r.PauseAfterEachStep, r.WithoutPauses, r.UpdatedAt = true, false, store.Micros(now)
			if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
		}
		v, err := s.upgradeAnswer(ctx, q, *r, now)
		if err != nil {
			return err
		}
		resp = server.PauseUpgradeRequest200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
	}
	return resp, err
}

// RunUpgradeRequestWithoutPauses has a request run the rest without pauses:
// a paused request goes on as by a resume, and the agent pauses no more,
// after its first worker included.
func (s *Server) RunUpgradeRequestWithoutPauses(ctx context.Context, req server.RunUpgradeRequestWithoutPausesRequestObject) (resp server.RunUpgradeRequestWithoutPausesResponseObject, err error) {
	now := s.now()
	resumed := false
	ender := &upgradeEnder{audit: s.audit, batch: &events.Batch{}}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		resumed = false
		ender.batch, ender.announces = ev, nil
		if _, err := expireOpenUpgrades(ctx, q, ender, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		r, err := upgradeOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.RunUpgradeRequestWithoutPauses404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request"))
			return nil
		}
		if detail, why := upgradeStepConflict(*r); detail != "" {
			resp = server.RunUpgradeRequestWithoutPauses409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
			return nil
		}
		paused := r.State == string(server.UpgradePaused)
		if paused || !r.WithoutPauses || r.PauseAfterEachStep {
			if !paused {
				// A paused request goes on by the resume any agent takes; one
				// that runs pauses no more only for an agent that said so.
				steps, err := stepsOf(ctx, q, req.ClusterId)
				if err != nil {
					return err
				}
				if !steps {
					resp = server.RunUpgradeRequestWithoutPauses409ApplicationProblemPlusJSONResponse(upgradeProblem(agentCannotStepDetail, server.UpgradeConflictAgentCannotStep))
					return nil
				}
			}
			r.WithoutPauses, r.PauseAfterEachStep, r.Resumed, r.UpdatedAt = true, false, true, store.Micros(now)
			if paused {
				// The agent is given the resume, for the step it waits before,
				// in the reply of its next poll, until it says that it went on.
				r.State, r.ResumeAsked, r.PauseHeld = string(server.UpgradeRunning), true, false
				resumed = true
			}
			if _, err := q.UpdateUpgradeRequest(ctx, *r); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindUpgradeRequest, r.ID, server.Updated, r.ClusterID)
		}
		v, err := s.upgradeAnswer(ctx, q, *r, now)
		if err != nil {
			return err
		}
		resp = server.RunUpgradeRequestWithoutPauses200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
	}
	if err == nil && resumed && s.applyWord != nil {
		s.applyWord(req.ClusterId)
	}
	return resp, err
}
