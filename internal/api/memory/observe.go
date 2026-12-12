package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// The agent link does not exist yet. UseJoinToken and Observe stand in for
// it: they are what the agent gateway will call, and the conformance tests
// call them directly.

// ErrJoinTokenRefused is returned for a join token that is unknown, used,
// expired or revoked, or whose cluster is gone. They are not told apart, so
// that the answer says nothing about a token the caller does not hold.
var ErrJoinTokenRefused = errors.New("join token refused")

// UseJoinToken spends a join token once and attaches its cluster. It returns
// the cluster id. Deleting a cluster removes its join tokens (DeleteCluster),
// and a token whose cluster is not there is refused here as well, without
// being spent: neither check relies on the other.
func (s *Server) UseJoinToken(secret string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hash := secretHash(secret)
	for _, t := range s.joinTokens {
		if t.hash != hash {
			continue
		}
		now := s.now()
		if t.State != server.Active || !now.Before(t.ExpiresAt) {
			return "", ErrJoinTokenRefused
		}
		c, ok := s.clusters[t.ClusterId]
		if !ok {
			return "", ErrJoinTokenRefused
		}
		t.State, t.UsedAt = server.Used, &now
		c.Attachment.State = server.AttachmentStateConnected
		if c.Attachment.AttachedAt == nil {
			c.Attachment.AttachedAt = &now
		}
		c.Attachment.LastSeenAt = &now
		s.events.publish(server.ResourceKindJoinToken, t.Id, server.Updated, t.ClusterId)
		s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
		return c.Id, nil
	}
	return "", ErrJoinTokenRefused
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
	AgentVersion      string
	KubernetesVersion string
	// KubernetesVersions are every API server\'s and kubelet\'s version.
	KubernetesVersions []string
	Machines           []ObservedMachine
	Health             server.ClusterHealth
	Changes            []server.Change
	// Components are the system components; nil keeps what was known.
	Components *server.ClusterComponents
	// Settings are the cluster's settings; nil keeps what was known.
	Settings *server.ClusterSettings
	// Rewrite are the facts a rewrite of the intent's text decides on, as
	// the hub draws them from the same report; kept with the settings, and
	// only with them (nil with settings keeps none).
	Rewrite *intent.RewriteFacts
	// Import are what an import of the configuration is made from, as the
	// hub draws them from the same report; kept with the settings, and only
	// with them.
	Import *intent.ImportFacts
}

