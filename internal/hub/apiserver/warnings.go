package apiserver

import (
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

// talosLineOf is the line ("1.14") of a Talos version tag, or "".
func talosLineOf(tag string) string {
	major, minor, ok := core.Line(tag)
	if !ok {
		return ""
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor)
}

// olderThanContract is the refusal of a request when a machine of ids, or any control plane, runs a Talos line older
// than contract, or one the hub has not read; "" when none does.
func olderThanContract(machines []server.Machine, ids []string, contract string) string {
	cm, cn, ok := core.Line("v" + contract + ".0")
	if !ok {
		return "the configuration's Talos version (contract) is not supported by this minosd"
	}
	for _, m := range machines {
		if !slices.Contains(ids, m.Id) {
			continue
		}
		major, minor, ok := core.Line(m.Versions.Talos)
		if !ok {
			return fmt.Sprintf("the Talos version of machine %s is not known yet, and the configuration needs Talos %s or later; try again in a few minutes", m.Id, contract)
		}
		if major < cm || major == cm && minor < cn {
			return fmt.Sprintf("machine %s runs Talos %s, and the configuration needs %s or later; upgrade it first, or deselect it", m.Id, m.Versions.Talos, contract)
		}
	}
	// A machine built for the contract trusts only a control plane of its
	// line or later: a worker of a contract after 1.14 asks trustd for a
	// certificate with a key usage an older trustd does not issue. Every
	// control plane is held to the contract, chosen or not.
	for _, m := range machines {
		if m.Role != server.Controlplane || slices.Contains(ids, m.Id) {
			continue
		}
		major, minor, ok := core.Line(m.Versions.Talos)
		if !ok {
			return fmt.Sprintf("the Talos version of control plane %s is not known yet, and the configuration needs Talos %s or later on every control plane; try again in a few minutes", m.Id, contract)
		}
		if major < cm || major == cm && minor < cn {
			return fmt.Sprintf("control plane %s runs Talos %s, and the configuration needs %s or later on every control plane, chosen or not; upgrade it first", m.Id, m.Versions.Talos, contract)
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
