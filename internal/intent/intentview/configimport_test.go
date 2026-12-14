package intentview

import (
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/intent"
)

// A cluster of one control plane and one worker, as Talos generates it,
// read by the agent: every part of the proposal is one a save takes. Its
// worker layer holds only values kept on the machine.
func TestTheProposalOfAGeneratedClusterIsSaved(t *testing.T) {
	in, err := generate.NewInput("minosd-proposal", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion)
	if err != nil {
		t.Fatal(err)
	}
	var r ImportReading
	for i, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		text, owned, err := intent.ReadWhole(raw)
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		m := ImportMachine{ID: []string{"cp-1", "w-1"}[i], Role: []string{"controlplane", "worker"}[i], Text: text}
		for _, o := range owned {
			m.OwnedByUpgrades = append(m.OwnedByUpgrades, ImportPath{Document: o.Document, Path: o.Path})
		}
		r.Machines = append(r.Machines, m)
	}
	view, parts, err := ProposeImport("ci-000000000000000000000001", "cl-1", time.Unix(1_800_000_000, 0), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) == 0 {
		t.Fatal("no part")
	}
	for _, rp := range view.RefusedParts {
		t.Errorf("a refused part: %+v", rp)
	}
}
