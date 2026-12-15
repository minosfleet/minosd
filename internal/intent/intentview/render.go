package intentview

import (
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// MaxRenderedFields bounds a rendering's fields, as the contract does.
const MaxRenderedFields = 10000

// ErrRenderTooLarge says that a rendering holds more fields than the
// contract answers.
var ErrRenderTooLarge = errors.New("intentview: the rendering holds more fields than are answered")

// RenderFor renders a machine's configuration from an intent of the whole
// form: its text and its layers (ordered as they take effect, OrderLayers)
// that reach the machine, narrower over broader. A layer targeted by node
// labels is not rendered: the hub does not hold the labels, and it is
// named instead. machines are the cluster's; found is false when the
// machine is not one of them.
func RenderFor(text string, layers []SetLayer, machines []server.Machine, machineID string, version int64) (out server.IntentRendering, found bool, err error) {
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
	parts := []wholeimport.Layer{{Name: "", Text: text}}
	out = server.IntentRendering{MachineId: machineID, Version: version, LabelLayerIds: []string{}, Fields: []server.IntentRenderedField{}}
	for _, l := range layers {
		switch {
		case reach.ByLabels(l.ID):
			out.LabelLayerIds = append(out.LabelLayerIds, l.ID)
		case reach.Reaches(l.ID, *m):
			parts = append(parts, wholeimport.Layer{Name: l.ID, Text: l.Patches})
		}
	}
	r, err := wholeimport.Render(parts)
	if err != nil {
		return out, true, err
	}
	if len(r.Sources) > MaxRenderedFields {
		return out, true, ErrRenderTooLarge
	}
	out.Text = r.Text
	for _, s := range r.Sources {
		f := server.IntentRenderedField{Document: s.Path.Document, Path: s.Path.Path, Kept: s.Kept}
		if s.Layer != "" {
			f.LayerId = ptrTo(s.Layer)
		}
		if s.Line > 0 {
			f.Line = ptrTo(int32(s.Line))
		}
		out.Fields = append(out.Fields, f)
	}
	return out, true, nil
}
