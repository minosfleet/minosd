package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// A preview is what applying the intent's current version would change on
// one machine an import read. The hub renders the machine's read and the
// intent's parts that reach the machine (with the label layers the
// machine's current report said reached it: the hub cannot see labels)
// through the same writer, and diffs the two with Talos's own textdiff, the
// one talosctl shows. The values are the import's: nothing more leaves the
// cluster, and only those who read the import read the preview. The agent
// applies what the hub renders (it refuses a machine whose result it cannot
// compare as equal), so the diff is what changes, except the fields Talos
// fills in when it takes a configuration.

// GetConfigImportPreview reads what an apply would change on one machine of
// an import's read.
func (s *Server) GetConfigImportPreview(ctx context.Context, req server.GetConfigImportPreviewRequestObject) (server.GetConfigImportPreviewResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.GetConfigImportPreview403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster read a preview")), nil
	}
	var (
		found, importFound, hasIntent bool
		row                           store.ConfigImport
		conflict                      *server.ConfigImportProblem
		set                           intentSet
		report                        store.IntentReport
		hasReport                     bool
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
		report, err = q.GetIntentReport(ctx, req.Params.MachineId)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		hasReport = true
		return nil
	})
	notWhole := func(detail string, why server.ConfigImportConflict) server.GetConfigImportPreviewResponseObject {
		return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem(detail, why))
	}
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.GetConfigImportPreview404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !importFound:
		return server.GetConfigImportPreview404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	case conflict != nil:
		return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(*conflict), nil
	case !hasIntent || !isWhole(&set.ClusterIntent):
		return notWhole("the cluster's intent is not of the whole form: there is nothing to preview", server.ConfigImportConflictNotWhole), nil
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return nil, fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	var read *intent.ImportMachine
	for i := range reading.Machines {
		if reading.Machines[i].ID == req.Params.MachineId {
			read = &reading.Machines[i]
		}
	}
	if read == nil {
		return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem("the import did not read this machine", server.ConfigImportConflictMachineNotRead)), nil
	}
	reached, ok := currentReached(report, hasReport, req.ClusterId, set, s.now())
	if !ok {
		return notWhole("the machine has no comparison of the intent's current version yet: wait for the agent's next comparison", server.ConfigImportConflictNotCompared), nil
	}
	// Judged after the read's transaction, as a save judges a text.
	if checkTextAs(server.IntentFormWhole, set.Patches) != nil {
		return notWhole("the intent's text is one this hub refuses; save it again", server.ConfigImportConflictNotWhole), nil
	}
	for _, l := range set.kept {
		if checkLayerAs(server.IntentFormWhole, l.Patches) != nil {
			return notWhole("layer "+l.ID+" holds a text this hub refuses; save it again", server.ConfigImportConflictNotWhole), nil
		}
	}
	parts, err := set.wholeParts()
	if err != nil {
		return nil, err
	}
	layers, err := intent.ReachedLayers(parts, read.ID, reached)
	if err != nil {
		// The report was held to these parts when it was taken.
		return notWhole("the machine's comparison does not fit the intent's layers: wait for the agent's next comparison", server.ConfigImportConflictNotCompared), nil
	}
	out, err := intent.Preview(layers, read.Text, talosLineOf(report.TalosVersion))
	if err != nil {
		return notWhole("the machine's configuration cannot be rendered from the intent: "+err.Error(), server.ConfigImportConflictNotWhole), nil
	}
	out.ImportId, out.MachineId, out.IntentVersion, out.ReadAt = row.ID, read.ID, set.Version, store.Time(row.ReadAt.Int64)
	return server.GetConfigImportPreview200JSONResponse(out), nil
}

// currentReached are the label layers the machine's report said reached
// it, when the report is current: of the intent's version and digest, of
// the whole form, and no older than a request would take.
func currentReached(r store.IntentReport, has bool, clusterID string, s intentSet, now time.Time) ([]string, bool) {
	age := now.Sub(store.Time(r.ReportedAt))
	if !has || r.ClusterID != clusterID || r.IntentVersion != s.Version || r.IntentDigest != s.digest || r.Reached == "" || age < 0 || age > recordAge {
		return nil, false
	}
	var reached []string
	if err := json.Unmarshal([]byte(r.Reached), &reached); err != nil {
		return nil, false
	}
	return reached, true
}
