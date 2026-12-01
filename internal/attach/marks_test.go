package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// A name is necessary and not enough. A ReplicaSet or a pod is the agent's
// by the shape of the name Kubernetes generates for attach's Deployment
// together with the labels of the agent's pods; an object under a name of
// the inventory is attach's with attach's mark. What is not attach's is
// listed as such, left, keeps the namespace, is never reported as attach's
// and never gets a command printed that deletes it.

// chartLabels are the labels the hub's chart (deploy/helm/minosd) puts on
// the objects and the pods of a release.
func chartLabels(release string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": "minosd", "app.kubernetes.io/instance": release, "app.kubernetes.io/managed-by": "Helm", "helm.sh/chart": "minosd-0.0.0"}
}

// with returns labels with one more.
func with(labels map[string]string, key, value string) map[string]string {
	out := map[string]string{key: value}
	for k, v := range labels {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// TestWhatKubernetesMadeForTheAgentAndWhatOnlyLooksLikeIt pins the rule for
// one ReplicaSet or pod. The names of the first two rows were read from a
// cluster: a ReplicaSet and a pod Kubernetes 1.37 made for attach's
// Deployment.
func TestWhatKubernetesMadeForTheAgentAndWhatOnlyLooksLikeIt(t *testing.T) {
	rs, pod := "apps/v1 ReplicaSet", "v1 Pod"
	for _, c := range []struct {
		kind, name string
		labels     map[string]string
		own        bool
	}{
		{rs, "minosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), true},
		{pod, "minosd-agent-6c8cb77f4d-sgrwm", agentsLabels("6c8cb77f4d"), true},
		{rs, "minosd-agent-56c68b4c8", agentsLabels("56c68b4c8"), true},
		{rs, "minosd-agent-5d4f8", agentsLabels("5d4f8"), true},
		// More labels than the agent's do not matter.
		{pod, "minosd-agent-5d4f8-x2x9z", with(agentsLabels("5d4f8"), "theirs", "too"), true},

		// The hash of the name is not the one of the label, or there is none.
		{rs, "minosd-agent-6c8cb77f4d", agentsLabels("56c68b4c8"), false},
		{pod, "minosd-agent-6c8cb77f4d-sgrwm", agentsLabels("6c8cb77f4"), false},
		{pod, "minosd-agent-6c8cb77f4d-sgrwm", map[string]string{"app.kubernetes.io/name": "minosd-agent", "app.kubernetes.io/part-of": "minosd"}, false},
		// A label of the agent's pods is missing, or says something else.
		{rs, "minosd-agent-6c8cb77f4d", map[string]string{"app.kubernetes.io/name": "minosd-agent", "pod-template-hash": "6c8cb77f4d"}, false},
		{rs, "minosd-agent-6c8cb77f4d", map[string]string{"app.kubernetes.io/part-of": "minosd", "pod-template-hash": "6c8cb77f4d"}, false},
		{pod, "minosd-agent-6c8cb77f4d-sgrwm", with(agentsLabels("6c8cb77f4d"), "app.kubernetes.io/part-of", "theirs"), false},
		{pod, "minosd-agent-6c8cb77f4d-sgrwm", nil, false},
		// The hub's chart installed as the release "minosd-agent": the
		// names are those of the agent's, the labels are the chart's.
		{rs, "minosd-agent-56c68b4c8", with(with(chartLabels("minosd-agent"), "app.kubernetes.io/part-of", "minosd"), "pod-template-hash", "56c68b4c8"), false},
		{pod, "minosd-agent-56c68b4c8-nlhkp", with(with(chartLabels("minosd-agent"), "app.kubernetes.io/part-of", "minosd"), "pod-template-hash", "56c68b4c8"), false},
		// Names that begin like the agent's and were made for something
		// else, even with the agent's labels on them.
		{rs, "minosd-agent-eu-cb75fc88d", agentsLabels("cb75fc88d"), false},
		{pod, "minosd-agent-eu-cb75fc88d-8x5mh", agentsLabels("cb75fc88d"), false},
		{rs, "minosd-agent-proxy-7d9f8c", agentsLabels("7d9f8c"), false},
		{pod, "minosd-agent-proxy-7d9f8c-abcde", agentsLabels("7d9f8c"), false},
		{pod, "minosd-agent-debug", agentsLabels("debug"), false},
		{pod, "minosd-agent-backup-8qt7x", agentsLabels("backup"), false},
		{rs, "minosd-agent", agentsLabels(""), false},
		{rs, "minosd-agent-", agentsLabels(""), false},
		{pod, "minosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), false},        // a pod under the name of a ReplicaSet
		{rs, "minosd-agent-6c8cb77f4d-sgrwm", agentsLabels("6c8cb77f4d"), false},   // and the other way round
		{pod, "minosd-agent-6c8cb77f4d-sgrw", agentsLabels("6c8cb77f4d"), false},   // four characters
		{pod, "minosd-agent-6c8cb77f4d-sgrwmx", agentsLabels("6c8cb77f4d"), false}, // six
		{rs, "minosd-agent-6c8cb77f4d2", agentsLabels("6c8cb77f4d2"), false},       // eleven: no 32-bit number has as many digits
		{rs, "minosd-agent-6c8cb77fad", agentsLabels("6c8cb77fad"), false},         // "a" is not a character Kubernetes generates
		{rs, "minosd-agent-6c8cb77f1d", agentsLabels("6c8cb77f1d"), false},         // nor is "1"
		{rs, "xminosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), false},
		// Another kind under such a name.
		{"apps/v1 StatefulSet", "minosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), false},
		{"batch/v1 Job", "minosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), false},
		{"v1 ReplicaSet", "minosd-agent-6c8cb77f4d", agentsLabels("6c8cb77f4d"), false},
		{"extensions/v1 Pod", "minosd-agent-6c8cb77f4d-sgrwm", agentsLabels("6c8cb77f4d"), false},
	} {
		apiVersion, kind, _ := strings.Cut(c.kind, " ")
		e := Entry{APIVersion: apiVersion, Kind: kind, Name: c.name, Labels: c.labels, PartOf: c.labels[LabelPartOf]}
		if got := e.agentsOwn(); got != c.own {
			t.Errorf("%s %s with the labels %v: the agent's own: %v, want %v", c.kind, c.name, c.labels, got, c.own)
		}
		ours, followers, foreign := classify([]Entry{e})
		if len(ours) != 0 || (len(followers) == 1) != c.own || (len(foreign) == 1) == c.own {
			t.Errorf("%s %s: classified as ours %v, followers %v, foreign %v", c.kind, c.name, ours, followers, foreign)
		}
	}
}

// TestTheAgentsPodLabelsAreThoseOfTheManifest: the labels detach asks of a
// ReplicaSet or a pod of the agent's are the labels of the pod template in
// attach's Deployment, in this version and in the earlier one, and the
// selector of the Deployment is among them. Every object of the manifest
// carries attach's mark, in both.
func TestTheAgentsPodLabelsAreThoseOfTheManifest(t *testing.T) {
	check := func(what string, docs []map[string]any) {
		t.Helper()
		deployments := 0
		for _, d := range docs {
			name := at(t, d, "metadata", "name").(string)
			labels, _ := at(t, d, "metadata", "labels").(map[string]any)
			if labels[LabelManagedBy] != ManagedBy || labels[LabelPartOf] != PartOf {
				t.Errorf("%s: %v %s carries the labels %v, not attach's mark", what, d["kind"], name, labels)
			}
			if d["kind"] != "Deployment" {
				continue
			}
			deployments++
			template, _ := at(t, d, "spec", "template", "metadata", "labels").(map[string]any)
			if len(template) != len(agentPodLabels) {
				t.Errorf("%s: the pod template carries the labels %v; detach asks for %v", what, template, agentPodLabels)
			}
			for k, v := range agentPodLabels {
				if template[k] != v {
					t.Errorf("%s: the pod template carries %s=%v; detach asks for %s", what, k, template[k], v)
				}
			}
			selector, _ := at(t, d, "spec", "selector", "matchLabels").(map[string]any)
			for k, v := range selector {
				if agentPodLabels[k] != v {
					t.Errorf("%s: the Deployment selects pods by %s=%v, which detach does not ask for", what, k, v)
				}
			}
			if name != AgentName {
				t.Errorf("%s: the Deployment is called %s", what, name)
			}
		}
		if deployments != 1 {
			t.Errorf("%s: %d Deployments", what, deployments)
		}
	}
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		check("Talos "+string(line), manifestObjects(t, m))
		// The two objects of the inventory that no manifest creates get the
		// mark from a command of their own, or cannot have one.
		if steps := string(m.file(FileSteps)); !strings.Contains(steps, "label secret "+JoinTokenSecret+" --namespace "+Namespace+" \\\n     "+LabelPartOf+"="+PartOf+" "+LabelManagedBy+"="+ManagedBy) {
			t.Errorf("Talos %s: the steps by hand do not put attach's mark on the Secret %s", line, JoinTokenSecret)
		}
	}
	content, err := os.ReadFile(olderAgentManifest)
	if err != nil {
		t.Fatal(err)
	}
	var older []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err != nil {
			break
		}
		if d != nil {
			older = append(older, d)
		}
	}
	check("an earlier attach", older)
	// The record is written with the mark as well, and so is the Secret of
	// the join token, by "attach --apply".
	f, _, _, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	for _, o := range append([]Object{TheRecord}, Objects...) {
		e := f.find(o.APIVersion, o.Kind, o.Name)
		if e == nil {
			t.Fatalf("attached, the cluster has no %s", o.ref())
		}
		if got := e.entry().marked(); got != (o.By == "attach") {
			t.Errorf("attached, %s, created by %s, carries attach's mark: %v", o.ref(), o.By, got)
		}
	}
	// And of the inventory, exactly one object is not attach's to label:
	// the Secret Talos makes.
	for _, o := range Objects {
		if (o.By == "Talos") != (o.Kind == "Secret" && o.Name == TalosServiceAccount) {
			t.Errorf("%s is created by %s: detach has a rule for the Secret Talos makes and for no other", o.ref(), o.By)
		}
	}
}

// owners is what a test plants into the agent's namespace of an attached
// cluster: workloads of the owner whose names begin with "minosd-agent-".
// The hub's chart installed as the release "minosd-agent-eu" (its
// Deployment, the ReplicaSet and the pod Kubernetes made for it, and two of
// its other objects), a Deployment "minosd-agent-proxy" with the chart's
// labels, a Job with its pod, and a bare pod.
func owners() []obj {
	// The chart gives its pods the labels it selects them by.
	pods := func(release, hash string) map[string]string {
		return map[string]string{"app.kubernetes.io/name": "minosd", "app.kubernetes.io/instance": release, "pod-template-hash": hash}
	}
	eu, proxy := pods("minosd-agent-eu", "cb75fc88d"), pods("minosd-agent-proxy", "7d9f8c")
	return []obj{
		{APIVersion: "apps/v1", Kind: "Deployment", Name: "minosd-agent-eu", PartOf: PartOf, Labels: chartLabels("minosd-agent-eu")},
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "minosd-agent-eu-cb75fc88d", PartOf: PartOf, Labels: eu, Owners: []string{"Deployment/minosd-agent-eu"}},
		{APIVersion: "v1", Kind: "Pod", Name: "minosd-agent-eu-cb75fc88d-8x5mh", PartOf: PartOf, Labels: eu, Owners: []string{"ReplicaSet/minosd-agent-eu-cb75fc88d"}},
		{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Name: "minosd-agent-eu", PartOf: PartOf, Labels: chartLabels("minosd-agent-eu")},
		{APIVersion: "v1", Kind: "ServiceAccount", Name: "minosd-agent-eu", PartOf: PartOf, Labels: chartLabels("minosd-agent-eu")},
		{APIVersion: "apps/v1", Kind: "Deployment", Name: "minosd-agent-proxy", PartOf: PartOf, Labels: chartLabels("minosd-agent-proxy")},
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "minosd-agent-proxy-7d9f8c", PartOf: PartOf, Labels: proxy, Owners: []string{"Deployment/minosd-agent-proxy"}},
		{APIVersion: "v1", Kind: "Pod", Name: "minosd-agent-proxy-7d9f8c-abcde", PartOf: PartOf, Labels: proxy, Owners: []string{"ReplicaSet/minosd-agent-proxy-7d9f8c"}},
		{APIVersion: "batch/v1", Kind: "Job", Name: "minosd-agent-backup"},
		{APIVersion: "v1", Kind: "Pod", Name: "minosd-agent-backup-8qt7x", Labels: map[string]string{"job-name": "minosd-agent-backup"}, Owners: []string{"Job/minosd-agent-backup"}, Finalizers: []string{"batch.kubernetes.io/job-tracking"}},
		{APIVersion: "v1", Kind: "Pod", Name: "minosd-agent-debug"},
	}
}

// noCommandThatChanges fails the test if a text for the owner holds a
// command that deletes, forces or patches an object: of what is not
// attach's nothing of the kind is ever printed.
func noCommandThatChanges(t *testing.T, what, text string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, "kubectl ") {
			continue
		}
		for _, word := range []string{" delete ", " patch ", "--force", "--grace-period", "finalizers", " replace ", " edit ", " apply "} {
			if strings.Contains(line, word) {
				t.Errorf("%s prints a command that changes an object: %q", what, line)
			}
		}
	}
}

// TestAnOwnersWorkloadWithTheAgentsPrefixIsLeft: on an attached cluster
// whose namespace also holds workloads of the owner named "minosd-agent-…",
// detach removes exactly what it removes without them and asks nothing of
// any of them. It does not list them as the agent's, does not say of one
// that nothing owns it, does not say that the agent may be running, and
// does not say that objects of attach are left. It keeps the namespace and
// ends with the error of a kept namespace, whose way out prints no command
// that deletes anything.
func TestAnOwnersWorkloadWithTheAgentsPrefixIsLeft(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			clean, ca, _, _ := attached(t, version)
			clean.mutations = nil
			if _, report, err := detachOf(t, ca); err != nil {
				t.Fatalf("the clean detach: %v\n%s", err, report)
			}
			want := without(clean.mutations, "delete Namespace/"+Namespace)

			f, a, _, _ := attached(t, version)
			theirs := owners()
			for _, o := range theirs {
				f.add(o)
			}
			f.noGC = true
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range append(append([]Entry{}, plan.Ours...), plan.Followers...) {
				if strings.HasPrefix(e.Name, "minosd-agent-eu") || strings.HasPrefix(e.Name, "minosd-agent-proxy") || strings.HasPrefix(e.Name, "minosd-agent-backup") || e.Name == "minosd-agent-debug" {
					t.Errorf("the plan takes %s for attach's", e.ref())
				}
			}
			if len(plan.Foreign) != len(theirs) || plan.NamespaceRemove {
				t.Errorf("the plan: %d foreign objects of %d, the namespace goes: %v", len(plan.Foreign), len(theirs), plan.NamespaceRemove)
			}
			var listing, report bytes.Buffer
			plan.Print(&listing, true)
			if strings.Contains(listing.String(), "NOTHING IN THE NAMESPACE OWNS IT") {
				t.Errorf("the dry run says that nothing owns an object, and each has its owner in the namespace:\n%s", listing.String())
			}
			const notTheAgents = " (its name begins with minosd-agent-; it does not have the name Kubernetes makes for attach's Deployment together with the labels of the agent's pods: not the agent's)\n"
			left := listing.String()[strings.Index(listing.String(), "\nNot created by attach, left alone:\n")+1:]
			for _, name := range []string{"ReplicaSet.apps minosd-system/minosd-agent-eu-cb75fc88d", "Pod minosd-system/minosd-agent-eu-cb75fc88d-8x5mh",
				"ReplicaSet.apps minosd-system/minosd-agent-proxy-7d9f8c", "Pod minosd-system/minosd-agent-proxy-7d9f8c-abcde",
				"Pod minosd-system/minosd-agent-backup-8qt7x", "Pod minosd-system/minosd-agent-debug"} {
				if !strings.Contains(left, "  "+name+notTheAgents) {
					t.Errorf("the dry run does not list %s as left, and why:\n%s", name, listing.String())
				}
			}
			if !strings.Contains(left, "  Deployment.apps minosd-system/minosd-agent-eu (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)\n") {
				t.Errorf("the dry run does not list the owner's Deployment as left:\n%s", listing.String())
			}

			err = a.Detach(context.Background(), plan, &report)
			var objects *ObjectsLeftError
			var kept *NamespaceLeftError
			if errors.As(err, &objects) || !errors.As(err, &kept) || kept.LabelLost || kept.RecordStays || len(kept.Dependents) != 0 || len(kept.Foreign) != len(theirs) {
				t.Fatalf("detach ended with: %v\n%s", err, report.String())
			}
			if got := strings.Join(f.mutations, "\n"); got != strings.Join(want, "\n") {
				t.Errorf("with the owner's workloads in the namespace detach changed:\n%s\nand without them:\n%s", got, strings.Join(want, "\n"))
			}
			for _, o := range theirs {
				if now := f.find(o.APIVersion, o.Kind, o.Name); now == nil || now.Terminating {
					t.Errorf("%s/%s of the owner is gone or going", o.Kind, o.Name)
				}
			}
			for _, said := range []string{"THE AGENT MAY STILL BE RUNNING", "objects of attach are still in it", "COULD NOT", "still there"} {
				if strings.Contains(report.String(), said) || strings.Contains(err.Error(), said) {
					t.Errorf("detach says %q, and nothing of attach is left:\n%s\n%v", said, report.String(), err)
				}
			}
			if !strings.Contains(report.String(), "left the namespace minosd-system: it holds objects that attach did not create:\n") ||
				!strings.Contains(report.String(), "  Pod minosd-system/minosd-agent-debug"+notTheAgents) {
				t.Errorf("detach does not say why it left the namespace:\n%s", report.String())
			}
			out := kept.WayOut()
			noCommandThatChanges(t, "the way out", out)
			for _, says := range []string{
				"\n  " + a.command("label", "namespaces.v1.", Namespace, LabelPartOf+"-", LabelManagedBy+"-") + "\n",
				"One of them is a ReplicaSet or a pod whose name begins with minosd-agent-.",
			} {
				if !strings.Contains(out, says) {
					t.Errorf("the way out does not say %q:\n%s", says, out)
				}
			}
			if strings.Contains(out, "has a name of the attach inventory") {
				t.Errorf("the way out speaks of a name of the inventory, and none is there:\n%s", out)
			}
			if !f.nsExists || f.state("10.6.0.2").Enabled || f.has("ConfigMap", RecordConfigMap) {
				t.Errorf("the namespace is there: %v; the feature is on: %v", f.nsExists, f.state("10.6.0.2").Enabled)
			}
		})
	}
}

