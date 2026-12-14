package apiserver

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// An apply of an intent of the whole form changes on a machine what its
// comparison names: a path that differs, one the machine lacks, and one
// only the machine holds, which the apply takes away. Those are the paths
// a request is judged by; the rest of the text is what the machine runs
// already. The agent judges every changed leaf again on the configuration
// it builds and refuses a word the request did not acknowledge. A field
// changed by hand after the comparison, with no word or with one the
// request acknowledged, is not refused: the apply puts the text back over
// it without its path having been shown.

// wholeChanging are the leaves an apply of a set of the whole form changes
// on the machines of ids (nil: every machine), from their current reports
// of the set. compared is false when a machine of ids has no current report
// of the set (the agent did not compare it, or not yet), or one that
// counted paths it did not name.
func wholeChanging(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string, now time.Time) (changing []core.Leaf, compared bool, err error) {
	rows, err := q.ListIntentReports(ctx, s.ClusterID)
	if err != nil {
		return nil, false, err
	}
	current := map[string]store.IntentReport{}
	for _, r := range rows {
		age := now.Sub(store.Time(r.ReportedAt))
		if age < 0 || age > recordAge || r.IntentVersion != s.Version || r.IntentDigest != s.digest {
			continue
		}
		current[r.MachineID] = r
	}
	compared = true
	seen := map[[3]string]bool{}
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) {
			continue
		}
		r, ok := current[m.Id]
		if !ok || r.UnnamedExtra > 0 {
			compared = false
			continue
		}
		var entries []server.IntentPathResult
		if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
			compared = false
			continue
		}
		for _, e := range entries {
			remove := false
			switch e.State {
			case server.IntentMatches:
				continue
			case server.IntentDiffers, server.IntentAbsent:
			case server.IntentExtra:
				remove = true
			default:
				// A state this hub does not judge by: the machine is not
				// told apart.
				compared = false
				continue
			}
			key := [3]string{e.Document, e.Path, string(e.State)}
			if seen[key] {
				continue
			}
			seen[key] = true
			l, ok := core.WholeLeaf(core.Path{Document: e.Document, Path: e.Path}, remove)
			if !ok {
				compared = false
				continue
			}
			changing = append(changing, l)
		}
	}
	return changing, compared, nil
}

// wholeRequestWarnings is requestWarnings for a set of the whole form:
// the warnings and the paths never applied are of what changes.
func wholeRequestWarnings(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string, now time.Time) (need []server.ApplyWarning, notApplied []server.ApplyWarningPath, compared bool, err error) {
	changing, compared, err := wholeChanging(ctx, q, s, machines, ids, now)
	if err != nil || !compared {
		return nil, nil, compared, err
	}
	var classes []livelist.Class
	for _, line := range machineLines(machines, ids) {
		w := intent.ApplyWarnings(changing, line)
		for _, x := range w.Warnings {
			classes = append(classes, livelist.Class{Words: []livelist.Word{livelist.Word(x)}})
		}
		for _, p := range w.Paths {
			key := [2]string{p.Document, pathText(p.Path)}
			if p.NotApplied && !slices.ContainsFunc(notApplied, func(x server.ApplyWarningPath) bool { return [2]string{x.Document, pathText(x.Path)} == key }) && len(notApplied) < intent.MaxWarningPaths {
				notApplied = append(notApplied, p)
			}
		}
	}
	return intent.Warnings(livelist.Union(classes...)), notApplied, true, nil
}

// wholeSetWarnings is setWarnings for a set of the whole form: the
// warnings of what the current reports say changes, on each line.
func wholeSetWarnings(ctx context.Context, q store.Queries, s intentSet, now time.Time) ([]server.ApplyWarningsLine, error) {
	machines, err := clusterMachines(ctx, q, s.ClusterID)
	if err != nil {
		return nil, err
	}
	changing, _, err := wholeChanging(ctx, q, s, machines, nil, now)
	if err != nil {
		return nil, err
	}
	out := []server.ApplyWarningsLine{}
	for _, line := range machineLines(machines, nil) {
		out = append(out, intent.ApplyWarnings(changing, line))
	}
	return out, nil
}
