package intentview

import (
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
)

// A report of the settings form has the whole form's shape: only what does
// not match, by path and state. The hub cannot render the machine's
// configuration, whose base the agent makes from the cluster's secrets
// bundle, which never leaves the cluster; it holds each path named to the
// settings of the parts that reach the machine, merged as the agent merges
// them (settingsmerge): a difference is named under the part whose value
// takes effect there (settingsmerge.SourceOf), and a path no value of the
// settings gives is Talos's base, marked talosDefault: an apply puts the
// base's value back there. An extra path is named under the part that
// takes it away (a removal, a value replaced whole, a document deleted,
// settingsmerge.ExtraAt), or, where no part does, marked talosDefault.
// The report is kept as named; the matching paths are not listed.
//
// Settings the agent cannot give to the machine (their parts merge
// otherwise than Talos applies them in turn, a value they keep is not on
// the machine, or Talos keeps a field they remove) are a report of invalid
// entries only, each with one of the three fixed messages, at a path the settings themselves name, a path
// above one, or a document alone.

// CheckSettingsReport holds an agent's report of the settings form for one
// machine against the parts of the set (as for the whole form), and
// returns what is kept. reached are the role and label layers the agent
// says reached the machine; namesExtra says that the cluster allows config
// imports, without which an extra path may not be named.
func CheckSettingsReport(parts []WholePart, machineID string, reached []string, entries []server.IntentPathResult, namesExtra bool) ([]server.IntentPathResult, error) {
	layers, err := reachedParts(parts, machineID, reached)
	if err != nil {
		return nil, err
	}
	sp := make([]settingsmerge.Part, 0, len(layers))
	for _, l := range layers {
		sp = append(sp, settingsmerge.Part{Layer: l.Name, Text: l.Text})
	}
	seen := map[Path]bool{}
	invalid := 0
	for _, e := range entries {
		p := Path{Document: e.Document, Path: e.Path}
		if seen[p] || e.Document == "" {
			return nil, fmt.Errorf("%w: a path reported twice, or unnamed", ErrReport)
		}
		seen[p] = true
		if e.State == server.IntentInvalid {
			invalid++
		}
	}
	if invalid > 0 {
		if invalid != len(entries) {
			return nil, fmt.Errorf("%w: settings that cannot be given beside differences", ErrReport)
		}
		return checkSettingsInvalid(sp, entries)
	}
	r, err := settingsmerge.Merge(sp)
	if err != nil {
		return nil, fmt.Errorf("%w: the parts that reach the machine cannot be merged", ErrReport)
	}
	// The documents the settings name: by a value, or by their header
	// alone (which states the document).
	documents := map[string]bool{}
	for _, id := range r.Documents {
		documents[id] = true
	}
	for _, l := range r.Leaves {
		documents[l.Document] = true
	}
	out := make([]server.IntentPathResult, 0, len(entries))
	for _, e := range entries {
		if e.Message != nil || e.TalosDefault != nil {
			return nil, fmt.Errorf("%w: a path with a message, or marked by the agent", ErrReport)
		}
		p := Path{Document: e.Document, Path: e.Path}
		switch {
		case e.State == server.IntentExtra:
			// A path or a document only the machine holds: named only
			// where config imports are allowed, never one the settings
			// give.
			if !namesExtra {
				return nil, fmt.Errorf("%w: an extra path named where the cluster does not allow config imports", ErrReport)
			}
			switch layer, kind := settingsmerge.ExtraAt(r.Leaves, p); {
			case kind == settingsmerge.ExtraTaken:
				// A part takes it away (a removal, a value replaced
				// whole, a document deleted): named under that part, as
				// the agent names it, and not Talos's default.
				if deref(e.LayerId) != layer || (e.LayerId != nil && *e.LayerId == "") {
					return nil, fmt.Errorf("%w: a path a part takes away named under another part", ErrReport)
				}
			case kind == settingsmerge.ExtraBase && e.LayerId == nil:
				// Neither the settings nor the base give it: an apply
				// takes it away, back to Talos's default.
				e.TalosDefault = ptrTo(true)
			default:
				return nil, fmt.Errorf("%w: an extra path the settings give, or under a layer", ErrReport)
			}
		case e.State == server.IntentAbsent && e.Path == "":
			// A document the rendering holds and the machine does not:
			// of the settings, or of Talos's base.
			if e.LayerId != nil {
				return nil, fmt.Errorf("%w: a document named under a layer", ErrReport)
			}
			if !documents[e.Document] {
				e.TalosDefault = ptrTo(true)
			}
		case e.State == server.IntentDiffers || e.State == server.IntentAbsent:
			source := settingsmerge.SourceOf(r.Leaves, p)
			if deref(e.LayerId) != source || (e.LayerId != nil && *e.LayerId == "") {
				return nil, fmt.Errorf("%w: a path named under a part whose value does not take effect", ErrReport)
			}
			if !settingsmerge.Sets(r.Leaves, p) {
				e.TalosDefault = ptrTo(true)
			}
		default:
			return nil, fmt.Errorf("%w: a state a report of the settings form does not hold", ErrReport)
		}
		out = append(out, e)
	}
	return out, nil
}

