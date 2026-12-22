package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// setLeaves are every leaf of the set: its text, its removals, then each
// layer's text and removals, in the order they take effect. A leaf names a
// path the set may change on some machine; which machines it reaches is
// the agent's to tell, so the hub holds a request to every leaf of the
// set (a request can only be asked to acknowledge too much).
func setLeaves(s intentSet) ([]core.Leaf, error) {
	var out []core.Leaf
	add := func(text string, removals []core.Removal) error {
		if text != "" {
			ls, err := core.Leaves(text)
			if err != nil {
				return err
			}
			out = append(out, ls...)
		}
		for _, r := range removals {
			l, err := core.RemovalLeaf(r)
			if err != nil {
				return err
			}
			out = append(out, l)
		}
		return nil
	}
	if err := add(s.Patches, s.removals); err != nil {
		return nil, err
	}
	for i, l := range s.layers {
		if err := add(l.Patches, s.kept[i].Removals); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// heldPaths are the paths of the set that the agent's current reports say
// every machine of ids (nil: every machine) already holds: no apply of the
// set changes them there, so they carry no warning. nil when a machine of
// ids has no current report: the hub cannot tell then, and every leaf
// counts. The agent judges each changed leaf again and refuses a word the
// request did not acknowledge, so a report that has gone stale can only
// make a machine refuse, never pass a warning by.
//
// A current report of an earlier version counts for the paths of the
// documents the two versions set alike, whole (wordsOfDocuments): its other
// paths, and every path of this set it does not name, count as changing.
func heldPaths(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string, now time.Time) (map[core.Path]bool, error) {
	rows, err := q.ListIntentReports(ctx, s.ClusterID)
	if err != nil {
		return nil, err
	}
	var mine map[string]string
	leaves, lerr := setLeaves(s)
	if lerr != nil {
		return nil, nil
	}
	earlier := map[string]map[string]string{} // the documents of each earlier version and digest reported
	reports := map[string][]server.IntentPathResult{}
	for _, r := range rows {
		age := now.Sub(store.Time(r.ReportedAt))
		if age < 0 || age > recordAge {
			continue
		}
		var entries []server.IntentPathResult
		if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
			continue
		}
		if r.IntentVersion == s.Version && r.IntentDigest == s.digest {
			reports[r.MachineID] = entries
			continue
		}
		if r.IntentVersion >= s.Version {
			continue
		}
		if mine == nil {
			if mine, err = wordsOfDocuments(s); err != nil {
				return nil, nil
			}
		}
		key := strconv.FormatInt(r.IntentVersion, 10) + "\x00" + r.IntentDigest
		theirs, ok := earlier[key]
		if !ok {
			theirs = versionDocuments(ctx, q, s.ClusterID, r.IntentVersion, r.IntentDigest)
			earlier[key] = theirs
		}
		if theirs == nil {
			continue
		}
		// A path of this set that the earlier report does not name may
		// reach the machine: it counts as changing there.
		var alike []server.IntentPathResult
		named := map[core.Path]bool{}
		for _, e := range entries {
			if d, ok := mine[e.Document]; !ok || d != theirs[e.Document] {
				e.State = server.IntentDiffers
			}
			named[core.Path{Document: e.Document, Path: e.Path}] = true
			alike = append(alike, e)
		}
		for _, l := range leaves {
			if !named[l.Path] {
				alike = append(alike, server.IntentPathResult{Document: l.Document, Path: l.Path.Path, State: server.IntentDiffers})
			}
		}
		reports[r.MachineID] = alike
	}
	held, changing := map[core.Path]bool{}, map[core.Path]bool{}
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) {
			continue
		}
		entries, ok := reports[m.Id]
		if !ok {
			return nil, nil
		}
		for _, e := range entries {
			p := core.Path{Document: e.Document, Path: e.Path}
			if e.State == server.IntentMatches {
				held[p] = true
			} else {
				changing[p] = true
			}
		}
	}
	for p := range changing {
		delete(held, p)
	}
	return held, nil
}

