package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"testing"
	"time"
)

var updateRuns = flag.Bool("update", false, "write the recorded runs of the web interface's tests")

// webRuns are runs of the engine, report by report, as the web interface's
// tests play them (web/src/lib/upgraderuns.test.ts): what the console says
// of a machine follows from the order the agent works in, and that order is
// the engine's, not the console's own idea of it.
const webRuns = "../../../web/src/test/upgrade-runs.gen.json"

type recordedRun struct {
	Name    string              `json:"name"`
	Kind    string              `json:"kind"`
	Drain   bool                `json:"drain"`
	Reports [][]recordedMachine `json:"reports"`
}

// recordedMachine is a machine of a report, in the words of the API.
type recordedMachine struct {
	Machine      string `json:"machine"`
	ControlPlane bool   `json:"controlPlane"`
	State        string `json:"state"`
	PutOff       bool   `json:"putOff,omitempty"`
	KubeProxyOff string `json:"kubeProxyOff,omitempty"`
}

// record runs a request to its end and keeps what each report changed.
func record(t *testing.T, name string, e *Engine, r Request) recordedRun {
	t.Helper()
	var got reports
	r.DrainTimeout = 10 * time.Minute
	rep := e.Run(context.Background(), r, Control{Report: got.add,
		Resume: func(context.Context) error { return nil }, HandOver: func(context.Context) error { return errFake }})
	if rep.End != "" {
		t.Fatalf("%s ended %q (%q): %v", name, rep.End, rep.Refused, states(rep))
	}
	run := recordedRun{Name: name, Kind: "talos", Drain: r.Drain}
	if r.Kind == KindKubernetes {
		run.Kind = "kubernetes"
	}
	for _, rp := range got.all {
		var ms []recordedMachine
		for _, m := range ProgressOf("r", rp).Machines {
			ms = append(ms, recordedMachine{m.Machine, m.ControlPlane, m.State, m.PutOff, m.KubeProxyOff})
		}
		if n := len(run.Reports); len(ms) > 0 && (n == 0 || !reflect.DeepEqual(run.Reports[n-1], ms)) {
			run.Reports = append(run.Reports, ms)
		}
	}
	return run
}

// TestWebUpgradeRuns: the recorded runs are what the engine gives now, byte
// for byte; make web-upgrade-runs-gen writes them.
func TestWebUpgradeRuns(t *testing.T) {
	noStandby := withStandby(&standby{})
	noProxy := newKubeCluster(3, 1, k8sFrom)
	for _, cp := range []string{"10.0.0.10", "10.0.0.11", "10.0.0.12"} {
		setField(noProxy, cp, "proxyDisabled", "true")
		setField(noProxy, cp, "kubeProxy", "")
		noProxy.m(cp).kc.run(noProxy.m(cp), noProxy.clock)
	}
	drained := func(r Request) Request { r.Drain = true; return r }
	const worker, second = "10.0.1.10", "10.0.0.11"
	runs := []recordedRun{
		record(t, "Talos, the agent on a worker", engine(t, newCluster(3, 2), worker), req()),
		record(t, "Talos, the agent on the second control plane, put off", engine(t, newCluster(3, 1), second, noStandby), req()),
		record(t, "Kubernetes with a drain", kubeEngine(t, newKubeCluster(3, 2, k8sFrom), worker), drained(kreq(k8sTo))),
		record(t, "Kubernetes without a drain", kubeEngine(t, newKubeCluster(3, 1, k8sFrom), worker), kreq(k8sTo)),
		record(t, "Kubernetes, the agent on the second control plane, put off", kubeEngine(t, newKubeCluster(3, 1, k8sFrom), second, noStandby), drained(kreq(k8sTo))),
		record(t, "Kubernetes, kube-proxy off with no image of its own", kubeEngine(t, noProxy, worker), drained(kreq(k8sTo))),
		record(t, "Kubernetes, one control plane", kubeEngine(t, newKubeCluster(1, 1, k8sFrom), worker), drained(kreq(k8sTo))),
	}
	want := []byte("[\n")
	for i, run := range runs {
		if i > 0 {
			want = append(want, ",\n"...)
		}
		head, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		// One report a line, so that a change of the order reads in a diff.
		head = bytes.ReplaceAll(head, []byte(`"reports":[[`), []byte("\"reports\":[\n["))
		want = append(want, bytes.ReplaceAll(head, []byte("],["), []byte("],\n["))...)
	}
	want = append(want, "\n]\n"...)
	if *updateRuns {
		if err := os.WriteFile(webRuns, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(webRuns)
	if err != nil {
		t.Fatalf("%v; run make web-upgrade-runs-gen", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is not what the engine reports; run make web-upgrade-runs-gen, review the difference and run the web interface's tests", webRuns)
	}
}
