package intentview

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/describe"
)

// Two machines whose keys the agent reads as one would get each other's
// layers: refused, by place, without the key.
func TestTwoMachinesOfOneKeyAreRefused(t *testing.T) {
	d := &describe.Description{
		Machines: []describe.Machine{
			{Name: "a", Role: "worker", Match: describe.Match{Key: "mac", Value: "AA-BB-CC-DD-EE-01"}},
			{Name: "b", Role: "controlplane", Match: describe.Match{Key: "mac", Value: "aa:bb:cc:dd:ee:01"}},
			{Name: "c", Role: "worker", Match: describe.Match{Key: "hostname", Value: "c"}},
		},
		Layers: []describe.Layer{{To: describe.Target{Machine: "a"}, Text: "a: b\n"}},
	}
	ps := RenderProblems(d)
	if len(ps) != 1 || !strings.Contains(ps.Error(), "spec.machines[1].match.mac: names the machine spec.machines[0] names") {
		t.Fatalf("%v", ps)
	}
	if strings.Contains(strings.ToLower(ps.Error()), "aa:bb") || strings.Contains(strings.ToLower(ps.Error()), "aa-bb") {
		t.Error("a problem repeats the key")
	}
	d.Machines[1].Match.Value = "aa:bb:cc:dd:ee:02"
	if ps := RenderProblems(d); ps != nil {
		t.Errorf("distinct keys: %v", ps)
	}
}