// TestAPodThatLostTheAgentsLabelsIsNotTakenForTheAgents: someone who may
// update pods took a label off the agent's pod, and its ReplicaSet let it
// go. Nothing but its name says that it was the agent's, and a name is not
// enough: detach does not delete it, keeps the namespace, ends with an
// error, and tells the owner to look at it. The agent's own account cannot
// do this: TestRoleGrantsTheAgentsOwnOnly pins that its Roles give it no
// right on a pod.
func TestAPodThatLostTheAgentsLabelsIsNotTakenForTheAgents(t *testing.T) {
	for name, strip := range map[string]func(*obj){
		"the label of the agent's name": func(p *obj) { delete(p.Labels, "app.kubernetes.io/name") },
		"the hash":                      func(p *obj) { delete(p.Labels, "pod-template-hash") },
		"the label attach uses":         func(p *obj) { p.PartOf = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			p := f.find("v1", "Pod", agentPod)
			strip(p)
			p.Owners = nil
			f.mutations = nil
			listing, report, err := detachOf(t, a)
			var objects *ObjectsLeftError
			var kept *NamespaceLeftError
			if errors.As(err, &objects) || !errors.As(err, &kept) || len(kept.Foreign) != 1 || kept.Foreign[0].Name != agentPod {
				t.Fatalf("detach ended with: %v\n%s", err, report)
			}
			if contains(f.mutations, "delete Pod/"+agentPod) || !f.has("Pod", agentPod) {
				t.Errorf("detach deleted a pod that only has the agent's name: %v", f.mutations)
			}
			if !strings.Contains(listing, "\nNot created by attach, left alone:\n  Pod minosd-system/"+agentPod+" (its name begins with minosd-agent-;") {
				t.Errorf("the dry run does not list the pod as left:\n%s", listing)
			}
			if strings.Contains(report, "THE AGENT MAY STILL BE RUNNING") {
				t.Errorf("detach says of a pod it does not take for the agent's that the agent may be running:\n%s", report)
			}
			out := kept.WayOut()
			noCommandThatChanges(t, "the way out", out)
			if !strings.Contains(out, "If it was a\npod of the agent's and its labels were taken off, it may still run the agent") {
				t.Errorf("the way out does not tell the owner to look at the pod:\n%s", out)
			}
			// What the agent works with is gone all the same.
			if f.has("Secret", TalosServiceAccount) || f.has("Role", AgentName) || f.state("10.6.0.2").Enabled {
				t.Errorf("the agent's certificate, its Role or the Talos feature is still there")
			}
		})
	}
}

