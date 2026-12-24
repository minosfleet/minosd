package intentview

import (
	"errors"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// RenderSettingsFor gives what an intent sets on a machine: the settings texts of its text and of the layers (ordered as
// they take effect, OrderLayers) that reach the machine, merged by the
// merge the agent builds with (settingsmerge), narrower over broader, and
// each value with the part that set it. It is not the machine's
// configuration: the rest is Talos's base, which only the agent makes,
// from the cluster's secrets. A layer targeted by node labels is not
// merged, since the hub does not hold the labels, and is named. found is false when the machine is
// not one of machines.
func RenderSettingsFor(text string, layers []SetLayer, machines []server.Machine, machineID string, version int64) (out server.IntentRendering, found bool, err error) {
	var m *server.Machine
	for i := range machines {
		if machines[i].Id == machineID {
			m = &machines[i]
		}
	}
	if m == nil {
		return out, false, nil
	}
	reach := NewSetReach(layers, machines)
	parts := []settingsmerge.Part{{Text: text}}
	out = server.IntentRendering{MachineId: machineID, Version: version, LabelLayerIds: []string{}, Fields: []server.IntentRenderedField{}}
	for _, l := range layers {
		switch {
		case reach.ByLabels(l.ID):
			out.LabelLayerIds = append(out.LabelLayerIds, l.ID)
		case reach.Reaches(l.ID, *m):
			parts = append(parts, settingsmerge.Part{Layer: l.ID, Text: l.Patches})
		}
	}
	r, err := settingsmerge.Merge(parts)
	if err != nil {
		return out, true, err
	}
	if len(r.Leaves) > MaxRenderedFields {
		return out, true, ErrRenderTooLarge
	}
	lines, err := settingsLines(r.Merged)
	if err != nil {
		return out, true, err
	}
	out.Text = r.Merged
	for _, l := range r.Leaves {
		// A map a narrower removal emptied is in the made text, which the
		// agent applies after the merged one: it sets no value.
		if l.Made() {
			continue
		}
		f := server.IntentRenderedField{Document: l.Document, Path: core.RenderNames(l.Names), Kept: l.Node() != nil && l.Node().Tag == talosbase.KeptTag}
		if l.Layer != "" {
			f.LayerId = ptrTo(l.Layer)
		}
		if n := lines(l.Document, l.Names); n > 0 {
			f.Line = ptrTo(int32(n))
		}
		out.Fields = append(out.Fields, f)
	}
	return out, true, nil
}

// errSettingsText says that the merged text could not be read back.
var errSettingsText = errors.New("intentview: the merged settings cannot be read")

// settingsLines reads a merged settings text and gives the line, from 1,
// of the key at a document's field names; 0 when it is not there.
func settingsLines(text string) (func(doc string, names []string) int, error) {
	byID := map[string]*yaml.Node{}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(d.Content) != 1 {
			return nil, errSettingsText
		}
		id, _ := settingsmerge.DocID(d.Content[0])
		byID[id] = d.Content[0]
	}
	return func(doc string, names []string) int {
		at, line := byID[doc], 0
		for _, name := range names {
			if at == nil || at.Kind != yaml.MappingNode {
				return 0
			}
			var next *yaml.Node
			for j := 0; j+1 < len(at.Content); j += 2 {
				if at.Content[j].Value == name {
					next, line = at.Content[j+1], at.Content[j].Line
					break
				}
			}
			if next == nil {
				return 0
			}
			at = next
		}
		return line
	}, nil
}

// ErrLabelLayers says that the intent has layers targeted by node labels:
// which of them reach the machine, and so where its values come from,
// the hub cannot tell.
var ErrLabelLayers = errors.New("intentview: layers targeted by node labels")

// ErrRenderingUnread says that the agent's rendering kept with an import
// cannot be read back as a configuration.
var ErrRenderingUnread = errors.New("intentview: the agent's rendering cannot be read")

// RenderSettingsWhole gives a machine's whole configuration as the agent
// rendered it from an intent of the settings form (rendered: Talos's base
// and the settings, the cluster's secrets `!kept`, as a config import's
// read holds it), each field with what gives it: a part of the intent, by
// the same merge as RenderSettingsFor, or Talos's base (TalosDefault): a
// kept value no setting gives is the base's too, from the cluster's
// secrets, and stays on the machine.
func RenderSettingsWhole(text string, layers []SetLayer, machines []server.Machine, machineID string, version int64, rendered string) (out server.IntentRendering, found bool, err error) {
	settings, found, err := RenderSettingsFor(text, layers, machines, machineID, version)
	if err != nil || !found {
		return out, found, err
	}
	if len(settings.LabelLayerIds) > 0 {
		return out, true, ErrLabelLayers
	}
	var m server.Machine
	for i := range machines {
		if machines[i].Id == machineID {
			m = machines[i]
		}
	}
	reach := NewSetReach(layers, machines)
	parts := []settingsmerge.Part{{Text: text}}
	for _, l := range layers {
		if reach.Reaches(l.ID, m) {
			parts = append(parts, settingsmerge.Part{Layer: l.ID, Text: l.Patches})
		}
	}
	merged, err := settingsmerge.Merge(parts)
	if err != nil {
		return out, true, err
	}
	valued := settingsmerge.Valued(merged.Leaves)
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: rendered}})
	if err != nil {
		return out, true, ErrRenderingUnread
	}
	if len(r.Sources) > MaxRenderedFields {
		return out, true, ErrRenderTooLarge
	}
	out = server.IntentRendering{MachineId: machineID, Version: version, LabelLayerIds: []string{}, Fields: make([]server.IntentRenderedField, 0, len(r.Sources)), Text: r.Text}
	for _, s := range r.Sources {
		f := server.IntentRenderedField{Document: s.Path.Document, Path: s.Path.Path, Kept: s.Kept}
		if s.Line > 0 {
			f.Line = ptrTo(int32(s.Line))
		}
		if settingsmerge.Sets(valued, s.Path) {
			if layer := settingsmerge.SourceOf(valued, s.Path); layer != "" {
				f.LayerId = ptrTo(layer)
			}
		} else {
			f.TalosDefault = ptrTo(true)
		}
		out.Fields = append(out.Fields, f)
	}
	return out, true, nil
}
