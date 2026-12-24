package describe

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// intentOrder is the order an intent applies its layers to one machine:
// the role layers of its role, then the match layers of its key, each
// rank by position (the intent's rule; ids never tie here).
func intentOrder(ls []IntentLayer, m Machine) []string {
	var reach []IntentLayer
	for _, l := range ls {
		if (l.Role != "" && l.Role == m.Role) || (l.Role == "" && l.Match == m.Match) {
			reach = append(reach, l)
		}
	}
	rank := func(l IntentLayer) int {
		if l.Role != "" {
			return 1
		}
		return 3
	}
	slices.SortStableFunc(reach, func(a, b IntentLayer) int {
		return cmp.Or(rank(a)-rank(b), a.Position-b.Position)
	})
	var out []string
	for _, l := range reach {
		out = append(out, l.Text)
	}
	return out
}

func stepTexts(d *Description, m Machine) []string {
	var out []string
	for _, i := range d.reaching(m) {
		out = append(out, d.Layers[i].Text)
	}
	return out
}

// Every machine gets from the rendered intent the layers the offline
// render gives it, in the same order.
func TestTheIntentGivesEachMachineTheDescriptionsSteps(t *testing.T) {
	d, err := Load(filepath.Join("testdata", "example", "cluster.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ps := d.IntentLayers(); len(ps) != 1 || !strings.Contains(ps.Error(), "spec.layers[0].replace: the hub does not apply replace: tag the value") {
		t.Fatalf("replace: %v", ps)
	}
	d.Layers[0].Replace = nil
	// A second group and a second machine layer, in an order that the
	// ranks must undo: machine, all, group, role, group, machine.
	d.Machines[2].Groups = []string{"edge"}
	d.Machines[1].Groups = append(d.Machines[1].Groups, "edge")
	d.Layers = append([]Layer{{To: Target{Machine: "w-2"}, Text: "w-2\n"}}, d.Layers...)
	d.Layers = append(d.Layers,
		Layer{To: Target{Group: "edge"}, Text: "edge\n"},
		Layer{To: Target{Role: "controlplane"}, Text: "cp\n"},
		Layer{To: Target{All: true}, Text: "all-2\n"},
	)
	ls, ps := d.IntentLayers()
	if ps != nil {
		t.Fatal(ps)
	}
	for _, m := range d.Machines {
		want, got := stepTexts(d, m), intentOrder(ls, m)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the intent gives\n%q\nthe render gives\n%q", m.Name, got, want)
		}
		if len(want) < 3 {
			t.Errorf("%s: only %d layers: the case proves little", m.Name, len(want))
		}
	}
	// Every layer is a role layer or a match layer by a key the file gave,
	// held to the role the file gives that machine.
	for _, l := range ls {
		if (l.Role == "") == (l.Match == Match{}) {
			t.Errorf("layer %d: role %q, match %v", l.Position, l.Role, l.Match)
		}
		if l.Role != "" && l.MachineRole != "" {
			t.Errorf("layer %d: a role layer held to a machine's role %q", l.Position, l.MachineRole)
		}
		for _, m := range d.Machines {
			if l.Role == "" && m.Match == l.Match && l.MachineRole != m.Role {
				t.Errorf("layer %d for %s: held to %q, the file says %q", l.Position, m.Name, l.MachineRole, m.Role)
			}
		}
	}
}

func TestADescriptionThatRendersToTooManyLayersIsRefused(t *testing.T) {
	d, err := Load(filepath.Join("testdata", "example", "cluster.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	d.Layers = nil
	for i := range 51 {
		d.Layers = append(d.Layers, Layer{To: Target{All: true}, Text: fmt.Sprintf("a: %d\n", i)})
	}
	if _, ps := d.IntentLayers(); !strings.Contains(ps.Error(), "renders to 102 layers of the intent") {
		t.Errorf("%v", ps)
	}
	d.Layers = d.Layers[:50]
	if ls, ps := d.IntentLayers(); ps != nil || len(ls) != 100 {
		t.Errorf("100 layers: %d %v", len(ls), ps)
	}
}

// The bound counts each layer's frame beside its text: 100 layers whose
// text alone is under what the agent reads are refused once the frames
// pass it, and kept a byte below.
func TestARenderingsBoundCountsEachLayersFrame(t *testing.T) {
	d, err := Load(filepath.Join("testdata", "example", "cluster.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	room := MaxIntentAnswer - 100*IntentLayerFrame
	at := func(total int) []Layer {
		var ls []Layer
		for i := range 50 {
			n := total / 100
			if i == 0 {
				n += (total - 100*n) / 2
			}
			ls = append(ls, Layer{To: Target{All: true}, Text: "#" + strings.Repeat("x", n-2) + "\n"})
		}
		return ls
	}
	d.Layers = at(room)
	if ls, ps := d.IntentLayers(); ps != nil || len(ls) != 100 {
		t.Errorf("at the bound: %d %v", len(ls), ps)
	}
	d.Layers = at(room + 2)
	if _, ps := d.IntentLayers(); !strings.Contains(ps.Error(), "the agent reads of an intent at once") {
		t.Errorf("past the bound by its frames: %v", ps)
	}
}
