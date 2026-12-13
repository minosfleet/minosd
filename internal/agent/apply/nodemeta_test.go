package apply

import (
	"context"
	"testing"
	"time"
)

// A change of node labels alone: after the try the engine waits for the
// Node to show it, not the settling time, then reads the usual gates.
func TestALabelOnlyChangeWaitsForTheNode(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "cp", "worker")
			c.x = newExt()
			c.x.nodeLag = 3 * time.Second
			began := c.clock.Now()
			r, _ := run(t, c, line)
			wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed")
			for _, h := range []string{"cp-a", "worker-b"} {
				wantLog(t, c, r, h, "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
					"sentTry done 150s", "nodeShows done 3s", "checksAfter done", "kept done")
			}
			// Two machines in well under one settling time each.
			if took := c.clock.Now().Sub(began); took >= DefaultSettle {
				t.Errorf("the rollout took %s on the test's clock; a settle is %s", took, DefaultSettle)
			}
		})
	}
}

// An annotation is node metadata too, and one removed is read for as its
// absence on the Node.
func TestAnAnnotationAndItsRemovalAreReadOnTheNode(t *testing.T) {
	base := genConfig(t, "1.13", false)
	before := patched(t, base, "machine:\n  nodeAnnotations:\n    gone: \"1\"\n    kept: \"1\"\n")
	sent := patched(t, base, "machine:\n  nodeAnnotations:\n    kept: \"2\"\n")
	exp, ok := metaChange(before, sent)
	if !ok || len(exp.annotations) != 2 || len(exp.labels) != 0 {
		t.Fatalf("the change: %+v %v", exp, ok)
	}
	if v := exp.annotations["kept"]; v == nil || *v != "2" {
		t.Errorf("the changed annotation is expected %v, want 2", v)
	}
	if v, has := exp.annotations["gone"]; !has || v != nil {
		t.Errorf("the removed annotation is expected %v, want absent", v)
	}
	for _, tc := range []struct {
		node map[string]string
		want bool
	}{
		{map[string]string{"kept": "2"}, true},
		{map[string]string{"kept": "2", "other": "x"}, true},
		{map[string]string{"kept": "2", "gone": "1"}, false},
		{map[string]string{"kept": "1"}, false},
		{map[string]string{}, false},
	} {
		if got := exp.shows(nil, tc.node); got != tc.want {
			t.Errorf("a Node with annotations %v shows the change: %v, want %v", tc.node, got, tc.want)
		}
	}
}

// Any leaf outside the labels, annotations and taints keeps the settling
// time: a sysctl, or a label or a taint beside it.
func TestAnotherLeafKeepsTheSettle(t *testing.T) {
	base := genConfig(t, "1.13", false)
	for name, patch := range map[string]string{
		"a sysctl":             "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n",
		"a label and a sysctl": "machine:\n  nodeLabels:\n    l1: \"1\"\n  sysctls:\n    net.core.somaxconn: \"1024\"\n",
		"a taint and a sysctl": "machine:\n  nodeTaints:\n    t1: v:NoSchedule\n  sysctls:\n    net.core.somaxconn: \"1024\"\n",
	} {
		if _, ok := metaChange(base, patched(t, base, patch)); ok {
			t.Errorf("%s was taken for node metadata", name)
		}
	}
	if _, ok := metaChange(base, base); ok {
		t.Error("no change was taken for node metadata")
	}
	if _, ok := metaChange(base, []byte("not: [a configuration")); ok {
		t.Error("a configuration that does not load was taken for node metadata")
	}

	c := newCluster(t, "1.13", "worker")
	c.x = newExt()
	e := c.engine(t, &events{}, nil)
	r := e.Run(context.Background(), leaves(t, "machine:\n  nodeLabels:\n    l1: \"1\"\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"))
	wantOutcome(t, c, r, "worker-a confirmed")
	wantLog(t, c, r, "worker-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "settled done 80s", "checksAfter done", "kept done")
	if c.x.nodeRead != 0 {
		t.Errorf("the Node was read %d times for a change that waits the settle", c.x.nodeRead)
	}
}

// Two documents that give one label two values: what the Node must show is
// not decided, and the change keeps the settle.
func TestALabelOfTwoValuesKeepsTheSettle(t *testing.T) {
	base := genConfig(t, "1.14", false)
	sent := patched(t, base, "machine:\n  nodeLabels:\n    l1: \"1\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  l1: \"2\"\n")
	if _, ok := metaChange(base, sent); ok {
		t.Error("a label of two values was taken for node metadata")
	}
	same := patched(t, base, "machine:\n  nodeLabels:\n    l1: \"1\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  l1: \"1\"\n")
	if exp, ok := metaChange(base, same); !ok || exp.labels["l1"] == nil || *exp.labels["l1"] != "1" {
		t.Errorf("a label given the same value twice: %+v %v", exp, ok)
	}
}

// A Node that never shows the change fails the gates within the wait, and
// the window takes the try back.
func TestANodeThatNeverShowsTheChangeFails(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	c.x = newExt()
	c.x.stale[c.byHost("worker-a").addr] = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack gatesFailed", "worker-b skipped halted")
	wantLog(t, c, r, "worker-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "nodeShows failed gatesFailed nodeNotShown@worker-a 30s", "rolledBack done gatesFailed")
	wantApplies(t, c, "worker-a try")
}

// A Node that shows the change late, but within the wait, passes.
func TestANodeThatShowsItLatePasses(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.x = newExt()
	c.x.nodeLag = 25 * time.Second
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed")
	wantLog(t, c, r, "worker-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "nodeShows done 25s", "checksAfter done", "kept done")
}

// A Talos reader that cannot read the Node keeps the settle.
func TestNoNodeReaderKeepsTheSettle(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	r, _ := run(t, c, "1.13")
	wantLog(t, c, r, "worker-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "settled done 80s", "checksAfter done", "kept done")
}

// A taint is node metadata: what the Node must show is its value and
// effect as Talos parses them; a removed one is read for as gone, and a
// taint of the same key that someone else set with another value, which
// Talos leaves, does not hold the change.
func TestATaintIsReadOnTheNode(t *testing.T) {
	base := genConfig(t, "1.13", true)
	before := patched(t, base, "machine:\n  nodeTaints:\n    gone: v:NoSchedule\n    kept: v:NoSchedule\n")
	sent := patched(t, base, "machine:\n  nodeLabels:\n    l1: \"1\"\n  nodeTaints:\n    kept: NoExecute\n")
	exp, ok := metaChange(before, sent)
	if !ok || len(exp.taints) != 1 || len(exp.taintsGone) != 1 || len(exp.labels) != 1 {
		t.Fatalf("the change: %+v %v", exp, ok)
	}
	if v := exp.taints["kept"]; v != (Taint{Value: "", Effect: "NoExecute"}) {
		t.Errorf("the changed taint is expected %v, want no value and NoExecute", v)
	}
	if v := exp.taintsGone["gone"]; v != (Taint{Value: "v", Effect: "NoSchedule"}) {
		t.Errorf("the removed taint is expected gone as %v, want v:NoSchedule", v)
	}
	for _, tc := range []struct {
		node map[string][]Taint
		want bool
	}{
		{map[string][]Taint{"kept": {{"", "NoExecute"}}}, true},
		{map[string][]Taint{"kept": {{"", "NoSchedule"}, {"", "NoExecute"}}, "other": {{"x", "NoSchedule"}}}, true},
		{map[string][]Taint{"kept": {{"", "NoExecute"}}, "gone": {{"other", "NoSchedule"}}}, true},
		{map[string][]Taint{"kept": {{"", "NoExecute"}}, "gone": {{"v", "NoSchedule"}}}, false},
		{map[string][]Taint{"kept": {{"v", "NoSchedule"}}}, false},
		{map[string][]Taint{"kept": {{"v", "NoExecute"}}}, false},
		{map[string][]Taint{}, false},
	} {
		if got := exp.showsTaints(tc.node); got != tc.want {
			t.Errorf("a Node with taints %v shows the change: %v, want %v", tc.node, got, tc.want)
		}
	}
}

// A change of a taint waits until the Node in Kubernetes shows it, on both
// lines, as a change of a label does.
func TestATaintChangeWaitsForTheNode(t *testing.T) {
	for line, text := range map[string]string{
		"1.13": "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
		"1.14": "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n",
	} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "cp")
			c.x = newExt()
			c.x.nodeLag = 3 * time.Second
			r := c.engine(t, &events{}, nil).Run(context.Background(), leaves(t, text))
			wantOutcome(t, c, r, "cp-a confirmed")
			wantLog(t, c, r, "cp-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
				"sentTry done 150s", "nodeShows done 3s", "checksAfter done", "kept done")
			if c.x.taintRead == 0 {
				t.Error("the Node's taints were never read")
			}
		})
	}
}