// TestAnInventoryNameWithoutAttachsMarkIsLeft: after a detach that kept the
// labelled namespace, the hub's chart is installed there as the release
// "minosd-agent". Its Deployment, NetworkPolicy and ServiceAccount have
// names of the attach inventory, and its ReplicaSet and pod have the names
// of the agent's. None is attach's: the next detach changes nothing at all,
// lists each with the reason, and ends with the error of a kept namespace.
func TestAnInventoryNameWithoutAttachsMarkIsLeft(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	f.nsExists, f.nsLabeled = true, true
	f.crd = true
	labels := chartLabels(AgentName)
	pods := with(with(labels, "pod-template-hash", "56c68b4c8"), "x", "y")
	delete(pods, "app.kubernetes.io/managed-by")
	release := []obj{
		{APIVersion: "apps/v1", Kind: "Deployment", Name: AgentName, PartOf: PartOf, Labels: labels},
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: AgentName + "-56c68b4c8", PartOf: PartOf, Labels: pods, Owners: []string{"Deployment/" + AgentName}},
		{APIVersion: "v1", Kind: "Pod", Name: AgentName + "-56c68b4c8-nlhkp", PartOf: PartOf, Labels: pods, Owners: []string{"ReplicaSet/" + AgentName + "-56c68b4c8"}},
		{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Name: AgentName, PartOf: PartOf, Labels: labels},
		{APIVersion: "v1", Kind: "ServiceAccount", Name: AgentName, PartOf: PartOf, Labels: labels},
		{APIVersion: "v1", Kind: "Service", Name: AgentName, PartOf: PartOf, Labels: labels},
	}
	for _, o := range release {
		f.add(o)
	}
	f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "kube-root-ca.crt"})
	f.add(obj{APIVersion: "v1", Kind: "ServiceAccount", Name: "default"})
	a := f.access1()
	listing, report, err := detachOf(t, a)
	var objects *ObjectsLeftError
	var kept *NamespaceLeftError
	if errors.As(err, &objects) || !errors.As(err, &kept) || len(kept.Foreign) != len(release) {
		t.Fatalf("detach ended with: %v\n%s", err, report)
	}
	if len(f.mutations) != 0 {
		t.Errorf("detach changed a cluster that holds nothing of attach's: %v", f.mutations)
	}
	const unmarked = " (it has attach's name, not attach's mark, the label app.kubernetes.io/managed-by=minosctl: not taken for attach's)\n"
	for _, text := range []string{listing, report} {
		for _, line := range []string{
			"  Deployment.apps minosd-system/minosd-agent" + unmarked,
			"  NetworkPolicy.networking.k8s.io minosd-system/minosd-agent" + unmarked,
			"  ServiceAccount minosd-system/minosd-agent" + unmarked,
			"  ReplicaSet.apps minosd-system/minosd-agent-56c68b4c8 (its name begins with minosd-agent-;",
			"  Pod minosd-system/minosd-agent-56c68b4c8-nlhkp (its name begins with minosd-agent-;",
		} {
			if !strings.Contains(text, line) {
				t.Errorf("detach does not say %q:\n%s", line, text)
			}
		}
	}
	if !strings.Contains(listing, "  nothing: no object of the attach inventory is in the cluster\n") {
		t.Errorf("the dry run lists something as attach's:\n%s", listing)
	}
	for _, said := range []string{"THE AGENT MAY STILL BE RUNNING", "objects of attach are still in it", "NOTHING IN THE NAMESPACE OWNS IT", "removed "} {
		if strings.Contains(listing+report, said) {
			t.Errorf("detach says %q:\n%s\n%s", said, listing, report)
		}
	}
	out := kept.WayOut()
	noCommandThatChanges(t, "the way out", out)
	if !strings.Contains(out, "One of them has a name of the attach inventory. A name is not enough") {
		t.Errorf("the way out does not say why an object under attach's name is left:\n%s", out)
	}
	// Attach does not take the namespace over either, and says whose the
	// objects are not.
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyAgain(t, f, a, m); err == nil || !strings.Contains(err.Error(), "Deployment.apps minosd-system/minosd-agent (it has attach's name, not attach's mark") || len(f.mutations) != 0 {
		t.Errorf("attach over objects under its names that are not its own: %v; changes: %v", err, f.mutations)
	}
}

