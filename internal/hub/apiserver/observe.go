package apiserver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/jointoken"
	"github.com/minosfleet/minosd/internal/store"
)

// UseJoinToken and Observe take a join token and a report in one call each;
// only tests call them. The agent link writes a report through
// ObservationOf, CheckObservation and WriteObservation (hub.go) instead.
// They are not operations of the public API and act for no principal: the
// caller decides who an agent is first. What an agent sent is decided here:
// a join token that does not have the form of one is refused before the
// store is asked, and a report is checked whole before any of it is written
// (see report.go).

// ErrJoinTokenRefused is returned for a join token that is unknown, used,
// expired or revoked, or whose cluster is gone. They are not told apart, so
// that the answer says nothing about a token the caller does not hold.
var ErrJoinTokenRefused = jointoken.ErrRefused

// UseJoinToken spends a join token once and attaches its cluster. It returns
// the cluster id. The rule is the one the agent link's enrolment uses
// (package jointoken); this call issues no certificate and makes no binding
// of the link.
func (s *Server) UseJoinToken(ctx context.Context, secret string) (clusterID string, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		clusterID = ""
		t, err := jointoken.Spend(ctx, q, secret, s.now())
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindJoinToken, t.ID, server.Updated, t.ClusterID)
		ev.Publish(server.ResourceKindCluster, t.ClusterID, server.Updated, t.ClusterID)
		clusterID = t.ClusterID
		return nil
	})
	return clusterID, err
}

// MachineID is the hub's id of a machine: derived from the cluster and the
// machine's own id, so that it stays the same from one report to the next.
func MachineID(clusterID, machineUID string) string {
	sum := sha256.Sum256([]byte(clusterID + "\x00" + machineUID))
	return "mc-" + hex.EncodeToString(sum[:8])
}

// ObservedMachine is a machine as the agent reports it: its id is the
// machine's own, and the hub derives its id from it (MachineID).
type ObservedMachine struct {
	UID     string
	Machine server.Machine
}

// Observation is one full report of the agent of a cluster. Machine ids in
// Health and Changes are hub ids (MachineID).
type Observation struct {
	// AgentVersion is the version of the agent's program. Empty, it keeps
	// the version known before, unless AgentVersionSaid: the agent said
	// what its version is (the link's Hello), and saying none clears it.
	AgentVersion      string
	AgentVersionSaid  bool
	KubernetesVersion string
	// KubernetesVersions are the distinct versions of every control
	// plane's API server and every kubelet, in version order.
	KubernetesVersions []string
	Machines           []ObservedMachine
	// MachinesPartial says that the agent said that Machines are not all: a
	// machine known before that is not among them has not left for it.
	MachinesPartial bool
	Health          server.ClusterHealth
	Changes         []server.Change
	// Components are the system components; nil keeps what was known.
	Components *server.ClusterComponents
	// Holds are the pods disruption budgets hold, drawn from the same
	// report; kept with the components, and only with them.
	Holds *budgetHolds
	// Pinned are the pods a drain could not move, kept the same way.
	Pinned *pinnedPods
	// Settings are the cluster's settings; nil keeps what was known.
	Settings *server.ClusterSettings
	// Rewrite are the facts a rewrite of the intent's text decides on,
	// drawn from the same report; kept with the settings, and only with
	// them (nil with settings keeps none).
	Rewrite *intent.RewriteFacts
	// Import are what an import of the configuration is made from, drawn
	// from the same report; kept with the settings, and only with them.
	Import *intent.ImportFacts
	// TalosAPIAccessOff says that Talos API access from Kubernetes is off
	// on every control plane whose configuration was read.
	TalosAPIAccessOff bool
}

// storedSettings is the document the hub keeps of a cluster's settings: the
// API's form, which the settings read decodes field by field (any other
// field is not read), and beside it the facts a rewrite decides on, which
// the API does not show.
type storedSettings struct {
	server.ClusterSettings
	Rewrite *intent.RewriteFacts `json:"rewrite,omitempty"`
	Import  *intent.ImportFacts  `json:"import,omitempty"`
}

