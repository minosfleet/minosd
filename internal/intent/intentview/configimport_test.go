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

	"github.com/minosfleet/minosd/internal/api/server"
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
	// Saved and applied, the proposal changes nothing: it is its read.
	if c := view.Check; c.Unchanged != 2 || len(c.Changing) != 0 || len(c.NotChecked) != 0 {
		t.Errorf("the check of a proposal against its own read: %+v", c)
	}
}

// Two control planes, one with an argument of its API server, and a
// worker: the other control plane holds the API server's document with no
// field the text writes, and its own part is that document's header alone.
// The proposal is one a save takes, with that part of no path.
func TestTheProposalOfADocumentHeaderAloneIsSaved(t *testing.T) {
	in, err := generate.NewInput("minosd-proposal", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion)
	if err != nil {
		t.Fatal(err)
	}
	var r ImportReading
	for i, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeControlPlane, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if !strings.Contains(string(raw), "kind: KubeAPIServerConfig\n") {
				t.Skip("the generated control plane has no KubeAPIServerConfig (1.13 form)")
			}
			raw = []byte(strings.Replace(string(raw), "kind: KubeAPIServerConfig\n", "kind: KubeAPIServerConfig\nextraArgs:\n  v: \"2\"\n", 1))
		}
		text, owned, err := intent.ReadWhole(raw)
		if err != nil {
			t.Fatalf("%s: %v", mt, err)
		}
		m := ImportMachine{ID: []string{"cp-1", "cp-2", "w-1"}[i], Role: []string{"controlplane", "controlplane", "worker"}[i], Text: text}
		for _, o := range owned {
			m.OwnedByUpgrades = append(m.OwnedByUpgrades, ImportPath{Document: o.Document, Path: o.Path})
		}
		r.Machines = append(r.Machines, m)
	}
	view, parts, err := ProposeImport("ci-000000000000000000000001", "cl-1", time.Unix(1_800_000_000, 0), r)
	if err != nil {
		t.Fatal(err)
	}
	for _, rp := range view.RefusedParts {
		t.Errorf("a refused part: %+v", rp)
	}
	bare := false
	for _, p := range parts {
		if p.Paths == 0 {
			bare = true
			if p.Target.MachineID != "cp-2" || !strings.Contains(p.Text, "kind: KubeAPIServerConfig\n") {
				t.Errorf("a part of no path: %+v", p)
			}
		}
	}
	if !bare {
		t.Error("no part of the API server's header alone")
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

// A worker that encrypts etcd with KMS holds the document with no secret
// in it, and the control plane does not hold it: the worker's layer holds
// it in clear, and the proposal is one a save takes.
func TestTheProposalOfAWorkerWithKMSIsSaved(t *testing.T) {
	enc := "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  apiVersion: apiserver.config.k8s.io/v1\n  kind: EncryptionConfiguration\n  resources:\n    - resources: [secrets]\n      providers:\n        - kms:\n            apiVersion: v2\n            name: kms1\n            endpoint: unix:///var/run/kms.sock\n        - identity: {}\n"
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
		if i == 1 {
			raw = append(raw, []byte("---\n"+enc)...)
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
	view, parts, err := ProposeImport("ci-000000000000000000000003", "cl-1", time.Unix(1_800_000_000, 0), r)
	if err != nil {
		t.Fatal(err)
	}
	inLayer := false
	for _, p := range parts {
		if p.Target.Kind != wholeimport.All && strings.Contains(p.Text, "kms1") {
			inLayer = true
		}
	}
	if !inLayer {
		t.Errorf("no layer holds the encryption configuration, so the case is not tried: %+v", parts)
	}
	for _, rp := range view.RefusedParts {
		t.Errorf("a refused part: %+v", rp)
	}
}

// A settings text the hub refuses names the field that is wrong; a secret is
// refused without a place.
func TestCheckSettingsTextNamesTheField(t *testing.T) {
	got := CheckSettingsText("machine:\n  nosuchfield: 1\n")
	if len(got) != 1 || got[0].Reason != server.UnknownField || got[0].Line != 2 || got[0].Path == nil || *got[0].Path != "machine.nosuchfield" {
		t.Errorf("a mistyped field: %+v", got)
	}
	got = CheckSettingsText("machine:\n  nosuchfield: 1\n  token: abc\n")
	if len(got) != 1 || got[0].Reason != server.SecretField || got[0].Path != nil {
		t.Errorf("a secret beside it: %+v", got)
	}
}