// TestEachObjectOfTheInventoryNeedsAttachsMark: on an attached cluster one
// object of the inventory at a time carries no mark, or someone else's.
// Detach then leaves that object and removes the others. The exception is
// the three objects the agent's own account may update: it writes their
// labels, so they are attach's by kind and name whatever they carry.
func TestEachObjectOfTheInventoryNeedsAttachsMark(t *testing.T) {
	for _, o := range Objects {
		if o.By != "attach" {
			continue
		}
		for _, c := range []struct {
			name   string
			change func(*obj)
			left   bool
		}{
			{"no label at all", func(x *obj) { x.Labels, x.PartOf = nil, "" }, !agentWritesInTheTest(o)},
			{"no managed-by", func(x *obj) { delete(x.Labels, LabelManagedBy) }, !agentWritesInTheTest(o)},
			{"managed by Helm", func(x *obj) { x.Labels[LabelManagedBy] = "Helm" }, !agentWritesInTheTest(o)},
			{"managed by nobody", func(x *obj) { x.Labels[LabelManagedBy] = "" }, !agentWritesInTheTest(o)},
			{"managed by MINOSCTL", func(x *obj) { x.Labels[LabelManagedBy] = "MINOSCTL" }, !agentWritesInTheTest(o)},
			{"the mark, and not the label attach uses", func(x *obj) { x.PartOf = "" }, false},
		} {
			t.Run(o.Kind+"/"+o.Name+"/"+c.name, func(t *testing.T) {
				shortWait(t)
				f, a, _, _ := attached(t, "v1.14.5")
				ownerSwitchesToManage(f)
				x := f.find(o.APIVersion, o.Kind, o.Name)
				c.change(x)
				f.noGC = true
				f.mutations = nil
				listing, report, err := detachOf(t, a)
				deleted := contains(f.mutations, "delete "+o.Kind+"/"+o.Name)
				if deleted == c.left || (f.find(o.APIVersion, o.Kind, o.Name) != nil) != c.left {
					t.Fatalf("left: want %v; deleted: %v, still there: %v\n%s", c.left, deleted, f.find(o.APIVersion, o.Kind, o.Name) != nil, report)
				}
				if !c.left {
					if err != nil || f.nsExists {
						t.Errorf("detach: %v\n%s", err, report)
					}
					return
				}
				var kept *NamespaceLeftError
				if !errors.As(err, &kept) || !f.nsExists {
					t.Fatalf("detach ended with: %v\n%s", err, report)
				}
				line := "  " + o.ref() + " (it has attach's name, not attach's mark, the label app.kubernetes.io/managed-by=minosctl: not taken for attach's)\n"
				if !strings.Contains(listing, line) || !strings.Contains(report, line) {
					t.Errorf("detach does not say %q:\n%s\n%s", line, listing, report)
				}
				noCommandThatChanges(t, "the way out", kept.WayOut())
				var objects *ObjectsLeftError
				if errors.As(err, &objects) {
					for _, e := range objects.Objects {
						if e.is(o) {
							t.Errorf("an object that is not attach's is reported as an object of attach's that is left: %v", err)
						}
					}
				}
				// The Talos configuration is put back whatever was left.
				if f.state("10.6.0.2").Enabled {
					t.Error("the Talos feature is still on")
				}
			})
		}
	}
}