// conditionKey is what makes a health condition the same one in two
// reports: its source, its check, its machine and its reason.
func conditionKey(c server.HealthCondition) string {
	key := string(c.Source) + "\x00" + c.Type
	if c.MachineId != nil {
		key += "\x00" + *c.MachineId
	}
	if c.Reason != nil {
		key += "\x00" + *c.Reason
	}
	return key
}

// conditionsSince sets when each condition was first seen in its status:
// the time the last report gave it, when it was in that status there, or
// now. The hub cannot know since when a status held before it saw it, so a
// condition of the first report of a cluster is dated by that report. A
// cache like the rest of the health: rebuilt from the clusters, with the
// times of the reports that rebuild it.
func conditionsSince(ctx context.Context, q store.Queries, clusterID string, conds []server.HealthCondition, now time.Time) error {
	was := map[string]server.HealthCondition{}
	doc, err := q.GetClusterHealth(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	default:
		var before server.ClusterHealth
		// A document the hub cannot read gives no time: every status is new.
		if json.Unmarshal([]byte(doc.Doc), &before) == nil {
			for _, c := range before.Conditions {
				was[conditionKey(c)] = c
			}
		}
	}
	for i := range conds {
		at := now
		if w, ok := was[conditionKey(conds[i])]; ok && w.Status == conds[i].Status && w.Since != nil {
			at = *w.Since
		}
		conds[i].Since = &at
	}
	return nil
}

// Observe takes a full report of the agent of a cluster: it replaces what is
// known of the cluster's machines and health, and adds the
// changes, of which it keeps the newest MaxChangesKept. A report that is too
// large, or holds what has the form of a secret in clear, is refused whole
// with an error that wraps ErrReportRefused, and nothing of it is written.
func (s *Server) Observe(ctx context.Context, clusterID string, o Observation) error {
	if err := checkObservation(o); err != nil {
		// The reason names a rule and a place, never a value.
		s.log.WarnContext(ctx, "report refused", "cluster", clusterID, "reason", err.Error())
		return err
	}
	return s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		return writeObservation(ctx, q, ev, clusterID, o, s.now())
	})
}