// A taint the Node never shows (the update Talos makes is refused) fails
// the gates, and the window takes the try back, labels of the same change
// included: "confirmed" is never said of a taint that is not there.
func TestATaintTheNodeNeverShowsIsTakenBack(t *testing.T) {
	c := newCluster(t, "1.13", "cp")
	c.x = newExt()
	c.x.stale[c.byHost("cp-a").addr] = true
	r := c.engine(t, &events{}, nil).Run(context.Background(), leaves(t, "machine:\n  nodeLabels:\n    l1: \"1\"\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n"))
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed")
	wantLog(t, c, r, "cp-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "nodeShows failed gatesFailed nodeNotShown@cp-a 30s", "rolledBack done gatesFailed")
}

// A taint the Node never shows, while its labels show, fails the gates:
// the taints are read, not taken from the labels.
func TestATaintAloneTheNodeNeverShowsIsTakenBack(t *testing.T) {
	c := newCluster(t, "1.14", "cp")
	c.x = newExt()
	c.x.taintStale[c.byHost("cp-a").addr] = true
	r := c.engine(t, &events{}, nil).Run(context.Background(), leaves(t, "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n"))
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed")
	wantLog(t, c, r, "cp-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "nodeShows failed gatesFailed nodeNotShown@cp-a 30s", "rolledBack done gatesFailed")
	if c.x.taintRead == 0 {
		t.Error("the Node's taints were never read")
	}
}

// An agent that cannot read the Nodes' taints keeps the settle for a
// change of a taint, as before.
func TestNoTaintReaderKeepsTheSettle(t *testing.T) {
	c := newCluster(t, "1.13", "cp")
	c.x = newExt()
	c.x.noTaints = true
	r := c.engine(t, &events{}, nil).Run(context.Background(), leaves(t, "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n"))
	wantOutcome(t, c, r, "cp-a confirmed")
	wantLog(t, c, r, "cp-a", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "settled done 80s", "checksAfter done", "kept done")
	if c.x.nodeRead != 0 || c.x.taintRead != 0 {
		t.Errorf("the Node was read %d times, its taints %d, for a change that waits the settle", c.x.nodeRead, c.x.taintRead)
	}
}

// A worker is never sent a taint: Talos cannot write it there. The
// refusal is found while the rollout is planned, so no machine changes.
func TestAWorkerIsNotSentATaint(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	c.x = newExt()
	r := c.engine(t, &events{}, nil).Run(context.Background(), leaves(t, "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n"))
	wantOutcome(t, c, r, "cp-a skipped halted", "worker-b refused taintOnWorker")
	wantApplies(t, c)
}
