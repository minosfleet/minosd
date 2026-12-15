package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
)

// The differences of an import's read are the hub's own comparison of each
// machine's read with what the intent's current version renders for it
// (with the label layers its current comparison said reached it: the hub
// cannot see labels), with the values on both sides. The values are the
// read's and the intent's: nothing more leaves the cluster, and only those
// who read the import read them. Machines that differ alike at a path are
// one entry, so that a change made on every machine reads once.

// maxDifferences bounds the list, maxDifferenceValue each value and
// maxDifferenceValues the values of one answer together: past it, an
// entry's values are left out as an overlong one's are.
var (
	maxDifferences      = 1000
	maxDifferenceValue  = 64 << 10
	maxDifferenceValues = 8 << 20
)

// GetConfigImportDifferences reads the differences of an import's read
// against the intent's current version.
func (s *Server) GetConfigImportDifferences(ctx context.Context, req server.GetConfigImportDifferencesRequestObject) (server.GetConfigImportDifferencesResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.GetConfigImportDifferences403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster read the differences of an import")), nil
	}
	var (
		found, importFound, hasIntent bool
		row                           store.ConfigImport
		conflict                      *server.ConfigImportProblem
		set                           intentSet
		reports                       []store.IntentReport
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if row, importFound, conflict, err = s.readyImport(ctx, q, req.ClusterId, req.Id); err != nil || !importFound || conflict != nil {
			return err
		}
		if set, hasIntent, err = readIntentSet(ctx, q, req.ClusterId); err != nil || !hasIntent {
			return err
		}
		reports, err = q.ListIntentReports(ctx, req.ClusterId)
		return err
	})
	notWhole := func(detail string, why server.ConfigImportConflict) server.GetConfigImportDifferencesResponseObject {
		return server.GetConfigImportDifferences409ApplicationProblemPlusJSONResponse(configImportProblem(detail, why))
	}
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.GetConfigImportDifferences404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !importFound:
		return server.GetConfigImportDifferences404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	case conflict != nil:
		return server.GetConfigImportDifferences409ApplicationProblemPlusJSONResponse(*conflict), nil
	case !hasIntent || !isWhole(&set.ClusterIntent):
		return notWhole("the cluster's intent is not of the whole form: save the import instead", server.ConfigImportConflictNotWhole), nil
	}
	// Judged after the read's transaction, as a save judges a text.
	if checkTextAs(server.IntentFormWhole, set.Patches) != nil {
		return notWhole("the intent's text is one this hub refuses; save it again", server.ConfigImportConflictNotPreviewed), nil
	}
	for _, l := range set.kept {
		if checkLayerAs(server.IntentFormWhole, l.Patches) != nil {
			return notWhole("layer "+l.ID+" holds a text this hub refuses; save it again", server.ConfigImportConflictNotPreviewed), nil
		}
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return nil, fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	parts, err := set.wholeParts()
	if err != nil {
		return nil, err
	}
	byMachine := map[string]store.IntentReport{}
	for _, r := range reports {
		byMachine[r.MachineID] = r
	}
	covered := coveredMachines(set.MachineIds)
	out := server.ConfigImportDifferences{ImportId: row.ID, IntentVersion: set.Version, ReadAt: store.Time(row.ReadAt.Int64),
		Differences: []server.ConfigImportDifference{}, NotCovered: []string{}, NotRead: []string{}, NotCompared: []string{}}
	read := map[string]bool{}
	type key struct {
		doc, path, state, layer, hub, cluster, clusterAt string
	}
	at := map[key]int{}
	left := map[key]bool{}
	given := 0
	now := s.now()
	for _, m := range reading.Machines {
		read[m.ID] = true
		if !slices.Contains(covered, m.ID) {
			out.NotCovered = append(out.NotCovered, m.ID)
			continue
		}
		report, has := byMachine[m.ID]
		reached, ok := currentReached(report, has, req.ClusterId, set, now)
		if !ok || report.UnnamedExtra > 0 {
			out.NotCompared = append(out.NotCompared, m.ID)
			continue
		}
		layers, err := intent.ReachedLayers(parts, m.ID, reached)
		if err != nil {
			out.NotCompared = append(out.NotCompared, m.ID)
			continue
		}
		// A machine the hub cannot render or compare is named with those
		// not compared; the others are still given.
		// Either is a fault of the hub: logged by the step, never with the
		// error's text, which may quote the configuration.
		r, err := wholeimport.Render(layers)
		if err != nil {
			s.log.WarnContext(ctx, "the differences of an import: a machine's parts cannot be rendered", "cluster", req.ClusterId, "machine", m.ID)
			out.NotCompared = append(out.NotCompared, m.ID)
			continue
		}
		vs, err := wholeimport.CompareValues(r, m.Text)
		if err != nil {
			s.log.WarnContext(ctx, "the differences of an import: a machine's read cannot be compared", "cluster", req.ClusterId, "machine", m.ID)
			out.NotCompared = append(out.NotCompared, m.ID)
			continue
		}
		since := sinceOf(report)
		for _, v := range vs {
			k := key{v.Path.Document, v.Path.Path, v.State, v.Layer, v.Hub, v.Cluster, v.ClusterAt}
			dm := server.ConfigImportDifferenceMachine{MachineId: m.ID}
			if t, ok := since[pathAt{v.Path.Document, v.Path.Path, server.IntentPathState(v.State)}]; ok {
				dm.Since = &t
			}
			if i, ok := at[k]; ok {
				out.Differences[i].Machines = append(out.Differences[i].Machines, dm)
				continue
			}
			if len(out.Differences) == maxDifferences {
				if !left[k] {
					left[k] = true
					out.LeftOut++
				}
				continue
			}
			d := server.ConfigImportDifference{Document: v.Path.Document, Path: v.Path.Path, State: server.IntentPathState(v.State),
				Machines: []server.ConfigImportDifferenceMachine{dm}}
			if v.Layer != "" {
				d.LayerId = ptr(v.Layer)
			}
			if v.ClusterAt != "" {
				d.ClusterAt = ptr(v.ClusterAt)
			}
			if size := len(v.Hub) + len(v.Cluster); len(v.Hub) > maxDifferenceValue || len(v.Cluster) > maxDifferenceValue || given+size > maxDifferenceValues {
				d.ValuesLeftOut = ptr(true)
			} else {
				given += size
				if v.Hub != "" {
					d.Hub = ptr(v.Hub)
				}
				if v.Cluster != "" {
					d.Cluster = ptr(v.Cluster)
				}
			}
			at[k] = len(out.Differences)
			out.Differences = append(out.Differences, d)
		}
	}
	for _, id := range covered {
		if !read[id] {
			out.NotRead = append(out.NotRead, id)
		}
	}
	return server.GetConfigImportDifferences200JSONResponse(out), nil
}

type pathAt struct {
	doc, path string
	state     server.IntentPathState
}

// sinceOf are the times a machine's report gives its paths.
func sinceOf(r store.IntentReport) map[pathAt]time.Time {
	out := map[pathAt]time.Time{}
	var entries []server.IntentPathResult
	if json.Unmarshal([]byte(r.Paths), &entries) != nil {
		return out
	}
	for _, e := range entries {
		if e.Since != nil {
			out[pathAt{e.Document, e.Path, e.State}] = *e.Since
		}
	}
	return out
}