// Observe takes a full report of the agent of a cluster: it replaces what is
// known of the cluster's machines and health, and adds the
// changes.
func (s *Server) Observe(clusterID string, o Observation) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	if c.Attachment.State == server.AttachmentStatePending {
		return errors.New("cluster " + clusterID + " has no agent yet")
	}
	now := s.now()

	seen := map[string]bool{}
	versions := map[string]bool{}
	counts := server.MachineCounts{}
	for _, om := range o.Machines {
		m := clone(om.Machine)
		m.Id, m.ClusterId = MachineID(clusterID, om.UID), clusterID
		action := server.Updated
		if _, ok := s.machines[m.Id]; !ok {
			action = server.Created
		}
		s.machines[m.Id] = &m
		seen[m.Id] = true
		versions[m.Versions.Talos] = true
		counts.Total++
		if m.Role == server.Controlplane {
			counts.ControlPlane++
		} else {
			counts.Worker++
		}
		if m.Ready {
			counts.Ready++
		}
		s.events.publish(server.ResourceKindMachine, m.Id, action, clusterID)
	}
	for id, m := range s.machines {
		if m.ClusterId == clusterID && !seen[id] {
			delete(s.machines, id)
			delete(s.intentReports, id)
			s.events.publish(server.ResourceKindMachine, id, server.Deleted, clusterID)
		}
	}

	h := clone(o.Health)
	h.ClusterId, h.ObservedAt = clusterID, &now
	if h.Conditions == nil {
		h.Conditions = []server.HealthCondition{}
	}
	if h.EtcdMembers == nil {
		h.EtcdMembers = []server.EtcdMember{}
	}
	s.health[clusterID] = &h
	s.events.publish(server.ResourceKindClusterHealth, clusterID, server.Updated, clusterID)

	if o.Components != nil {
		comps := clone(*o.Components)
		comps.ClusterId, comps.ObservedAt = clusterID, &now
		if comps.Components == nil {
			comps.Components = []server.Component{}
		}
		if comps.TalosNotRead == nil {
			comps.TalosNotRead = []server.TalosComponentPart{}
		}
		s.components[clusterID] = &comps
	}
	if o.Settings != nil {
		set := clone(*o.Settings)
		set.ClusterId, set.ObservedAt = clusterID, &now
		if set.NotRead == nil {
			set.NotRead = []string{}
		}
		if set.Sections == nil {
			set.Sections = []server.SettingsSection{}
		}
		s.settings[clusterID] = &set
		if o.Rewrite != nil {
			f := clone(*o.Rewrite)
			s.rewrite[clusterID] = &f
		} else {
			delete(s.rewrite, clusterID)
		}
		if o.Import != nil {
			f := clone(*o.Import)
			s.imports[clusterID] = &f
		} else {
			delete(s.imports, clusterID)
		}
	}

	for _, ch := range o.Changes {
		ch := clone(ch)
		ch.Id, ch.ClusterId = s.nextID("ch"), clusterID
		s.changes[ch.Id] = &ch
		s.events.publish(server.ResourceKindChange, ch.Id, server.Created, clusterID)
	}

	talos := make([]string, 0, len(versions))
	for v := range versions {
		talos = append(talos, v)
	}
	slices.Sort(talos)
	observed := &server.ClusterObserved{
		ObservedAt:    now,
		TalosVersions: talos,
		Health:        h.Status,
		Machines:      counts,
	}
	if o.KubernetesVersion != "" {
		observed.KubernetesVersion = ptr(o.KubernetesVersion)
	}
	if len(o.KubernetesVersions) > 0 {
		observed.KubernetesVersions = &o.KubernetesVersions
	}
	c.Observed = observed
	c.Attachment.State = server.AttachmentStateConnected
	c.Attachment.LastSeenAt = &now
	if o.AgentVersion != "" {
		c.Attachment.AgentVersion = ptr(o.AgentVersion)
	}
	s.events.publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
	return nil
}