// writeObservation writes a checked report with q and records its events
// in ev. Both the report a caller hands to Observe and the view derived
// from a snapshot of the link (view.go) are written here.
func writeObservation(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, o Observation, now time.Time) error {
	c, err := q.GetCluster(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("no cluster " + clusterID)
	}
	if err != nil {
		return err
	}
	if c.AttachmentState == string(server.AttachmentStatePending) {
		return errors.New("cluster " + clusterID + " has no agent yet")
	}

	before, err := q.ListClusterMachines(ctx, clusterID)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	earlier := map[string]server.Machine{}
	for _, m := range before {
		known[m.ID] = true
		var was server.Machine
		if json.Unmarshal([]byte(m.Doc), &was) == nil {
			earlier[m.ID] = was
		}
	}
	seen := map[string]bool{}
	var came, reported []server.Machine
	versions := map[string]bool{}
	counts := server.MachineCounts{}
	machines := make([]server.Machine, 0, len(o.Machines))
	for _, om := range o.Machines {
		m := om.Machine
		m.Id, m.ClusterId = MachineID(clusterID, om.UID), clusterID
		seen[m.Id] = true
		machines = append(machines, m)
	}
	if o.MachinesPartial {
		for _, m := range notListed(earlier, seen) {
			seen[m.Id] = true
			machines = append(machines, m)
		}
	}
	for _, m := range machines {
		// A report that leaves the time unset did not see the machine: the
		// time it was last seen stays, and so do the versions it was last
		// seen with. A machine that was never seen keeps the zero time,
		// which says so, and has no version.
		if m.LastSeenAt.IsZero() {
			if was, ok := earlier[m.Id]; ok {
				m.LastSeenAt = was.LastSeenAt
				if m.Versions.Talos == "" {
					m.Versions = was.Versions
				}
			}
		}
		if err := q.UpsertMachine(ctx, store.Machine{ID: m.Id, ClusterID: clusterID, Doc: mustJSON(m)}); err != nil {
			return err
		}
		action := server.Updated
		if !known[m.Id] {
			action = server.Created
		}
		// A machine whose version was not read has none to count.
		if m.Versions.Talos != "" {
			versions[m.Versions.Talos] = true
		}
		counts.Total++
		if m.Role == server.Controlplane {
			counts.ControlPlane++
		} else {
			counts.Worker++
		}
		if m.Ready {
			counts.Ready++
		}
		ev.Publish(server.ResourceKindMachine, m.Id, action, clusterID)
		if !known[m.Id] {
			came = append(came, m)
		}
		reported = append(reported, m)
	}
	var went []server.Machine
	for _, m := range before {
		if !seen[m.ID] {
			if _, err := q.DeleteMachine(ctx, m.ID); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindMachine, m.ID, server.Deleted, clusterID)
			was, ok := earlier[m.ID]
			if !ok {
				was = server.Machine{Id: m.ID, Hostname: m.ID, Role: server.Worker}
			}
			went = append(went, was)
		}
	}
	// The cluster's first report, after an attach or into a store rebuilt
	// from the clusters, records no machine as joined.
	if len(before) > 0 {
		if err := recordMembership(ctx, q, ev, clusterID, came, went, reported, now); err != nil {
			return err
		}
	}

	h := o.Health
	h.ClusterId, h.ObservedAt = clusterID, &now
	h.Conditions, h.EtcdMembers = nonNil(h.Conditions), nonNil(h.EtcdMembers)
	if err := conditionsSince(ctx, q, clusterID, h.Conditions, now); err != nil {
		return err
	}
	if err := q.UpsertClusterHealth(ctx, store.ClusterDoc{ClusterID: clusterID, Doc: mustJSON(h)}); err != nil {
		return err
	}
	ev.Publish(server.ResourceKindClusterHealth, clusterID, server.Updated, clusterID)

	if o.Components != nil {
		comps := *o.Components
		comps.ClusterId, comps.ObservedAt = clusterID, &now
		comps.Components, comps.TalosNotRead = nonNil(comps.Components), nonNil(comps.TalosNotRead)
		if err := q.UpsertClusterComponents(ctx, store.ClusterDoc{ClusterID: clusterID, Doc: mustJSON(storedComponents{ClusterComponents: comps, Holds: o.Holds, Pinned: o.Pinned})}); err != nil {
			return err
		}
	}
	if o.Settings != nil {
		set := *o.Settings
		set.ClusterId, set.ObservedAt = clusterID, &now
		set.NotRead, set.Sections = nonNil(set.NotRead), nonNil(set.Sections)
		if err := q.UpsertClusterSettings(ctx, store.ClusterDoc{ClusterID: clusterID, Doc: mustJSON(storedSettings{ClusterSettings: set, Rewrite: o.Rewrite, Import: o.Import})}); err != nil {
			return err
		}
	}

	for _, ch := range o.Changes {
		ch.Id, ch.ClusterId = newID("ch"), clusterID
		if err := q.InsertChange(ctx, store.Change{ID: ch.Id, ClusterID: clusterID, ObservedAt: store.Micros(ch.ObservedAt), Doc: mustJSON(ch)}); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindChange, ch.Id, server.Created, clusterID)
	}
	if len(o.Changes) > 0 {
		gone, err := q.DeleteChangesBeyond(ctx, clusterID, MaxChangesKept)
		if err != nil {
			return err
		}
		for _, id := range gone {
			ev.Publish(server.ResourceKindChange, id, server.Deleted, clusterID)
		}
	}

	talos := make([]string, 0, len(versions))
	for v := range versions {
		talos = append(talos, v)
	}
	slices.Sort(talos)
	observed := server.ClusterObserved{ObservedAt: now, TalosVersions: talos, Health: h.Status, Machines: counts}
	if o.KubernetesVersion != "" {
		observed.KubernetesVersion = ptr(o.KubernetesVersion)
	}
	if len(o.KubernetesVersions) > 0 {
		observed.KubernetesVersions = &o.KubernetesVersions
	}
	if o.TalosAPIAccessOff {
		observed.TalosAPIAccessOff = ptr(true)
	}
	row := store.ClusterObserved{ClusterID: clusterID, LastSeenAt: sql.NullInt64{Int64: store.Micros(now), Valid: true},
		Observed: sql.NullString{String: mustJSON(observed), Valid: true}}
	var prevView *server.ClusterObserved
	if prev, err := q.GetClusterObserved(ctx, clusterID); err == nil {
		row.AgentVersion = prev.AgentVersion
		if prev.Observed.Valid {
			var b server.ClusterObserved
			if json.Unmarshal([]byte(prev.Observed.String), &b) == nil {
				prevView = &b
			}
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err := ringWentBack(ctx, q, ev, clusterID, prevView, &observed, slices.Collect(maps.Values(earlier)), reported, now); err != nil {
		return err
	}
	switch {
	case o.AgentVersion != "":
		row.AgentVersion = sql.NullString{String: o.AgentVersion, Valid: true}
	case o.AgentVersionSaid:
		row.AgentVersion = sql.NullString{}
	}
	if err := q.UpsertClusterObserved(ctx, row); err != nil {
		return err
	}
	// A view ends the agent's word that it cannot read the cluster.
	if err := q.DeleteClusterReadFailure(ctx, clusterID); err != nil {
		return err
	}
	if c.AttachmentState != string(server.AttachmentStateConnected) {
		c.AttachmentState = string(server.AttachmentStateConnected)
		if _, err := q.UpdateClusterAttachment(ctx, c); err != nil {
			return err
		}
	}
	ev.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
	return nil
}

// notListed gives the machines known before that a partial list leaves out,
// each as a machine that did not answer: what it is and when it was last
// seen. They are at most as many as a view holds, the last seen first, so
// that an agent that never sends a whole list does not make them grow
// without end; the others are taken as gone.
func notListed(known map[string]server.Machine, listed map[string]bool) []server.Machine {
	var out []server.Machine
	for id, m := range known {
		if !listed[id] {
			out = append(out, server.Machine{Id: id, ClusterId: m.ClusterId, Hostname: m.Hostname, Role: m.Role, Addresses: m.Addresses,
				Stage: server.MachineStageUnknown, Versions: m.Versions, LastSeenAt: m.LastSeenAt})
		}
	}
	slices.SortFunc(out, func(a, b server.Machine) int {
		return cmp.Or(b.LastSeenAt.Compare(a.LastSeenAt), cmp.Compare(a.Id, b.Id))
	})
	return out[:min(len(out), MaxViewMachines)]
}

// ---------------------------------------------------------------------------
// Machines

// machineFilter holds the filters of both machine lists. Its fields are
// exported so that it has a JSON form for the cursor signature.
type machineFilter struct {
	Sort         *server.MachineFiltersSort         `json:"sort,omitempty"`
	Hostname     *server.MachineFiltersHostname     `json:"hostname,omitempty"`
	Role         *server.MachineFiltersRole         `json:"role,omitempty"`
	Stage        *server.MachineFiltersStage        `json:"stage,omitempty"`
	Ready        *server.MachineFiltersReady        `json:"ready,omitempty"`
	TalosVersion *server.MachineFiltersTalosVersion `json:"talosVersion,omitempty"`
	ClusterID    *[]string                          `json:"clusterId,omitempty"`
	Q            *string                            `json:"q,omitempty"`
	// Scope keeps the cursors of the fleet-wide list and of a cluster's
	// list apart.
	Scope string `json:"scope"`
}

var machineSorts = map[server.MachineSort]sortSpec[server.Machine]{
	server.Hostname:        {key: func(m server.Machine) string { return m.Hostname }},
	server.MinusHostname:   {key: func(m server.Machine) string { return m.Hostname }, desc: true},
	server.LastSeenAt:      {key: func(m server.Machine) string { return timeKey(m.LastSeenAt) }},
	server.MinusLastSeenAt: {key: func(m server.Machine) string { return timeKey(m.LastSeenAt) }, desc: true},
}

// listMachines filters, sorts and pages machine rows the caller may see.
//
// names are the names of the clusters by id, for the search; read only when
// the filter has one.
func listMachines(ctx context.Context, rows []store.Machine, names map[string]string, f machineFilter, after *string, size *int32) ([]server.Machine, *string, error, error) {
	if f.Sort == nil {
		f.Sort = ptr(server.Hostname)
	}
	words := search.Parse(f.Q)
	var items []server.Machine
	for _, row := range rows {
		if !canSee(ctx, row.ClusterID) {
			continue
		}
		var m server.Machine
		if err := json.Unmarshal([]byte(row.Doc), &m); err != nil {
			return nil, nil, nil, fmt.Errorf("machine %s: %w", row.ID, err)
		}
		if !anyOf(f.ClusterID, m.ClusterId) || !anyOf(f.Hostname, m.Hostname) || !anyOf(f.Role, m.Role) ||
			!anyOf(f.Stage, m.Stage) || !anyOf(f.TalosVersion, m.Versions.Talos) ||
			(f.Ready != nil && *f.Ready != m.Ready) || !words.Match(search.Machine(m, names[m.ClusterId])...) {
			continue
		}
		items = append(items, m)
	}
	page, next, err := paginate(items, func(m server.Machine) string { return m.Id }, machineSorts[server.MachineSort(*f.Sort)], signature(f), after, size)
	return nonNil(page), next, err, nil
}

// ListClusterMachines lists the machines of one cluster.
func (s *Server) ListClusterMachines(ctx context.Context, req server.ListClusterMachinesRequestObject) (server.ListClusterMachinesResponseObject, error) {
	var rows []store.Machine
	var names map[string]string
	found := false
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if rows, err = q.ListClusterMachines(ctx, req.ClusterId); err != nil {
			return err
		}
		names, err = clusterNamesFor(ctx, q, req.Params.Q)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListClusterMachines404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	f := machineFilter{
		Sort: p.Sort, Hostname: p.Hostname, Role: p.Role, Stage: p.Stage, Ready: p.Ready,
		TalosVersion: p.TalosVersion, ClusterID: &[]string{req.ClusterId}, Q: p.Q, Scope: "cluster",
	}
	page, next, bad, err := listMachines(ctx, rows, names, f, p.Cursor, p.PageSize)
	if err != nil {
		return nil, err
	}
	if bad != nil {
		return server.ListClusterMachines400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListClusterMachines200JSONResponse{Items: page, NextCursor: next}, nil
}

// ListMachines lists the machines of every cluster the caller may see.
func (s *Server) ListMachines(ctx context.Context, req server.ListMachinesRequestObject) (server.ListMachinesResponseObject, error) {
	var rows []store.Machine
	var names map[string]string
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if rows, err = q.ListMachines(ctx); err != nil {
			return err
		}
		names, err = clusterNamesFor(ctx, q, req.Params.Q)
		return err
	}); err != nil {
		return nil, err
	}
	p := req.Params
	f := machineFilter{
		Sort: p.Sort, Hostname: p.Hostname, Role: p.Role, Stage: p.Stage, Ready: p.Ready,
		TalosVersion: p.TalosVersion, ClusterID: p.ClusterId, Q: p.Q, Scope: "fleet",
	}
	page, next, bad, err := listMachines(ctx, rows, names, f, p.Cursor, p.PageSize)
	if err != nil {
		return nil, err
	}
	if bad != nil {
		return server.ListMachines400ApplicationProblemPlusJSONResponse(problem(400, bad.Error())), nil
	}
	return server.ListMachines200JSONResponse{Items: page, NextCursor: next}, nil
}

