package memory

import (
	"errors"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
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
	if !ok || *r.IntentVersion != in.Version || textOf(in) == "" {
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
	tag := ""
	if r.TalosVersion != nil {
		tag = *r.TalosVersion
	}
	ordered, err := s.checkReport(in, m.Id, tag, r.Paths)
	if err != nil {
		return err
	}
	r.Paths = ordered
	// Made against the version held, so against its digest, as the hub keeps it.
	r.IntentDigest = in.Digest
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
	// An intent without a text of its own is not compared, as on the hub.
	if !ok || !reported || textOf(in) == "" {
		return intent.NotCompared(m)
	}
	kept := r
	cur := &intent.Current{Version: in.Version, Digest: *in.Digest, Patches: textOf(in), Whole: in.Form == server.IntentFormWhole}
	if !cur.Whole {
		cur.Refused = !intent.Serves(textOf(in))
	} else {
		layers, _ := s.setLayers(in.ClusterId)
		for _, l := range layers {
			cur.Layers = append(cur.Layers, l.Patches)
		}
		cur.Judge()
	}
	return intent.ReportOf(m, cur, &kept)
}

// counted fills the counts of each path from the reports against the
// current version; every other machine stays not compared.
func (s *Server) counted(in *server.ClusterIntent, sums []server.IntentPathSummary) []server.IntentPathSummary {
	for _, m := range s.clusterMachines(in.ClusterId) {
		r := s.reportOf(m)
		if r.Comparison != server.Current {
			continue
		}
		for i := range sums {
			sum := &sums[i]
			if sum.Refused != nil {
				continue
			}
			for _, e := range r.Paths {
				if e.Document != sum.Document || e.Path != sum.Path {
					continue
				}
				sum.NotCompared--
				switch e.State {
				case server.IntentMatches:
					sum.Matches++
				case server.IntentDiffers:
					sum.Differs++
				case server.IntentAbsent:
					sum.Absent++
				case server.IntentInvalid:
					sum.Invalid++
				}
				break
			}
		}
	}
	return sums
}

// ErrIntentChanged answers a report against another version than the
// intent's current one, or of a cluster without one: nothing is kept.
var ErrIntentChanged = errors.New("the intent is not of the version reported")

// checkReport holds a report's entries as the hub holds them: against the
// text alone while the cluster has no layer, and otherwise against the text
// and the layers, each path under the last part that reaches the machine
// and names it.
func (s *Server) checkReport(in *server.ClusterIntent, machineID, tag string, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	layers, machine := s.setLayers(in.ClusterId)
	if in.Form == server.IntentFormWhole {
		// Only what does not match, with the role layers that reach the
		// machine; here no label layer does.
		parts := []intent.WholePart{{Text: textOf(in)}}
		for _, l := range layers {
			parts = append(parts, intent.WholePart{ID: l.ID, Text: l.Patches, Machine: machine[l.ID], ForMachine: machine[l.ID] != ""})
		}
		var named []server.IntentPathResult
		for _, e := range entries {
			if e.State != server.IntentMatches {
				named = append(named, e)
			}
		}
		var machines []server.Machine
		for _, m := range s.machines {
			if m.ClusterId == in.ClusterId {
				machines = append(machines, *m)
			}
		}
		return intent.CheckWholeReport(parts, machineID, intent.RoleReached(layers, machines, *s.machines[machineID]), named, true)
	}
	if len(layers) == 0 {
		return intent.CheckReport(textOf(in), tag, entries)
	}
	var sources []intent.Source
	if text := textOf(in); text != "" {
		p, err := intent.SetPaths(text)
		if err != nil {
			return nil, err
		}
		sources = append(sources, intent.Source{Paths: p})
	}
	for _, l := range layers {
		p, err := intent.SetPaths(l.Patches)
		if err != nil {
			return nil, err
		}
		sources = append(sources, intent.Source{ID: l.ID, Paths: p, Machine: machine[l.ID], ForMachine: machine[l.ID] != ""})
	}
	return intent.CheckSetReport(sources, machineID, tag, entries)
}

// withIntentCounts sets observed.intent as the hub does: the cluster's
// machines counted by their worst path against the current intent.
func (s *Server) withIntentCounts(c *server.Cluster) {
	if c.Observed == nil {
		return
	}
	// As on the hub: an intent without a text of its own counts nothing.
	if in, ok := s.intents[c.Id]; !ok || textOf(in) == "" {
		return
	}
	var reports []server.IntentReport
	for _, m := range s.clusterMachines(c.Id) {
		reports = append(reports, s.reportOf(m))
	}
	in := s.intents[c.Id]
	cur := &intent.Current{Whole: in.Form == server.IntentFormWhole}
	if in.MachineIds != nil {
		cur.Covers = *in.MachineIds
	}
	c.Observed.Intent = intent.NodeCounts(reports, cur, s.now())
}