// checkSettingsInvalid holds a report of settings that cannot be given to
// the machine: each entry invalid, with one of the three fixed messages,
// under no layer, at a path a part names or above one, or at a document a
// part names or the machine configuration's. Each part is read alone: the
// parts may not merge.
func checkSettingsInvalid(parts []settingsmerge.Part, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	var leaves []settingsmerge.Leaf
	for _, p := range parts {
		r, err := settingsmerge.Merge([]settingsmerge.Part{p})
		if err != nil {
			return nil, fmt.Errorf("%w: a part that reaches the machine cannot be read", ErrReport)
		}
		leaves = append(leaves, r.Leaves...)
	}
	named := func(e server.IntentPathResult) bool {
		if e.Path == "" && e.Document == "v1alpha1" {
			return true
		}
		for _, l := range leaves {
			if l.Document != e.Document {
				continue
			}
			lp := core.RenderNames(l.Names)
			if e.Path == "" || lp == e.Path || hasPrefixPath(lp, e.Path) {
				return true
			}
		}
		return false
	}
	for _, e := range entries {
		if e.Message == nil || (*e.Message != core.MsgSettingsUnmerged && *e.Message != core.MsgSettingsKeptAbsent && *e.Message != core.MsgSettingsTalosKeeps) {
			return nil, fmt.Errorf("%w: an invalid path without one of the settings' messages", ErrReport)
		}
		if e.LayerId != nil || e.TalosDefault != nil || !named(e) {
			return nil, fmt.Errorf("%w: an invalid path the settings do not name", ErrReport)
		}
	}
	return entries, nil
}

// hasPrefixPath says whether the path p is under the path q.
func hasPrefixPath(p, q string) bool {
	return len(p) > len(q) && p[:len(q)] == q && (p[len(q)] == '.' || p[len(q)] == '[')
}

// ServesSettings says whether this hub takes the text and every layer of
// an intent of the settings form, by the checks the agent judges them with
// (core.CheckSettings).
func ServesSettings(text string, layers []string) bool {
	for _, t := range append([]string{text}, layers...) {
		if t == "" {
			continue
		}
		if _, why := core.CheckSettings(t, redaction); why != "" {
			return false
		}
	}
	return true
}

// SettingsSetSummaries is SetSummaries for a set of the settings form:
// each part's paths as the part alone sets them (settingsmerge), each
// value once; a part the agent's checks refuse is one refused entry.
func SettingsSetSummaries(text string, layers []SetLayer, notCompared func(i int) int) []server.IntentPathSummary {
	var out []server.IntentPathSummary
	add := func(sums []server.IntentPathSummary, layer *string, n int) {
		for _, s := range sums {
			s.Position = int32(len(out) + 1)
			s.LayerId = layer
			s.NotCompared = int32(n)
			out = append(out, s)
		}
	}
	if text != "" {
		add(settingsSummaries(text), nil, notCompared(-1))
	}
	for i, l := range layers {
		id := l.ID
		add(settingsSummaries(l.Patches), &id, notCompared(i))
	}
	if out == nil {
		out = []server.IntentPathSummary{}
	}
	return out
}

// settingsSummaries are the summaries of one part of the settings form.
func settingsSummaries(text string) []server.IntentPathSummary {
	refused := func(reason server.IntentRefusalReason) []server.IntentPathSummary {
		return []server.IntentPathSummary{{Position: 1, Document: "v1alpha1", Refused: &reason}}
	}
	switch _, why := core.CheckSettings(text, redaction); why {
	case "":
	case core.SettingsSecret:
		return refused(server.SecretField)
	case core.SettingsIdentity:
		return refused(server.IdentityValue)
	default:
		return refused(server.NotYaml)
	}
	r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: text}})
	if err != nil {
		return refused(server.NotYaml)
	}
	var paths []Path
	for _, l := range r.Leaves {
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			paths = append(paths, Path{Document: l.Document})
			continue
		}
		paths = append(paths, Path{Document: l.Document, Path: core.RenderNames(l.Names)})
	}
	return Summaries(paths, 0)
}

// SettingsTextStates says, of an intent of the settings form, whether its
// own text states a path: the path itself, a field within it or a field
// that holds it, or the whole document. A text the agent's checks refuse
// states every path (it is applied to no machine); an empty text, or one
// that sets nothing, none.
func SettingsTextStates(text string) func(document, path string) bool {
	if _, why := core.CheckSettings(text, redaction); why != "" {
		return func(string, string) bool { return true }
	}
	r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: text}})
	if err != nil {
		return func(string, string) bool { return true }
	}
	// An empty map or a null gives no value: a path under it is the
	// base's.
	var paths []Path
	for _, l := range settingsmerge.Valued(r.Leaves) {
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			paths = append(paths, Path{Document: l.Document})
			continue
		}
		paths = append(paths, Path{Document: l.Document, Path: core.RenderNames(l.Names)})
	}
	return func(document, path string) bool {
		for _, p := range paths {
			if p.Document != document {
				continue
			}
			if p.Path == "" || p.Path == path || hasPrefixPath(path, p.Path) || hasPrefixPath(p.Path, path) {
				return true
			}
		}
		return false
	}
}
