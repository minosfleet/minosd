package apiserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
// it builds and refuses a word the request did not acknowledge. A request
// is bound to what it was judged on: per machine, the digest of the
// differences its comparison named (intent.ShownDigest), which the agent
// computes again from the machine before it changes anything. A machine
// whose differences changed since the comparison the request was judged on (a path, its
// state or the layer that sets it) is refused (changedSinceCompared). That
// digest holds no value; a change by hand at a path already shown as
// differing is caught by the agent's own digest of the values
// (comparedValues).

// wholeChanging are the leaves an apply of a set of the whole form changes
// on the machines of ids (nil: every machine), from their current reports
// of the set, and per machine, by the address the agent names it by, the
// digest of the differences its report names. compared is false when a
// machine of ids has no current report of the set (the agent did not
// compare it, or not yet), one that counted paths it did not name, one
// that names a path or a state the hub cannot judge, or no address the
// agent names it by. overwrites names, by machine id, the paths its
// report marks as changed on the machine, not by a save (overwritesChange).
// defaults names, by machine id, the paths an apply of an intent of the
// settings form returns to Talos's base: those its report marks
// talosDefault, as the hub checked it against the parts that reach the
// machine (returnsToDefault). An intent saved from a description has no
// text, so every path it does not describe is one.
func wholeChanging(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string, now time.Time) (changing []core.Leaf, shown map[string]string, overwrites, defaults map[string][]server.ApplyWarningPath, compared bool, err error) {
	rows, err := q.ListIntentReports(ctx, s.ClusterID)
	if err != nil {
		return nil, nil, nil, nil, false, err
	}
	shown, overwrites, defaults = map[string]string{}, map[string][]server.ApplyWarningPath{}, map[string][]server.ApplyWarningPath{}
	settings := s.Form == string(server.IntentFormSettings)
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
		addr, ok := addressOf(s.ClusterID, m)
		if !ok {
			compared = false
			continue
		}
		var named []core.Shown
		judged := true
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
				judged = false
				continue
			}
			layer := ""
			if e.LayerId != nil {
				layer = *e.LayerId
			}
			named = append(named, core.Shown{Document: e.Document, Path: e.Path, State: string(e.State), Layer: layer})
			if e.ChangedOnMachine != nil && *e.ChangedOnMachine {
				overwrites[m.Id] = append(overwrites[m.Id], overwritten(e))
			}
			if settings && e.TalosDefault != nil && *e.TalosDefault {
				defaults[m.Id] = append(defaults[m.Id], server.ApplyWarningPath{Document: e.Document, Path: ptr(e.Path),
					Warnings: []server.ApplyWarning{server.ApplyWarningReturnsToDefault}})
			}
			// Every machine's paths are read as leaves, not only the
			// first machine's: one that names a path the hub cannot read
			// is not judged, whichever machine named it first.
			l, ok := core.WholeLeaf(core.Path{Document: e.Document, Path: e.Path}, remove)
			if !ok {
				judged = false
				continue
			}
			key := [3]string{e.Document, e.Path, string(e.State)}
			if seen[key] {
				continue
			}
			seen[key] = true
			changing = append(changing, l)
		}
		// Only a machine judged on every path it names is bound: one that
		// is not has no digest, so the agent refuses it.
		if !judged {
			compared = false
			continue
		}
		shown[addr] = core.ShownDigest(named)
	}
	return changing, shown, overwrites, defaults, compared, nil
}

// unnamedWhy is the refusal of a request on a chosen machine whose current
// comparison counted fields only the machine holds and did not name them:
// the apply would take away what nobody can be shown. It says which
// machines and how many, why, whether a later comparison may name them, and
// what the owner can do; "" when no such machine is chosen.
//
// While the agent says that config imports are forbidden it names none. Else
// it names them until the report is full: a report that names one and
// leaves others out is full, as is one of the most paths, and the next is as
// well. Another one that names none was made before the agent said that it
// may (it says so at its start, a comparison later).
func unnamedWhy(ctx context.Context, q store.Queries, c store.Cluster, s intentSet, machines []server.Machine, ids []string, now time.Time) (string, error) {
	rows, err := q.ListIntentReports(ctx, s.ClusterID)
	if err != nil {
		return "", err
	}
	var held, full []string
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) {
			continue
		}
		for _, r := range rows {
			age := now.Sub(store.Time(r.ReportedAt))
			if r.MachineID != m.Id || r.UnnamedExtra == 0 || age < 0 || age > recordAge || r.IntentVersion != s.Version || r.IntentDigest != s.digest {
				continue
			}
			said := fmt.Sprintf("%s (%d)", cmp.Or(m.Hostname, m.Id), r.UnnamedExtra)
			held = append(held, said)
			var entries []server.IntentPathResult
			if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
				return "", err
			}
			if len(entries) >= core.MaxPaths || slices.ContainsFunc(entries, func(e server.IntentPathResult) bool { return e.State == server.IntentExtra }) {
				full = append(full, said)
			}
		}
	}
	if len(held) == 0 {
		return "", nil
	}
	because, then := "its next comparison may name them", "Wait for it, describe those fields"
	switch {
	case c.AgentConfigImport == store.ConfigImportForbidden:
		because, then = "the cluster's owner forbids config imports, so it only counts them, and a later comparison says the same", "Describe those fields"
	case len(full) > 0:
		// Those that waiting does not help are said first, alone.
		held = full
		because, then = fmt.Sprintf("a comparison names at most %d paths, and a later one says the same", core.MaxPaths), "Describe those fields"
	}
	if n := len(held) - maxUnnamedMachines; n > 0 {
		held = append(held[:maxUnnamedMachines:maxUnnamedMachines], fmt.Sprintf("and %d more", n))
	}
	states := "the intent does not state"
	if s.Form == string(server.IntentFormSettings) {
		states = "neither the intent nor Talos's base states"
	}
	return fmt.Sprintf("machines hold fields %s, and the agent has not named them: %s. The apply would remove them, and nobody can be shown which: %s. %s, remove them with talosctl, or leave these machines out", states, strings.Join(held, ", "), because, then), nil
}

