package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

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

// talosLineOf is the line ("1.14") of a Talos version tag, or "".
func talosLineOf(tag string) string {
	major, minor, ok := core.Line(tag)
	if !ok {
		return ""
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor)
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
// read; nil when the set's leaves cannot be read (the read says the set is
// refused then).
func setWarnings(ctx context.Context, q store.Queries, s intentSet) ([]server.ApplyWarningsLine, error) {
	leaves, err := setLeaves(s)
	if err != nil {
		return nil, nil
	}
	machines, err := clusterMachines(ctx, q, s.ClusterID)
	if err != nil {
		return nil, err
	}
	out := []server.ApplyWarningsLine{}
	for _, line := range machineLines(machines, nil) {
		out = append(out, intent.ApplyWarnings(leaves, line))
	}
	return out, nil
}

// requestWarnings are what a request of the set on the machines of ids
// (nil: every machine) must acknowledge, and the paths the manage mode
// never applies there. ok is false when the set's leaves cannot be read.
func requestWarnings(machines []server.Machine, ids []string, s intentSet) (need []server.ApplyWarning, notApplied []server.ApplyWarningPath, ok bool) {
	leaves, err := setLeaves(s)
	if err != nil {
		return nil, nil, false
	}
	var classes []livelist.Class
	seen := map[[2]string]bool{}
	for _, line := range machineLines(machines, ids) {
		w := intent.ApplyWarnings(leaves, line)
		for _, x := range w.Warnings {
			classes = append(classes, livelist.Class{Words: []livelist.Word{livelist.Word(x)}})
		}
		for _, p := range w.Paths {
			key := [2]string{p.Document, pathText(p.Path)}
			if p.NotApplied && !seen[key] && len(notApplied) < intent.MaxWarningPaths {
				seen[key] = true
				notApplied = append(notApplied, p)
			}
		}
	}
	return intent.Warnings(livelist.Union(classes...)), notApplied, true
}

// acknowledgedOf are the warnings a request acknowledged, in the list's
// order; a word this hub does not know is an error (the column holds only
// words the hub wrote).
func acknowledgedOf(r store.ApplyRequest) ([]livelist.Word, error) {
	if !r.AcknowledgedWarnings.Valid {
		return nil, nil
	}
	var words []string
	if err := json.Unmarshal([]byte(r.AcknowledgedWarnings.String), &words); err != nil {
		return nil, err
	}
	var cs []livelist.Class
	for _, w := range words {
		if !livelist.IsWord(w) {
			return nil, fmt.Errorf("apply request %s: an acknowledged warning the hub does not know", r.ID)
		}
		cs = append(cs, livelist.Class{Words: []livelist.Word{livelist.Word(w)}})
	}
	return livelist.Union(cs...), nil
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