// overwrittenPaths are, by machine id, the paths of a set of the patches
// form whose value changed on the machine and not by a save, as the
// machine's last report marks them (changedOnMachine): an apply puts the
// intent's value over that change (overwritesChange). The report counts
// whatever its age: only a newer one says that the change is gone, and an
// agent that was silent since has said nothing. One of an earlier version
// counts for the paths this set still sets, so that a save right before the
// apply does not hide a change nobody was asked about; when that save took
// the change in, the apply asks until the next comparison.
func overwrittenPaths(ctx context.Context, q store.Queries, s intentSet, machines []server.Machine, ids []string) (map[string][]server.ApplyWarningPath, error) {
	leaves, err := setLeaves(s)
	if err != nil {
		return nil, nil
	}
	set := map[core.Path]bool{}
	for _, l := range leaves {
		set[l.Path] = true
	}
	rows, err := q.ListIntentReports(ctx, s.ClusterID)
	if err != nil {
		return nil, err
	}
	// A machine that could not be compared since has its last comparison
	// aside: nothing said that the change is gone.
	aside, err := q.ListIntentReportsAside(ctx, s.ClusterID)
	if err != nil {
		return nil, err
	}
	rows = append(rows, aside...)
	out := map[string][]server.ApplyWarningPath{}
	for _, r := range rows {
		if r.IntentVersion > s.Version || (ids != nil && !slices.Contains(ids, r.MachineID)) ||
			!slices.ContainsFunc(machines, func(m server.Machine) bool { return m.Id == r.MachineID }) {
			continue
		}
		var entries []server.IntentPathResult
		if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
			return nil, fmt.Errorf("the intent report of machine %s: %w", r.MachineID, err)
		}
		for _, e := range entries {
			if e.State != server.IntentMatches && e.ChangedOnMachine != nil && *e.ChangedOnMachine && set[core.Path{Document: e.Document, Path: e.Path}] {
				out[r.MachineID] = append(out[r.MachineID], overwritten(e))
			}
		}
	}
	return out, nil
}

// overwritten is a report's path as a warning names it (overwritesChange).
func overwritten(e server.IntentPathResult) server.ApplyWarningPath {
	return server.ApplyWarningPath{Document: e.Document, Path: ptr(e.Path), Warnings: []server.ApplyWarning{server.ApplyWarningOverwritesChange}}
}

// warnPaths adds a warning of the hub's own to a line's warnings, with the
// paths it is of: each named once, after the paths the list holds, within
// its cap.
func warnPaths(w *server.ApplyWarningsLine, word server.ApplyWarning, paths []server.ApplyWarningPath) {
	if len(paths) == 0 {
		return
	}
	if !slices.Contains(w.Warnings, word) {
		w.Warnings = append(w.Warnings, word)
	}
	for _, p := range paths {
		if len(w.Paths) >= intent.MaxWarningPaths || slices.ContainsFunc(w.Paths, func(x server.ApplyWarningPath) bool {
			return x.Document == p.Document && pathText(x.Path) == pathText(p.Path) && slices.Contains(x.Warnings, word)
		}) {
			continue
		}
		w.Paths = append(w.Paths, p)
	}
}

// versionDocuments are the documents of an earlier version of a
// cluster's intent (wordsOfDocuments), when the store keeps it and its digest
// is the one the report was of; nil otherwise.
func versionDocuments(ctx context.Context, q store.Queries, clusterID string, version int64, digest string) map[string]string {
	v, err := q.GetIntentVersion(ctx, clusterID, version)
	if err != nil {
		return nil
	}
	set, err := setOf(store.ClusterIntent{ClusterID: clusterID, Patches: v.Patches, Version: v.Version, Removals: v.Removals, Members: v.Members}, v.Layers)
	if err != nil || set.digest != digest {
		return nil
	}
	out, err := wordsOfDocuments(set)
	if err != nil {
		return nil
	}
	return out
}

