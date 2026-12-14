package intentview

import (
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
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

// A cluster of the 1.13 form, where a machine without a setting of its
// network holds `network: {}`: one worker names its host, so the empty
// map lands in a layer; the proposal is still one a save takes.
func TestTheProposalOfAClusterWithAnEmptyNetworkIsSaved(t *testing.T) {
	in, err := generate.NewInput("minosd-proposal", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, generate.WithVersionContract(config.TalosVersion1_13))
	if err != nil {
		t.Fatal(err)
	}
	var r ImportReading
	for i, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if p, err = p.PatchV1Alpha1(func(c *v1alpha1.Config) error {
				c.MachineConfig.MachineNetwork = &v1alpha1.NetworkConfig{}
				if i == 2 {
					c.MachineConfig.MachineNetwork.NetworkHostname = "w-2"
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		text, owned, err := intent.ReadWhole(raw)
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		m := ImportMachine{ID: []string{"cp-1", "w-1", "w-2"}[i], Role: []string{"controlplane", "worker", "worker"}[i], Text: text}
		for _, o := range owned {
			m.OwnedByUpgrades = append(m.OwnedByUpgrades, ImportPath{Document: o.Document, Path: o.Path})
		}
		r.Machines = append(r.Machines, m)
	}
	view, parts, err := ProposeImport("ci-000000000000000000000002", "cl-1", time.Unix(1_800_000_000, 0), r)
	if err != nil {
		t.Fatal(err)
	}
	empty := false
	for _, p := range parts {
		if p.Target.Kind != wholeimport.All && strings.Contains(p.Text, "network: {}") {
			empty = true
		}
	}
	if !empty {
		t.Errorf("no layer holds the empty network, so the case is not tried: %+v", parts)
	}
	for _, rp := range view.RefusedParts {
		t.Errorf("a refused part: %+v", rp)
	}
}
