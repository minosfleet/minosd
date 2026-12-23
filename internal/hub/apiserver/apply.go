package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// Apply requests: the owner asks the cluster's agent to apply a version of
// the cluster's intent. The hub records the request; the agent in the
// manage mode takes it over its link (ApplyLink), runs the engine in the
// cluster and reports each machine as a state and a reason from closed
// lists. Nothing of a configuration reaches the hub.
//
// Two switches, both needed: the cluster's setting apply (onRequest), which
// an operator writes through the API, and the agent's mode (manage), which
// the owner sets in the cluster and the agent says in its Hello. One
// request of a cluster is unfinished at a time.
//
// A request the agent stops speaking of is not left open: pending for
// ApplyLost without being taken, it fails notTaken; sent or running for
// ApplyLost without a word of the agent, it fails agentLost. Reads show
// that at once; the writes of the API and of the link, and the hub's
// sweep, record it with an audit entry.

// ApplyLost is how long a request may wait for the agent to take it, or go
// without a word of the agent while it is sent or running. The agent
// reports a request it runs at least every 15 seconds, and a machine's step
// takes at most about eight minutes.
const ApplyLost = 10 * time.Minute

const applyPrefix = "ar"

// The actions of the audit entries the hub writes itself.
const auditApplyEnd = "endApplyRequest"