// agentWritesInTheTest names the three objects the agent's own account may
// update, written out here and not taken from the code under test. The
// account writes their labels, so they are attach's by kind and name alone.
func agentWritesInTheTest(o Object) bool {
	return (o.Kind == "Secret" && (o.Name == "minosd-agent-link" || o.Name == "minosd-agent-digest-key")) ||
		(o.Kind == "Lease" && o.Name == "minosd-agent")
}

// TestTheSecretTalosMakesIsAttachsOnlyNextToAttachsTalosServiceAccount:
// Talos puts no label on the Secret it makes for a Talos ServiceAccount; it
// names that ServiceAccount as its owner, and does not use a Secret of the
// name that its ServiceAccount does not own. So a Secret under that name is
// attach's while attach's own Talos ServiceAccount, with attach's mark, is
// there and the Secret names it. Any other Secret under the name is left.
func TestTheSecretTalosMakesIsAttachsOnlyNextToAttachsTalosServiceAccount(t *testing.T) {
	account := func(f *fakeCluster) *obj { return f.find("talos.dev/v1alpha1", "ServiceAccount", TalosServiceAccount) }
	secret := func(f *fakeCluster) *obj { return f.find("v1", "Secret", TalosServiceAccount) }
	for _, c := range []struct {
		name   string
		change func(f *fakeCluster)
		left   []string
	}{
		{"as Talos made it", func(f *fakeCluster) {}, nil},
		{"the Secret names no owner: Talos did not make it", func(f *fakeCluster) { secret(f).Owners = nil },
			[]string{"Secret/" + TalosServiceAccount}},
		{"the Secret names another owner", func(f *fakeCluster) {
			f.noGC = true
			secret(f).Owners = []string{"ServiceAccount/someone-else"}
		},
			[]string{"Secret/" + TalosServiceAccount}},
		{"attach's Talos ServiceAccount is gone", func(f *fakeCluster) {
			f.noGC = true
			f.remove("talos.dev/v1alpha1", "ServiceAccount", TalosServiceAccount)
		}, []string{"Secret/" + TalosServiceAccount}},
		{"the Talos ServiceAccount under the name is not attach's", func(f *fakeCluster) { account(f).Labels = map[string]string{LabelManagedBy: "Helm"} },
			[]string{"ServiceAccount/" + TalosServiceAccount, "Secret/" + TalosServiceAccount}},
	} {
		t.Run(c.name, func(t *testing.T) {
			shortWait(t)
			f, a, _, _ := attached(t, "v1.14.5")
			c.change(f)
			f.mutations = nil
			listing, report, err := detachOf(t, a)
			if len(c.left) == 0 {
				if err != nil || f.nsExists {
					t.Fatalf("detach: %v\n%s", err, report)
				}
				return
			}
			var kept *NamespaceLeftError
			var objects *ObjectsLeftError
			if !errors.As(err, &kept) || errors.As(err, &objects) || len(kept.Foreign) != len(c.left) {
				t.Fatalf("detach ended with: %v\n%s", err, report)
			}
			for _, l := range c.left {
				kind, name, _ := strings.Cut(l, "/")
				if contains(f.mutations, "delete "+l) || !f.has(kind, name) {
					t.Errorf("detach deleted %s: %v", l, f.mutations)
				}
			}
			line := "  Secret minosd-system/minosd-agent-talos-secrets (it has the name of the Secret Talos makes for attach, and attach's Talos ServiceAccount is not there with attach's mark, or this Secret does not name it as its owner: not taken for attach's)\n"
			if !strings.Contains(listing, line) || !strings.Contains(report, line) {
				t.Errorf("detach does not say %q:\n%s\n%s", line, listing, report)
			}
			noCommandThatChanges(t, "the way out", kept.WayOut())
			// Attach's mark is not what this Secret lacks: the way out does
			// not tell the owner to put it on.
			if says := strings.Contains(kept.WayOut(), "has a name of the attach inventory"); says != (len(c.left) > 1) {
				t.Errorf("the way out speaks of attach's mark: %v\n%s", says, kept.WayOut())
			}
		})
	}
}

