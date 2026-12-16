package intentview

import (
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// The check counts a machine changed when the parts that reach it no
// longer give back its read, and one it cannot render as not checked.
func TestTheCheckSaysWhatAProposalWouldChange(t *testing.T) {
	in, err := generate.NewInput("minosd-proposal", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion)
	if err != nil {
		t.Fatal(err)
	}
	var ms []wholeimport.Machine
	for i, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		text, _, err := intent.ReadWhole(raw)
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, wholeimport.Machine{ID: []string{"cp-1", "w-1"}[i], Role: wholeimport.Role([]string{"controlplane", "worker"}[i]), Text: text})
	}
	prop, err := wholeimport.Propose(ms, intent.IsIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if c := CheckProposal(prop.Parts, ms); c.Unchanged != 2 || len(c.Changing) != 0 || len(c.NotChecked) != 0 {
		t.Fatalf("the proposal against its own read: %+v", c)
	}
	// Without the common part, every machine misses its common fields.
	var rest []wholeimport.Part
	for _, p := range prop.Parts {
		if p.Target.Kind != wholeimport.All {
			rest = append(rest, p)
		}
	}
	c := CheckProposal(rest, ms)
	if c.Unchanged != 0 || len(c.Changing) != 2 || len(c.NotChecked) != 0 {
		t.Fatalf("without the common part: %+v", c)
	}
	for _, m := range c.Changing {
		if m.Paths < 1 {
			t.Errorf("%s changes and names no path", m.MachineId)
		}
	}
	// A part that cannot be read leaves every machine it reaches unchecked.
	broken := append([]wholeimport.Part{{Target: wholeimport.Target{Kind: wholeimport.All}, Text: "machine: [\n"}}, rest...)
	if c := CheckProposal(broken, ms); c.Unchanged != 0 || len(c.NotChecked) != 2 {
		t.Errorf("with a part that cannot be read: %+v", c)
	}
}
