package memory

import (
	"errors"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// ReportIntent records how one machine stands against its cluster's
// intent, as the agent reports it: the in-memory stand-in for the agent's
// report, as Observe is for its snapshot. The report names the version it
// was made against; the hub's views judge it against the intent as it is
// when they are read (current or outdated). The digest is the held
// version's, whatever r says; the ids and host name are the machine's. A
// report whose comparison is none says that the agent could not compare
// the machine: the kept report goes, as the hub does. A report against the
// current version is held to the intent's paths as the hub holds it; one
// against another version keeps nothing and answers ErrIntentChanged.
func (s *Server) ReportIntent(machineID string, r server.IntentReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	m, ok := s.machines[machineID]
	if !ok {
		return errors.New("no such machine")
	}
	if r.IntentVersion == nil || r.ReportedAt == nil {
		return errors.New("a report names the version it was made against and when")
	}
	in, ok := s.intents[m.ClusterId]
	if !ok || *r.IntentVersion != in.Version || intent.OldForm(in) || s.none(in) {
		// As the hub: a report against another version than the one held
		// keeps nothing. An outdated report is one the intent was saved
		// after.
		return ErrIntentChanged
	}
	if r.Comparison == server.None {
		delete(s.intentReports[m.ClusterId], m.Id)
		if r.NotCompared != nil {
			if s.intentReports[m.ClusterId] == nil {
				s.intentReports[m.ClusterId] = map[string]server.IntentReport{}
			}
			s.intentReports[m.ClusterId][m.Id] = server.IntentReport{Comparison: server.None, IntentVersion: r.IntentVersion, NotCompared: r.NotCompared}
		}
		return nil
	}
	ordered, err := s.checkReport(in, m.Id, r.Paths)
	if err != nil {
		return err
	}
	r.Paths = ordered
	// Made against the version held, so against its digest, as the hub keeps it.
	r.IntentDigest = in.Digest
	if r.IntentDigest == nil {
		r.IntentDigest = ptr("") // an intent of targeted layers alone has no text of its own
	}
	r.MachineId, r.ClusterId, r.Hostname = m.Id, m.ClusterId, m.Hostname
	r.Paths = slices.Clone(r.Paths)
	// The times are the hub's to keep, never the caller's; the stand-in
	// keeps none.
	for i := range r.Paths {
		r.Paths[i].Since = nil
	}
	if s.intentReports[m.ClusterId] == nil {
		s.intentReports[m.ClusterId] = map[string]server.IntentReport{}
	}
	s.intentReports[m.ClusterId][m.Id] = r
	return nil
}

// reportOf is a machine's report as the views show it: not compared when
// the cluster has no intent or the machine no report, outdated when the
// report was made against another version, as the hub's views do it: no
// report stands against a text this hub refuses, and an outdated one shows
// no states.
func (s *Server) reportOf(m server.Machine) server.IntentReport {
	in, ok := s.intents[m.ClusterId]
	r, reported := s.intentReports[m.ClusterId][m.Id]
	if !ok || !reported || s.none(in) {
		return intent.NotCompared(m)
	}
	kept := r
	cur := s.current(in)
	cur.Judge()
	return intent.ReportOf(m, cur, &kept)
}

// current is an intent as the views of its reports hold it.
func (s *Server) current(in *server.ClusterIntent) *intent.Current {
	cur := &intent.Current{Version: in.Version, Patches: textOf(in), OldForm: intent.OldFormOf(storedForm(in.OldForm)), Covers: listOf(in.MachineIds)}
	if in.Digest != nil {
		cur.Digest = *in.Digest
	}
	layers, _ := s.setLayers(in.ClusterId)
	for _, l := range layers {
		cur.Layers = append(cur.Layers, l.Patches)
	}
	return cur
}

// ErrIntentChanged answers a report against another version than the
// intent's current one, or of a cluster without one: nothing is kept.
var ErrIntentChanged = errors.New("the intent is not of the version reported")

// checkReport holds a report's entries as the hub holds them, to the parts
// that reach the machine: only what does not match, with the role layers
// that reach the machine; here no label layer does.
func (s *Server) checkReport(in *server.ClusterIntent, machineID string, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	layers, machine := s.setLayers(in.ClusterId)
	parts := []intent.SetPart{{Text: textOf(in)}}
	for _, l := range layers {
		parts = append(parts, intent.SetPart{ID: l.ID, Text: l.Patches, Machine: machine[l.ID], ForMachine: machine[l.ID] != ""})
	}
	var named []server.IntentPathResult
	for _, e := range entries {
		if e.State != server.IntentMatches {
			named = append(named, e)
		}
	}
	return intent.CheckSettingsReport(parts, machineID, intent.RoleReached(layers, s.clusterMachines(in.ClusterId), *s.machines[machineID]), named, true)
}

// withLead sets who leads the cluster's configuration.
func (s *Server) withLead(c *server.Cluster) {
	c.LeadBy = server.LeadByHub
	if l := s.leadOf(c.Id); l.By == server.LeadByExternal && l.State == server.LeadActive {
		c.LeadBy = server.LeadByExternal
	}
}

// withIntentCounts sets who leads, the upgrades the description asks for,
// whether the agent's form has to move,
// and observed.intent as the hub does: the cluster's
// machines counted by their worst path against the current intent.
func (s *Server) withIntentCounts(c *server.Cluster) {
	s.withLead(c)
	if c.Observed == nil {
		return
	}
	// This server's agents run in a Kubernetes Deployment; a detached
	// cluster has none.
	if c.Attachment.State != server.AttachmentStateDetached && upgradetargets.RunsContainerLine(c.Observed.TalosVersions, false) {
		c.Observed.AgentFormMove = ptr(true)
	}
	if d, ok := s.descriptions[c.Id]; ok {
		v := describe.Versions{Talos: d.Versions.Talos, Kubernetes: d.Versions.Kubernetes}
		if asked := intent.RequestedUpgrades(v, c.Observed, d.File, d.SavedAt); len(asked) > 0 {
			c.Observed.RequestedUpgrades = &asked
		}
	}
	in, ok := s.intents[c.Id]
	if !ok || s.none(in) {
		return
	}
	var reports []server.IntentReport
	for _, m := range s.clusterMachines(c.Id) {
		reports = append(reports, s.reportOf(m))
	}
	c.Observed.Intent = intent.NodeCounts(reports, s.current(in), s.now())
}
