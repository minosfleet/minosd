package intentview

import (
	"fmt"

	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// SetPart is a part of a set: the text (ID "") or a layer, in the order
// they take effect. Machine is the machine id a layer for one machine
// reaches.
type SetPart struct {
	ID         string
	Text       string
	Machine    string
	ForMachine bool
}

// reachedParts are the parts of a set that reach a machine, in the order
// they take effect: the text, the role and label layers reached says
// reached it (the hub cannot see a machine's labels), and the layer for
// that machine (the hub's own to tell); none may. A layer said twice, a
// layer for one machine said, or one the set does not hold is refused.
func reachedParts(parts []SetPart, machineID string, reached []string) ([]wholeimport.Layer, error) {
	said := map[string]bool{}
	for _, id := range reached {
		if id == "" || said[id] {
			return nil, fmt.Errorf("%w: a layer said to reach the machine twice, or empty", ErrReport)
		}
		said[id] = true
	}
	var layers []wholeimport.Layer
	for _, p := range parts {
		switch {
		case p.ID == "":
			if p.Text != "" {
				layers = append(layers, wholeimport.Layer{Text: p.Text})
			}
		case p.ForMachine:
			if said[p.ID] {
				return nil, fmt.Errorf("%w: a layer for one machine said to reach it", ErrReport)
			}
			if p.Machine == machineID {
				layers = append(layers, wholeimport.Layer{Name: p.ID, Text: p.Text})
			}
		case said[p.ID]:
			delete(said, p.ID)
			layers = append(layers, wholeimport.Layer{Name: p.ID, Text: p.Text})
		}
	}
	if len(said) > 0 {
		return nil, fmt.Errorf("%w: it names a layer the intent does not hold", ErrReport)
	}
	return layers, nil
}
