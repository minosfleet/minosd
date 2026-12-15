package apiserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// A preview is what applying the intent's current version would change on
// one machine an import read. The hub renders the machine's read and the
// intent's parts that reach the machine (with the role and label layers
// the machine's current report said reached it: the hub cannot see labels)
// through the same writer, and diffs the two with Talos's own textdiff, the
// one talosctl shows. The values are the import's: nothing more leaves the
// cluster, and only those who read the import read the preview. A preview
// is given only while the read and the machine's current comparison name
// the same differences (paths, states, layers), the ones a request is bound
// to (ADR 0159). A request that names the import (configImportId) is also
// bound to the read itself: the agent refuses a machine no longer as read
// (ADR 0161); one that does not name it is bound to its comparison only.
// The fields Talos fills in when it takes a configuration are not in the
// diff.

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
		report, err = q.GetIntentReport(ctx, req.MachineId)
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
		if reading.Machines[i].ID == req.MachineId {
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
	if report.UnnamedExtra > 0 {
		return notWhole("the machine's comparison counted paths it did not name (the cluster forbids imports, or they were more than a report holds): it cannot be held to the read", server.ConfigImportConflictNotCompared), nil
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
	parts, err := set.wholeParts()
	if err != nil {
		return nil, err
	}
	layers, err := intent.ReachedLayers(parts, read.ID, reached)
	if err != nil {
		// The report was held to these parts when it was taken.
		return notWhole("the machine's comparison does not fit the intent's layers: wait for the agent's next comparison", server.ConfigImportConflictNotCompared), nil
	}
	out, shown, err := intent.Preview(layers, read.Text, talosLineOf(report.TalosVersion))
	switch {
	case errors.Is(err, intent.ErrLineNotManaged):
		return notWhole("the machine runs a Talos line the manage mode does not change: an apply leaves it", server.ConfigImportConflictLineNotManaged), nil
	case err != nil:
		return notWhole("no preview of this machine: "+err.Error(), server.ConfigImportConflictNotPreviewed), nil
	}
	// The read may be older than the comparison a request is judged on: a
	// preview is given only while both name the same differences, so that
	// the diff shows what an apply judged now would change, values Talos
	// fills in excepted; a request that names this import is bound to the
	// read as well (ADR 0161).
	now, ok := reportShown(report)
	if !ok || core.ShownDigest(now) != core.ShownDigest(shown) {
		return notWhole("the machine's current comparison names other differences than the import's read: the machine changed since the read, or was compared before it; import again, or wait for the agent's next comparison", server.ConfigImportConflictMachineChanged), nil
	}
	// The hub's own word: its reports say a path changed on the machine.
	if changedOnMachine(report) && !slices.Contains(out.Warnings, server.ApplyWarningOverwritesChange) {
		out.Warnings = append(out.Warnings, server.ApplyWarningOverwritesChange)
	}
	out.ImportId, out.MachineId, out.IntentVersion, out.ReadAt = row.ID, read.ID, set.Version, store.Time(row.ReadAt.Int64)
	out.PreviewDigest = previewDigest(row.ID, set.Version, set.digest, core.ShownDigest(now))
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

// reportShown are the differences a stored report of the whole form names,
// as a request is bound to them; ok is false for a report that counted
// paths it did not name, or one the hub cannot read.
func reportShown(r store.IntentReport) (shown []core.Shown, ok bool) {
	if r.UnnamedExtra > 0 {
		return nil, false
	}
	var entries []server.IntentPathResult
	if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
		return nil, false
	}
	for _, e := range entries {
		switch e.State {
		case server.IntentMatches:
			continue
		case server.IntentDiffers, server.IntentAbsent, server.IntentExtra:
		default:
			return nil, false
		}
		layer := ""
		if e.LayerId != nil {
			layer = *e.LayerId
		}
		shown = append(shown, core.Shown{Document: e.Document, Path: e.Path, State: string(e.State), Layer: layer})
	}
	return shown, true
}

// changedOnMachine says whether a report names a path that changed on the
// machine and not by a save (overwritesChange).
func changedOnMachine(r store.IntentReport) bool {
	var entries []server.IntentPathResult
	if json.Unmarshal([]byte(r.Paths), &entries) != nil {
		return false
	}
	for _, e := range entries {
		if e.State != server.IntentMatches && e.ChangedOnMachine != nil && *e.ChangedOnMachine {
			return true
		}
	}
	return false
}

// previewDigest is what a preview was given on, as a request echoes it
// (previewed): the import, the intent's version and digest, and the
// digest of the differences the machine's comparison named. The layers
// that reach a machine are in those differences, so a node's labels
// moved after the preview change it.
func previewDigest(importID string, version int64, intentDigest, shown string) string {
	sum := sha256.Sum256([]byte(importID + "\x00" + strconv.FormatInt(version, 10) + "\x00" + intentDigest + "\x00" + shown))
	return hex.EncodeToString(sum[:])
}