// forgetObserved drops the machines of a cluster.
func (s *Server) forgetObserved(clusterID string) {
	for id, m := range s.machines {
		if m.ClusterId == clusterID {
			delete(s.machines, id)
			delete(s.intentReports, id)
		}
	}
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

func (s *Server) listMachines(f machineFilter, after *string, size *int32) ([]server.Machine, *string, error) {
	if f.Sort == nil {
		f.Sort = ptr(server.Hostname)
	}
	var items []server.Machine
	words := search.Parse(f.Q)
	for _, m := range s.machines {
		if !anyOf(f.ClusterID, m.ClusterId) || !anyOf(f.Hostname, m.Hostname) || !anyOf(f.Role, m.Role) ||
			!anyOf(f.Stage, m.Stage) || !anyOf(f.TalosVersion, m.Versions.Talos) ||
			(f.Ready != nil && *f.Ready != m.Ready) || !words.Match(search.Machine(*m, s.clusterName(m.ClusterId))...) {
			continue
		}
		items = append(items, clone(*m))
	}
	page, next, err := paginate(items, func(m server.Machine) string { return m.Id }, machineSorts[server.MachineSort(*f.Sort)], signature(f), after, size)
	return nonNil(page), next, err
}

// ListMachines lists the machines of every cluster.
func (s *Server) ListMachines(_ context.Context, req server.ListMachinesRequestObject) (server.ListMachinesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	f := machineFilter{
		Sort: p.Sort, Hostname: p.Hostname, Role: p.Role, Stage: p.Stage, Ready: p.Ready,
		TalosVersion: p.TalosVersion, ClusterID: p.ClusterId, Q: p.Q, Scope: "fleet",
	}
	page, next, err := s.listMachines(f, p.Cursor, p.PageSize)
	if err != nil {
		return server.ListMachines400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListMachines200JSONResponse{Items: page, NextCursor: next}, nil
}

// GetMachine reads one machine.
func (s *Server) GetMachine(_ context.Context, req server.GetMachineRequestObject) (server.GetMachineResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	m, ok := s.machines[req.Id]
	if !ok {
		return server.GetMachine404ApplicationProblemPlusJSONResponse(problem(404, "no such machine")), nil
	}
	return server.GetMachine200JSONResponse(clone(*m)), nil
}

// clusterName is the name of a cluster by id, "" when there is none.
func (s *Server) clusterName(id string) string {
	if c := s.clusters[id]; c != nil {
		return c.Name
	}
	return ""
}

// ---------------------------------------------------------------------------
// Changes

var changeSorts = map[server.ChangeSort]sortSpec[server.Change]{
	server.ObservedAt:      {key: func(c server.Change) string { return timeKey(c.ObservedAt) }},
	server.MinusObservedAt: {key: func(c server.Change) string { return timeKey(c.ObservedAt) }, desc: true},
}

// ListChanges lists observed changes.
func (s *Server) ListChanges(_ context.Context, req server.ListChangesRequestObject) (server.ListChangesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.MinusObservedAt)
	}
	var items []server.Change
	words := search.Parse(p.Q)
	for _, c := range s.changes {
		machine := ""
		if c.MachineId != nil {
			machine = *c.MachineId
		}
		if !anyOf(p.ClusterId, c.ClusterId) || !anyOf(p.Kind, c.Kind) || !inWindow(c.ObservedAt, p.Since, p.Until) ||
			(p.MachineId != nil && len(*p.MachineId) > 0 && !slices.Contains(*p.MachineId, machine)) ||
			(p.PathPrefix != nil && !strings.HasPrefix(c.Path, *p.PathPrefix)) ||
			!words.Match(search.Change(*c, s.clusterName(c.ClusterId))...) {
			continue
		}
		items = append(items, clone(*c))
	}
	page, next, err := paginate(items, func(c server.Change) string { return c.Id }, changeSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListChanges400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListChanges200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetChange reads one change.
func (s *Server) GetChange(_ context.Context, req server.GetChangeRequestObject) (server.GetChangeResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.changes[req.Id]
	if !ok {
		return server.GetChange404ApplicationProblemPlusJSONResponse(problem(404, "no such change")), nil
	}
	return server.GetChange200JSONResponse(clone(*c)), nil
}

// SetAttachmentState puts a cluster whose agent has joined in a state the
// agent link gives it: detached after the agent's goodbye, disconnected or
// stale after it stopped reporting. For tests and the development server,
// which have no agent link.
func (s *Server) SetAttachmentState(clusterID string, state server.AttachmentState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	if c.Attachment.State == server.AttachmentStatePending || state == server.AttachmentStatePending {
		return errors.New("cluster " + clusterID + ": no agent has joined, or pending asked for")
	}
	was := c.Attachment.State
	c.Attachment.State = state
	s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
	// The bell, as the hub records it.
	switch {
	case state == server.AttachmentStateDetached && was != state:
		s.notify(c.Id, server.NotificationGoodbye, nil, nil)
	case state == server.AttachmentStateDisconnected && (was == server.AttachmentStateConnected || was == server.AttachmentStateStale):
		s.notify(c.Id, server.NotificationDisconnected, nil, nil)
	case was == server.AttachmentStateDisconnected && (state == server.AttachmentStateConnected || state == server.AttachmentStateStale):
		s.notify(c.Id, server.NotificationReconnected, nil, nil)
	}
	return nil
}
