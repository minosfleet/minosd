package intentview

import (
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// passes is how long a machine may go unread before that is counted as one
// that cannot be compared: a reboot or an upgrade ends well before it.
const passes = 10 * time.Minute

// CannotCompare says whether waiting for the agent's next comparison of
// the machine does not help.
func CannotCompare(r server.IntentReport, now time.Time) bool {
	if r.Comparison != server.None || r.NotCompared == nil {
		return false
	}
	switch r.NotCompared.Reason {
	case server.NothingReaches:
		return false // nothing to compare
	case server.NotRead, server.NotSaid:
		return now.Sub(r.NotCompared.Since) >= passes
	}
	return true
}

// NodeCounts counts machines by the worst state of their paths, as the
// cluster's Intent tab does: invalid before differs before absent before
// matches. A field the machine holds and the intent does
// not (extra, named or only counted) counts as differs: an apply would
// change the machine. A report that is not against the current intent is not
// compared; a current report that no path reaches counts nowhere. A machine
// the intent does not cover counts as not imported alone,
// whatever its comparison says: an apply leaves it. nil when no machine is
// counted at all.
func NodeCounts(reports []server.IntentReport, cur *Current, now time.Time) *server.IntentNodeCounts {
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
			if CannotCompare(r, now) {
				out.CannotCompare++
			}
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
		if w != server.IntentMatches && slices.ContainsFunc(r.Paths, madeOnMachine) {
			out.ChangedOnMachine++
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
	out.Version = cur.Version
	return &out
}

// madeOnMachine says that a path does not match by a change made on the
// machine, outside minosd.
func madeOnMachine(p server.IntentPathResult) bool {
	return p.State != server.IntentMatches && p.ChangedOnMachine != nil && *p.ChangedOnMachine
}

// ChangedOnMachine says that some path of a comparison does not match by a
// change made on the machine.
func ChangedOnMachine(paths []server.IntentPathResult) bool {
	return slices.ContainsFunc(paths, madeOnMachine)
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