// notComparedWords say, in a refusal, why a machine was not compared and
// what helps.
var notComparedWords = map[server.IntentNotComparedReason]string{
	server.NotRead:         "it, or a control plane the comparison needs, could not be read; the agent tries again in its next period",
	server.NotJudged:       "this agent cannot give the intent to what it holds, or cannot judge its Talos version",
	server.TooLarge:        "its configuration is larger than the agent reads, or has more fields than a report holds",
	server.NothingReaches:  "no part of the intent reaches it: leave it out",
	server.IntentRefused:   "the agent's checks refuse this version: update the agent when it is older than the hub",
	server.ReportRefused:   "this hub refused the comparison the agent made: its log says why",
	server.SecretElsewhere: "a value Talos keeps secret is also written where Talos does not hide it: take that copy out with talosctl",
	server.NotSaid:         "the agent, of an earlier version, did not say why",
}

// notComparedWhy is the refusal of a request on a chosen machine the agent
// said it could not compare with this version: which machines, by
// reason; "" when it said so of none.
func notComparedWhy(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string) (string, error) {
	rows, err := q.ListIntentNotCompared(ctx, s.ClusterID)
	if err != nil {
		return "", err
	}
	of := map[server.IntentNotComparedReason][]string{}
	var order []server.IntentNotComparedReason
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) {
			continue
		}
		for _, r := range rows {
			if r.MachineID != m.Id || r.IntentVersion != s.Version {
				continue
			}
			why := server.IntentNotComparedReason(r.Reason)
			if len(of[why]) == 0 {
				order = append(order, why)
			}
			of[why] = append(of[why], cmp.Or(m.Hostname, m.Id))
		}
	}
	if len(order) == 0 {
		return "", nil
	}
	said := make([]string, 0, len(order))
	for _, why := range order {
		names := of[why]
		if n := len(names) - maxUnnamedMachines; n > 0 {
			names = append(names[:maxUnnamedMachines:maxUnnamedMachines], fmt.Sprintf("and %d more", n))
		}
		said = append(said, fmt.Sprintf("%s: %s", strings.Join(names, ", "), cmp.Or(notComparedWords[why], string(why))))
	}
	return "the agent could not compare chosen machines with this version, so what the apply would change there cannot be told. " + strings.Join(said, "; ") + ". The machines it compared can be chosen alone", nil
}

// maxUnnamedMachines is the most machines unnamedWhy names, and
// notComparedWhy for one reason.
const maxUnnamedMachines = 10

// wholeRequestWarnings is requestWarnings for a set of the whole form:
// the warnings and the paths never applied are of what changes.
func wholeRequestWarnings(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string, now time.Time) (need []server.ApplyWarning, notApplied []server.ApplyWarningPath, shown map[string]string, compared bool, err error) {
	changing, shown, overwrites, defaults, compared, err := wholeChanging(ctx, q, s, machines, ids, now)
	if err != nil || !compared {
		return nil, nil, nil, compared, err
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
	need = intent.Warnings(livelist.Union(classes...))
	// A word of the hub's alone: the agent does not see what changed on
	// the machine since the version, the hub's reports do.
	if len(overwrites) > 0 {
		need = append(need, server.ApplyWarningOverwritesChange)
	}
	// So is a return to Talos's base of what a description does not state.
	if len(defaults) > 0 {
		need = append(need, server.ApplyWarningReturnsToDefault)
	}
	return need, notApplied, shown, true, nil
}

// wholeSetWarnings is setWarnings for a set of the whole form: the
// warnings of what the current reports say changes, on each line, with the
// number of the line's machines no current report speaks for.
func wholeSetWarnings(ctx context.Context, q store.Queries, s intentSet, now time.Time) ([]server.ApplyWarningsLine, error) {
	machines, err := clusterMachines(ctx, q, s.ClusterID)
	if err != nil {
		return nil, err
	}
	changing, shown, overwrites, defaults, _, err := wholeChanging(ctx, q, s, machines, nil, now)
	if err != nil {
		return nil, err
	}
	out := []server.ApplyWarningsLine{}
	for _, line := range machineLines(machines, nil) {
		w := intent.ApplyWarnings(changing, line)
		// The changes made on a machine that the apply overwrites, and the
		// paths a description does not state, which go back to Talos's base.
		for _, m := range machines {
			if talosLineOf(m.Versions.Talos) == line && w.Managed {
				warnPaths(&w, server.ApplyWarningOverwritesChange, overwrites[m.Id])
			}
		}
		for _, m := range machines {
			if talosLineOf(m.Versions.Talos) == line && w.Managed {
				warnPaths(&w, server.ApplyWarningReturnsToDefault, defaults[m.Id])
			}
		}
		// The machines of the line with no current comparison: what an
		// apply changes there is not in these warnings.
		var n int32
		for _, m := range machines {
			if talosLineOf(m.Versions.Talos) != line {
				continue
			}
			if addr, ok := addressOf(s.ClusterID, m); !ok || shown[addr] == "" {
				n++
			}
		}
		if n > 0 {
			w.NotCompared = &n
		}
		out = append(out, w)
	}
	return out, nil
}
