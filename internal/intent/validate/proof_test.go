package validate

import (
	"context"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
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