// TestNothingOwnsItIsSaidOnlyWhenTrue: the dry run says of a ReplicaSet or
// a pod of the agent's that nothing in the namespace owns it only when no
// object it names as its owner is in the namespace, attach's or not.
func TestNothingOwnsItIsSaidOnlyWhenTrue(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	// The Deployment is there and is not attach's any more: its mark was
	// taken off. The ReplicaSet it owns is still the agent's.
	delete(f.find("apps/v1", "Deployment", AgentName).Labels, LabelManagedBy)
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var listing bytes.Buffer
	plan.Print(&listing, true)
	if strings.Contains(listing.String(), "NOTHING IN THE NAMESPACE OWNS IT") {
		t.Errorf("the dry run says that nothing owns the ReplicaSet, and the Deployment it names is in the namespace:\n%s", listing.String())
	}
	if !strings.Contains(listing.String(), "  ReplicaSet.apps minosd-system/"+agentRS+"\n") || !strings.Contains(listing.String(), "  Deployment.apps minosd-system/minosd-agent (it has attach's name, not attach's mark") {
		t.Errorf("the dry run:\n%s", listing.String())
	}
	// With the Deployment gone it is true, and said.
	f.noGC = true
	f.remove("apps/v1", "Deployment", AgentName)
	if plan, err = a.BuildPlan(context.Background()); err != nil {
		t.Fatal(err)
	}
	listing.Reset()
	plan.Print(&listing, true)
	if !strings.Contains(listing.String(), "  ReplicaSet.apps minosd-system/"+agentRS+"\n      NOTHING IN THE NAMESPACE OWNS IT") {
		t.Errorf("the dry run does not say that nothing owns the ReplicaSet:\n%s", listing.String())
	}
}

