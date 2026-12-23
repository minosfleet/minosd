package settingsmerge

import (
	"errors"
	"slices"

	"github.com/siderolabs/talos/pkg/machinery/config"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// ErrInTurn says that Talos refuses the parts applied one after another.
var ErrInTurn = errors.New("settingsmerge: Talos refuses the parts applied one after another")

// InTurn is the base with each settings text patched in after the other by
// Talos's patcher; an empty text says nothing.
func InTurn(base config.Provider, texts ...string) (config.Provider, error) {
	var all []talosbase.Settings
	for _, text := range texts {
		if text == "" {
			continue
		}
		s, err := talosbase.Compile([]byte(text))
		if err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return talosbase.RenderInTurn(base, all...)
}

// CrossCheck compares out, the base with the merged settings, with the
// base with each text patched in after the other by Talos's patcher, and
// gives where they differ. A difference is allowed only at lists, the paths
// where a narrower list replaced a broader one whole (talosctl would append
// it). A text Talos refuses in turn is ErrInTurn. The merge has no types,
// Talos's merger has (pointer or value, a list replaced or appended), and
// only the two agreeing is taken.
func CrossCheck(base, out config.Provider, texts, lists []string) ([]talosbase.Diff, error) {
	each, err := InTurn(base, texts...)
	if err != nil {
		return nil, ErrInTurn
	}
	d, err := talosbase.Diffs(each, out)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(d, func(p talosbase.Diff) bool { return accepted(lists, p) }), nil
}

// accepted says whether the difference d is one taken by design: d is
// exactly at a path where a narrower list replaced a broader one whole
// (lists, ListKey), not above it or under it.
func accepted(lists []string, d talosbase.Diff) bool {
	return d.Only == "" && slices.Contains(lists, ListKey(d.ID, d.Names))
}