// wordsOfDocuments are, for each document a set's leaves name, everything the
// set says of it: each leaf with the part that sets it (the text, or a
// layer's place and target), its path, and its value or removal. Two sets
// whose words of a document are equal leave a machine the same document,
// whatever Talos's merge replaces whole inside it: the hub knows no
// machine's configuration, so it compares no less than a document.
func wordsOfDocuments(s intentSet) (map[string]string, error) {
	words := map[string][]string{}
	add := func(part, text string, removals []core.Removal) error {
		var ls []core.Leaf
		if text != "" {
			var err error
			if ls, err = core.Leaves(text); err != nil {
				return err
			}
		}
		for _, r := range removals {
			l, err := core.RemovalLeaf(r)
			if err != nil {
				return err
			}
			ls = append(ls, l)
		}
		for _, l := range ls {
			id, err := json.Marshal(l.Identity)
			if err != nil {
				return err
			}
			words[l.Document] = append(words[l.Document], fmt.Sprintf("%s\x00%s\x00%s\x00%t\x00%s", part, id, l.Path.Path, l.Remove, l.ValueWords()))
		}
		return nil
	}
	if err := add("", s.Patches, s.removals); err != nil {
		return nil, err
	}
	for i, l := range s.layers {
		if err := add(fmt.Sprintf("%d\x00%s", i, l.Target), l.Patches, s.kept[i].Removals); err != nil {
			return nil, err
		}
	}
	out := make(map[string]string, len(words))
	for d, ws := range words {
		slices.Sort(ws)
		out[d] = strings.Join(ws, "\x01")
	}
	return out, nil
}

// changingLeaves are the leaves an apply may change: all of them but
// those held (heldPaths). A removal's leaf always counts.
func changingLeaves(leaves []core.Leaf, held map[core.Path]bool) []core.Leaf {
	if held == nil {
		return leaves
	}
	return slices.DeleteFunc(slices.Clone(leaves), func(l core.Leaf) bool { return !l.Remove && held[l.Path] })
}

// talosLineOf is the line ("1.14") of a Talos version tag, or "".
func talosLineOf(tag string) string {
	major, minor, ok := core.Line(tag)
	if !ok {
		return ""
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor)
}

// olderThanContract is the refusal of a request of the settings form
// when a machine of ids runs a Talos line older than contract, or one the
// hub has not read; "" when none does.
func olderThanContract(machines []server.Machine, ids []string, contract string) string {
	cm, cn, ok := core.Line("v" + contract + ".0")
	if !ok {
		return "the intent's contract is not one this hub reads"
	}
	for _, m := range machines {
		if !slices.Contains(ids, m.Id) {
			continue
		}
		major, minor, ok := core.Line(m.Versions.Talos)
		if !ok {
			return fmt.Sprintf("the Talos version of machine %s is not known yet: the intent is settings over Talos's base for %s, which is built only for a machine of that line or later; wait for the agent to read it", m.Id, contract)
		}
		if major < cm || major == cm && minor < cn {
			return fmt.Sprintf("machine %s runs Talos %s, older than the intent's contract %s: upgrade it first, or leave it out", m.Id, m.Versions.Talos, contract)
		}
	}
	return ""
}

// machineLines are the Talos lines of a cluster's machines, or of those
// of ids when ids is not nil, each once, in ascending order. A machine
// whose version is not read is passed over: the agent refuses it.
func machineLines(machines []server.Machine, ids []string) []string {
	var out []string
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) {
			continue
		}
		if line := talosLineOf(m.Versions.Talos); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		am, an, _ := core.Line("v" + a + ".0")
		bm, bn, _ := core.Line("v" + b + ".0")
		if am != bm {
			return am - bm
		}
		return an - bn
	})
	return out
}