// GetMachine reads one machine. A machine of a cluster the caller may not
// see is answered like one that is not there.
func (s *Server) GetMachine(ctx context.Context, req server.GetMachineRequestObject) (resp server.GetMachineResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetMachine(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !canSee(ctx, row.ClusterID)) {
			resp = server.GetMachine404ApplicationProblemPlusJSONResponse(problem(404, "no such machine"))
			return nil
		}
		if err != nil {
			return err
		}
		var m server.Machine
		if err := json.Unmarshal([]byte(row.Doc), &m); err != nil {
			return fmt.Errorf("machine %s: %w", row.ID, err)
		}
		resp = server.GetMachine200JSONResponse(m)
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// Changes

var changeSorts = map[server.ChangeSort]sortSpec[server.Change]{
	server.ObservedAt:      {key: func(c server.Change) string { return timeKey(c.ObservedAt) }},
	server.MinusObservedAt: {key: func(c server.Change) string { return timeKey(c.ObservedAt) }, desc: true},
}

// ListChanges lists observed changes of the clusters the caller may see.
func (s *Server) ListChanges(ctx context.Context, req server.ListChangesRequestObject) (server.ListChangesResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.MinusObservedAt)
	}
	top, err := newChangeTop(changeSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListChanges400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	words := search.Parse(p.Q)
	err = s.store.Read(ctx, func(q store.Queries) error {
		clusters, err := q.ListClusters(ctx)
		if err != nil {
			return err
		}
		for _, cl := range clusters {
			if !canSee(ctx, cl.ID) || !anyOf(p.ClusterId, cl.ID) {
				continue
			}
			if err := eachChange(ctx, q, cl.ID, top.from, top.past, func(c server.Change) {
				// Rows written before the hub took the link's clock in UTC keep
				// the host's offset: they are returned in UTC as every other time.
				c.ObservedAt = c.ObservedAt.UTC()
				machine := ""
				if c.MachineId != nil {
					machine = *c.MachineId
				}
				if !anyOf(p.Kind, c.Kind) || !inWindow(c.ObservedAt, p.Since, p.Until) ||
					(p.MachineId != nil && len(*p.MachineId) > 0 && !slices.Contains(*p.MachineId, machine)) ||
					(p.PathPrefix != nil && !strings.HasPrefix(c.Path, *p.PathPrefix)) ||
					!words.Match(search.Change(c, cl.Name)...) {
					return
				}
				top.add(c)
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(top.items, func(c server.Change) string { return c.Id }, changeSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListChanges400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListChanges200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetChange reads one change. A change of a cluster the caller may not see
// is answered like one that is not there.
func (s *Server) GetChange(ctx context.Context, req server.GetChangeRequestObject) (resp server.GetChangeResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetChange(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !canSee(ctx, row.ClusterID)) {
			resp = server.GetChange404ApplicationProblemPlusJSONResponse(problem(404, "no such change"))
			return nil
		}
		if err != nil {
			return err
		}
		var c server.Change
		if err := json.Unmarshal([]byte(row.Doc), &c); err != nil {
			return fmt.Errorf("change %s: %w", row.ID, err)
		}
		c.ObservedAt = c.ObservedAt.UTC()
		resp = server.GetChange200JSONResponse(c)
		return nil
	})
	return resp, err
}

// recordMembership records the machines that joined (came) or left (went)
// the cluster since its report before: a change of the cluster's machines
// each, and a notification for a control plane, and for a machine that
// joined on a Talos older than that of every other machine the report
// lists. Each is the hub's own record; the change carries the machine's
// host name, role and Talos version then, as the machine read gave them.
func recordMembership(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, came, went, reported []server.Machine, now time.Time) error {
	record := func(m server.Machine, event server.MembershipEvent, kind server.ChangeKind, older bool) error {
		mem := server.MachineMembership{Event: event, Hostname: m.Hostname, Role: m.Role}
		if m.Versions.Talos != "" {
			mem.Talos = ptr(m.Versions.Talos)
		}
		if older {
			mem.OlderTalos = ptr(true)
		}
		ch := server.Change{Id: newID("ch"), ClusterId: clusterID, MachineId: ptr(m.Id), ObservedAt: now, Kind: kind, Membership: &mem}
		if err := q.InsertChange(ctx, store.Change{ID: ch.Id, ClusterID: clusterID, ObservedAt: store.Micros(now), Doc: mustJSON(ch)}); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindChange, ch.Id, server.Created, clusterID)
		bell := ""
		switch {
		case m.Role == server.Controlplane && event == server.MembershipJoined:
			bell = store.NotificationControlPlaneJoined
		case m.Role == server.Controlplane:
			bell = store.NotificationControlPlaneLeft
		case older:
			bell = store.NotificationJoinedOnOlderTalos
		}
		if bell == "" {
			return nil
		}
		return notify(ctx, q, ev, store.Notification{Key: membershipKey(bell, clusterID, m.Id, now), At: store.Micros(now), ClusterID: clusterID, Kind: bell})
	}
	for _, m := range came {
		if err := record(m, server.MembershipJoined, server.Added, olderTalos(m, reported)); err != nil {
			return err
		}
	}
	for _, m := range went {
		if err := record(m, server.MembershipLeft, server.Removed, false); err != nil {
			return err
		}
	}
	if len(came)+len(went) == 0 {
		return nil
	}
	gone, err := q.DeleteChangesBeyond(ctx, clusterID, MaxChangesKept)
	if err != nil {
		return err
	}
	for _, id := range gone {
		ev.Publish(server.ResourceKindChange, id, server.Deleted, clusterID)
	}
	return nil
}

// olderTalos says whether m runs a Talos older than that of every other
// machine of the report whose version was read, there being one.
func olderTalos(m server.Machine, reported []server.Machine) bool {
	if !semver.IsValid(m.Versions.Talos) {
		return false
	}
	others := 0
	for _, o := range reported {
		if o.Id == m.Id || !semver.IsValid(o.Versions.Talos) {
			continue
		}
		if semver.Compare(m.Versions.Talos, o.Versions.Talos) >= 0 {
			return false
		}
		others++
	}
	return others > 0
}

// membershipKey is one machine joining or leaving in one report.
func membershipKey(kind, clusterID, machineID string, now time.Time) string {
	return kind + "/" + clusterID + "/" + machineID + "/" + strconv.FormatInt(store.Micros(now), 10)
}

// ringWentBack rings the bell for each kind in which the cluster is behind
// the hub's last finished upgrade in this view and was not in the view
// before (against the same upgrade request): once per kind and report in
// which it first appears. had and has are the machines of the two views.
func ringWentBack(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, before, now *server.ClusterObserved, had, has []server.Machine, at time.Time) error {
	requests, err := q.ListUpgradeRequests(ctx, clusterID)
	if err != nil {
		return err
	}
	was := map[server.UpgradeKind]string{}
	for _, b := range readSince(behindOf(before, requests), had) {
		was[b.Kind] = b.RequestId
	}
	for _, b := range readSince(behindOf(now, requests), has) {
		if was[b.Kind] == b.RequestId {
			continue
		}
		key := store.NotificationWentBack + "/" + clusterID + "/" + string(b.Kind) + "/" + b.RequestId + "/" + strconv.FormatInt(store.Micros(at), 10)
		if err := notify(ctx, q, ev, store.Notification{Key: key, At: store.Micros(at), ClusterID: clusterID, Kind: store.NotificationWentBack,
			UpgradeRequestID: sql.NullString{String: b.RequestId, Valid: true}}); err != nil {
			return err
		}
	}
	return nil
}
