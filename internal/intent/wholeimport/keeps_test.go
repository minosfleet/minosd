package wholeimport

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// overBase is overRole of a worker.
func overBase(t *testing.T, contract string, texts ...string) (leaves []settingsmerge.Leaf, order []string, base, out config.Provider) {
	t.Helper()
	return overRole(t, contract, machine.TypeWorker, texts...)
}

// overRole is Talos's generated machine of the contract and role, the texts
// merged as layers over it, broader first, and their names in that order.
func overRole(t *testing.T, contract string, role machine.Type, texts ...string) (leaves []settingsmerge.Leaf, order []string, base, out config.Provider) {
	t.Helper()
	c := talosbase.ContractNamed(contract)
	b, err := secrets.NewBundle(secrets.NewFixedClock(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)), c)
	if err != nil {
		t.Fatal(err)
	}
	base, err = talosbase.Base(talosbase.Inputs{ClusterName: "example", Endpoint: "https://10.9.0.10:6443", Kubernetes: "1.36.3", Contract: c}, b, role)
	if err != nil {
		t.Fatal(err)
	}
	var parts []settingsmerge.Part
	for i, text := range texts {
		order = append(order, string(rune('a'+i)))
		parts = append(parts, settingsmerge.Part{Layer: order[i], Text: text})
	}
	r, err := settingsmerge.Merge(parts)
	if err != nil {
		t.Fatal(err)
	}
	if out, err = settingsmerge.InTurn(base, texts...); err != nil {
		t.Fatal(err)
	}
	return r.Leaves, order, base, out
}

const (
	noSeccomp = "machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n"
	kubelet   = "apiVersion: v1alpha1\nkind: KubeletConfig\ndefaultRuntimeSeccompProfileEnabled: false\n"
)

// The 1.13 contract writes the kubelet's field into the machine
// configuration, the 1.14 one into a KubeletConfig (Talos's
// config/generate): there the removal takes nothing away, whichever part
// says the document's own value.
func TestAFieldAnotherDocumentGovernsIsKept(t *testing.T) {
	const path = "machine.kubelet.defaultRuntimeSeccompProfileEnabled"
	for name, c := range map[string]struct {
		contract string
		texts    []string
		kept     bool
	}{
		"Talos's own document":                 {"1.14", []string{noSeccomp}, true},
		"Talos's own document, stated besides": {"1.14", []string{noSeccomp + "---\n" + kubelet}, true},
		"the field":                            {"1.13", []string{noSeccomp}, false},
	} {
		leaves, order, base, out := overBase(t, c.contract, c.texts...)
		got, err := KeptElsewhere(leaves, order, base, out)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var want []intent.Path
		if c.kept {
			want = []intent.Path{{Document: "v1alpha1", Path: path}}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// Which part states the document decides, where the base does not hold it:
// the 1.13 contract writes one label of a control plane into
// machine.nodeLabels, no taint and nothing on a worker, and no KubeSpan
// anywhere (Talos's config/generate).
func TestARemovalCountsByThePartThatStatesTheDocument(t *testing.T) {
	const (
		noLabels = "machine:\n  nodeLabels: !remove\n"
		noTaints = "machine:\n  nodeTaints: !remove\n"
		noSpan   = "machine:\n  network:\n    kubespan: !remove\n"
		labels   = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: gold\n"
		both     = labels + "taints:\n  dedicated: gold:NoSchedule\n"
		span     = "apiVersion: v1alpha1\nkind: KubeSpanConfig\nenabled: true\nmtu: 1400\n"
		spanOff  = "apiVersion: v1alpha1\nkind: KubeSpanConfig\nenabled: false\n"
	)
	cp, worker := machine.TypeControlPlane, machine.TypeWorker
	for name, c := range map[string]struct {
		role  machine.Type
		texts []string
		kept  string
	}{
		"Talos's labels make room for a broader part's document":     {cp, []string{labels, noLabels}, ""},
		"no labels of Talos's: the broader part's document stays":    {worker, []string{labels, noLabels}, "machine.nodeLabels"},
		"no labels of Talos's: the same part states the document":    {worker, []string{noLabels + "---\n" + labels}, ""},
		"no labels of Talos's: a narrower part states the document":  {worker, []string{noLabels, labels}, ""},
		"no taint of Talos's, though its labels stood in the way":    {cp, []string{noLabels + "---\n" + both, noTaints}, "machine.nodeTaints"},
		"the part states one value, a broader part's others stay on": {worker, []string{span, noSpan + "---\n" + spanOff}, "machine.network.kubespan"},
	} {
		leaves, order, base, out := overRole(t, "1.13", c.role, c.texts...)
		got, err := KeptElsewhere(leaves, order, base, out)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var want []intent.Path
		if c.kept != "" {
			want = []intent.Path{{Document: "v1alpha1", Path: c.kept}}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// A field Talos has none of is not decided, and hides nothing decided beside it.
func TestARemovalOfNoFieldIsNotDecided(t *testing.T) {
	leaves, order, base, out := overBase(t, "1.14", noSeccomp)
	other, err := settingsmerge.Merge([]settingsmerge.Part{{Layer: "a", Text: "machine:\n  nope: !remove\n"}})
	if err != nil {
		t.Fatal(err)
	}
	leaves = append(other.Leaves, leaves...)
	by, undecided, err := Governed(context.Background(), leaves, order, base, out)
	if err != nil || len(by) != 1 || !slices.Equal(by[0].Kinds, []string{"KubeletConfig"}) ||
		!slices.Equal(undecided, []intent.Path{{Document: "v1alpha1", Path: "machine.nope"}}) {
		t.Errorf("%+v, undecided %v, %v", by, undecided, err)
	}
	if got, err := KeptElsewhere(leaves, order, base, out); err == nil {
		t.Errorf("the agent is told %v of a removal that is not decided", got)
	}
}

// The check of a request that ended stops, and says nothing it did not find.
func TestTheRemovalsAreNotReadPastTheContext(t *testing.T) {
	leaves, order, base, out := overBase(t, "1.14", noSeccomp)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if by, undecided, err := Governed(ctx, leaves, order, base, out); !errors.Is(err, context.Canceled) || by != nil || undecided != nil {
		t.Errorf("%v %v %v, want the context's error alone", by, undecided, err)
	}
}