// applyStep is one machine of a request as the hub keeps it.
type applyStep struct {
	Machine      string `json:"machine"`
	ControlPlane bool   `json:"controlPlane"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	StartedAt    int64  `json:"startedAt,omitempty"`
	EndedAt      int64  `json:"endedAt,omitempty"`
	// Steps are the agent's log of the machine; none from an agent that
	// keeps no log.
	Steps        []applyLogStep `json:"steps,omitempty"`
	StepsLeftOut int64          `json:"stepsLeftOut,omitempty"`
}

// applyLogStep is one step of a machine's log as the hub keeps it: words
// of the contract's closed lists, an address, and paths of the intent.
type applyLogStep struct {
	Step         string         `json:"step"`
	Outcome      string         `json:"outcome"`
	At           int64          `json:"at"`
	Reason       string         `json:"reason,omitempty"`
	Gate         string         `json:"gate,omitempty"`
	GateMachine  string         `json:"gateMachine,omitempty"`
	Seconds      int64          `json:"seconds,omitempty"`
	Paths        []applyLogPath `json:"paths,omitempty"`
	PathsLeftOut int64          `json:"pathsLeftOut,omitempty"`
}

type applyLogPath struct {
	Document string `json:"document"`
	Path     string `json:"path"`
	// TalosDefault: the change takes the path back to Talos's base, as the
	// machine's report of the request's intent marked it (settings form).
	TalosDefault bool `json:"talosDefault,omitempty"`
}

// agentRefusals are the reasons an agent may give for a run that reached no
// machine: the engine's own refusals of a rollout and the agent's.
var agentRefusals = map[string]bool{
	string(server.ApplyReasonUnreachable):      true,
	string(server.ApplyReasonMembersUnknown):   true,
	string(server.ApplyReasonTooManyMachines):  true,
	string(server.ApplyReasonBusy):             true,
	string(server.ApplyReasonUnexpected):       true,
	string(server.ApplyReasonIntentChanged):    true,
	string(server.ApplyReasonIntentUnreadable): true,
	// Only of a request limited to chosen machines (chosenSteps).
	string(server.ApplyReasonChosenMachineGone): true,
}

// batchOf is how many workers of a request go at once after the first:
// count machines or percent of the chosen workers; both 0 is one at a time.
type batchOf struct{ count, percent uint32 }

// set says whether the batch takes more than one worker at a time: "1" is
// one at a time, which every agent does, and needs no word of the agent.
func (b batchOf) set() bool { return b.count > 1 || b.percent != 0 }

// maxBatch is the largest count and percentage of a batch.
const maxBatch = 50

// parseBatch reads workersAtOnce as the contract writes it: a number from 1
// to maxBatch, with "%" for a percentage, in its plain form (no sign, no
// leading zero, no space); nil is one at a time. ok is false for any other
// text.
func parseBatch(w *string) (b batchOf, ok bool) {
	if w == nil {
		return batchOf{}, true
	}
	text, percent := strings.CutSuffix(*w, "%")
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || n > maxBatch || strconv.Itoa(n) != text {
		return batchOf{}, false
	}
	if percent {
		return batchOf{percent: uint32(n)}, true
	}
	return batchOf{count: uint32(n)}, true
}

// shownOf is what a request of the whole form was judged on, per machine,
// in the order of the addresses; nil for a request of the patches form.
func shownOf(r store.ApplyRequest) ([]*linkv1alpha1.MachineShown, error) {
	if !r.Shown.Valid {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(r.Shown.String), &m); err != nil {
		return nil, fmt.Errorf("apply request %s: what it was judged on is not a map of digests", r.ID)
	}
	// A request bound to a config import carries each machine's read: one
	// without its read would go bound to its comparison only, so the
	// request is not offered at all.
	bound, err := boundOf(r)
	if err != nil {
		return nil, err
	}
	out := make([]*linkv1alpha1.MachineShown, 0, len(m))
	for _, addr := range slices.Sorted(maps.Keys(m)) {
		x := &linkv1alpha1.MachineShown{Machine: addr, Digest: m[addr]}
		if bound != nil {
			read, ok := bound[addr]
			if !ok {
				return nil, fmt.Errorf("apply request %s: a machine it was judged on has no read of its config import", r.ID)
			}
			x.Read = read
		}
		out = append(out, x)
	}
	return out, nil
}

// chosenOf is the addresses a request is limited to, in the order they were
// named; nil for every machine of the cluster.
func chosenOf(r store.ApplyRequest) ([]string, error) {
	if !r.ChosenMachines.Valid {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(r.ChosenMachines.String), &out); err != nil || len(out) == 0 {
		return nil, fmt.Errorf("chosen machines of apply request %s: not a list of machines", r.ID)
	}
	return out, nil
}

// addressOf returns the address the cluster's view names a machine by: the
// first of its addresses, from which its id is derived (MachineID). A
// machine whose id is not that address's is not taken. The host name is
// never used: it is the machine's name, not an address, and an older view
// that held the address there holds it first in the addresses too.
func addressOf(clusterID string, m server.Machine) (string, bool) {
	if len(m.Addresses) == 0 {
		return "", false
	}
	first := m.Addresses[0]
	a, err := netip.ParseAddr(first)
	if err != nil || a.Zone() != "" || a.String() != first || MachineID(clusterID, first) != m.Id {
		return "", false
	}
	return first, true
}

// chooseMachines resolves the machine ids a caller named to the addresses
// the cluster's view names the machines by (the address a machine's id is
// derived from, MachineID). rule is set when the ids are refused: one named
// twice, or one that is not a machine of the cluster now.
func chooseMachines(ctx context.Context, q store.Queries, clusterID string, ids []string) (addrs []string, rule server.ApplyMachinesRule, err error) {
	// An empty list is no choice: taken as one it would read as nil, a
	// request of every machine. The contract refuses it too; the hub does
	// not rest on that.
	if len(ids) == 0 {
		return nil, server.ApplyMachinesNone, nil
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return nil, server.ApplyMachinesTwice, nil
		}
		seen[id] = true
	}
	machines, err := clusterMachines(ctx, q, clusterID)
	if err != nil {
		return nil, "", err
	}
	byID := map[string]string{}
	for _, m := range machines {
		if a, ok := addressOf(clusterID, m); ok {
			byID[m.Id] = a
		}
	}
	for _, id := range ids {
		a, ok := byID[id]
		if !ok {
			return nil, server.ApplyMachinesUnknown, nil
		}
		addrs = append(addrs, a)
	}
	return addrs, "", nil
}

// coveredChoice is the machines a request of the whole or the settings
// form reaches:
// those it chose, each covered by the version, or, for a request of every
// machine, the covered machines that are in the cluster now. why is the
// refusal's detail when a chosen machine is not covered, or when no
// machine of the cluster is.
func coveredChoice(ctx context.Context, q store.Queries, set intentSet, asked *[]string) (ids []string, why string, err error) {
	clusterID := set.ClusterID
	covered := set.covered()
	byMatch := set.CoversBy == store.CoversMatch
	if asked != nil {
		for _, id := range *asked {
			if !slices.Contains(covered, id) {
				if byMatch {
					return nil, "a chosen machine is not in the configuration: the intent's version covers the machines the agent matched the description's machines to; leave it out, or describe it", nil
				}
				return nil, "a chosen machine is not in the configuration: the intent's version covers the machines an import read into it; leave it out, or import it", nil
			}
		}
		return *asked, "", nil
	}
	machines, err := clusterMachines(ctx, q, clusterID)
	if err != nil {
		return nil, "", err
	}
	for _, m := range machines {
		if slices.Contains(covered, m.Id) {
			ids = append(ids, m.Id)
		}
	}
	if len(ids) == 0 {
		if byMatch {
			return nil, "no machine of the cluster is in the configuration: the agent has not matched the described machines yet, or none of them is in the cluster", nil
		}
		return nil, "no machine of the cluster is in the configuration: import the machines first", nil
	}
	return ids, "", nil
}

// chosenSteps holds a report of a request to its chosen machines: a machine
// it names is reported as any machine of a run, every other one notChosen,
// and the end of the run names every chosen machine; a request of every
// machine has none notChosen, and only a request of chosen machines may be
// refused chosenMachineGone. The hub cannot stop an agent that changed a
// machine it was not given; it refuses to keep a report that says so, and
// the refusal stops the run.
func chosenSteps(r *linkv1alpha1.ApplyProgressRequest, steps []applyStep, chosen []string) error {
	notChosen := string(server.MachineApplyNotChosen)
	// A machine the run was not given has no log: steps on it would show
	// work on a machine the owner did not offer.
	for _, st := range steps {
		if st.State == notChosen && (len(st.Steps) > 0 || st.StepsLeftOut > 0) {
			return applyRefused("steps on a machine that was not chosen")
		}
	}
	if chosen == nil {
		for _, st := range steps {
			if st.State == notChosen {
				return applyRefused("a machine not chosen in a request of every machine")
			}
		}
		if r.GetRefused() == string(server.ApplyReasonChosenMachineGone) {
			return applyRefused("a chosen machine gone in a request of every machine")
		}
		return nil
	}
	in := map[string]bool{}
	for _, a := range chosen {
		in[a] = true
	}
	named := 0
	for _, st := range steps {
		switch {
		case in[st.Machine] && st.State == notChosen:
			return applyRefused("a chosen machine reported not chosen")
		case !in[st.Machine] && st.State != notChosen:
			return applyRefused("a machine that was not chosen reported in the run")
		case in[st.Machine]:
			named++
		}
	}
	if r.GetPhase() == linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED && r.GetRefused() == "" && named != len(chosen) {
		return applyRefused("the end of a run that does not name every chosen machine")
	}
	return nil
}

func applyFinal(state string) bool {
	switch server.ApplyRequestState(state) {
	case server.ApplyDone, server.ApplyFailed, server.ApplyCanceled:
		return true
	}
	return false
}

// applyDue returns the state a request is in at now: an open one that
// waited too long is failed, at the moment its bound ran out (at). changed
// says that it differs from the row.
func applyDue(r store.ApplyRequest, now time.Time, lost time.Duration) (state, reason string, at time.Time, changed bool) {
	orAt := func(v sql.NullInt64, or int64) time.Time {
		if v.Valid {
			return store.Time(v.Int64)
		}
		return store.Time(or)
	}
	switch server.ApplyRequestState(r.State) {
	case server.ApplyPending:
		if end := store.Time(r.CreatedAt).Add(lost); !now.Before(end) {
			return string(server.ApplyFailed), string(server.ApplyReasonNotTaken), end, true
		}
	case server.ApplySent, server.ApplyRunning:
		heard := orAt(r.HeardAt, r.CreatedAt)
		if r.SentAt.Valid && store.Time(r.SentAt.Int64).After(heard) {
			heard = store.Time(r.SentAt.Int64)
		}
		if end := heard.Add(lost); !now.Before(end) {
			return string(server.ApplyFailed), string(server.ApplyReasonAgentLost), end, true
		}
	}
	return r.State, r.Reason.String, time.Time{}, false
}

// applyEnder writes the end of requests with their audit entries and
// events, inside a transaction of the caller.
type applyEnder struct {
	audit *audit.Recorder
	batch *events.Batch
	// announces are the audit entries' announcements, after the commit.
	announces []func()
	// woken are the clusters whose agent is told after the commit: a
	// request was made, or one the agent has was asked to stop.
	woken []string
}

// tell tells the agents of the clusters woken, after the commit.
func (s *Server) tell(e *applyEnder) {
	if s.applyWord == nil {
		return
	}
	for _, id := range e.woken {
		s.applyWord(id)
	}
}

// end makes r final with state and reason, writes it, and records the end.
func (e *applyEnder) end(ctx context.Context, q store.Queries, r *store.ApplyRequest, state, reason string, now time.Time) error {
	return e.endAt(ctx, q, r, state, reason, now, now)
}

// endAt is end with the time the request ended, which may be before now.
func (e *applyEnder) endAt(ctx context.Context, q store.Queries, r *store.ApplyRequest, state, reason string, now, ended time.Time) error {
	r.State, r.UpdatedAt = state, store.Micros(now)
	r.Reason = sql.NullString{String: reason, Valid: reason != ""}
	r.EndedAt = sql.NullInt64{Int64: store.Micros(ended), Valid: true}
	if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
		return err
	}
	e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, r.ClusterID)
	// The bell: every end of a request is recorded here, in the
	// transaction that makes it final.
	if err := notify(ctx, q, e.batch, applyEndedNotification(*r, now)); err != nil {
		return err
	}
	if e.audit == nil {
		return nil
	}
	outcome := audit.OutcomeSuccess
	if state == string(server.ApplyFailed) {
		outcome = audit.OutcomeFailed
	}
	why := state
	if reason != "" {
		why += " " + reason
	}
	announce, err := e.audit.Within(ctx, q, audit.Entry{ActorKind: audit.ActorSystem, Action: auditApplyEnd, ResourceType: "apply-requests",
		ResourceID: r.ID, Outcome: outcome, Status: 200, Reason: why})
	if err != nil {
		return err
	}
	e.announces = append(e.announces, announce)
	return nil
}

func (e *applyEnder) flush(p events.Publisher) {
	if p != nil {
		e.batch.Flush(p)
	}
	for _, a := range e.announces {
		a()
	}
}

// expireOpen records the end of the cluster's open requests that waited
// too long, and returns the requests of the cluster that are still open.
// It reads the open rows only.
func expireOpen(ctx context.Context, q store.Queries, e *applyEnder, clusterID string, now time.Time, lost time.Duration) ([]store.ApplyRequest, error) {
	rows, err := q.ListOpenApplyRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	var open []store.ApplyRequest
	for i := range rows {
		if state, reason, at, changed := applyDue(rows[i], now, lost); changed {
			if err := e.endAt(ctx, q, &rows[i], state, reason, now, at); err != nil {
				return nil, err
			}
			continue
		}
		open = append(open, rows[i])
	}
	return open, nil
}

// requestOf reads a request of the cluster; nil when the cluster has none
// of that id.
func requestOf(ctx context.Context, q store.Queries, clusterID, id string) (*store.ApplyRequest, error) {
	r, err := q.GetApplyRequest(ctx, id)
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

// openOf returns the cluster's unfinished request, or nil.
func openOf(rows []store.ApplyRequest) *store.ApplyRequest {
	for i := range rows {
		if !applyFinal(rows[i].State) {
			return &rows[i]
		}
	}
	return nil
}

func actorOf(ctx context.Context) (kind string, id sql.NullString) {
	kind = string(server.ActorKindAnonymous)
	if p := auth.From(ctx); p != nil {
		kind = p.Kind
		id = store.NullString(ptr(p.ActorID()))
	}
	return kind, id
}

// applyView renders a request as the API shows it at now. machines are
// the ids of the cluster's machines in its view.
func applyView(r store.ApplyRequest, now time.Time, lost time.Duration, machines map[string]bool) (server.ApplyRequest, error) {
	state, reason, lostAt, _ := applyDue(r, now, lost)
	out := server.ApplyRequest{
		Id:              r.ID,
		ClusterId:       r.ClusterID,
		IntentVersion:   r.IntentVersion,
		State:           server.ApplyRequestState(state),
		CancelRequested: r.CancelRequested,
		RequestedBy:     server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)},
		CreatedAt:       store.Time(r.CreatedAt),
		UpdatedAt:       store.Time(r.UpdatedAt),
		SentAt:          store.NullTime(r.SentAt),
		StartedAt:       store.NullTime(r.StartedAt),
		EndedAt:         store.NullTime(r.EndedAt),
		Machines:        []server.MachineApplyProgress{},
	}
	ack, err := acknowledgedOf(r)
	if err != nil {
		return out, err
	}
	out.AcknowledgedWarnings = warningWords(ack)
	if r.ConfigImportID.Valid {
		out.ConfigImportId = &r.ConfigImportID.String
	}
	chosen, err := chosenOf(r)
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
	if r.WorkersAtOnce.Valid {
		out.WorkersAtOnce = ptr(r.WorkersAtOnce.String)
	}
	if reason != "" {
		out.Reason = ptr(server.ApplyRequestReason(reason))
	}
	if state != r.State {
		// Shown failed at the read, at the moment its bound ran out; the
		// end is recorded by the next write, with the same time.
		out.EndedAt = ptr(lostAt.UTC().Truncate(time.Microsecond))
	}
	if r.CanceledByKind.Valid {
		out.CanceledBy = &server.Actor{Kind: server.ActorKind(r.CanceledByKind.String), Id: store.StringPtr(r.CanceledByID)}
	}
	var steps []applyStep
	if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil {
		return out, fmt.Errorf("machines of apply request %s: %w", r.ID, err)
	}
	for _, st := range steps {
		m := server.MachineApplyProgress{Machine: st.Machine, ControlPlane: st.ControlPlane, State: server.MachineApplyState(st.State)}
		if id := MachineID(r.ClusterID, st.Machine); machines[id] {
			m.MachineId = ptr(id)
		}
		if st.Reason != "" {
			m.Reason = ptr(server.MachineApplyReason(st.Reason))
		}
		if st.StartedAt > 0 {
			m.StartedAt = ptr(store.Time(st.StartedAt))
		}
		if st.EndedAt > 0 {
			m.EndedAt = ptr(store.Time(st.EndedAt))
		}
		if len(st.Steps) > 0 {
			steps := make([]server.MachineApplyStep, 0, len(st.Steps))
			for _, ls := range st.Steps {
				steps = append(steps, logStepView(ls))
			}
			m.Steps = &steps
		}
		if st.StepsLeftOut > 0 {
			m.StepsLeftOut = ptr(int32(min(st.StepsLeftOut, math.MaxInt32)))
		}
		out.Machines = append(out.Machines, m)
	}
	return out, nil
}

// applyTimes is applyView without the logs of the machines: of each its id,
// its state and when it was changed.
func applyTimes(r store.ApplyRequest, now time.Time, lost time.Duration, machines map[string]bool) (server.ApplyRequest, error) {
	whole := r.Machines
	r.Machines = "[]"
	out, err := applyView(r, now, lost, machines)
	if err != nil {
		return out, err
	}
	var steps []struct {
		Machine   string `json:"machine"`
		State     string `json:"state"`
		StartedAt int64  `json:"startedAt"`
		EndedAt   int64  `json:"endedAt"`
	}
	if err := json.Unmarshal([]byte(whole), &steps); err != nil {
		return out, fmt.Errorf("machines of apply request %s: %w", r.ID, err)
	}
	for _, st := range steps {
		id := MachineID(r.ClusterID, st.Machine)
		if !machines[id] || st.StartedAt <= 0 {
			continue
		}
		m := server.MachineApplyProgress{Machine: st.Machine, MachineId: ptr(id), State: server.MachineApplyState(st.State), StartedAt: ptr(store.Time(st.StartedAt))}
		if st.EndedAt > 0 {
			m.EndedAt = ptr(store.Time(st.EndedAt))
		}
		out.Machines = append(out.Machines, m)
	}
	return out, nil
}

// logStepView is a step of a machine's log as the API shows it.
func logStepView(ls applyLogStep) server.MachineApplyStep {
	v := server.MachineApplyStep{Step: server.ApplyStepKind(ls.Step), Outcome: server.ApplyStepOutcome(ls.Outcome), At: store.Time(ls.At)}
	if ls.Reason != "" {
		v.Reason = ptr(server.MachineApplyReason(ls.Reason))
	}
	if ls.Gate != "" {
		v.Gate = ptr(server.ApplyGate(ls.Gate))
	}
	if ls.GateMachine != "" {
		v.GateMachine = ptr(ls.GateMachine)
	}
	if ls.Seconds > 0 {
		v.Seconds = ptr(int32(min(ls.Seconds, math.MaxInt32)))
	}
	if len(ls.Paths) > 0 {
		paths := make([]server.ApplyStepPath, 0, len(ls.Paths))
		for _, p := range ls.Paths {
			sp := server.ApplyStepPath{Document: p.Document, Path: p.Path}
			if p.TalosDefault {
				sp.TalosDefault = ptr(true)
			}
			paths = append(paths, sp)
		}
		v.Paths = &paths
	}
	if ls.PathsLeftOut > 0 {
		v.PathsLeftOut = ptr(int32(min(ls.PathsLeftOut, math.MaxInt32)))
	}
	return v
}

// machineIDs are the ids of the machines in the cluster's view: a machine
// is named by the address it is read at, as in a snapshot.
func machineIDs(ctx context.Context, q store.Queries, clusterID string) (map[string]bool, error) {
	rows, err := q.ListClusterMachines(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, m := range rows {
		out[m.ID] = true
	}
	return out, nil
}

func applyLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/apply-requests/" + id
}

func applyProblem(detail string, why server.ApplyConflict) server.ApplyProblem {
	p := problem(409, detail)
	return server.ApplyProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func (s *Server) applyLostAfter() time.Duration {
	if s.applyLost > 0 {
		return s.applyLost
	}
	return ApplyLost
}

// CreateApplyRequest records an apply request, pending.
func (s *Server) CreateApplyRequest(ctx context.Context, req server.CreateApplyRequestRequestObject) (resp server.CreateApplyRequestResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createApplyRequest/"+req.ClusterId)
	// The stored text is judged outside the transaction, as the intent's
	// read does; the transaction holds the version and the digest to it.
	var judged intentSet
	if err := s.store.Read(ctx, func(q store.Queries) error {
		set, found, err := readIntentSet(ctx, q, req.ClusterId)
		if found {
			judged = set
		}
		return err
	}); err != nil {
		return nil, err
	}
	served := !judged.none() && judged.served()
	ender := &applyEnder{audit: s.audit, batch: &events.Batch{}}
	now := s.now()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces, ender.woken = ev, nil, nil
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.CreateApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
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
			p := problem(422, idempotencyMismatch)
			resp = server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
			return nil
		}
		if prev != nil {
			var first server.ApplyRequest
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			// The record keeps no name: it is read now, as on every read.
			if err := nameRequest(ctx, q, &first); err != nil {
				return err
			}
			resp = server.CreateApplyRequest201JSONResponse{Body: first, Headers: server.CreateApplyRequest201ResponseHeaders{Location: applyLocation(first.ClusterId, first.Id)}}
			return nil
		}
		batch, ok := parseBatch(body.WorkersAtOnce)
		if !ok {
			p := problem(422, "workersAtOnce is a number of machines from 1 to 50 (\"5\") or a percentage of the chosen workers from 1 to 50 (\"10%\")")
			resp = server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
			return nil
		}
		if why := previewedForm(body); why != "" {
			p := problem(422, why)
			resp = server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
			return nil
		}
		var chosen []string
		if body.MachineIds != nil {
			var rule server.ApplyMachinesRule
			if chosen, rule, err = chooseMachines(ctx, q, req.ClusterId, *body.MachineIds); err != nil {
				return err
			}
			if rule != "" {
				detail := "a machine is named twice: name each machine once"
				switch rule {
				case server.ApplyMachinesUnknown:
					detail = "a machine id is not one of the cluster's machines now: read the cluster's machines again"
				case server.ApplyMachinesNone:
					detail = "the list of machines is empty: leave it out for a request of every machine"
				}
				p := problem(422, detail)
				resp = server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Rule: &rule}
				return nil
			}
		}
		rows, err := expireOpen(ctx, q, ender, req.ClusterId, now, s.applyLostAfter())
		if err != nil {
			return err
		}
		cur, found, err := readIntentSet(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		// A request of the whole or the settings form reaches only the
		// machines the version covers: one of every machine is stored as those that are
		// in the cluster now (a machine joining during the run is not
		// taken), and one that chooses another machine is refused.
		// It is judged after the version: a caller holding an old version
		// is told to read the intent again, not to import.
		var wholeIDs []string
		notCovered := ""
		if found && cur.Version == body.IntentVersion && heldForm(&cur.ClusterIntent) {
			ids, why, err := coveredChoice(ctx, q, cur, body.MachineIds)
			if err != nil {
				return err
			}
			notCovered = why
			wholeIDs = ids
			if why == "" && body.MachineIds == nil {
				var rule server.ApplyMachinesRule
				if chosen, rule, err = chooseMachines(ctx, q, req.ClusterId, ids); err != nil {
					return err
				}
				if rule != "" || len(chosen) == 0 {
					// Covered ids are read from the cluster's machines just
					// now; a request stored without a list would be one of
					// every machine.
					return fmt.Errorf("cluster %s: the covered machines %v are not a choice (%s)", req.ClusterId, ids, rule)
				}
			}
		}
		takes, err := takesLayers(ctx, q, c)
		if err != nil {
			return err
		}
		if takes && cur.hasMatch() {
			if takes, err = takesMatch(ctx, q, c); err != nil {
				return err
			}
		}
		unresolved, err := cur.unresolved(ctx, q)
		if err != nil {
			return err
		}
		takesRem, err := takesRemovals(ctx, q, c)
		if err != nil {
			return err
		}
		takesBatch, err := takesBatches(ctx, q, c)
		if err != nil {
			return err
		}
		takesW, err := takesWhole(ctx, q, c)
		if err != nil {
			return err
		}
		takesS, err := takesSettings(ctx, q, c)
		if err != nil {
			return err
		}
		// A machine of the settings form is built from Talos's base for
		// the contract: one whose Talos line is older, or not known, is
		// refused before a run (S4).
		tooOld := ""
		if notCovered == "" && found && cur.Version == body.IntentVersion && isSettings(&cur.ClusterIntent) {
			machines, err := clusterMachines(ctx, q, req.ClusterId)
			if err != nil {
				return err
			}
			tooOld = olderThanContract(machines, wholeIDs, cur.Contract)
		}
		takesM := true
		if len(cur.members) > 0 {
			if takesM, err = takesMembers(ctx, q, c); err != nil {
				return err
			}
		}
		updating, err := openAgentUpdate(ctx, q, req.ClusterId, now, s.agentUpdateLost())
		if err != nil {
			return err
		}
		upgrading, err := openUpgrade(ctx, q, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter())
		if err != nil {
			return err
		}
		blind, err := currentReadFailure(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		switch {
		case c.ApplySetting != store.ApplyOnRequest:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's setting apply is report: the hub takes no apply request for it", server.ApplyConflictApplyOff))
			return nil
		case c.AgentMode != store.AgentManage:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's agent observes: the owner switches it to the manage mode in the cluster", server.ApplyConflictAgentObserves))
			return nil
		case blind != nil:
			// An agent that cannot read its cluster can neither compare
			// nor apply: every machine would fail. The remedy is the
			// owner's, in the cluster.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(fmt.Sprintf("the cluster's agent cannot read it since %s (%s): nothing can be compared or applied until it reads again", store.Time(blind.Since).UTC().Format(time.RFC3339), blind.Reason), server.ApplyConflictAgentCannotRead))
			return nil
		case chosen != nil && !c.AgentChooses:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's agent has not said in its session that it takes a request limited to chosen machines (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotChoose))
			return nil
		case batch.set() && !takesBatch:
			// An agent that does not take batches would run the request one
			// machine at a time, not as the caller was told.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's agent has not said in its session that it takes workers in batches (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade; or leave workersAtOnce out", server.ApplyConflictAgentCannotBatch))
			return nil
		case !found || cur.Version != body.IntentVersion:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent version is not the cluster's current one; read the intent again", server.ApplyConflictIntentNotCurrent))
			return nil
		case !cur.none() && sameSet(cur, judged) && !served:
			// Before what the agent has not said yet: it is given nothing of
			// an intent the hub refuses, so it would never say it.
			why, err := cur.refusedWhy(ctx, q)
			if err != nil {
				return err
			}
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictIntentRefused))
			return nil
		case notCovered != "":
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(notCovered, server.ApplyConflictMachineNotImported))
			return nil
		case tooOld != "":
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(tooOld, server.ApplyConflictIntentRefused))
			return nil
		case cur.Form == string(server.IntentFormWhole) && !takesW:
			// An agent that does not say it takes the whole form would
			// refuse every machine.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent is the machines' whole configuration and the cluster's agent has not said in its session that it applies that form (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotApplyWhole))
			return nil
		case cur.Form == string(server.IntentFormSettings) && !takesS:
			// Nor one of the settings form: an agent that does not build it
			// would refuse every machine.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent is settings over Talos's base and the cluster's agent has not said in its session that it builds that form (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotApplySettings))
			return nil
		case cur.none():
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent has neither a text nor a layer: there is nothing to apply", server.ApplyConflictIntentRefused))
			return nil
		case !takesM:
			// Nor one with members to an agent that does not match them:
			// it could not tell which machines the intent is of.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent is of the machines its description names, and the cluster's agent has not said in its session that it matches them (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotLayer))
			return nil
		case len(cur.layers) > 0 && !takes:
			// An agent that does not take layers would apply the text
			// without them.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent has targeted layers, or a layer that names its machine by keys, and the cluster's agent has not said in its session that it takes them (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotLayer))
			return nil
		case cur.hasRemovals() && !takesRem:
			// An agent that does not take removals would apply the rest
			// without them.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent has removals (the revert of an apply) and the cluster's agent has not said in its session that it takes them (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotRemove))
			return nil
		case unresolved:
			why, err := cur.unresolvedWhy(ctx, q)
			if err != nil {
				return err
			}
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictMachineLayerUnresolved))
			return nil
		case !sameSet(cur, judged):
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent changed while the request was made; read it again", server.ApplyConflictIntentNotCurrent))
			return nil
		case updating:
			// The agent's pod is about to be replaced: a run would end with it.
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("an agent update of the cluster is not finished: its agent's pod is about to be replaced", server.ApplyConflictAgentUpdateOpen))
			return nil
		case upgrading:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("an upgrade request of the cluster is not finished: cancel it first", server.ApplyConflictUpgradeOpen))
			return nil
		case openOf(rows) != nil:
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("another apply request of the cluster is not finished", server.ApplyConflictRequestOpen))
			return nil
		}
		// What the version means on the request's machines: a path the
		// manage mode never changes refuses the request, and the warnings
		// must be acknowledged exactly.
		machines, err := clusterMachines(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		var ids []string
		if body.MachineIds != nil {
			ids = *body.MachineIds
		}
		if wholeIDs != nil {
			ids = wholeIDs
		}
		var (
			need       []server.ApplyWarning
			notApplied []server.ApplyWarningPath
			readable   = true
			shown      map[string]string
		)
		if heldForm(&cur.ClusterIntent) {
			// A request of the settings form is judged as one of the
			// whole form: by what the comparisons name.
			var compared bool
			need, notApplied, shown, compared, err = wholeRequestWarnings(ctx, q, cur, machines, ids, now)
			if err != nil {
				return err
			}
			if !compared {
				why, err := unnamedWhy(ctx, q, c, cur, machines, ids, now)
				if err == nil && why == "" {
					why, err = notComparedWhy(ctx, q, cur, machines, ids)
				}
				if err != nil {
					return err
				}
				if why != "" {
					resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictIntentNotCompared))
					return nil
				}
				what := "the intent is the machines' whole configuration"
				if cur.Form == string(server.IntentFormSettings) {
					what = "the intent is settings over Talos's base"
				}
				resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(what+" and a chosen machine has no comparison of this version yet, or one that named paths this hub cannot judge, or says the settings cannot be given to it: what the apply would change there cannot be told; wait for the agent's next comparison, or choose the compared machines", server.ApplyConflictIntentNotCompared))
				return nil
			}
		} else {
			held, err := heldPaths(ctx, q, cur, machines, ids, now)
			if err != nil {
				return err
			}
			overwrites, err := overwrittenPaths(ctx, q, cur, machines, ids)
			if err != nil {
				return err
			}
			need, notApplied, readable = requestWarnings(machines, ids, cur, held, overwrites)
		}
		switch {
		case !readable:
			why, err := cur.refusedWhy(ctx, q)
			if err != nil {
				return err
			}
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictIntentRefused))
			return nil
		case len(notApplied) > 0:
			p := applyProblem("the intent changes paths the manage mode never changes on these machines: notApplied names each with notAppliedFor, the rule that keeps it out; take them out of the intent", server.ApplyConflictIntentNotApplied)
			p.NotApplied = &notApplied
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(p)
			return nil
		case !sameWarnings(body.AcknowledgedWarnings, need):
			p := applyProblem("the intent carries warnings for these machines that the request does not acknowledge exactly: acknowledge the warnings named here", server.ApplyConflictWarningsNotAcknowledged)
			p.Warnings = &need
			resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(p)
			return nil
		}
		// The read the caller was shown, machine by machine: the agent
		// refuses a machine that is no longer as it was read.
		var bound map[string]string
		if body.ConfigImportId != nil {
			var why string
			var conflict server.ApplyConflict
			bound, conflict, why, err = s.boundReads(ctx, q, c, *body.ConfigImportId, cur.Form == string(server.IntentFormWhole), shown)
			if err != nil {
				return err
			}
			if why != "" {
				resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, conflict))
				return nil
			}
			if body.Previewed != nil {
				if why := previewedHeld(cur, *body.ConfigImportId, machines, ids, shown, *body.Previewed); why != "" {
					resp = server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictPreviewChanged))
					return nil
				}
			}
		}
		kind, id := actorOf(ctx)
		row := store.ApplyRequest{
			ID: newID(applyPrefix), ClusterID: req.ClusterId, IntentVersion: cur.Version, IntentDigest: cur.digest,
			State: string(server.ApplyPending), RequestedByKind: kind, RequestedByID: id,
			CreatedAt: store.Micros(now), UpdatedAt: store.Micros(now), Machines: "[]",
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
		if len(need) > 0 {
			b, err := json.Marshal(need)
			if err != nil {
				return err
			}
			row.AcknowledgedWarnings = sql.NullString{String: string(b), Valid: true}
		}
		if shown != nil {
			// What the request was judged on, machine by machine: the
			// agent refuses a machine whose differences are no longer these.
			b, err := json.Marshal(shown)
			if err != nil {
				return err
			}
			row.Shown = sql.NullString{String: string(b), Valid: true}
		}
		if bound != nil {
			if err := withBound(&row, *body.ConfigImportId, bound); err != nil {
				return err
			}
		}
		if row.ShownValues, err = comparedValues(ctx, q, cur, machines, ids); err != nil {
			return err
		}
		// What the machines had at the intent's paths now, for a later
		// revert of this request to tell a field it adds from one it
		// changes.
		before, err := pathsBefore(ctx, q, cur, now)
		if err != nil {
			return err
		}
		row.PathsBefore = sql.NullString{String: before, Valid: true}
		if err := q.InsertApplyRequest(ctx, row); err != nil {
			return err
		}
		gone, err := q.DeleteApplyRequestsBeyond(ctx, req.ClusterId, store.ApplyRequestsKept)
		if err != nil {
			return err
		}
		for _, id := range gone {
			ev.Publish(server.ResourceKindApplyRequest, id, server.Deleted, req.ClusterId)
		}
		view, err := applyView(row, now, s.applyLostAfter(), nil)
		if err != nil {
			return err
		}
		// The idempotency record keeps the view without names.
		kept := view
		if err := nameRequest(ctx, q, &view); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindApplyRequest, row.ID, server.Created, row.ClusterID)
		ender.woken = append(ender.woken, row.ClusterID)
		resp = server.CreateApplyRequest201JSONResponse{Body: view, Headers: server.CreateApplyRequest201ResponseHeaders{Location: applyLocation(row.ClusterID, row.ID)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if err == nil {
		ender.flush(nil)
		s.tell(ender)
	}
	return resp, err
}

// applyPage cuts the page of a list of requests from their heads: filtered
// by the state shown at now, sorted and cut by what a head holds. Only the
// page's requests are read whole, with their machines and logs. bad is what
// is wrong with the cursor.
func (s *Server) applyPage(ctx context.Context, q store.Queries, heads []store.ApplyRequestHead, states *[]server.ApplyRequestState, now time.Time,
	spec sortSpec[store.ApplyRequestHead], sig string, after *string, size *int32) (items []server.ApplyRequest, next *string, bad, err error) {
	if states != nil {
		heads = slices.DeleteFunc(heads, func(h store.ApplyRequestHead) bool {
			state, _, _, _ := applyDue(store.ApplyRequest{State: h.State, CreatedAt: h.CreatedAt, SentAt: h.SentAt, HeardAt: h.HeardAt}, now, s.applyLostAfter())
			return !contains(*states, server.ApplyRequestState(state))
		})
	}
	page, next, bad := paginate(heads, func(h store.ApplyRequestHead) string { return h.ID }, spec, sig, after, size)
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
		v, err := s.readApply(ctx, q, h.ID, now, machines[h.ClusterID], names)
		if err != nil {
			return nil, nil, nil, err
		}
		items = append(items, v)
	}
	return items, next, nil, nil
}

// readApply reads one request whole, as the API shows it at now, with the
// names of the users who asked for it or canceled it.
func (s *Server) readApply(ctx context.Context, q store.Queries, id string, now time.Time, machines map[string]bool, names userNames) (server.ApplyRequest, error) {
	r, err := q.GetApplyRequest(ctx, id)
	if err != nil {
		return server.ApplyRequest{}, err
	}
	v, err := applyView(r, now, s.applyLostAfter(), machines)
	if err != nil {
		return v, err
	}
	for _, a := range []*server.Actor{&v.RequestedBy, v.CanceledBy} {
		if err := names.read(ctx, q, a); err != nil {
			return v, err
		}
		names.fill(a)
	}
	return v, nil
}

var applySorts = map[server.ApplyRequestSort]sortSpec[store.ApplyRequestHead]{
	server.ApplyRequestSortCreatedAt:      {key: applyCreated},
	server.ApplyRequestSortMinusCreatedAt: {key: applyCreated, desc: true},
}

func applyCreated(h store.ApplyRequestHead) string {
	return store.Time(h.CreatedAt).UTC().Format(sortableTime)
}

const sortableTime = "2006-01-02T15:04:05.000000Z"

// ListApplyRequests lists a cluster's requests.
func (s *Server) ListApplyRequests(ctx context.Context, req server.ListApplyRequestsRequestObject) (server.ListApplyRequestsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ApplyRequestSortMinusCreatedAt)
	}
	spec, ok := applySorts[*p.Sort]
	if !ok {
		return server.ListApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var (
		found bool
		page  []server.ApplyRequest
		next  *string
		bad   error
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		heads, err := q.ListApplyRequestHeads(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		page, next, bad, err = s.applyPage(ctx, q, heads, p.State, s.now(), spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.ListApplyRequests404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case bad != nil:
		return server.ListApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListApplyRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// onlyOpen reports whether every state of a filter is one a request has
// only before it ends: such a list reads the open rows alone. A row stored
// open may be shown failed (applyDue), so the filter is still applied to
// what is shown.
func onlyOpen(states *[]server.ApplyRequestState) bool {
	if states == nil || len(*states) == 0 {
		return false
	}
	for _, st := range *states {
		if applyFinal(string(st)) {
			return false
		}
	}
	return true
}

// ListFleetApplyRequests lists the requests of every cluster the caller
// may read, by the rule of the list of clusters (canSee).
func (s *Server) ListFleetApplyRequests(ctx context.Context, req server.ListFleetApplyRequestsRequestObject) (server.ListFleetApplyRequestsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ApplyRequestSortMinusCreatedAt)
	}
	spec, ok := applySorts[*p.Sort]
	if !ok {
		return server.ListFleetApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var (
		page []server.ApplyRequest
		next *string
		bad  error
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		var heads []store.ApplyRequestHead
		if onlyOpen(p.State) {
			open, err := q.ListOpenApplyRequests(ctx)
			if err != nil {
				return err
			}
			for _, r := range open {
				if canSee(ctx, r.ClusterID) {
					heads = append(heads, store.ApplyRequestHead{ID: r.ID, ClusterID: r.ClusterID, State: r.State, CreatedAt: r.CreatedAt, SentAt: r.SentAt, HeardAt: r.HeardAt})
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
				of, err := q.ListApplyRequestHeads(ctx, c.ID)
				if err != nil {
					return err
				}
				heads = append(heads, of...)
			}
		}
		var err error
		page, next, bad, err = s.applyPage(ctx, q, heads, p.State, s.now(), spec, signature(p), p.Cursor, p.PageSize)
		return err
	})
	if err != nil {
		return nil, err
	}
	if bad != nil {
		return server.ListFleetApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListFleetApplyRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// GetApplyRequest reads one request of a cluster.
func (s *Server) GetApplyRequest(ctx context.Context, req server.GetApplyRequestRequestObject) (resp server.GetApplyRequestResponseObject, err error) {
	resp = server.GetApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request"))
	err = s.store.Read(ctx, func(q store.Queries) error {
		r, err := requestOf(ctx, q, req.ClusterId, req.Id)
		if err != nil || r == nil {
			return err
		}
		machines, err := machineIDs(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		v, err := applyView(*r, s.now(), s.applyLostAfter(), machines)
		if err != nil {
			return err
		}
		if err := nameRequest(ctx, q, &v); err != nil {
			return err
		}
		resp = server.GetApplyRequest200JSONResponse(v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// CancelApplyRequest cancels a request: at once when the agent has not
// taken it, by asking the agent to stop when it runs.
func (s *Server) CancelApplyRequest(ctx context.Context, req server.CancelApplyRequestRequestObject) (resp server.CancelApplyRequestResponseObject, err error) {
	ender := &applyEnder{audit: s.audit, batch: &events.Batch{}}
	now := s.now()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces, ender.woken = ev, nil, nil
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.CancelApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request"))
			return err
		}
		if _, err := expireOpen(ctx, q, ender, req.ClusterId, now, s.applyLostAfter()); err != nil {
			return err
		}
		r, err := requestOf(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if r == nil {
			resp = server.CancelApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request"))
			return nil
		}
		if err := s.cancelOne(ctx, q, ender, r, now); err != nil {
			return err
		}
		if applyFinal(r.State) && r.State != string(server.ApplyCanceled) {
			resp = server.CancelApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the request has ended: it can no longer be canceled", server.ApplyConflictEnded))
			return nil
		}
		machines, err := machineIDs(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		v, err := applyView(*r, now, s.applyLostAfter(), machines)
		if err != nil {
			return err
		}
		if err := nameRequest(ctx, q, &v); err != nil {
			return err
		}
		resp = server.CancelApplyRequest200JSONResponse(v)
		return nil
	})
	if err == nil {
		ender.flush(nil)
		s.tell(ender)
	}
	return resp, err
}

// cancelOne cancels an open request for the caller: one the agent was not
// given ends canceled; one it was given (sent or running) is marked for the
// agent to stop, and ends on its word or by the bound. A final one is left
// as it is.
func (s *Server) cancelOne(ctx context.Context, q store.Queries, e *applyEnder, r *store.ApplyRequest, now time.Time) error {
	if applyFinal(r.State) || r.CancelRequested {
		return nil
	}
	kind, id := actorOf(ctx)
	r.CanceledByKind, r.CanceledByID = sql.NullString{String: kind, Valid: true}, id
	r.CancelRequested = true
	// The bound of a canceled request runs from the cancel; no report of
	// the agent moves it (Progress), so the request ends within it.
	r.HeardAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	if server.ApplyRequestState(r.State) == server.ApplyPending {
		return e.end(ctx, q, r, string(server.ApplyCanceled), string(server.ApplyReasonCanceled), now)
	}
	r.UpdatedAt = store.Micros(now)
	if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
		return err
	}
	e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, r.ClusterID)
	// The agent has it, or may: told at once, so that the stop does not
	// wait for the run's next report.
	e.woken = append(e.woken, r.ClusterID)
	return nil
}

// cancelAll cancels the cluster's open requests for the caller: the
// cluster's setting went to report.
func (s *Server) cancelAll(ctx context.Context, q store.Queries, e *applyEnder, clusterID string, now time.Time) error {
	rows, err := expireOpen(ctx, q, e, clusterID, now, s.applyLostAfter())
	if err != nil {
		return err
	}
	for i := range rows {
		if err := s.cancelOne(ctx, q, e, &rows[i], now); err != nil {
			return err
		}
	}
	return nil
}

// ApplyLink is the hub's side of apply requests on the agent link
// (link.ApplyHooks). It writes inside the link's transactions.
type ApplyLink struct {
	// Audit records the end of a request; nil records nothing.
	Audit *audit.Recorder
	// Events gives where the events go; nil for none.
	Events func() events.Publisher
	// Lost overrides ApplyLost.
	Lost time.Duration
}

func (a *ApplyLink) lost() time.Duration {
	if a.Lost > 0 {
		return a.Lost
	}
	return ApplyLost
}

// updateLost is how long an agent update stays open, as UpdateLink
// counts it: Lost when set (tests), AgentUpdateLost otherwise.
func (a *ApplyLink) updateLost() time.Duration {
	if a.Lost > 0 {
		return a.Lost
	}
	return AgentUpdateLost
}

func (a *ApplyLink) ender() *applyEnder { return &applyEnder{audit: a.Audit, batch: &events.Batch{}} }

func (a *ApplyLink) announce(e *applyEnder) func() {
	if len(e.announces) == 0 && e.batch.Empty() {
		return nil
	}
	return func() {
		var p events.Publisher
		if a.Events != nil {
			p = a.Events()
		}
		e.flush(p)
	}
}

// Mode records the agent's mode; an agent that observes fails the
// cluster's unfinished requests.
func (a *ApplyLink) Mode(ctx context.Context, q store.Queries, clusterID string, manage, chooses bool, layersEpoch, removalsEpoch, batchesEpoch int64, now time.Time) (func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	mode := store.AgentObserve
	if manage {
		mode = store.AgentManage
	}
	e := a.ender()
	chooses = manage && chooses
	if !manage {
		batchesEpoch = 0
	}
	if c.AgentMode != mode || c.AgentChooses != chooses || c.AgentLayersEpoch != layersEpoch || c.AgentRemovalsEpoch != removalsEpoch || c.AgentBatchesEpoch != batchesEpoch {
		if _, err := q.SetClusterAgentMode(ctx, clusterID, mode, chooses, layersEpoch, removalsEpoch, batchesEpoch); err != nil {
			return nil, err
		}
		e.batch.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
	}
	if !manage {
		rows, err := expireOpen(ctx, q, e, clusterID, now, a.lost())
		if err != nil {
			return nil, err
		}
		for i := range rows {
			if !applyFinal(rows[i].State) {
				if err := e.end(ctx, q, &rows[i], string(server.ApplyFailed), string(server.ApplyReasonAgentObserves), now); err != nil {
					return nil, err
				}
			}
		}
		// Upgrade requests too: an agent that observes runs none.
		ue := &upgradeEnder{audit: a.Audit, batch: e.batch}
		if err := failUpgrades(ctx, q, ue, clusterID, string(server.UpgradeReasonAgentObserves), now); err != nil {
			return nil, err
		}
		e.announces = append(e.announces, ue.announces...)
	}
	return a.announce(e), nil
}

// Offer gives the cluster's agent its unfinished request: a pending one,
// marked sent, or the one sent before, whose answer may have been lost.
func (a *ApplyLink) Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.ApplyOffer, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	e := a.ender()
	rows, err := expireOpen(ctx, q, e, clusterID, now, a.lost())
	if err != nil {
		return nil, nil, err
	}
	r := openOf(rows)
	if r == nil || c.AgentMode != store.AgentManage || server.ApplyRequestState(r.State) == server.ApplyRunning {
		return nil, a.announce(e), nil
	}
	// A request is offered in one session only: asked for from another,
	// the run it was given to may go on in the cluster unheard, and a
	// second one must not begin. Offered again in the same session (the
	// answer may have been lost), it is not heard of: an agent that keeps
	// asking and never takes it does not keep it open past the bound.
	switch {
	case r.State == string(server.ApplySent) && (!r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch):
		if err := e.end(ctx, q, r, string(server.ApplyFailed), string(server.ApplyReasonAgentLost), now); err != nil {
			return nil, nil, err
		}
		return nil, a.announce(e), nil
	case r.State == string(server.ApplySent) && r.CancelRequested:
		// The agent asks in the session it was given the request in: it
		// runs nothing (it asks only then), so the cancel ends it.
		if err := e.end(ctx, q, r, string(server.ApplyCanceled), string(server.ApplyReasonCanceled), now); err != nil {
			return nil, nil, err
		}
		return nil, a.announce(e), nil
	}
	if c.ApplySetting != store.ApplyOnRequest {
		// The setting is written with the cancel of the open requests; a
		// request that is open under report is not given.
		return nil, a.announce(e), nil
	}
	// Nor while an agent update of the cluster is open: the agent's pod is
	// about to be replaced, and the run would end with it. The request
	// waits; it is offered once the update has ended.
	if updating, err := openAgentUpdate(ctx, q, clusterID, now, a.updateLost()); err != nil || updating {
		return nil, a.announce(e), err
	}
	// Nor while an upgrade request of the cluster is open (the API refuses
	// an apply then; a hub of an earlier version on the same database does
	// not), or one the hub ended may still run unheard (upgradeHolds): one
	// request of a cluster runs at a time. The apply waits.
	if upgrading, err := upgradeBusy(ctx, q, clusterID, now, UpgradeNotTaken, a.lost()); err != nil || upgrading {
		return nil, a.announce(e), err
	}
	offer, why, err := a.offerOf(ctx, q, c, *r, epoch)
	if err != nil {
		return nil, nil, err
	}
	if why != "" {
		if err := e.end(ctx, q, r, string(server.ApplyFailed), why, now); err != nil {
			return nil, nil, err
		}
		return nil, a.announce(e), nil
	}
	if r.State == string(server.ApplyPending) {
		r.State, r.SentAt, r.UpdatedAt = string(server.ApplySent), sql.NullInt64{Int64: store.Micros(now), Valid: true}, store.Micros(now)
		r.SentEpoch = sql.NullInt64{Int64: epoch, Valid: true}
		if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
			return nil, nil, err
		}
		e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, clusterID)
	}
	return offer, a.announce(e), nil
}

// offerOf is the offer of r to the session of epoch, or why r cannot be
// given to it (a reason of the request's closed list: the request then
// fails).
func (a *ApplyLink) offerOf(ctx context.Context, q store.Queries, c store.Cluster, r store.ApplyRequest, epoch int64) (*linkv1alpha1.ApplyOffer, string, error) {
	clusterID := c.ID
	cur, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil {
		return nil, "", err
	}
	chosen, err := chosenOf(r)
	if err != nil {
		return nil, "", err
	}
	unresolved, err := cur.unresolved(ctx, q)
	if err != nil {
		return nil, "", err
	}
	var stored *string
	if r.WorkersAtOnce.Valid {
		stored = &r.WorkersAtOnce.String
	}
	batch, ok := parseBatch(stored)
	if !ok {
		// The store holds only the texts parseBatch reads.
		return nil, "", fmt.Errorf("apply request %s: workersAtOnce is not one of the texts the store takes", r.ID)
	}
	membersHeld := true
	if found && cur.CoversBy == store.CoversMatch {
		if membersHeld, err = cur.membersHold(ctx, q, chosen); err != nil {
			return nil, "", err
		}
	}
	why := ""
	switch {
	case !found || cur.Version != r.IntentVersion || cur.digest != r.IntentDigest:
		why = string(server.ApplyReasonIntentChanged)
	case !cur.served():
		why = string(server.ApplyReasonIntentRefused)
	case cur.Form == string(server.IntentFormWhole) && c.AgentIntentWholeEpoch != epoch,
		cur.Form == string(server.IntentFormSettings) && c.AgentIntentSettingsEpoch != epoch:
		// Nor one of the whole or the settings form to an agent that did
		// not say it takes that form: it would refuse every machine.
		why = string(server.ApplyReasonIntentRefused)
	case r.BoundReads.Valid && c.AgentApplyReadsEpoch != epoch:
		// Nor one bound to a read to an agent that did not say it checks
		// machines against their reads: it would apply what was not shown.
		why = string(server.ApplyReasonAgentCannotCheckReads)
	case len(cur.layers) > 0 && c.AgentLayersEpoch != epoch,
		cur.hasMatch() && c.AgentIntentMatchEpoch != epoch,
		len(cur.members) > 0 && c.AgentIntentMembersEpoch != epoch:
		// An agent that did not say in this session that it takes layers
		// is given no request on an intent that has them: it would apply
		// the text alone. Nor one that did not say it matches keys.
		why = string(server.ApplyReasonAgentCannotLayer)
	case cur.hasRemovals() && c.AgentRemovalsEpoch != epoch:
		// Nor one on an intent with removals to an agent that did not say
		// it takes them: it would apply the rest without them.
		why = string(server.ApplyReasonAgentCannotRemove)
	case unresolved:
		why = string(server.ApplyReasonMachineLayerUnresolved)
	case !membersHeld:
		// A request of a version saved from a description reaches only
		// machines its members are matched to; one whose chosen machine
		// no matched member names now (its keys match another machine,
		// or none, or the machine left) is given to no agent.
		why = string(server.ApplyReasonMachineLayerUnresolved)
	case chosen != nil && !c.AgentChooses:
		// An agent that does not take chosen machines is given no such
		// request: it could run it as a request of every machine.
		why = string(server.ApplyReasonAgentCannotChoose)
	case batch.set() && c.AgentBatchesEpoch != epoch:
		// Nor one with a batch to an agent that did not say in this session
		// that it takes batches: it would run it one machine at a time.
		why = string(server.ApplyReasonAgentCannotBatch)
	}
	if why != "" {
		return nil, why, nil
	}
	ack, err := acknowledgedOf(r)
	if err != nil {
		return nil, "", err
	}
	words := make([]string, 0, len(ack))
	for _, w := range ack {
		words = append(words, string(w))
	}
	shown, err := shownOf(r)
	if err != nil {
		return nil, "", err
	}
	if (cur.Form == string(server.IntentFormWhole) || cur.Form == string(server.IntentFormSettings)) && (shown == nil || chosen == nil) {
		// A request of the whole or the settings form is bound to what it
		// was judged on and to the machines its version covers; one the
		// store holds without either (made before the hub kept them) is
		// given to no agent: it would reach a machine that was never read.
		return nil, string(server.ApplyReasonIntentRefused), nil
	}
	values, err := valuesOf(r)
	if err != nil {
		return nil, "", err
	}
	return &linkv1alpha1.ApplyOffer{Request: r.ID, IntentVersion: uint64(r.IntentVersion), IntentDigest: r.IntentDigest, Machines: chosen,
		BatchCount: batch.count, BatchPercent: batch.percent, AcknowledgedWarnings: words, Shown: shown, Values: values}, "", nil
}

// Takeover gives the cluster's running request whose session is gone to
// the session of epoch, whose poll said it takes one over: once, with the
// last report of its machines the hub took. Given in this session and not
// heard of since (the answer may have been lost), it is given again. A
// request canceled meanwhile ends canceled, and one the session cannot be
// given (its intent is no longer the cluster's, or the agent cannot run its
// form) fails: the machine its run left under a try is taken back by
// Talos's window. nil when there is none to take over; Offer is asked then.
func (a *ApplyLink) Takeover(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.ApplyOffer, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	e := a.ender()
	rows, err := expireOpen(ctx, q, e, clusterID, now, a.lost())
	if err != nil {
		return nil, nil, err
	}
	r := openOf(rows)
	if r == nil || c.AgentMode != store.AgentManage || r.State != string(server.ApplyRunning) {
		return nil, a.announce(e), nil
	}
	if r.SentEpoch.Valid && r.SentEpoch.Int64 == epoch {
		// Given in this session: given again only when nothing of it was
		// heard since it was given.
		if !r.SentAt.Valid || (r.HeardAt.Valid && r.HeardAt.Int64 >= r.SentAt.Int64) {
			return nil, a.announce(e), nil
		}
	}
	if r.CancelRequested {
		if err := e.end(ctx, q, r, string(server.ApplyCanceled), string(server.ApplyReasonCanceled), now); err != nil {
			return nil, nil, err
		}
		return nil, a.announce(e), nil
	}
	offer, why, err := a.offerOf(ctx, q, c, *r, epoch)
	if err != nil {
		return nil, nil, err
	}
	if why != "" {
		if err := e.end(ctx, q, r, string(server.ApplyFailed), why, now); err != nil {
			return nil, nil, err
		}
		return nil, a.announce(e), nil
	}
	var steps []applyStep
	if r.Machines != "" {
		if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil {
			return nil, nil, fmt.Errorf("apply request %s: its machines do not read: %w", r.ID, err)
		}
	}
	offer.Takeover, offer.Last = true, lastSteps(steps)
	if r.SentEpoch.Valid && r.SentEpoch.Int64 == epoch {
		// Given again in the session it was given to: nothing moves, so
		// that a session that keeps asking and never reports does not keep
		// the request open past its bound.
		return offer, a.announce(e), nil
	}
	// The request moves to this session. Its bound counts again from the
	// move only when the session it was with had reported it since it was
	// given: a session that was given it and never reported gives the next
	// one no more time.
	if !r.SentAt.Valid || (r.HeardAt.Valid && r.HeardAt.Int64 >= r.SentAt.Int64) {
		r.SentAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	}
	r.SentEpoch, r.UpdatedAt = sql.NullInt64{Int64: epoch, Valid: true}, store.Micros(now)
	if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
		return nil, nil, err
	}
	e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, clusterID)
	return offer, a.announce(e), nil
}

// lastSteps are the machines the hub keeps of a run, in the link's form.
func lastSteps(steps []applyStep) []*linkv1alpha1.MachineStep {
	out := make([]*linkv1alpha1.MachineStep, 0, len(steps))
	for _, st := range steps {
		m := &linkv1alpha1.MachineStep{Machine: st.Machine, ControlPlane: st.ControlPlane, State: st.State, Reason: st.Reason,
			StartedMicros: st.StartedAt, EndedMicros: st.EndedAt, StepsLeftOut: uint32(max(0, min(st.StepsLeftOut, math.MaxUint32)))}
		for _, ls := range st.Steps {
			l := &linkv1alpha1.ApplyLogStep{Step: ls.Step, Outcome: ls.Outcome, AtMicros: ls.At, Reason: ls.Reason, Gate: ls.Gate,
				GateMachine: ls.GateMachine, Seconds: uint32(max(0, min(ls.Seconds, math.MaxUint32))), PathsLeftOut: uint32(max(0, min(ls.PathsLeftOut, math.MaxUint32)))}
			for _, p := range ls.Paths {
				l.Paths = append(l.Paths, &linkv1alpha1.ApplyLogPath{Document: p.Document, Path: p.Path})
			}
			m.Steps = append(m.Steps, l)
		}
		out = append(out, m)
	}
	return out
}

// ErrApplyReportRefused is wrapped, with content.ErrRefused, by every
// refusal of an apply report. Its words name a rule, never what the agent
// sent.
var ErrApplyReportRefused = errors.New("the apply report is refused")

func applyRefused(rule string) error {
	return fmt.Errorf("%w: %w: %s", content.ErrRefused, ErrApplyReportRefused, rule)
}

// timeBound is how far a time the agent reports may be from the hub's
// clock; one further is not kept.
const timeBound = 24 * time.Hour

// applySteps holds a report's machines to their closed lists.
func applySteps(r *linkv1alpha1.ApplyProgressRequest, now time.Time) ([]applyStep, error) {
	seen := map[string]bool{}
	out := make([]applyStep, 0, len(r.GetMachines()))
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
	for _, m := range r.GetMachines() {
		addr, err := netip.ParseAddr(m.GetMachine())
		if err != nil || addr.Zone() != "" || addr.String() != m.GetMachine() {
			return nil, applyRefused("a machine that is not an address")
		}
		if seen[m.GetMachine()] {
			return nil, applyRefused("a machine named twice")
		}
		seen[m.GetMachine()] = true
		if !server.MachineApplyState(m.GetState()).Valid() {
			return nil, applyRefused("a state that is not one of the list")
		}
		if m.GetReason() != "" && !server.MachineApplyReason(m.GetReason()).Valid() {
			return nil, applyRefused("a reason that is not one of the list")
		}
		st := applyStep{Machine: m.GetMachine(), ControlPlane: m.GetControlPlane(), State: m.GetState(), Reason: m.GetReason(),
			StartedAt: keep(m.GetStartedMicros()), EndedAt: keep(m.GetEndedMicros()), StepsLeftOut: int64(m.GetStepsLeftOut())}
		if len(m.GetSteps()) > maxLogSteps {
			return nil, applyRefused("more steps of a machine than its bound")
		}
		for _, ls := range m.GetSteps() {
			kept, err := logStep(ls, keep)
			if err != nil {
				return nil, err
			}
			st.Steps = append(st.Steps, kept)
		}
		out = append(out, st)
	}
	if r.GetRefused() != "" && !agentRefusals[r.GetRefused()] {
		return nil, applyRefused("a refusal of the run that is not one of the list")
	}
	return out, nil
}

// Bounds of a machine's log: the agent's (internal/agent/apply).
const (
	maxLogSteps     = 16
	maxLogStepPaths = 16
)

// logStep holds a step of a machine's log to its closed lists. Its paths
// are held to the intent's by holdPaths.
func logStep(ls *linkv1alpha1.ApplyLogStep, keep func(int64) int64) (applyLogStep, error) {
	out := applyLogStep{Step: ls.GetStep(), Outcome: ls.GetOutcome(), At: keep(ls.GetAtMicros()), Reason: ls.GetReason(),
		Gate: ls.GetGate(), GateMachine: ls.GetGateMachine(), Seconds: int64(ls.GetSeconds()), PathsLeftOut: int64(ls.GetPathsLeftOut())}
	switch {
	case !server.ApplyStepKind(out.Step).Valid():
		return out, applyRefused("a step that is not one of the list")
	case !server.ApplyStepOutcome(out.Outcome).Valid():
		return out, applyRefused("an outcome of a step that is not one of the list")
	case out.Reason != "" && !server.MachineApplyReason(out.Reason).Valid():
		return out, applyRefused("a reason of a step that is not one of the list")
	case out.Gate != "" && !server.ApplyGate(out.Gate).Valid():
		return out, applyRefused("a gate that is not one of the list")
	case out.Gate != "" && out.Outcome != string(server.ApplyStepFailed):
		return out, applyRefused("a gate on a step that did not fail")
	case out.At == 0:
		return out, applyRefused("a step without a time in its bound")
	case len(ls.GetPaths()) > maxLogStepPaths:
		return out, applyRefused("more paths of a step than its bound")
	case (len(ls.GetPaths()) > 0 || out.PathsLeftOut > 0) && out.Step != string(server.ApplyStepBuilt):
		return out, applyRefused("paths on a step that builds nothing")
	}
	if out.GateMachine != "" {
		addr, err := netip.ParseAddr(out.GateMachine)
		if err != nil || addr.Zone() != "" || addr.String() != out.GateMachine || out.Gate == "" {
			return out, applyRefused("a machine of a gate that is not an address")
		}
	}
	for _, p := range ls.GetPaths() {
		if p.GetPath() == "" {
			// A document named whole, as released agents name one their
			// change adds: no path of the intent, left out and counted.
			out.PathsLeftOut++
			continue
		}
		out.Paths = append(out.Paths, applyLogPath{Document: p.GetDocument(), Path: p.GetPath()})
	}
	return out, nil
}

// holdPaths holds the paths of the machines' logs to the intent the
// request applies (keep says whether a path is one of its own). Of the
// patches form, a path that is not one refuses the report; of the whole and
// the settings form (lenient), such a path is left out and counted: an
// apply of those forms also changes what no part of the version names (a
// value back to Talos's default, a path the version no longer holds).
// keep is nil when the hub cannot tell the request's paths (the cluster's
// intent is no longer that version): the paths are then not kept, only
// counted. defaults, when not nil, says that the machine's report of the
// version marked a path talosDefault: such a path is kept, and marked, as
// a name the hub was already given and has judged.
func holdPaths(steps []applyStep, keep func(intentPathKey) bool, defaults func(machine string, k intentPathKey) bool, lenient bool) error {
	for i := range steps {
		for j := range steps[i].Steps {
			ls := &steps[i].Steps[j]
			if keep == nil {
				ls.PathsLeftOut += int64(len(ls.Paths))
				ls.Paths = nil
				continue
			}
			var kept []applyLogPath
			for _, p := range ls.Paths {
				k := intentPathKey{p.Document, p.Path}
				p.TalosDefault = defaults != nil && defaults(steps[i].Machine, k)
				switch {
				case p.TalosDefault || keep(k):
					kept = append(kept, p)
				case lenient:
					ls.PathsLeftOut++
				default:
					return applyRefused("a path of a step that is not one of the intent's")
				}
			}
			ls.Paths = kept
		}
	}
	return nil
}

// logHasPaths says whether a step of the machines' logs names a path.
// reportDefaults says, by the address a machine is named by, which paths
// its report of the cluster's current intent names as only the machine's
// (extra) and marks talosDefault: the paths an apply of the settings form
// takes back to Talos's base, as the hub checked the report against the
// parts (intentview). A report of another version or digest says nothing.
// A path the request's stored log (kept, the request's machines as the
// hub last kept them) already kept and marked for the machine stays one:
// the comparison after the machine's change no longer names it, and every
// report of a run carries the whole log again.
func reportDefaults(ctx context.Context, q store.Queries, cur intentSet, kept string) (func(machine string, k intentPathKey) bool, error) {
	rows, err := q.ListIntentReports(ctx, cur.ClusterID)
	if err != nil {
		return nil, err
	}
	marked := map[string]map[intentPathKey]bool{}
	mark := func(id string, k intentPathKey) {
		if marked[id] == nil {
			marked[id] = map[intentPathKey]bool{}
		}
		marked[id][k] = true
	}
	for _, r := range rows {
		if r.IntentVersion != cur.Version || r.IntentDigest != cur.digest {
			continue
		}
		var entries []server.IntentPathResult
		if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
			continue
		}
		for _, e := range entries {
			if e.State == server.IntentExtra && e.TalosDefault != nil && *e.TalosDefault {
				mark(r.MachineID, intentPathKey{e.Document, e.Path})
			}
		}
	}
	if kept != "" {
		var before []applyStep
		if err := json.Unmarshal([]byte(kept), &before); err == nil {
			for _, st := range before {
				for _, ls := range st.Steps {
					for _, p := range ls.Paths {
						if p.TalosDefault && ls.Step == string(server.ApplyStepBuilt) {
							mark(MachineID(cur.ClusterID, st.Machine), intentPathKey{p.Document, p.Path})
						}
					}
				}
			}
		}
	}
	return func(machine string, k intentPathKey) bool {
		return marked[MachineID(cur.ClusterID, machine)][k]
	}, nil
}

func logHasPaths(steps []applyStep) bool {
	for _, st := range steps {
		for _, ls := range st.Steps {
			if len(ls.Paths) > 0 {
				return true
			}
		}
	}
	return false
}

// intentPathKey is a path of the intent, its document and its path.
type intentPathKey struct{ document, path string }

// requestPaths says which paths of a log are the intent's that a request
// applies, when the cluster's intent is still that version; nil otherwise.
// Of the whole form, they are the paths of each of its parts rendered
// (wholeRequestPaths); of the settings form, a path a setting of one of
// its parts gives (settingsRequestPaths).
func requestPaths(cur intentSet, found bool, r store.ApplyRequest) func(intentPathKey) bool {
	if !found || cur.Version != r.IntentVersion || cur.digest != r.IntentDigest {
		return nil
	}
	var paths map[intentPathKey]bool
	switch cur.Form {
	case string(server.IntentFormWhole):
		paths = wholeRequestPaths(cur)
	case string(server.IntentFormSettings):
		return settingsRequestPaths(cur)
	default:
		sources, err := cur.reportSources()
		if err != nil {
			// The hub's own intent does not read: nothing can be held to it.
			return nil
		}
		paths = map[intentPathKey]bool{}
		for _, src := range sources {
			for _, p := range src.Paths {
				paths[intentPathKey{p.Document, p.Path}] = true
			}
		}
	}
	if paths == nil {
		return nil
	}
	return func(k intentPathKey) bool { return paths[k] }
}

// settingsRequestPaths are the paths a log of a request of the settings
// form may keep: those a setting of one of the set's parts names itself,
// each part read alone (settingsmerge.Named): a leaf's own path, and the
// paths inside a map it replaces whole. A path under a value or a removal
// is left out and counted: what Talos's base holds there the hub cannot
// tell, and a name it cannot make itself is not kept. A log does not say
// which parts reached the machine, so it is held to all of them. nil when
// this hub does not serve the set, or a part does not merge alone.
func settingsRequestPaths(cur intentSet) func(intentPathKey) bool {
	if !cur.settingsServed() {
		return nil
	}
	texts := []string{cur.Patches}
	for _, l := range cur.layers {
		texts = append(texts, l.Patches)
	}
	named := map[intentPathKey]bool{}
	for _, t := range texts {
		if t == "" {
			continue
		}
		r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: t}})
		if err != nil {
			return nil
		}
		for _, p := range settingsmerge.Named(r.Leaves) {
			named[intentPathKey{document: p.Document, path: p.Path}] = true
		}
	}
	return func(k intentPathKey) bool { return named[k] }
}

// wholeRequestPaths are the paths a log of a request of the whole form may
// keep: those of each part of the set rendered alone, `!kept` values
// included, as the set's summaries read them. A machine's rendering is of
// the parts that reach it, and a narrower part replaces a value or a list
// whole, so its paths are among these; a log does not say which parts
// reached the machine, so it is held to all of them. nil when this hub does
// not take every text of the set, or a part does not render.
func wholeRequestPaths(cur intentSet) map[intentPathKey]bool {
	if !cur.wholeServed() {
		return nil
	}
	parts, err := cur.wholeParts()
	if err != nil {
		return nil
	}
	paths, err := intent.WholePaths(parts)
	if err != nil {
		return nil
	}
	out := make(map[intentPathKey]bool, len(paths))
	for _, p := range paths {
		out[intentPathKey{p.Document, p.Path}] = true
	}
	return out
}

// endOf is the state a run that the agent reported ended comes to.
func endOf(r *linkv1alpha1.ApplyProgressRequest, steps []applyStep, cancel bool) (state, reason string) {
	if r.GetRefused() != "" {
		return string(server.ApplyFailed), r.GetRefused()
	}
	if len(steps) == 0 {
		return string(server.ApplyFailed), string(server.ApplyReasonUnexpected)
	}
	done := true
	for _, st := range steps {
		// A machine the request does not name is not part of it
		// (chosenSteps holds that only such a request has one).
		ok := st.State == string(server.MachineApplyConfirmed) || st.State == string(server.MachineApplyNotChosen) ||
			(st.State == string(server.MachineApplyRefused) && st.Reason == string(server.MachineApplyReasonNoChange))
		done = done && ok
	}
	switch {
	case done:
		return string(server.ApplyDone), ""
	case cancel:
		return string(server.ApplyCanceled), string(server.ApplyReasonCanceled)
	}
	return string(server.ApplyFailed), string(server.ApplyReasonMachineNotConfirmed)
}

// stoppedOnly says whether a run that did not end as asked was called off
// and nothing else: a machine ended canceled, and every other one ended as
// asked or was not reached.
func stoppedOnly(steps []applyStep) bool {
	canceled := false
	for _, st := range steps {
		switch {
		case st.State == string(server.MachineApplyConfirmed), st.State == string(server.MachineApplyNotChosen),
			st.State == string(server.MachineApplyRefused) && st.Reason == string(server.MachineApplyReasonNoChange):
		case st.State == string(server.MachineApplyFailed):
			// What the machine holds is not known: that is said first.
			return false
		case st.Reason == string(server.MachineApplyReasonCanceled):
			canceled = true
		case st.State == string(server.MachineApplySkipped):
		default:
			return false
		}
	}
	return canceled
}

// Progress keeps a report of the cluster's agent.
func (a *ApplyLink) Progress(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.ApplyProgressRequest, now time.Time) (known, stop bool, announce func(), err error) {
	steps, err := applySteps(req, now)
	if err != nil {
		return false, false, nil, err
	}
	e := a.ender()
	if _, err := expireOpen(ctx, q, e, clusterID, now, a.lost()); err != nil {
		return false, false, nil, err
	}
	r, err := requestOf(ctx, q, clusterID, req.GetRequest())
	if err != nil {
		return false, false, nil, err
	}
	if r == nil {
		return false, false, a.announce(e), nil
	}
	chosen, err := chosenOf(*r)
	if err != nil {
		return false, false, nil, err
	}
	if err := chosenSteps(req, steps, chosen); err != nil {
		return false, false, nil, err
	}
	// The paths of the logs are held to the intent the request applies.
	cur, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil {
		return false, false, nil, err
	}
	if logHasPaths(steps) {
		lenient := found && (cur.Form == string(server.IntentFormWhole) || cur.Form == string(server.IntentFormSettings))
		keep := requestPaths(cur, found, *r)
		var defaults func(machine string, k intentPathKey) bool
		if keep != nil && cur.Form == string(server.IntentFormSettings) {
			if defaults, err = reportDefaults(ctx, q, cur, r.Machines); err != nil {
				return false, false, nil, err
			}
		}
		if err := holdPaths(steps, keep, defaults, lenient); err != nil {
			return false, false, nil, err
		}
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return false, false, nil, err
	}
	machines := string(b)
	heard := sql.NullInt64{Int64: store.Micros(now), Valid: true}
	ended := req.GetPhase() == linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED
	if r.State == string(server.ApplyPending) {
		// Never given to an agent: no run of it can be reported.
		return false, false, nil, applyRefused("a report of a request that was not given")
	}
	if applyFinal(r.State) {
		// The request is final: the agent stops. Nothing of a final
		// request changes, except a request the hub ended without the
		// agent (lost): what the agent says of its machines is kept until
		// its own report of the end, so that the record says what was done.
		if r.Reason.String == string(server.ApplyReasonAgentLost) && !r.AgentEnded && (len(steps) > 0 || ended) {
			if len(steps) > 0 {
				r.Machines = machines
			}
			r.HeardAt, r.UpdatedAt, r.AgentEnded = heard, store.Micros(now), ended
			if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
				return false, false, nil, err
			}
			e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, clusterID)
		}
		return true, true, a.announce(e), nil
	}
	if r.State != string(server.ApplyRunning) {
		r.State, r.StartedAt = string(server.ApplyRunning), heard
		if !r.SentAt.Valid {
			r.SentAt = heard
		}
	}
	if len(steps) > 0 || r.Machines == "" {
		// A report that names no machine says nothing of any: what earlier
		// reports said of them stays. A session that takes a run over may
		// have reached none yet, or end refused.
		r.Machines = machines
	}
	r.UpdatedAt = store.Micros(now)
	if !r.CancelRequested {
		r.HeardAt = heard
	}
	if ended {
		r.AgentEnded = true
		state, reason := endOf(req, steps, r.CancelRequested)
		if reason == string(server.ApplyReasonMachineNotConfirmed) && stoppedOnly(steps) &&
			(!found || cur.Version != r.IntentVersion || cur.digest != r.IntentDigest) {
			// The hub stopped it itself, for the intent was saved again.
			reason = string(server.ApplyReasonIntentChanged)
		}
		if err := e.end(ctx, q, r, state, reason, now); err != nil {
			return false, false, nil, err
		}
		return true, true, a.announce(e), nil
	}
	if _, err := q.UpdateApplyRequest(ctx, *r); err != nil {
		return false, false, nil, err
	}
	e.batch.Publish(server.ResourceKindApplyRequest, r.ID, server.Updated, clusterID)
	// The run stops when it is canceled, and when the intent it applies is
	// no longer the cluster's (replaced, deleted, or refused by this hub).
	gone := !found || cur.Version != r.IntentVersion || cur.digest != r.IntentDigest || !cur.served()
	return true, r.CancelRequested || gone, a.announce(e), nil
}

// SweepApplyRequests records the end of every open request that waited
// too long, with its audit entry: the hub's jobs call it, so that a request
// whose cluster nobody touches still ends.
func SweepApplyRequests(ctx context.Context, st store.Store, rec *audit.Recorder, p events.Publisher, lost time.Duration, now time.Time) error {
	if lost <= 0 {
		lost = ApplyLost
	}
	e := &applyEnder{audit: rec, batch: &events.Batch{}}
	err := st.Write(ctx, func(q store.Queries) error {
		e.batch, e.announces = &events.Batch{}, nil
		rows, err := q.ListOpenApplyRequests(ctx)
		if err != nil {
			return err
		}
		for i := range rows {
			if state, reason, at, changed := applyDue(rows[i], now, lost); changed {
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
