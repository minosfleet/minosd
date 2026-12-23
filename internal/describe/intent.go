package describe

import (
	"fmt"
	"slices"
)

// MaxIntentLayers is the most layers an intent holds, as the hub's store
// keeps it. A rendering's layer text, with IntentLayerFrame bytes for each
// layer, is at most MaxIntentAnswer: what the agent reads of an intent in
// one answer (256 KiB, and 4 KiB more for the answer's own fields). The
// frame is the most a layer's id, rank, position, digest, key and resolved
// address take on the link; a test measures it. A description that renders
// to more is refused, so that the agent can always read its intent.
const (
	MaxIntentLayers  = 100
	MaxIntentAnswer  = 256 << 10
	IntentLayerFrame = 512
)

// replaceNotKept is why a hub does not keep a layer with `replace`, by
// whether the base is generated.
var replaceNotKept = map[bool]string{
	false: "the hub does not apply replace yet: render this description offline, or write the layer without it",
	true:  "the hub does not apply replace yet: over a generated base, tag the value in the layer with !replace instead (a list replaces a broader one without it)",
}

// IntentLayer is one layer of the intent a description renders to: a
// role layer when Role is set, else a match layer by Match, held to
// MachineRole, the role the description gives that machine: the agent
// lets the layer reach the machine only when it is of that role. Position
// is its order among the intent's layers; From is the index of the
// description's layer it comes from.
type IntentLayer struct {
	Role        string
	Match       Match
	MachineRole string
	Text        string
	Position    int
	From        int
}

// IntentLayers renders the description into the layers of an intent of
// the patches form, with no text of its own, that give every machine the
// description's layers in the order Steps gives them: `to: all` is a pair
// of role layers before every `to: role`; a group is one match layer per
// member before every `to: machine`; a machine is a match layer by its
// key. Role layers rank before match layers in an intent, and within a
// rank the positions follow the description's ranks, then the file's
// order. A layer with `replace` is refused: the hub does not apply it yet.
func (d *Description) IntentLayers() ([]IntentLayer, Problems) {
	var ps Problems
	for i, l := range d.Layers {
		if len(l.Replace) > 0 {
			ps = append(ps, Problem{Where: fmt.Sprintf("spec.layers[%d].replace", i), What: replaceNotKept[d.Base == BaseGenerated]})
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	var out []IntentLayer
	add := func(l IntentLayer) {
		l.Position = len(out)
		out = append(out, l)
	}
	for rank := 0; rank <= 3; rank++ {
		for i, l := range d.Layers {
			if l.To.rank() != rank {
				continue
			}
			switch {
			case l.To.All:
				add(IntentLayer{Role: "controlplane", Text: l.Text, From: i})
				add(IntentLayer{Role: "worker", Text: l.Text, From: i})
			case l.To.Role != "":
				add(IntentLayer{Role: l.To.Role, Text: l.Text, From: i})
			case l.To.Group != "":
				for _, m := range d.Machines {
					if slices.Contains(m.Groups, l.To.Group) {
						add(IntentLayer{Match: m.Match, MachineRole: m.Role, Text: l.Text, From: i})
					}
				}
			default:
				for _, m := range d.Machines {
					if m.Name == l.To.Machine {
						add(IntentLayer{Match: m.Match, MachineRole: m.Role, Text: l.Text, From: i})
					}
				}
			}
		}
	}
	size := 0
	for _, l := range out {
		size += len(l.Text)
	}
	switch {
	case len(out) > MaxIntentLayers:
		return nil, Problems{{Where: "spec.layers", What: fmt.Sprintf("renders to %d layers of the intent (a pair for each `to: all`, one for each member of a group): a hub keeps at most %d", len(out), MaxIntentLayers)}}
	case size+len(out)*IntentLayerFrame > MaxIntentAnswer:
		return nil, Problems{{Where: "spec.layers", What: fmt.Sprintf("renders to %d bytes of layer text in %d layers of the intent (a copy for each layer it renders to): with %d bytes for each layer's id and key, more than the %d the agent reads of an intent at once", size, len(out), IntentLayerFrame, MaxIntentAnswer)}}
	}
	return out, nil
}
