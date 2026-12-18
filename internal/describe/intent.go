package describe

import (
	"fmt"
	"slices"
)

// MaxIntentLayers and MaxIntentText are the most layers an intent holds
// and the most bytes their texts hold together: a description that
// renders to more is refused. The hub's store holds the same numbers.
const (
	MaxIntentLayers = 100
	MaxIntentText   = 1 << 20
)

// IntentLayer is one layer of the intent a description renders to: a
// role layer when Role is set, else a match layer by Match. Position is
// its order among the intent's layers; From is the index of the
// description's layer it comes from.
type IntentLayer struct {
	Role     string
	Match    Match
	Text     string
	Position int
	From     int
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
			ps = append(ps, Problem{Where: fmt.Sprintf("spec.layers[%d].replace", i), What: "the hub does not apply replace yet: render this description offline, or write the layer without it"})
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
						add(IntentLayer{Match: m.Match, Text: l.Text, From: i})
					}
				}
			default:
				for _, m := range d.Machines {
					if m.Name == l.To.Machine {
						add(IntentLayer{Match: m.Match, Text: l.Text, From: i})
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
	case size > MaxIntentText:
		return nil, Problems{{Where: "spec.layers", What: fmt.Sprintf("renders to %d bytes of layer text in the intent (a copy for each layer it renders to): a hub keeps at most %d", size, MaxIntentText)}}
	}
	return out, nil
}
