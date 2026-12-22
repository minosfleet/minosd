package intentview

import (
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
)

// SettingsRevertPaths are the settings that differ between a version of the
// settings form that a revert takes back and the one it goes back to, part
// by part: a setting the earlier version says comes back (restore), one it
// does not say is no setting any more (unset). Nothing is unknown and
// nothing is computed for the new version: it is the earlier one, and the
// base holds what it does not say. The parts are those of the earlier
// version in their order, then those only the reverted one had. A layer
// that stood at another place among the others comes back there: each of
// its settings is said, since which part wins may change. One for other
// machines is the core.RevertError RevertTargetChanged.
func SettingsRevertPaths(earlier, reverted []core.RevertPart) ([]server.IntentRevertPath, error) {
	type at struct{ document, path string }
	read := func(p core.RevertPart) (order []at, said map[at]string, err error) {
		said = map[at]string{}
		if p.Patches == "" {
			return nil, said, nil
		}
		leaves, err := settingsmerge.ChangesOf(p.Patches)
		if err != nil {
			return nil, nil, err
		}
		for _, l := range leaves {
			k := at{l.Path.Document, l.Path.Path}
			v := "removed"
			if !l.Remove {
				b, err := yaml.Marshal(l.Node)
				if err != nil {
					return nil, nil, err
				}
				v = "=" + string(b)
			}
			if _, twice := said[k]; !twice {
				order = append(order, k)
			}
			said[k] = v
		}
		return order, said, nil
	}
	of := func(parts []core.RevertPart, layer string) core.RevertPart {
		if i := slices.IndexFunc(parts, func(p core.RevertPart) bool { return p.Layer == layer }); i >= 0 {
			return parts[i]
		}
		return core.RevertPart{Layer: layer}
	}
	parts := make([]string, 0, len(earlier)+len(reverted))
	for _, p := range append(slices.Clone(earlier), reverted...) {
		if !slices.Contains(parts, p.Layer) {
			parts = append(parts, p.Layer)
		}
	}
	out := []server.IntentRevertPath{}
	for _, layer := range parts {
		was, is := of(earlier, layer), of(reverted, layer)
		both := was.Target != "" && is.Target != ""
		if both && was.Target != is.Target {
			return nil, &core.RevertError{Reason: core.RevertTargetChanged, Path: &core.PartPath{Layer: layer}}
		}
		moved := both && was.Position != is.Position
		eOrder, e, err := read(was)
		if err != nil {
			return nil, err
		}
		rOrder, r, err := read(is)
		if err != nil {
			return nil, err
		}
		add := func(k at, action server.IntentRevertAction) {
			p := server.IntentRevertPath{Document: k.document, Path: k.path, Action: action}
			if layer != "" {
				id := layer
				p.LayerId = &id
			}
			out = append(out, p)
		}
		for _, k := range eOrder {
			if v, ok := r[k]; !ok || v != e[k] || moved {
				add(k, server.IntentRevertRestores)
			}
		}
		for _, k := range rOrder {
			if _, ok := e[k]; !ok {
				add(k, server.IntentRevertUnset)
			}
		}
	}
	return out, nil
}
