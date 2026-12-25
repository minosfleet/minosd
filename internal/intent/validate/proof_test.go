package validate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
)

const apiServerArgs = "cluster:\n  apiServer:\n    extraArgs:\n      audit-log-maxage: \"7\"\n"

func on(t *testing.T, text, line string, roles []machine.Type, held []Held) []Problem {
	t.Helper()
	ps, err := SettingsOn(context.Background(), text, line, roles, held)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

var (
	controlPlanes = []machine.Type{machine.TypeControlPlane}
	workers       = []machine.Type{machine.TypeWorker}
	// A control plane first configured on 1.14 holds a KubeAPIServerConfig;
	// one upgraded from 1.13 does not.
	cp114 = Held{Role: machine.TypeControlPlane, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeAPIServerConfig", "KubeNodeConfig"}}
	cp113 = Held{Role: machine.TypeControlPlane, Kinds: []string{"v1alpha1", "HostnameConfig"}}
	w114  = Held{Role: machine.TypeWorker, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeNodeConfig"}}
)

// cluster.apiServer beside a KubeAPIServerConfig the cluster's machines
// hold is an error, and the schema's "Talos still takes it" is not said.
func TestAConflictTheClusterHoldsIsAnError(t *testing.T) {
	ps := on(t, apiServerArgs, "1.14", controlPlanes, []Held{cp114, cp114, cp113})
	if !find(ps, func(p Problem) bool {
		return p.Severity == Error && p.Kind == Conflict && p.Path == "cluster.apiServer" && p.Line == 2 &&
			strings.Contains(p.Message, "on 2 machines of this cluster, which hold a KubeAPIServerConfig document") &&
			strings.Contains(p.Hint, "set it in a KubeAPIServerConfig document")
	}) {
		t.Errorf("no error for the conflict two machines hold:%s", show(ps))
	}
	if find(ps, func(p Problem) bool { return strings.Contains(p.Message, "Talos still takes it") }) {
		t.Errorf("the schema says Talos takes what the cluster refuses:%s", show(ps))
	}
}

// Without a machine that holds the cause, or without the cluster's
// machines at all, the conflict stays a warning.
func TestAConflictNoMachineHoldsStaysAWarning(t *testing.T) {
	// A control plane upgraded from 1.13 to which its owner added a
	// VolumeConfig holds a document only 1.14's configurations have, and
	// not the one Talos refuses the text beside.
	volume := Held{Role: machine.TypeControlPlane, Kinds: []string{"v1alpha1", "HostnameConfig", "VolumeConfig"}}
	for name, held := range map[string][]Held{"none known": nil, "upgraded only": {cp113}, "workers only": {w114}, "another document": {volume}} {
		ps := on(t, apiServerArgs, "1.14", nil, held)
		if e := errorsOf(ps); len(e) != 0 {
			t.Errorf("%s: errors:%s", name, show(ps))
		}
		if !find(ps, func(p Problem) bool { return p.Kind == Conflict && strings.Contains(p.Message, "only") }) {
			t.Errorf("%s: no warning for the conflict:%s", name, show(ps))
		}
	}
}

// machine.nodeLabels on a worker that holds a KubeNodeConfig: an error.
func TestNodeLabelsBesideTheWorkersKubeNodeConfigIsAnError(t *testing.T) {
	ps := on(t, nodeLabels, "1.14", workers, []Held{w114})
	if !find(ps, func(p Problem) bool {
		return p.Severity == Error && p.Kind == Conflict && p.Path == "machine.nodeLabels" && strings.Contains(p.Message, "a KubeNodeConfig document")
	}) {
		t.Errorf("no error:%s", show(ps))
	}
}

// A conflict Talos raises for a field (machine.nodeLabels of a control
// plane upgraded from 1.13, beside a KubeNodeConfig of the text) proves
// nothing: the hub does not know the machines' fields.
func TestAConflictOfAFieldProvesNothing(t *testing.T) {
	ps := on(t, kubeNodeConfig, "1.14", controlPlanes, []Held{cp113})
	if e := errorsOf(ps); len(e) != 0 {
		t.Errorf("errors:%s", show(ps))
	}
}

// machine.install on a worker first configured on 1.14, which holds an
// UnattendedInstallConfig: Talos refuses it ("... is incompatible with
// v1alpha1 config (.machine.install)"), so the validation says so.
func TestInstallBesideTheUnattendedInstallConfigIsAnError(t *testing.T) {
	text := "machine:\n  install:\n    extraKernelArgs:\n      - console=ttyS1\n"
	held := Held{Role: machine.TypeWorker, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeNodeConfig", "UnattendedInstallConfig"}}
	ps := on(t, text, "1.14", workers, []Held{held})
	if !find(ps, func(p Problem) bool {
		return p.Severity == Error && p.Kind == Conflict && p.Path == "machine.install" && strings.Contains(p.Message, "an UnattendedInstallConfig document")
	}) {
		t.Errorf("no error for machine.install beside the UnattendedInstallConfig the worker holds:%s", show(ps))
	}
	// The schema's word on the field is corrected: Talos refuses it here.
	if !find(ps, func(p Problem) bool {
		return p.Severity == Warning && p.Path == "machine.install" &&
			strings.HasSuffix(p.Message, "; Talos refuses it on machines of this cluster (the conflict at machine.install)")
	}) {
		t.Errorf("the schema's warning does not say Talos refuses machine.install here:%s", show(ps))
	}
	if find(ps, func(p Problem) bool { return strings.Contains(p.Message, "Talos still takes it") }) {
		t.Errorf("the schema says Talos takes what the cluster refuses:%s", show(ps))
	}
}

const seccompRemoved = "machine:\n  sysctls:\n    a.b: \"1\"\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n"

func under(t *testing.T, text, line, contract string, present []machine.Type, held []Held) []Problem {
	t.Helper()
	ps, err := SettingsUnder(context.Background(), text, line, contract, nil, present, held)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// Under the 1.14 contract Talos writes the kubelet's settings as a
// KubeletConfig: the old field is not in the machine configuration, and
// removing it there changes nothing. The agent refuses such a text for every
// machine when it compares; the check says so before the save. What decides
// is the contract agents build under, not what a machine holds now.
func TestARemovalAnotherDocumentGovernsIsSaid(t *testing.T) {
	const at = "machine.kubelet.defaultRuntimeSeccompProfileEnabled"
	said := func(sev Severity, path string, line int, words string) func(Problem) bool {
		return func(p Problem) bool {
			return p.Severity == sev && p.Document == "v1alpha1" && p.Path == path && p.Line == line && strings.HasPrefix(p.Message, "removing this field changes nothing") && strings.HasSuffix(p.Message, words)
		}
	}
	any := func(p Problem) bool { return strings.HasPrefix(p.Message, "removing this field changes nothing") }
	holds := []Held{{Role: machine.TypeWorker, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeletConfig", "KubeNodeConfig"}}}
	for name, held := range map[string][]Held{"no machine known": nil, "one holds the document": holds, "one does not": {cp113}} {
		if ps := under(t, seccompRemoved, "1.14", "1.14", workers, held); !find(ps, said(Error, at, 5, "another document of the configuration")) {
			t.Errorf("%s, the 1.14 contract: no error at the field:%s", name, show(ps))
		}
		if ps := under(t, seccompRemoved, "1.14", "1.13", workers, held); find(ps, any) {
			t.Errorf("%s, the 1.13 contract, where Talos writes the field: %s", name, show(ps))
		}
		if ps := on(t, seccompRemoved, "1.14", workers, held); find(ps, said(Error, at, 5, "")) || !find(ps, said(Warning, at, 5, "(only on a machine first configured on Talos 1.14)")) {
			t.Errorf("%s, the contract not known: want a warning and no error:%s", name, show(ps))
		}
	}
	// A document of the control planes alone.
	const argRemoved = "cluster:\n  apiServer:\n    extraArgs: !remove\n"
	if ps := under(t, argRemoved, "1.14", "1.14", append(controlPlanes, workers...), nil); !find(ps, said(Error, "cluster.apiServer.extraArgs", 3, "(only on a control plane)")) {
		t.Errorf("both roles: no error of the control plane:%s", show(ps))
	}
	if ps := under(t, argRemoved, "1.14", "1.14", workers, nil); find(ps, any) {
		t.Errorf("a text for workers is told of control planes:%s", show(ps))
	}
}

// The labels moved to a KubeNodeConfig on a cluster of the 1.13 contract:
// taken the first day, and the day after, when every machine holds the
// document the text brought.
func TestAMovedFieldIsNoErrorTheDayAfter(t *testing.T) {
	const moved = "machine:\n  nodeLabels: !remove\n---\n" + "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"
	for name, held := range map[string][]Held{"before": {cp113}, "after": {{Role: machine.TypeControlPlane, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeNodeConfig"}}, {Role: machine.TypeWorker, Kinds: []string{"v1alpha1", "HostnameConfig", "KubeNodeConfig"}}}} {
		if e := errorsOf(under(t, moved, "1.14", "1.13", append(controlPlanes, workers...), held)); len(e) != 0 {
			t.Errorf("%s:%s", name, show(e))
		}
	}
	for _, role := range append(controlPlanes, workers...) {
		ps, err := Whole(context.Background(), []settingsmerge.Part{{Text: moved}}, "1.14", "1.13", role)
		if err != nil || len(errorsOf(ps)) != 0 {
			t.Errorf("a %s: %v%s", role, err, show(ps))
		}
	}
}

// Of a machine's whole settings, over the contract its agent builds under,
// what is said is certain: an error is one, and nothing is said of machines
// first configured on another line.
func TestTheWholeOfAMachineIsJudgedOverItsContract(t *testing.T) {
	for name, c := range map[string]struct {
		text, contract string
		conflict       bool
	}{
		"a KubeNodeConfig beside the old labels":       {kubeNodeConfig, "1.13", true},
		"a KubeNodeConfig, where Talos has the one":    {kubeNodeConfig, "1.14", false},
		"the old arguments beside the document":        {apiServerArgs, "1.14", true},
		"the old arguments, where there is none":       {apiServerArgs, "1.13", false},
		"the install disk, which agents build without": {"machine:\n  install:\n    disk: /dev/sdb\n", "1.14", false},
	} {
		ps, err := Whole(context.Background(), []settingsmerge.Part{{Text: c.text}}, "1.14", c.contract, machine.TypeControlPlane)
		if err != nil {
			t.Fatal(err)
		}
		if got := find(ps, func(p Problem) bool { return p.Severity == Error && p.Kind == Conflict }); got != c.conflict {
			t.Errorf("%s: an error %v, want %v:%s", name, got, c.conflict, show(ps))
		}
		if find(ps, func(p Problem) bool { return strings.Contains(p.Message, "only on ") }) {
			t.Errorf("%s: a machine is told of others:%s", name, show(ps))
		}
	}
}

// A removal Talos knows no field for: the agent cannot build the machine's
// configuration, so the check does not pass it in silence, nor what stands
// beside it.
func TestARemovalOfNoFieldIsSaid(t *testing.T) {
	ps := under(t, "machine:\n  nope: !remove\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n", "1.14", "1.14", workers, nil)
	for _, path := range []string{"machine.nope", "machine.kubelet.defaultRuntimeSeccompProfileEnabled"} {
		if !find(ps, func(p Problem) bool { return p.Severity == Error && p.Path == path }) {
			t.Errorf("no error at %s:%s", path, show(ps))
		}
	}
}

// More problems than an answer holds: the errors are among those it gives.
func TestTheErrorsAreNotCutOff(t *testing.T) {
	var b strings.Builder
	b.WriteString("machine:\n  kubelet:\n    extraArgs:\n")
	for i := range 120 {
		fmt.Fprintf(&b, "      a%d: !remove\n", i)
	}
	b.WriteString("  nodeLabels:\n    tier: web\n")
	ps := on(t, b.String(), "1.14", workers, []Held{w114})
	if len(ps) != MaxProblems || !find(ps, func(p Problem) bool { return p.Severity == Error && p.Path == "machine.nodeLabels" }) {
		t.Errorf("%d problems, want %d with the error of the labels:%s", len(ps), MaxProblems, show(errorsOf(ps)))
	}
	if !slices.IsSortedFunc(ps, func(a, b Problem) int { return a.Line - b.Line }) {
		t.Error("not in the order of the text")
	}
}
