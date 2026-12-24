//go:build stand

package attach

import (
	"context"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The settings' text and a change made by hand (make stand-e2e-apply, after
// the cut):
//
//  1. A config import of every machine is saved as the cluster's
//     configuration. Every machine's comparison of it must name nothing:
//     the machines are what was read.
//  2. A node label written into the text is applied: the request ends
//     done and the label is on every node.
//  3. The label taken out of the text is applied: the label is gone from
//     every node, and every machine's configuration is what it was before
//     step 2 (a removed line is removed; secrets and identity, kept on the
//     machines, are as they were).
//  4. A label put on one machine with talosctl: that machine's comparison
//     names the change, marked as made on the machine, and no other's does.
//  5. The version applied again, its warnings acknowledged: the label is
//     gone, and every machine's configuration is again what it was before
//     step 2.
//
// Nothing of a configuration is printed: states, paths and counts.

// e2eWholeLabel is the label the text puts on every node.
const e2eWholeLabel = "minosd.io/whole-e2e"

// e2eHandLabel is the label put on one machine by hand, with talosctl.
const e2eHandLabel = "minosd.io/whole-hand"

type e2eWholeRun struct {
	hub     *e2eHub
	a       *Access
	facts   *Facts
	base    string // the cluster's path in the API
	cluster string // its id
	talos   string // the control plane's Talos version
	request func(what string, version int64, ids ...string) client.ApplyRequest
	// plantHand skips the apply of step 5 and says in caught that the
	// checks after it caught that.
	plantHand bool
	caught    map[string]string
}

// e2eNodeLabel is a patch that puts a label on a node, as the line writes
// one: machine.nodeLabels on 1.13, a KubeNodeConfig document on 1.14.
func e2eNodeLabel(talos, label string) string {
	if strings.HasPrefix(talos, "v1.14.") {
		return "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  " + label + ": \"1\"\n"
	}
	return "machine:\n  nodeLabels:\n    " + label + ": \"1\"\n"
}

func e2eWhole(t *testing.T, r e2eWholeRun) {
	t.Helper()
	ctx := context.Background()
	hub := r.hub
	n := len(r.facts.Nodes)
	// off is what the machines' comparisons name, by machine.
	off := func() map[string][]string {
		t.Helper()
		var page client.IntentReportPage
		if code := hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("whole: reading the reports: %d", code)
		}
		out := map[string][]string{}
		for _, rep := range page.Items {
			for _, p := range rep.Paths {
				if p.State != client.IntentMatches {
					by := ""
					if p.ChangedOnMachine != nil && *p.ChangedOnMachine && p.Since != nil {
						by = " by hand"
					}
					out[rep.MachineId] = append(out[rep.MachineId], string(p.State)+" "+p.Document+" "+p.Path+by)
				}
			}
			if rep.UnnamedExtra != nil && *rep.UnnamedExtra > 0 {
				out[rep.MachineId] = append(out[rep.MachineId], "unnamed extra fields")
			}
		}
		return out
	}

	// 1. Import and save.
	in := hub.adopt(t, r.cluster)
	waitReports(t, hub, r.base, in.Version, n)
	for id, named := range off() {
		t.Errorf("whole: %s does not match the configuration read from it: %s", id, strings.Join(named, "; "))
	}
	t.Logf("whole: the import saved as version %d; %d machines compared", in.Version, n)

	before, err := machineConfigs(ctx, r.a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	asBefore := func(what string) {
		t.Helper()
		after, err := machineConfigs(ctx, r.a, r.facts)
		if err != nil {
			t.Fatal(err)
		}
		for addr, raw := range before {
			was, err1 := parseConfig(string(raw))
			is, err2 := parseConfig(string(after[addr]))
			if err1 != nil || err2 != nil || !reflect.DeepEqual(was, is) {
				t.Errorf("whole: %s: the configuration of %s is not what it was before the label", what, addr)
			}
		}
	}
	on := func(label string) int {
		t.Helper()
		escaped := strings.ReplaceAll(label, ".", `\.`)
		return len(strings.Fields(string(mustKubectl(t, r.a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.`+escaped+`}{" "}{end}`))))
	}
	replace := func(text string) int64 {
		t.Helper()
		var cur, out client.ClusterIntent
		if code := hub.call(http.MethodGet, r.base+"/intent", nil, nil, &cur); code != http.StatusOK {
			t.Fatalf("whole: reading the intent: %d", code)
		}
		if code := hub.callWith(http.MethodPut, r.base+"/intent", client.ClusterIntentReplace{Patches: &text}, &out, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
			t.Fatalf("whole: replacing the text: %d", code)
		}
		waitReports(t, hub, r.base, out.Version, n)
		return out.Version
	}

	// 2. A label written into the text.
	ar := r.request("whole: a label in the text", replace(hub.overAdopted(t, e2eNodeLabel(r.talos, e2eWholeLabel))))
	if ar.State != client.ApplyDone {
		t.Errorf("whole: a label in the text: the request ended %s %v", ar.State, ar.Reason)
	}
	for _, m := range ar.Machines {
		if m.State != client.MachineApplyConfirmed {
			t.Errorf("whole: a label in the text: %s ended %s %v: %s", m.Machine, m.State, m.Reason, e2eSteps(m))
		}
	}
	if got := on(e2eWholeLabel); got != n {
		t.Errorf("whole: the label is on %d of %d nodes", got, n)
	}

	// 3. The label taken out.
	version := replace(hub.adopted)
	ar = r.request("whole: the label taken out", version)
	if ar.State != client.ApplyDone {
		t.Errorf("whole: the label taken out: the request ended %s %v", ar.State, ar.Reason)
	}
	if got := on(e2eWholeLabel); got != 0 {
		t.Errorf("whole: the label is still on %d nodes", got)
	}
	asBefore("the label taken out")
	t.Logf("whole: a label applied and taken out through the text; %d machines read", len(before))

	// 4. A label by hand on one machine.
	node := r.facts.Nodes[len(r.facts.Nodes)-1]
	file := t.TempDir() + "/hand.yaml"
	if err := os.WriteFile(file, []byte(e2eNodeLabel(r.talos, e2eHandLabel)), 0o600); err != nil {
		t.Fatal(err)
	}
	mustTalosctl(t, r.a, []string{node.Address}, "patch", "machineconfig", "--patch", "@"+file, "--mode=no-reboot")
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		named, byHand := off(), 0
		for id, ps := range named {
			for _, p := range ps {
				if strings.Contains(p, e2eHandLabel) && strings.HasSuffix(p, " by hand") {
					byHand++
				} else {
					t.Errorf("whole: a difference other than the change by hand: %s: %s", id, p)
				}
			}
		}
		if byHand == 1 && len(named) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("whole: no comparison names the change made with talosctl on %s alone after 5 minutes: %v", node.Address, named)
		}
	}
	t.Logf("whole: the change made with talosctl on %s is marked as made on the machine", node.Address)

	// 5. The version applied over it.
	if !r.plantHand {
		ar = r.request("whole: over the change by hand", version)
		if ar.State != client.ApplyDone {
			t.Errorf("whole: over the change by hand: the request ended %s %v", ar.State, ar.Reason)
		}
	}
	if got := on(e2eHandLabel); got != 0 {
		t.Errorf("whole: the hand label is still on %d nodes", got)
		if r.plantHand && r.caught != nil && r.caught[e2ePlantHand] == "" {
			r.caught[e2ePlantHand] = "the hand label after the apply over it"
		}
	}
	asBefore("over the change by hand")
}