// setWarnings are the warnings of a set on each line, for the intent's
// read, of the paths that change (heldPaths); nil when the set's leaves cannot be read (the read says the set is
// refused then).
func setWarnings(ctx context.Context, q store.Queries, s intentSet, now time.Time) ([]server.ApplyWarningsLine, error) {
	leaves, err := setLeaves(s)
	if err != nil {
		return nil, nil
	}
	machines, err := clusterMachines(ctx, q, s.ClusterID)
	if err != nil {
		return nil, err
	}
	held, err := heldPaths(ctx, q, s, machines, nil, now)
	if err != nil {
		return nil, err
	}
	overwrites, err := overwrittenPaths(ctx, q, s, machines, nil)
	if err != nil {
		return nil, err
	}
	changing := changingLeaves(leaves, held)
	out := []server.ApplyWarningsLine{}
	for _, line := range machineLines(machines, nil) {
		// The warnings of what changes; the paths never applied of every
		// leaf, as a request refuses them (requestWarnings).
		w := intent.ApplyWarnings(leaves, line)
		w.Warnings = intent.ApplyWarnings(changing, line).Warnings
		w.Paths = slices.DeleteFunc(w.Paths, func(p server.ApplyWarningPath) bool {
			return !p.NotApplied && held[core.Path{Document: p.Document, Path: pathText(p.Path)}]
		})
		for _, m := range machines {
			if talosLineOf(m.Versions.Talos) == line && w.Managed {
				warnPaths(&w, server.ApplyWarningOverwritesChange, overwrites[m.Id])
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// requestWarnings are what a request of the set on the machines of ids
// (nil: every machine) must acknowledge, and the paths the manage mode
// never applies there. ok is false when the set's leaves cannot be read.
// The warnings are of the leaves that may change (changingLeaves); the
// paths never applied are of every leaf. overwrites names the machines whose
// own change the apply puts the intent's value over (overwrittenPaths).
func requestWarnings(machines []server.Machine, ids []string, s intentSet, held map[core.Path]bool, overwrites map[string][]server.ApplyWarningPath) (need []server.ApplyWarning, notApplied []server.ApplyWarningPath, ok bool) {
	leaves, err := setLeaves(s)
	if err != nil {
		return nil, nil, false
	}
	changing := changingLeaves(leaves, held)
	for _, line := range machineLines(machines, ids) {
		for _, p := range intent.ApplyWarnings(leaves, line).Paths {
			key := [2]string{p.Document, pathText(p.Path)}
			if p.NotApplied && !slices.ContainsFunc(notApplied, func(x server.ApplyWarningPath) bool { return [2]string{x.Document, pathText(x.Path)} == key }) && len(notApplied) < intent.MaxWarningPaths {
				notApplied = append(notApplied, p)
			}
		}
	}
	var classes []livelist.Class
	for _, line := range machineLines(machines, ids) {
		for _, x := range intent.ApplyWarnings(changing, line).Warnings {
			classes = append(classes, livelist.Class{Words: []livelist.Word{livelist.Word(x)}})
		}
	}
	need = intent.Warnings(livelist.Union(classes...))
	// A word of the hub's alone: the agent does not see what changed on
	// the machine since the version, the hub's reports do.
	if len(overwrites) > 0 {
		need = append(need, server.ApplyWarningOverwritesChange)
	}
	return need, notApplied, true
}

// hubWords are the warnings the hub alone gives, of what it read of the
// machines (overwritesChange, returnsToDefault): no change of the agent
// carries one, and the agent passes them over (livelist.Known).
var hubWords = []livelist.Word{livelist.Word(server.ApplyWarningOverwritesChange), livelist.Word(server.ApplyWarningReturnsToDefault)}

// acknowledgedOf are the warnings a request acknowledged: the agent's in
// the list's order, then the hub's own; a word this hub does not know is
// an error (the column holds only words the hub wrote).
func acknowledgedOf(r store.ApplyRequest) ([]livelist.Word, error) {
	if !r.AcknowledgedWarnings.Valid {
		return nil, nil
	}
	var words []string
	if err := json.Unmarshal([]byte(r.AcknowledgedWarnings.String), &words); err != nil {
		return nil, err
	}
	var cs []livelist.Class
	hub := map[livelist.Word]bool{}
	for _, w := range words {
		switch {
		case livelist.IsWord(w):
			cs = append(cs, livelist.Class{Words: []livelist.Word{livelist.Word(w)}})
		case slices.Contains(hubWords, livelist.Word(w)):
			hub[livelist.Word(w)] = true
		default:
			return nil, fmt.Errorf("apply request %s: an acknowledged warning the hub does not know", r.ID)
		}
	}
	out := livelist.Union(cs...)
	for _, w := range hubWords {
		if hub[w] {
			out = append(out, w)
		}
	}
	return out, nil
}

func pathText(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// sameWarnings says whether a request acknowledged exactly need, in any
// order, each once.
func sameWarnings(ack *[]server.ApplyWarning, need []server.ApplyWarning) bool {
	var got []server.ApplyWarning
	if ack != nil {
		got = *ack
	}
	if len(got) != len(need) {
		return false
	}
	for i, w := range got {
		if slices.Contains(got[:i], w) || !slices.Contains(need, w) {
			return false
		}
	}
	return true
}

// warningWords are words as the API names them.
func warningWords(ws []livelist.Word) []server.ApplyWarning { return intent.Warnings(ws) }
