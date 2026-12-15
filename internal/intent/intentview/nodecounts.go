package intentview

import (
	"github.com/minosfleet/minosd/internal/api/server"
)

// NodeCounts counts machines by the worst state of their paths, as the
// cluster's Intent tab does: invalid before differs before absent before
// matches. A field the machine holds and an intent of the whole form does
// not (extra, named or only counted) counts as differs: an apply would
// change the machine. A report that is not against the current intent is not
// compared; a current report that no path reaches counts nowhere. A machine
// an intent of the whole form does not cover counts as not imported alone,
// whatever its comparison says: an apply leaves it. nil when no machine is
// counted at all.
func NodeCounts(reports []server.IntentReport, cur *Current) *server.IntentNodeCounts {
	var out server.IntentNodeCounts
	counted := false
	for _, r := range reports {
		if !cur.Covered(r.MachineId) {
			out.NotImported++
			counted = true
			continue
		}
		if r.Comparison != server.Current {
			out.NotCompared++
			counted = true
			continue
		}
		unnamed := r.UnnamedExtra != nil && *r.UnnamedExtra > 0
		if len(r.Paths) == 0 && !unnamed {
			continue
		}
		counted = true
		if r.ReportedAt != nil && (out.ComparedAt == nil || r.ReportedAt.After(*out.ComparedAt)) {
			at := r.ReportedAt.UTC()
			out.ComparedAt = &at
		}
		w := worst(r.Paths)
		if w != server.IntentInvalid && unnamed {
			w = server.IntentDiffers
		}
		switch w {
		case server.IntentInvalid:
			out.Invalid++
		case server.IntentDiffers, server.IntentExtra:
			out.Differs++
		case server.IntentAbsent:
			out.Absent++
		default:
			out.Matches++
		}
	}
	if !counted {
		return nil
	}
	return &out
}

// worst is the worst state among a machine's paths.
func worst(paths []server.IntentPathResult) server.IntentPathState {
	rank := map[server.IntentPathState]int{server.IntentInvalid: 3, server.IntentDiffers: 2, server.IntentExtra: 2, server.IntentAbsent: 1}
	w := server.IntentMatches
	for _, p := range paths {
		if rank[p.State] > rank[w] {
			w = p.State
		}
	}
	return w
}