// TestDetachDeletesNoMoreOfTheAgentsPodsThanItsBound: something in the
// cluster makes a new pod of the agent's, under a new name, whenever one is
// deleted, and it is not attach's Deployment. Detach asks for the delete of
// a bounded number of them in one run, says that it reached the bound and
// that the agent may be running, takes away what the agent works with all
// the same, and ends with an error.
func TestDetachDeletesNoMoreOfTheAgentsPodsThanItsBound(t *testing.T) {
	const bound = 32 // written out here: the constant of the code is what is tested
	old := waitFor
	waitFor = 3 * time.Second
	t.Cleanup(func() { waitFor = old })

	f, a, _, _ := attached(t, "v1.14.5")
	f.noGC = true
	f.remove("apps/v1", "Deployment", AgentName)
	f.remove("apps/v1", "ReplicaSet", agentRS)
	const alphabet = "bcdfghjklmnpqrstvwxz2456789"
	made := 0
	f.onListing = func() {
		for _, e := range f.entries {
			if e.Kind == "Pod" && !e.Terminating {
				return
			}
		}
		suffix := fmt.Sprintf("%c%c%c%c%c", alphabet[made%27], alphabet[made/27%27], 'b', 'c', 'd')
		f.add(obj{APIVersion: "v1", Kind: "Pod", Name: AgentName + "-5d4f8-" + suffix, PartOf: PartOf,
			Labels: map[string]string{"app.kubernetes.io/name": AgentName, "pod-template-hash": "5d4f8"}})
		made++
	}
	f.mutations = nil
	_, report, err := detachOf(t, a)
	deletes := 0
	for _, mu := range f.mutations {
		if strings.HasPrefix(mu, "delete Pod/") {
			deletes++
		}
	}
	if deletes != bound || maxFollowerDeletes != bound {
		t.Errorf("detach asked for the delete of %d pods; its bound is %d and the test expects %d\n%s", deletes, maxFollowerDeletes, bound, report)
	}
	var objects *ObjectsLeftError
	if !errors.As(err, &objects) || !objects.AgentMayRun {
		t.Fatalf("detach ended with: %v\n%s", err, report)
	}
	for _, says := range []string{
		"THE AGENT MAY STILL BE RUNNING: detach asked for the delete of 32 ReplicaSets and pods of the agent in this run, which is its bound, and another is there that it did not ask for: something in the cluster makes them again",
		"Detach deletes no further one in this run.\n",
		"  Detach goes on all the same and takes away what the agent works with",
		"left the namespace minosd-system: objects of attach are still in it:\n",
	} {
		if !strings.Contains(report, says) {
			t.Errorf("detach does not say %q:\n%s", says, report)
		}
	}
	if f.has("Secret", TalosServiceAccount) || f.has("Role", AgentName) || f.has("ServiceAccount", AgentName) || f.state("10.6.0.2").Enabled {
		t.Errorf("at its bound detach left what the agent works with: %v", f.mutations)
	}
}

// TestTheBoundIsTheOneTheDocumentationNames: the number of deletes the
// documentation promises is the constant of the code.
func TestTheBoundIsTheOneTheDocumentationNames(t *testing.T) {
	want := fmt.Sprintf("at most %d ReplicaSets and pods of the", maxFollowerDeletes)
	for _, file := range []string{publishedInventory, "../../docs/adr/0026-attach-with-the-owners-tools.md"} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), want) {
			t.Errorf("%s does not say %q", file, want)
		}
	}
}
