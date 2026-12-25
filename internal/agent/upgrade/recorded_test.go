package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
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
	Name string `json:"name"`
	// AtOnce is how many workers go at once.
	AtOnce  int                 `json:"atOnce"`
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
	run := recordedRun{Name: name, AtOnce: max(r.BatchCount, 1), Kind: "talos", Drain: r.Drain}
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

// byMachine is what each machine went through, in order.
func (r recordedRun) byMachine() map[string][]recordedMachine {
	out := map[string][]recordedMachine{}
	for _, ms := range r.Reports {
		for _, m := range ms {
			if seen := out[m.Machine]; len(seen) == 0 || seen[len(seen)-1] != m {
				out[m.Machine] = append(seen, m)
			}
		}
	}
	return out
}

// began are the machines in the order each left "pending".
func (r recordedRun) began() []string {
	var out []string
	for _, ms := range r.Reports {
		for _, m := range ms {
			if m.State != string(Pending) && !slices.Contains(out, m.Machine) {
				out = append(out, m.Machine)
			}
		}
	}
	return out
}

// together are the pairs of workers a report shows under way at once.
func (r recordedRun) together() map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, ms := range r.Reports {
		var at []string
		for _, m := range ms {
			if !m.ControlPlane && m.State != string(Pending) && m.State != string(Done) {
				at = append(at, m.Machine)
			}
		}
		slices.Sort(at)
		for i, a := range at {
			for _, b := range at[i+1:] {
				out[[2]string{a, b}] = true
			}
		}
	}
	return out
}

// differs says how a recorded run is not what the engine gives now, "" when
// it is. Workers that go at once report in no order between them: of such a
// run it compares what each machine goes through, which workers go together,
// and the order of all that do not. again: the only difference is that two
// recorded together were not seen so this time, which chance can do.
func (r recordedRun) differs(now recordedRun) (how string, again bool) {
	if r.Name != now.Name || r.AtOnce != now.AtOnce || r.Kind != now.Kind || r.Drain != now.Drain {
		return "another request", false
	}
	if r.AtOnce == 1 {
		if !reflect.DeepEqual(r.Reports, now.Reports) {
			return "other reports", false
		}
		return "", false
	}
	if !reflect.DeepEqual(r.byMachine(), now.byMachine()) {
		return "a machine goes through other steps", false
	}
	was, is := r.together(), now.together()
	for pair := range is {
		if !was[pair] {
			return fmt.Sprintf("%v go together", pair), false
		}
	}
	order := now.began()
	for i, a := range r.began() {
		for _, b := range r.began()[i+1:] {
			if !was[[2]string{min(a, b), max(a, b)}] && slices.Index(order, a) > slices.Index(order, b) {
				return fmt.Sprintf("%s goes before %s", b, a), false
			}
		}
	}
	for pair := range was {
		if !is[pair] {
			return fmt.Sprintf("%v do not go together", pair), true
		}
	}
	return "", false
}

// TestWebUpgradeRuns: the recorded runs are what the engine gives now; make
// web-upgrade-runs-gen writes them.
func TestWebUpgradeRuns(t *testing.T) {
	noStandby := withStandby(&standby{})
	drained := func(r Request) Request { r.Drain = true; return r }
	pairs := func(r Request) Request { r.BatchCount = 2; return r }
	const worker, second = "10.0.1.10", "10.0.0.11"
	runs := []func() recordedRun{
		func() recordedRun {
			return record(t, "Talos, the agent on a worker", engine(t, newCluster(3, 3), worker), req())
		},
		func() recordedRun {
			return record(t, "Talos, the agent on the second control plane, put off", engine(t, newCluster(3, 1), second, noStandby), req())
		},
		func() recordedRun {
			return record(t, "Kubernetes with a drain", kubeEngine(t, newKubeCluster(3, 3, k8sFrom), worker), drained(kreq(k8sTo)))
		},
		func() recordedRun {
			return record(t, "Kubernetes without a drain", kubeEngine(t, newKubeCluster(3, 1, k8sFrom), worker), kreq(k8sTo))
		},
		func() recordedRun {
			return record(t, "Kubernetes, the agent on the second control plane, put off", kubeEngine(t, newKubeCluster(3, 1, k8sFrom), second, noStandby), drained(kreq(k8sTo)))
		},
		func() recordedRun {
			noProxy := newKubeCluster(3, 1, k8sFrom)
			for _, cp := range []string{"10.0.0.10", "10.0.0.11", "10.0.0.12"} {
				setField(noProxy, cp, "proxyDisabled", "true")
				setField(noProxy, cp, "kubeProxy", "")
				noProxy.m(cp).kc.run(noProxy.m(cp), noProxy.clock)
			}
			return record(t, "Kubernetes, kube-proxy off with no image of its own", kubeEngine(t, noProxy, worker), drained(kreq(k8sTo)))
		},
		func() recordedRun {
			return record(t, "Talos, two workers at once", engine(t, newCluster(1, 5), worker), pairs(req()))
		},
		func() recordedRun {
			return record(t, "Kubernetes, two workers at once", kubeEngine(t, newKubeCluster(3, 5, k8sFrom), worker), pairs(drained(kreq(k8sTo))))
		},
		func() recordedRun {
			return record(t, "Kubernetes, one control plane", kubeEngine(t, newKubeCluster(1, 1, k8sFrom), worker), drained(kreq(k8sTo)))
		},
	}
	var kept []recordedRun
	raw, err := os.ReadFile(webRuns)
	if err == nil {
		err = json.Unmarshal(raw, &kept)
	}
	if err != nil || len(kept) != len(runs) {
		kept = make([]recordedRun, len(runs))
	}
	stale := false
	for i, run := range runs {
		now := run()
		how, again := kept[i].differs(now)
		for try := 0; again && try < 20; try++ {
			now = run()
			how, again = kept[i].differs(now)
		}
		if how == "" {
			continue
		}
		stale = true
		if !*updateRuns {
			t.Errorf("%s: %q is not what the engine reports: %s; run make web-upgrade-runs-gen, review the difference and run the web interface's tests", webRuns, now.Name, how)
		}
		// Of five workers the first goes alone and the others in two pairs: a
		// run is kept only when its reports show both.
		for try := 0; try < 200 && now.AtOnce > 1 && len(now.together()) < 2; try++ {
			now = run()
		}
		kept[i] = now
	}
	if !stale || !*updateRuns {
		return
	}
	out := []byte("[\n")
	for i, run := range kept {
		if i > 0 {
			out = append(out, ",\n"...)
		}
		b, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		// One report a line, so that a change of the order reads in a diff.
		b = bytes.ReplaceAll(b, []byte(`"reports":[[`), []byte("\"reports\":[\n["))
		out = append(out, bytes.ReplaceAll(b, []byte("],["), []byte("],\n["))...)
	}
	if err := os.WriteFile(webRuns, append(out, "\n]\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
}
