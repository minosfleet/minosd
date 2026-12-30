//go:build stand

package attach

// Tests on real Talos clusters ("stands"), run by "make stand-check". They
// are not part of "make check": they need a cluster of each supported line
// that exists for this purpose and nothing else.
//
// A stand is a directory with a kubeconfig and a talosconfig of a cluster
// whose name starts with "minosd-"; the kube context is "admin@" and the
// directory's name. Any other context is refused.
//
//	MINOSD_STAND_113, MINOSD_STAND_114        the directories
//	MINOSD_TALOSCTL_113, MINOSD_TALOSCTL_114  talosctl of each line
//	MINOSD_STAND_ATTACH                       the lines on which attach and detach run ("1.14", or "1.13,1.14")
//	MINOSD_STAND_PRIOR                        the forms the configuration holds the feature in before
//	                                          attach: "absent", "disabled" (enabled: false), "empty" (the
//	                                          field as {}), "lists" (enabled: false with lists),
//	                                          "lists-only" (lists without "enabled"); all by default
//	MINOSD_STAND_UPGRADE                      the directory of a cluster on Talos 1.13 that can be upgraded
//	                                          (virtual machines), for TestStandUpgrade and
//	                                          TestStandUpgradeAfterDetach
//	MINOSD_STAND_UPGRADE_IMAGE                the installer image of Talos 1.14 to upgrade it to
//	MINOSD_STAND_IMAGE                        an image by digest to stand in for the agent
//	MINOSD_KUBECTL                            the kubectl binary, when it is not "kubectl" of the PATH
//	MINOSD_STAND_PLANT                        faults the run must fail on, separated by commas: "1" puts
//	                                          a label on an object of the owner while attached; "config"
//	                                          makes the record of attach lie about the prior form (absent
//	                                          for a form of the field, the field switched off for absent);
//	                                          "health" adds a machine that does not exist to the last
//	                                          talosctl health of the run; "same-version", for
//	                                          TestStandUpgradeAfterDetach only, upgrades to the version
//	                                          the machines run instead of Talos 1.14. Each plant names
//	                                          the checks that must catch it (standplant_test.go): the log
//	                                          says which one did, and a plant none of them caught fails
//	                                          the run with "PLANT ... NOT CAUGHT"
//
// What the cluster holds of attach before attach runs depends on the prior
// form, so that one run of all forms meets every way a cluster comes to
// attach:
//
//	absent                 nothing of attach
//	disabled, lists        attached by hand with an earlier version: no record, and the earlier
//	                       Role, which allowed "create", applied with plain "kubectl apply", so
//	                       that another field manager owns its rules; a Secret and a Lease the
//	                       agent made under it, which attach must refuse while they hold something
//	empty, lists-only      attached with "attach --apply" and brought to the earlier shape: the
//	                       record, the earlier Role under attach's own field manager, and a Secret
//	                       and a Lease the agent made under it, which attach must keep
//
// While attached, the agent's three objects are changed with the agent's own
// rights in every way "update" allows (finalizers, an owner reference, an
// immutable Secret, labels that are not attach's, a large value), and detach
// must still leave nothing.
//
// Two more things are planted before detach, and each makes the first run
// of detach end with something left, on purpose:
//
//   - With the agent's rights, an owner reference whose name is written as
//     lines of a listing that name objects of the owner: a ClusterRole, a
//     Namespace and a ConfigMap that the test creates as "minosd-stand-victim*"
//     and removes again. Detach must not touch them.
//   - The agent's pod is held by a finalizer, and its Deployment and its
//     ReplicaSet are deleted without it: a pod that nothing owns, and that
//     runs. Detach must say that the agent may be running and end with an
//     error; when the pod is let go, detach ends clean.
//
// And two workloads of the owner's whose names begin like the agent's, in
// the agent's namespace: a Deployment "minosd-agent-proxy" with the labels
// of the hub's chart, with the ReplicaSet and the pod Kubernetes makes for
// it, and a bare pod "minosd-agent-debug". Detach must leave all four as
// they are, by their UIDs, must not say of them that the agent may be
// running, and must end with the error of a kept namespace.
//
// Nothing here prints a machine configuration or the content of a Secret.
// TestStandAttachDetach with a prior form other than "absent" writes that
// form of the field into the configuration of the control plane machines
// first, as an owner would, and removes it again at its end.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// A small image that runs as any user and does nothing: it stands in for
// the agent, whose image is not released yet. registry.k8s.io/pause:3.10.1.
const standInImage = "registry.k8s.io/pause@sha256:278fb9dbcca9518083ad1e11276933a2e96f23de604a3a08cc3c80002767d24c"

// recorder passes every command on and keeps what was run.
type recorder struct {
	next Runner
	cmds []string
}

func (r *recorder) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	r.cmds = append(r.cmds, filepath.Base(bin)+" "+strings.Join(args, " "))
	return r.next.Run(ctx, bin, args, stdin)
}

func (r *recorder) Feed(ctx context.Context, bin string, args []string, secret []byte) error {
	r.cmds = append(r.cmds, filepath.Base(bin)+" "+strings.Join(args, " "))
	f, ok := r.next.(Feeder)
	if !ok {
		return errors.New("the runner under the recorder cannot feed")
	}
	return f.Feed(ctx, bin, args, secret)
}

func (r *recorder) Pipe(ctx context.Context, bin string, from, to []string) error {
	r.cmds = append(r.cmds, filepath.Base(bin)+" "+strings.Join(from, " "), filepath.Base(bin)+" "+strings.Join(to, " "))
	return r.next.Pipe(ctx, bin, from, to)
}

// stand returns the access to the stand of a line, or skips the test.
func stand(t *testing.T, line Line) (*Access, *recorder) {
	t.Helper()
	suffix := strings.ReplaceAll(string(line), ".", "")
	dir, talosctl := os.Getenv("MINOSD_STAND_"+suffix), os.Getenv("MINOSD_TALOSCTL_"+suffix)
	if dir == "" || talosctl == "" {
		if os.Getenv("MINOSD_STAND_REQUIRED") != "" {
			t.Fatalf("no stand for Talos %s: STAND_%s and TALOSCTL_%s are not set", line, suffix, suffix)
		}
		t.Skipf("no stand for Talos %s: set MINOSD_STAND_%s and MINOSD_TALOSCTL_%s", line, suffix, suffix)
	}
	return standAt(t, dir, talosctl)
}

// standAt returns the access to the stand in a directory, with a talosctl.
func standAt(t *testing.T, dir, talosctl string) (*Access, *recorder) {
	t.Helper()
	name := filepath.Base(filepath.Clean(dir))
	if !strings.HasPrefix(name, "minosd-") {
		t.Fatalf("refused: %s is not a cluster named minosd-*", name)
	}
	rec := &recorder{next: ExecRunner{}}
	a := &Access{
		Kubectl:  os.Getenv("MINOSD_KUBECTL"), // "kubectl" of the PATH when empty
		Talosctl: talosctl, Kubeconfig: filepath.Join(dir, "kubeconfig"), KubeContext: "admin@" + name,
		Talosconfig: filepath.Join(dir, "talosconfig"), CacheDir: t.TempDir(), Runner: rec,
	}
	if err := a.check(); err != nil {
		t.Fatal(err)
	}
	return a, rec
}

// readOnly reports whether a recorded command only reads. The tool is told
// by its arguments, not by the name of its binary: either can be named by a
// path of its own.
func readOnly(cmd string) bool {
	f := strings.Fields(cmd)
	if len(f) > 1 && f[1] == "--kubeconfig" {
		for i, x := range f {
			if x == "--cache-dir" && i+2 < len(f) {
				return f[i+2] == "get" || f[i+2] == "api-resources"
			}
		}
		return false
	}
	if cmd == f[0]+" version --client --short" {
		return true
	}
	if len(f) > 1 && f[1] == "--talosconfig" {
		for i, x := range f {
			if x == "--nodes" && i+2 < len(f) {
				return f[i+2] == "get"
			}
		}
	}
	return false
}

// TestReadOnly pins the helper the dry-run checks lean on: it must call a
// change a change, whatever the binaries are called.
func TestReadOnly(t *testing.T) {
	for cmd, want := range map[string]bool{
		"kubectl --kubeconfig f --context c --request-timeout 30s --cache-dir d get nodes -o json":         true,
		"kubectl-v1.37.1 --kubeconfig f --context c --request-timeout 30s --cache-dir d get nodes -o json": true,
		"kubectl-v1.37.1 --kubeconfig f --context c --request-timeout 30s --cache-dir d api-resources":     true,
		"kubectl-v1.37.1 --kubeconfig f --context c --request-timeout 5m --cache-dir d delete -f -":        false,
		"kubectl --kubeconfig f --context c --request-timeout 30s --cache-dir d apply --server-side -f x":  false,
		"kubectl --kubeconfig f --context c --request-timeout 30s --cache-dir d label secret x a=b":        false,
		"talosctl-v1.14.5 version --client --short":                                                        true,
		"talosctl-v1.14.5 --talosconfig f --nodes 10.6.0.2 get machineconfig v1alpha1 -o json":             true,
		"talosctl --talosconfig f --nodes 10.6.0.2 patch machineconfig --patch @p --mode=no-reboot":        false,
		"talosctl --talosconfig f --nodes 10.6.0.2 upgrade --image i":                                      false,
		"something-else get everything": false,
	} {
		if got := readOnly(cmd); got != want {
			t.Errorf("readOnly(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// TestStandDryRun: on a cluster of each line, the dry run reads the line
// from the nodes, lists what Talos leaves, and issues reading commands
// only.
func TestStandDryRun(t *testing.T) {
	for _, line := range Lines {
		t.Run(string(line), func(t *testing.T) {
			a, rec := stand(t, line)
			ctx := context.Background()
			got, err := a.DetectLine(ctx)
			if err != nil || got != line {
				t.Fatalf("the line read from the nodes is %q: %v", got, err)
			}
			plan, err := a.BuildPlan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			plan.Print(&out, true)
			t.Logf("\n%s", out.String())

			for _, cmd := range rec.cmds {
				if !readOnly(cmd) {
					t.Errorf("the dry run ran a command that is not a read: %s", cmd)
				}
			}
			if len(rec.cmds) < 10 {
				t.Errorf("only %d commands were run", len(rec.cmds))
			}
			// The six things Talos leaves are each named, present or not.
			for _, want := range []string{
				"CustomResourceDefinition " + RemainCRD + ": ", "APIService " + RemainAPIService + ": ",
				"Service default/talos: ", "EndpointSlices of the Service default/talos", "IPAddress of the Service default/talos: ",
				"key " + RemainInventoryKey + " in ConfigMap kube-system/" + RemainInventory + ": ",
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("the dry run does not name %q", want)
				}
			}
			if len(plan.Remains) != 6 {
				t.Errorf("%d remains", len(plan.Remains))
			}
			if len(plan.Config) == 0 {
				t.Error("no control plane machine in the plan")
			}
			// A stand at rest is detached: nothing of attach is in it.
			if len(plan.Ours) != 0 || plan.NamespaceExists {
				t.Errorf("the stand is not detached: %v", plan.Ours)
			}
			for _, c := range plan.Config {
				if c.State.Enabled || c.Remove || c.Blocked || !c.Feature.equal(absent()) {
					t.Errorf("the feature is %s (%s) on %s", c.State, c.Feature, c.Node)
				}
			}
			if plan.RecordExists {
				t.Error("a record of attach is in a stand at rest")
			}
		})
	}
}

func mustKubectl(t *testing.T, a *Access, stdin []byte, args ...string) []byte {
	t.Helper()
	out, err := a.kubectl(context.Background(), stdin, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustTalosctl(t *testing.T, a *Access, nodes []string, args ...string) []byte {
	t.Helper()
	out, err := a.talosctl(context.Background(), nodes, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// nodeControllerTaintsGone waits, up to bound, until no node holds a taint
// the node controller puts on a node that is not Ready yet or stopped
// answering (nodeControllerTaint): a node that has just joined or come back
// from a reboot holds one for a moment after it is Ready, until the
// controller takes it off, and a snapshot taken in that moment holds a
// taint the cluster drops by itself. Lasting taints (a cordon, pressure on
// disk or memory, the owner's own) are not waited for: they are part of the
// stand as it is. It says what it waited for, and fails with the taints
// when they stay.
func nodeControllerTaintsGone(t *testing.T, a *Access, what string, bound time.Duration) {
	t.Helper()
	began := time.Now()
	for {
		out := mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}{"="}{range .spec.taints[*]}{.key}{":"}{.effect}{","}{end}{"\n"}{end}`)
		var held []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			name, taints, _ := strings.Cut(line, "=")
			for _, taint := range strings.Split(taints, ",") {
				key, _, _ := strings.Cut(taint, ":")
				if nodeControllerTaint(key) {
					held = append(held, name+" "+taint)
				}
			}
		}
		if len(held) == 0 {
			if waited := time.Since(began); waited > time.Second {
				t.Logf("%s: waited %s until no node held the node controller's taints", what, waited.Round(time.Second))
			}
			return
		}
		if time.Since(began) > bound {
			t.Fatalf("%s: after %s nodes still hold the node controller's taints: %s", what, bound, strings.Join(held, "; "))
		}
		time.Sleep(3 * time.Second)
	}
}

func takeSnapshot(t *testing.T, a *Access, facts *Facts) *snapshot {
	t.Helper()
	s := &snapshot{objects: map[string]map[string]any{}, configs: map[string]any{}, talos: map[string]string{}}
	for _, n := range facts.Nodes {
		// The configuration the machine runs with, from the Talos API: the
		// file on its disk cannot be read on every kind of machine.
		var answer machineConfigAnswer
		if err := json.Unmarshal(mustTalosctl(t, a, []string{n.Address}, "get", "machineconfig", "v1alpha1", "-o", "json"), &answer); err != nil ||
			answer.Node != n.Address || answer.Metadata.ID != "v1alpha1" {
			t.Fatalf("the configuration of %s cannot be read", n.Address)
		}
		docs, err := parseConfig(answer.Spec)
		if err != nil {
			t.Fatalf("the configuration of %s cannot be parsed", n.Address)
		}
		if len(docs) == 0 {
			t.Fatalf("the configuration of %s is empty", n.Address)
		}
		s.configs[n.Address] = docs

		var ids []string
		for _, kind := range []string{"manifests", "staticpods"} {
			dec := json.NewDecoder(bytes.NewReader(mustTalosctl(t, a, []string{n.Address}, "get", kind, "-o", "json")))
			for {
				var r struct {
					Metadata struct {
						ID string `json:"id"`
					} `json:"metadata"`
				}
				if err := dec.Decode(&r); err != nil {
					break
				}
				ids = append(ids, kind+" "+r.Metadata.ID)
			}
		}
		sort.Strings(ids)
		s.talos[n.Address] = strings.Join(ids, "\n")
	}

	for _, r := range strings.Fields(string(mustKubectl(t, a, nil, "api-resources", "--verbs=list", "-o", "name"))) {
		// Events change by the second on a cluster at rest; measurements
		// are not objects, and neither are componentstatuses: each read
		// probes the scheduler and the controller manager there and then
		// (a restart of the API server just before can fail the probe).
		if r == "events" || r == "events.events.k8s.io" || strings.HasSuffix(r, ".metrics.k8s.io") || r == "componentstatuses" {
			continue
		}
		// Leases are compared in the agent's namespace only. Everywhere
		// else they are the heartbeats of the nodes and the leader
		// elections of the control plane: their renewTime changes every
		// few seconds whatever attach does, so two snapshots never agree
		// on them. Attach creates exactly one Lease, in its own namespace,
		// and that one is compared.
		where := []string{"--all-namespaces"}
		if r == "leases.coordination.k8s.io" {
			where = []string{"--namespace", Namespace}
		}
		s.resources = append(s.resources, r)
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(mustKubectl(t, a, nil, append([]string{"get", r, "-o", "json"}, where...)...), &list); err != nil {
			t.Fatalf("the list of %s cannot be read", r)
		}
		for _, item := range list.Items {
			meta, _ := item["metadata"].(map[string]any)
			delete(meta, "resourceVersion")
			delete(meta, "managedFields")
			delete(item, "status")
			if item["kind"] == "Secret" && item["apiVersion"] == "v1" {
				for _, field := range []string{"data", "stringData"} {
					if data, ok := item[field].(map[string]any); ok {
						for k, v := range data {
							sum := sha256.Sum256([]byte(fmt.Sprint(v)))
							data[k] = "sha256:" + hex.EncodeToString(sum[:])
						}
					}
				}
			}
			ns, _ := meta["namespace"].(string)
			name, _ := meta["name"].(string)
			s.objects[r+" "+ns+"/"+name] = item
		}
	}
	sort.Strings(s.resources)
	return s
}

// standPlants reads the plants of one run, refuses one this test does not
// know, and reports at the end of the test which check caught each.
func standPlants(t *testing.T, upgradeAfterDetach bool) *plants {
	t.Helper()
	p, err := parsePlants(os.Getenv("MINOSD_STAND_PLANT"), upgradeAfterDetach)
	if err != nil {
		t.Fatalf("STAND_PLANT: %v", err)
	}
	t.Cleanup(func() { p.report(t) })
	return p
}

// TestStandAttachDetach attaches a real cluster and detaches it again, and
// compares the cluster after detach with the snapshot taken before attach:
// the difference must be exactly what Talos leaves. It does so for each
// line of MINOSD_STAND_ATTACH and each prior form of MINOSD_STAND_PRIOR.
func TestStandAttachDetach(t *testing.T) {
	var lines []Line
	for _, l := range strings.Split(os.Getenv("MINOSD_STAND_ATTACH"), ",") {
		line, err := ParseLine(strings.TrimSpace(l))
		if err != nil {
			if os.Getenv("MINOSD_STAND_REQUIRED") != "" {
				t.Fatalf("STAND_ATTACH: %v", err)
			}
			t.Skip("MINOSD_STAND_ATTACH does not name the lines to attach and detach on")
		}
		lines = append(lines, line)
	}
	priors := os.Getenv("MINOSD_STAND_PRIOR")
	if priors == "" {
		priors = strings.Join(priorList, ",")
	}
	for _, line := range lines {
		for _, prior := range strings.Split(priors, ",") {
			prior = strings.TrimSpace(prior)
			if _, ok := priorFeature(prior); !ok {
				t.Fatalf("STAND_PRIOR: %q is not one of %s", prior, priorNames)
			}
			t.Run(string(line)+"/"+prior, func(t *testing.T) {
				pl := standPlants(t, false)
				a, rec := stand(t, line)
				standAttachDetach(t, a, rec, line, prior, pl, nil, nil)
			})
		}
	}
}

// earlierRole returns the Role minosd-agent and its RoleBinding as an
// earlier minosctl wrote them, when the Role allowed "create".
func earlierRole(t *testing.T) []byte {
	t.Helper()
	content, err := os.ReadFile(olderAgentManifest)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, doc := range strings.Split(string(content), "\n---\n") {
		var d struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
			t.Fatalf("%s: %v", olderAgentManifest, err)
		}
		if (d.Kind == "Role" || d.Kind == "RoleBinding") && d.Metadata.Name == AgentName {
			out.WriteString("---\n" + doc + "\n")
		}
	}
	if !strings.Contains(out.String(), `verbs: ["create"]`) {
		t.Fatalf("%s holds no Role %s that allows create", olderAgentManifest, AgentName)
	}
	return out.Bytes()
}

// outLines returns the non-empty lines a command printed.
func outLines(out []byte) []string {
	var ls []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

// The objects of the owner that the forged owner reference names. They are
// this test's own: it creates them and removes them.
const (
	victimClusterRole = "minosd-stand-victim"
	victimNamespace   = "minosd-stand-victim-ns"
	victimConfigMap   = "minosd-stand-victim"
	podHold           = "stand.minosd.io/hold-the-pod"
	// A hub that someone installed into the agent's namespace, as far as
	// detach can tell: objects with the labels the hub's chart writes.
	hubName = "minosd-stand-hub"
)

// hubLabels are the labels the hub's chart puts on every object of a
// release named hubName; the second to last is the one attach uses too.
const hubLabels = `"labels":{"app.kubernetes.io/name":"minosd","app.kubernetes.io/instance":"` + hubName + `","app.kubernetes.io/managed-by":"Helm","` + LabelPartOf + `":"` + PartOf + `","helm.sh/chart":"minosd-0.0.0"}`

// Two workloads of the owner's whose names begin like those of the agent's
// ReplicaSets and pods: a Deployment with the chart's labels and one pod,
// and a bare pod.
const (
	proxyName   = AgentName + "-proxy"
	debugPod    = AgentName + "-debug"
	proxyLabels = `"labels":{"app.kubernetes.io/name":"minosd","app.kubernetes.io/instance":"` + proxyName + `","app.kubernetes.io/managed-by":"Helm","` + LabelPartOf + `":"` + PartOf + `","helm.sh/chart":"minosd-0.0.0"}`
	// A pod the "restricted" standard of the namespace lets in.
	restrictedPod = `{"automountServiceAccountToken":false,"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},` +
		`"containers":[{"name":"stand","image":"` + standInImage + `","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}`
)

// plantLookalikes creates them, with the owner's rights, and waits until
// the Deployment has its pod.
func plantLookalikes(t *testing.T, a *Access) {
	t.Helper()
	for _, manifest := range []string{
		`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"` + proxyName + `","namespace":"` + Namespace + `",` + proxyLabels + `},` +
			`"spec":{"replicas":1,"selector":{"matchLabels":{"app.kubernetes.io/instance":"` + proxyName + `"}},"template":{"metadata":{` + proxyLabels + `},"spec":` + restrictedPod + `}}}`,
		`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"` + debugPod + `","namespace":"` + Namespace + `"},"spec":` + restrictedPod + `}`,
	} {
		mustKubectl(t, a, []byte(manifest), "create", "-f", "-")
	}
	mustKubectl(t, a, nil, "rollout", "status", "deployment/"+proxyName, "--namespace", Namespace, "--timeout=240s")
}

// lookalikes returns the four objects, each with its kind, its name, its
// uid and whether it is being deleted: what must be the same before and
// after detach. The ReplicaSet and the pod of the Deployment are found by
// the label Kubernetes copies to them.
func lookalikes(t *testing.T, a *Access) []string {
	t.Helper()
	const each = `{.kind}/{.metadata.name}/{.metadata.uid}/{.metadata.deletionTimestamp}{"\n"}`
	lines := outLines(mustKubectl(t, a, nil, "get", "deployments.apps,replicasets.apps,pods", "--namespace", Namespace,
		"--selector", "app.kubernetes.io/instance="+proxyName, "-o", "jsonpath={range .items[*]}"+each+"{end}"))
	return append(lines, outLines(mustKubectl(t, a, nil, "get", "pods", debugPod, "--namespace", Namespace, "--ignore-not-found", "-o", "jsonpath="+each))...)
}

// removeLookalikes deletes them again and waits; it reports what could not
// go.
func removeLookalikes(ctx context.Context, a *Access) error {
	var errs []error
	for _, o := range [][2]string{{"deployments.apps", proxyName}, {"pods", debugPod}} {
		if _, err := a.kubectl(ctx, nil, "delete", o[0], o[1], "--namespace", Namespace, "--ignore-not-found", "--wait=true", "--timeout=120s"); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := a.kubectl(ctx, nil, "wait", "--for=delete", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/instance="+proxyName, "--timeout=120s"); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// hubObjects are the objects of that hub: a ConfigMap, a Secret and a
// Deployment of no pods, as kubectl is told them.
var hubObjects = [][2]string{{"configmaps", hubName}, {"secrets", hubName}, {"deployments.apps", hubName}}

// plantHub creates them, with the owner's rights.
func plantHub(t *testing.T, a *Access) {
	t.Helper()
	meta := `"metadata":{"name":"` + hubName + `","namespace":"` + Namespace + `",` + hubLabels + `}`
	for _, manifest := range []string{
		`{"apiVersion":"v1","kind":"ConfigMap",` + meta + `,"data":{"hub":"config"}}`,
		`{"apiVersion":"v1","kind":"Secret","type":"Opaque",` + meta + `,"data":{"stand":"Y2hlY2s="}}`,
		`{"apiVersion":"apps/v1","kind":"Deployment",` + meta + `,"spec":{"replicas":0,"selector":{"matchLabels":{"app.kubernetes.io/instance":"` + hubName + `"}},` +
			`"template":{"metadata":{` + hubLabels + `},"spec":{"containers":[{"name":"hub","image":"` + standInImage + `"}]}}}}`,
	} {
		mustKubectl(t, a, []byte(manifest), "create", "-f", "-")
	}
}

// hubState returns, for each object of the hub, its uid and whether it is
// being deleted: what must be the same before and after detach.
func hubState(t *testing.T, a *Access) string {
	t.Helper()
	var state []string
	for _, o := range hubObjects {
		out := mustKubectl(t, a, nil, "get", o[0], o[1], "--namespace", Namespace, "--ignore-not-found",
			"-o", `jsonpath={.metadata.uid}/{.metadata.deletionTimestamp}/{.metadata.labels.app\.kubernetes\.io/part-of}`)
		state = append(state, o[0]+" "+strings.TrimSpace(string(out)))
	}
	return strings.Join(state, "\n")
}

// attachs returns the names that are not those of the hub's objects and of
// what Kubernetes makes for its Deployment, nor those of the owner's two
// workloads.
func attachs(names []string) []string {
	var out []string
	for _, n := range names {
		if n != hubName && !strings.HasPrefix(n, hubName+"-") && n != proxyName && !strings.HasPrefix(n, proxyName+"-") && n != debugPod {
			out = append(out, n)
		}
	}
	return out
}

// removeHub deletes them again and waits; it reports what could not go.
func removeHub(ctx context.Context, a *Access) error {
	var errs []error
	for _, o := range hubObjects {
		if _, err := a.kubectl(ctx, nil, "delete", o[0], o[1], "--namespace", Namespace, "--ignore-not-found", "--wait=true", "--timeout=120s"); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// forgedOwner is a name for an owner reference, written as lines of the
// listing an earlier version of detach read as text: they name the victims
// as objects that carry the label of attach.
var forgedOwner = "b,\t\t\nrbac.authorization.k8s.io/v1\tClusterRole\t" + victimClusterRole + "\tminosd\t\t\t\n" +
	"v1\tNamespace\t" + victimNamespace + "\tminosd\t\t\t\n" +
	"v1\tConfigMap\t" + victimConfigMap + "\tminosd\t\t\t\n" +
	"v1\tSecret\t" + LinkSecret + "\tminosd\tZ/z"

// victims returns which of the three victims are in the cluster.
func victims(t *testing.T, a *Access) []string {
	t.Helper()
	var there []string
	for _, v := range [][]string{
		{"clusterroles.rbac.authorization.k8s.io", victimClusterRole},
		{"namespaces", victimNamespace},
		{"configmaps", victimConfigMap, "--namespace", Namespace},
	} {
		out := mustKubectl(t, a, nil, append(append([]string{"get"}, v...), "--ignore-not-found", "-o", "jsonpath={.metadata.name}/{.metadata.deletionTimestamp}")...)
		if strings.TrimSpace(string(out)) == v[1]+"/" {
			there = append(there, v[0]+" "+v[1])
		}
	}
	return there
}

// namesOf returns the names of the objects of a kind in the agent's
// namespace.
func namesOf(t *testing.T, a *Access, resource string) []string {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", resource, "--namespace", Namespace, "-o", "json"), &list); err != nil {
		t.Fatalf("the list of %s cannot be read", resource)
	}
	var names []string
	for _, it := range list.Items {
		names = append(names, it.Metadata.Name)
	}
	return names
}

// health runs Talos's own check of the cluster, with the nodes named: not
// every cluster lets talosctl find them by itself. planted adds a machine
// that does not exist to the workers, so that the check must fail; it then
// waits a shorter time for the cluster that cannot come.
func health(a *Access, facts *Facts, planted bool) error {
	var workers []string
	for _, n := range facts.Nodes {
		if !n.ControlPlane && n.Address != "" {
			workers = append(workers, n.Address)
		}
	}
	wait := "10m"
	if planted {
		workers = append(workers, plantedNode)
		wait = "3m"
	}
	cps := facts.controlPlanes()
	if len(cps) == 0 {
		return fmt.Errorf("no control plane machine to ask")
	}
	args := []string{"health", "--wait-timeout", wait, "--control-plane-nodes", strings.Join(cps, ",")}
	if len(workers) > 0 {
		args = append(args, "--worker-nodes", strings.Join(workers, ","))
	}
	long := *a
	long.Runner = ExecRunner{Timeout: 12 * time.Minute}
	_, err := long.talosctl(context.Background(), cps[:1], args...)
	return err
}

// atRest fails the test unless the stand holds nothing of attach and the
// configuration of every control plane machine does not mention the
// feature. It returns the plan it read.
func atRest(t *testing.T, a *Access) *Plan {
	t.Helper()
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ours) != 0 || plan.NamespaceExists || plan.RecordExists {
		t.Fatalf("the stand is not detached; detach it first:\n%v", plan.Ours)
	}
	for _, c := range plan.Config {
		if c.Blocked || c.State.Enabled || !c.Feature.equal(absent()) {
			t.Fatalf("the stand is not at rest: on %s the feature is %s (%s) %s", c.Node, c.State, c.Feature, c.Reason)
		}
	}
	return plan
}

// setPrior writes a form of the feature into the configuration of every
// control plane machine, as the owner of the cluster would before attach,
// and arranges for it to be removed again when the test ends.
func setPrior(t *testing.T, access func() *Access, plan *Plan, prior Feature) {
	t.Helper()
	if prior.Form == FormAbsent {
		return
	}
	ctx := context.Background()
	a := access()
	patch, err := fieldPatch(prior)
	if err != nil {
		t.Fatal(err)
	}
	removeFieldAtEnd(t, access, plan)
	for _, n := range plan.Facts.controlPlaneNodes() {
		if err := a.applyChange(ctx, n.Address, &change{Patches: [][]byte{patch}, To: prior}); err != nil {
			t.Fatal(err)
		}
		if err := a.waitFeature(ctx, n, prior); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("the owner's configuration now holds the feature as: %s", prior)
}

// removeFieldAtEnd arranges for the field of the feature to be removed from
// the configuration of every control plane machine when the test ends, if
// it is there and switched off. It is called before the detach of the
// test's own cleanup is arranged, so that it runs after that detach.
func removeFieldAtEnd(t *testing.T, access func() *Access, plan *Plan) {
	t.Helper()
	ctx := context.Background()
	for _, n := range plan.Facts.controlPlaneNodes() {
		n := n
		t.Cleanup(func() {
			// Runs after the detach of the test's own cleanup: the stand is
			// left with a configuration that does not mention the feature.
			// The access is asked for again: after an upgrade it names
			// another talosctl.
			a := access()
			m, err := a.readMachine(ctx, n)
			if err != nil || !m.Known {
				t.Errorf("THE STAND STILL HOLDS THE FIELD OF THIS TEST on %s: it could not be read", n.Address)
				return
			}
			if m.Feature.Form == FormAbsent {
				return
			}
			if m.Feature.on() {
				t.Errorf("THE STAND IS STILL ATTACHED on %s: the feature is %s", n.Address, m.Feature)
				return
			}
			c := &change{Patches: [][]byte{deletePatch(FormField)}, To: absent()}
			if err := a.applyChange(ctx, n.Address, c); err != nil {
				t.Errorf("THE STAND STILL HOLDS THE FIELD OF THIS TEST on %s: %v", n.Address, err)
			} else if err := a.waitFeature(ctx, n, absent()); err != nil {
				t.Errorf("THE STAND STILL HOLDS THE FIELD OF THIS TEST on %s: %v", n.Address, err)
			}
		})
	}
}

// stage is a step of a stand test between attach and detach, or after
// detach: an upgrade. It returns the access to use from then on, which
// names the talosctl of the line the machines are on afterwards.
type stage func(t *testing.T, a *Access, facts *Facts) *Access

// standAttachDetach is the body of TestStandAttachDetach for one stand and
// one prior form. between, when given, runs while the cluster is attached;
// after, when given, runs once detach and every check of it are done, with
// nothing of minosd left in the cluster. pl are the plants of the run.
func standAttachDetach(t *testing.T, a *Access, rec *recorder, line Line, priorName string, pl *plants, between, after stage) {
	ctx := context.Background()
	as := "--as=system:serviceaccount:" + Namespace + ":" + AgentName
	prior, _ := priorFeature(priorName)

	// The stand as it is at rest, before the owner's form is written: the
	// test leaves it like this.
	plan := atRest(t, a)
	rest := takeSnapshot(t, a, plan.Facts)
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		p, err := a.BuildPlan(ctx)
		if err != nil {
			t.Errorf("the stand could not be read at the end: %v", err)
			return
		}
		if between != nil || after != nil {
			return // the machines are on another Talos now: nothing to compare with
		}
		unexpected, _ := compare(rest, takeSnapshot(t, a, p.Facts))
		for _, u := range unexpected {
			t.Errorf("at the end the stand differs from what it was before the test: %s", u)
		}
	})
	setPrior(t, func() *Access { return a }, plan, prior)
	plan, err := a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range plan.Config {
		if !c.Feature.equal(prior) || c.State.Enabled {
			t.Fatalf("before attach the feature on %s is %s", c.Node, c.Feature)
		}
	}
	before := takeSnapshot(t, a, plan.Facts)
	t.Logf("before: %d kinds, %d objects, %d nodes", len(before.resources), len(before.objects), len(before.configs))

	// Whatever happens below, the stand is left detached.
	detached := false
	t.Cleanup(func() {
		if detached {
			return
		}
		t.Log("cleaning up: detaching the stand")
		if p, err := a.BuildPlan(ctx); err != nil {
			t.Errorf("THE STAND MAY STILL BE ATTACHED: %v", err)
		} else if err := a.Detach(ctx, p, io.Discard); err != nil {
			t.Errorf("THE STAND MAY STILL BE ATTACHED: %v", err)
		}
	})

	// Before that: nothing of the two plants below outlives the test. A pod
	// the test holds is let go, and the victims are removed.
	t.Cleanup(func() {
		if out, err := a.kubectl(ctx, nil, "get", "namespaces", Namespace, "--ignore-not-found", "-o", "name"); err == nil && len(out) > 0 {
			for _, pod := range namesOf(t, a, "pods") {
				a.kubectl(ctx, nil, "patch", "pods", pod, "--namespace", Namespace, "--type=merge", "-p", `{"metadata":{"finalizers":null}}`)
			}
			a.kubectl(ctx, nil, "delete", "configmaps", victimConfigMap, "--namespace", Namespace, "--ignore-not-found")
			if err := removeHub(ctx, a); err != nil {
				t.Errorf("THE STAND STILL HOLDS THE OBJECTS %s OF THIS TEST in %s: %v", hubName, Namespace, err)
			}
			if err := removeLookalikes(ctx, a); err != nil {
				t.Errorf("THE STAND STILL HOLDS THE OBJECTS %s AND %s OF THIS TEST in %s: %v", proxyName, debugPod, Namespace, err)
			}
		}
		if _, err := a.kubectl(ctx, nil, "delete", "clusterroles.rbac.authorization.k8s.io", victimClusterRole, "--ignore-not-found"); err != nil {
			t.Errorf("THE STAND STILL HOLDS THE ClusterRole %s OF THIS TEST: %v", victimClusterRole, err)
		}
		if _, err := a.kubectl(ctx, nil, "delete", "namespaces", victimNamespace, "--ignore-not-found", "--wait=true", "--timeout=120s"); err != nil {
			t.Errorf("THE STAND STILL HOLDS THE Namespace %s OF THIS TEST: %v", victimNamespace, err)
		}
	})

	// A join token that no hub issued, of the form a hub gives.
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		t.Fatal(err)
	}
	token := joinTokenPrefix + base64.RawURLEncoding.EncodeToString(tokenBytes)
	tokenFile := filepath.Join(t.TempDir(), "join-token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	image := os.Getenv("MINOSD_STAND_IMAGE")
	if image == "" {
		image = standInImage
	}
	m, err := Render(Params{
		ClusterID: "stand-check", HubURL: "https://hub.invalid:8443", HubCAFile: "testdata/hub-ca.pem",
		JoinTokenFile: tokenFile, AgentImage: image, Line: line,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "attach")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	// The cluster's answer to "may the agent's account do this?", which is
	// "yes" or "no" and nothing else. kubectl prints "no" and exits with 1;
	// a failure of the question itself exits with 1 too, and prints no
	// answer: that is not taken for a "no".
	canI := func(namespace string, question ...string) string {
		t.Helper()
		cmd := exec.Command(a.kubectlBin(), a.kubectlArgs(append([]string{"auth", "can-i", as, "--namespace", namespace}, question...)...)...)
		cmd.Env = toolEnv()
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		answer := strings.TrimSpace(out.String())
		if (err == nil && answer == "yes") || (err != nil && answer == "no") {
			return answer
		}
		t.Fatalf("may the agent %v in %s? the cluster did not answer with yes or no: %q, %v, %s", question, namespace, answer, err, errOut.String())
		return ""
	}
	// refused fails the test unless err is the API server refusing a create
	// for want of the right to it. Any other failure (a manifest it does not
	// accept, a server that does not answer) would prove nothing.
	refused := func(what, resource string, err error) bool {
		t.Helper()
		var te *ToolError
		if err == nil {
			return false
		}
		// As the API server of Kubernetes 1.36 and 1.37 words it.
		want := ` is forbidden: User "system:serviceaccount:` + Namespace + `:` + AgentName + `" cannot create resource "` + resource + `"`
		if !errors.As(err, &te) || !strings.Contains(te.Stderr, want) {
			t.Errorf("creating %s with the agent's rights failed, and not because the right is missing: %v", what, err)
		}
		return true
	}
	secretKeys := func(name string) []string {
		return outLines(mustKubectl(t, a, nil, "get", "secret", name, "--namespace", Namespace,
			"-o", `go-template={{range $k, $v := .data}}{{$k}}{{"\n"}}{{end}}`))
	}
	leaseHolder := func() string {
		return strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
			"-o", `jsonpath={.spec.holderIdentity}`)))
	}

	// What an agent could do under the earlier Role: it creates its Secret
	// and its Lease itself, without the labels of attach, and fills them.
	asEarlierAgent := func() {
		t.Helper()
		for _, what := range []string{"secrets", "leases.coordination.k8s.io"} {
			if got := canI(Namespace, "create", what); got != "yes" {
				t.Fatalf("with the Role of an earlier attach, may the agent create %s? %s: the stand is not in the earlier shape", what, got)
			}
		}
		mustKubectl(t, a, nil, "create", "secret", "generic", LinkSecret, "--namespace", Namespace, "--from-literal=earlier=agent", as)
		mustKubectl(t, a, []byte(`{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"`+AgentName+`","namespace":"`+Namespace+`"},"spec":{"holderIdentity":"earlier-agent"}}`),
			"create", "-f", "-", as)
	}
	var report bytes.Buffer
	keptByAttach := false
	switch priorName {
	case priorAbsent:
		// Attach meets a cluster that has nothing of it.
	case priorDisabled, priorLists:
		// Attached by hand with an earlier minosctl: the namespace, and the
		// Role and its binding as they were when the Role allowed "create",
		// applied with plain "kubectl apply". Their fields then belong to
		// another field manager than attach's. No record.
		mustKubectl(t, a, nil, "apply", "--server-side", "--field-manager="+FieldManager, "-f", filepath.Join(dir, FileNamespace))
		mustKubectl(t, a, earlierRole(t), "apply", "-f", "-")
		asEarlierAgent()
		t.Log("attached by hand with an earlier version: the Role allows create and was applied client-side; the agent has created and filled its Secret and its Lease; there is no record")
		// Without a record, attach takes over neither object while it holds
		// something, and changes nothing before it says so.
		for _, o := range []struct{ kind, name, says string }{
			{"secret", LinkSecret, "Secret " + Namespace + "/" + LinkSecret + " is already in the cluster and it holds 1 key, and no record"},
			{"leases.coordination.k8s.io", AgentName, "Lease.coordination.k8s.io " + Namespace + "/" + AgentName + " is already in the cluster and it has a holder, and no record"},
		} {
			refusedDir := filepath.Join(t.TempDir(), "refused")
			if err := m.Write(refusedDir); err != nil {
				t.Fatal(err)
			}
			mark := len(rec.cmds)
			err := a.Apply(ctx, m, refusedDir, &report)
			if err == nil || !strings.Contains(err.Error(), o.says) {
				t.Fatalf("attach over a %s that holds something, without a record: %v\n%s", o.kind, err, report.String())
			}
			for _, cmd := range rec.cmds[mark:] {
				if !readOnly(cmd) {
					t.Errorf("attach changed the cluster before it refused: %s", cmd)
				}
			}
			t.Logf("attach refused, as it must: %v", err)
			// The way out it names.
			mustKubectl(t, a, nil, "delete", o.kind, o.name, "--namespace", Namespace)
		}
		if st, err := a.readRecord(ctx); err != nil || st.Exists {
			t.Fatalf("a refused attach left a record: %v", err)
		}
		report.Reset()
	case priorEmpty, priorListsOnly:
		// Attached with "attach --apply" of an earlier minosctl: this
		// version attaches, and the cluster is then brought to the earlier
		// shape. The earlier Role replaces the new one under attach's own
		// field manager, as the earlier "attach --apply" wrote it, and the
		// two objects that version did not create are taken away.
		earlierDir := filepath.Join(t.TempDir(), "attach-earlier")
		if err := m.Write(earlierDir); err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(ctx, m, earlierDir, &report); err != nil {
			t.Fatalf("the first attach: %v\n%s", err, report.String())
		}
		ownersCopy(t, a, earlierDir)
		report.Reset()
		mustKubectl(t, a, earlierRole(t), "apply", "--server-side", "--field-manager="+FieldManager, "-f", "-")
		mustKubectl(t, a, nil, "delete", "secret", LinkSecret, "--namespace", Namespace)
		mustKubectl(t, a, nil, "delete", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace)
		asEarlierAgent()
		keptByAttach = true
		t.Log("attached with attach --apply and brought to the earlier shape: the Role allows create; the agent has created and filled its Secret and its Lease; the record is there")
	}

	if err := a.Apply(ctx, m, dir, &report); err != nil {
		t.Fatalf("attach: %v\n%s", err, report.String())
	}
	// Detach gets the file this attach wrote, as --record-file gives it.
	ownersCopy(t, a, dir)
	t.Logf("attach:\n%s", report.String())
	// One line for each object attach kept with what the agent wrote.
	for _, line := range []string{
		"kept Secret " + Namespace + "/" + LinkSecret + " as it is: it holds 1 key",
		"kept Lease.coordination.k8s.io " + Namespace + "/" + AgentName + " as it is: it has a holder",
	} {
		if strings.Contains(report.String(), line) != keptByAttach {
			t.Errorf("attach says, or does not say, %q", line)
		}
	}
	if !strings.Contains(report.String(), "asked the cluster: the agent's account may not create Secrets or Leases in "+Namespace) {
		t.Error("attach does not say that it asked the cluster what the agent may do")
	}

	// The record is in the cluster and in the directory, and says what the
	// configuration held before attach.
	st, err := a.readRecord(ctx)
	if err != nil || st.Record == nil {
		t.Fatalf("the record of attach in the cluster: %v, %+v", err, st)
	}
	for _, n := range plan.Facts.controlPlaneNodes() {
		r := st.Record.machine(n.Name)
		if r == nil || !r.Prior.equal(prior) || r.Wrote != ours(line).Form {
			t.Errorf("the record of %s says %+v; before attach the feature was %s", n.Name, r, prior)
		}
	}
	// A run that kept what an earlier attach recorded of every machine
	// writes no file of its own: the owner's file is that attach's.
	if b, err := os.ReadFile(filepath.Join(dir, FileRecord)); os.IsNotExist(err) && a.OwnersRecord != nil {
		t.Logf("this run wrote no %s: the file of the earlier attach covers the machines", FileRecord)
	} else if err != nil || !bytes.Contains(b, []byte(RecordConfigMap)) {
		t.Errorf("the owner's copy of the record in the directory: %v", err)
	}

	// The pod starts under the "restricted" standard, with the Secret
	// Talos issued and the join token mounted.
	mustKubectl(t, a, nil, "rollout", "status", "deployment/"+AgentName, "--namespace", Namespace, "--timeout=240s")
	if keys := secretKeys(TalosServiceAccount); len(keys) != 1 || keys[0] != "config" {
		t.Errorf("the Secret Talos issued has the keys %v", keys)
	}
	// Attach creates what the agent keeps, and creates it empty: the two
	// Secrets without a key, the Lease held by nobody.
	if keys := secretKeys(DigestKeySecret); len(keys) != 0 {
		t.Errorf("the Secret %s was created with the keys %v", DigestKeySecret, keys)
	}
	if !keptByAttach {
		if keys := secretKeys(LinkSecret); len(keys) != 0 {
			t.Errorf("the Secret %s was created with the keys %v", LinkSecret, keys)
		}
		if h := leaseHolder(); h != "" {
			t.Errorf("the Lease was created held by %q", h)
		}
	} else {
		// What an earlier agent had created is taken into the inventory as
		// it is: its content stays, and it now carries the labels of attach.
		if keys := secretKeys(LinkSecret); len(keys) != 1 || keys[0] != "earlier" {
			t.Errorf("attach over the Secret an earlier agent created left it with the keys %v", keys)
		}
		if h := leaseHolder(); h != "earlier-agent" {
			t.Errorf("attach over the Lease an earlier agent created left it held by %q", h)
		}
	}
	for _, object := range []string{"secrets/" + LinkSecret, "leases.coordination.k8s.io/" + AgentName} {
		label := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", object, "--namespace", Namespace,
			"-o", `jsonpath={.metadata.labels.app\.kubernetes\.io/part-of}{"/"}{.metadata.labels.app\.kubernetes\.io/managed-by}`)))
		if label != PartOf+"/"+ManagedBy {
			t.Errorf("%s carries the labels %q, not those of attach", object, label)
		}
	}
	// The token of this test is no hub's; the test itself may compare it.
	stored := mustKubectl(t, a, nil, "get", "secret", JoinTokenSecret, "--namespace", Namespace, "-o", `go-template={{.data.token | base64decode}}`)
	if string(stored) != token {
		t.Error("the Secret does not hold the token of the file")
	}

	// What the agent may do, asked of the cluster itself: read and update
	// three objects by name, and create, list and delete nothing.
	for _, q := range []struct{ verb, what, want string }{
		{"create", "secrets", "no"},
		{"create", "secrets/" + LinkSecret, "no"},
		{"get", "secrets/" + LinkSecret, "yes"},
		{"update", "secrets/" + LinkSecret, "yes"},
		{"patch", "secrets/" + LinkSecret, "no"},
		{"get", "secrets/" + DigestKeySecret, "yes"},
		{"update", "secrets/" + DigestKeySecret, "yes"},
		{"delete", "secrets/" + DigestKeySecret, "no"},
		{"patch", "secrets/" + DigestKeySecret, "no"},
		{"create", "leases.coordination.k8s.io", "no"},
		{"create", "leases.coordination.k8s.io/" + AgentName, "no"},
		{"get", "leases.coordination.k8s.io/" + AgentName, "yes"},
		{"update", "leases.coordination.k8s.io/" + AgentName, "yes"},
		{"patch", "leases.coordination.k8s.io/" + AgentName, "no"},
		{"delete", "leases.coordination.k8s.io/" + AgentName, "no"},
		{"list", "leases.coordination.k8s.io", "no"},
		{"watch", "leases.coordination.k8s.io", "no"},
		{"deletecollection", "leases.coordination.k8s.io", "no"},
		{"deletecollection", "secrets", "no"},
		{"watch", "secrets", "no"},
		{"create", "configmaps", "no"},
		{"create", "events", "no"},
		{"create", "pods", "no"},
		{"get", "secrets/" + TalosServiceAccount, "no"},
		{"get", "secrets/" + JoinTokenSecret, "no"},
		{"list", "secrets", "no"},
		{"delete", "secrets/" + LinkSecret, "no"},
		{"get", "pods", "no"},
		{"get", "deployments.apps/" + AgentName, "yes"},
		{"get", "deployments.apps/other", "no"},
		{"list", "deployments.apps", "no"},
		{"update", "deployments.apps/" + AgentName, "no"},
		{"patch", "deployments.apps/" + AgentName, "no"},
		{"delete", "deployments.apps/" + AgentName, "no"},
		{"get", "configmaps", "no"},
		{"get", "configmaps/" + RecordConfigMap, "no"},
		{"update", "configmaps/" + RecordConfigMap, "no"},
		{"create", "serviceaccounts.talos.dev", "no"},
		{"patch", "deployments.apps/" + AgentName, "no"},
		// Detach knows the agent's ReplicaSets and pods by their labels:
		// the agent's account can change none.
		{"update", "pods", "no"},
		{"patch", "pods", "no"},
		{"delete", "pods", "no"},
		{"update", "replicasets.apps", "no"},
		{"patch", "replicasets.apps", "no"},
	} {
		if got := canI(Namespace, q.verb, q.what); got != q.want {
			t.Errorf("may the agent %s %s? %s, want %s", q.verb, q.what, got, q.want)
		}
	}
	for _, elsewhere := range []string{"kube-system", "default"} {
		if canI(elsewhere, "create", "secrets") != "no" || canI(elsewhere, "get", "secrets") != "no" {
			t.Errorf("the agent may create or read Secrets in %s", elsewhere)
		}
	}
	// The agent's own objects, written as the agent would write them, with
	// the rights of its service account: each is filled by an update of
	// the object attach created.
	labels := `"labels":{"app.kubernetes.io/name":"` + AgentName + `","` + LabelPartOf + `":"` + PartOf + `","` + LabelManagedBy + `":"` + ManagedBy + `"}`
	fill := func(name, data string) []byte {
		return []byte(`{"apiVersion":"v1","kind":"Secret","type":"Opaque","metadata":{"name":"` + name + `","namespace":"` + Namespace + `",` + labels + `},"data":` + data + `}`)
	}
	mustKubectl(t, a, fill(LinkSecret, `{"stand":"Y2hlY2s="}`), "replace", "-f", "-", as)
	// The keys are named after the two letters in which kubectl is asked
	// for the shape of a Secret: a key is counted, never printed.
	mustKubectl(t, a, fill(DigestKeySecret, `{"i":"c3RhbmQtY2hlY2s=","x.i-x":"c3RhbmQ="}`), "replace", "-f", "-", as)
	mustKubectl(t, a, []byte(`{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"`+AgentName+`","namespace":"`+Namespace+`",`+labels+`},"spec":{"holderIdentity":"stand-check"}}`),
		"replace", "-f", "-", as)
	filled := func(when string) {
		t.Helper()
		if keys := secretKeys(LinkSecret); len(keys) != 1 {
			t.Errorf("%s, the agent's Secret for the hub has the keys %v", when, keys)
		}
		if keys := secretKeys(DigestKeySecret); len(keys) != 2 {
			t.Errorf("%s, the digest key Secret has the keys %v", when, keys)
		}
		if h := leaseHolder(); h != "stand-check" {
			t.Errorf("%s, the Lease is held by %q", when, h)
		}
	}
	filled("filled as the agent fills them")

	// And what the agent must not be able to do, tried and not only asked:
	// with its rights nothing can be created in the namespace. Each create
	// is tried twice. First as an account that may create, and that must
	// work: the command is one the API server accepts, and "--as" reaches
	// it. Then as the agent, and that must be refused for want of the
	// right, not for any other reason. What was created is removed again
	// with the owner's rights.
	mayCreate := []string{"--as=minosd-stand-check", "--as-group=system:masters"}
	lease := []byte(`{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"stand-check-other","namespace":"` + Namespace + `"}}`)
	for _, c := range []struct {
		what, kind, resource string
		stdin                []byte
		args                 []string
	}{
		{"a Secret", "secrets", "secrets", nil, []string{"create", "secret", "generic", "stand-check-other", "--namespace", Namespace, "--from-literal=stand=check"}},
		{"a ConfigMap", "configmaps", "configmaps", nil, []string{"create", "configmap", "stand-check-other", "--namespace", Namespace}},
		{"a Lease", "leases.coordination.k8s.io", "leases", lease, []string{"create", "-f", "-"}},
	} {
		remove := func() {
			if _, err := a.kubectl(ctx, nil, "delete", c.kind, "stand-check-other", "--namespace", Namespace, "--ignore-not-found"); err != nil {
				t.Errorf("%s of this test could not be removed again: %v", c.what, err)
			}
		}
		if _, err := a.kubectl(ctx, c.stdin, append(append([]string{}, c.args...), mayCreate...)...); err != nil {
			t.Errorf("creating %s as an account that may create it failed: the refusal below proves nothing: %v", c.what, err)
		}
		remove()
		if _, err := a.kubectl(ctx, c.stdin, append(append([]string{}, c.args...), as)...); !refused(c.what, c.resource, err) {
			t.Errorf("with the agent's rights %s was created in %s", c.what, Namespace)
			remove()
		}
	}

	// Attach run again on the attached cluster, as the owner of a cluster
	// attached by an earlier version runs it: it wipes nothing the agent
	// wrote, and the agent's rights are as before.
	againDir := filepath.Join(t.TempDir(), "attach-again")
	if err := m.Write(againDir); err != nil {
		t.Fatal(err)
	}
	report.Reset()
	if err := a.Apply(ctx, m, againDir, &report); err != nil {
		t.Fatalf("attach again: %v\n%s", err, report.String())
	}
	ownersCopy(t, a, againDir)
	t.Logf("attach again:\n%s", report.String())
	filled("after attach was run again")
	for _, what := range []string{"secrets", "leases.coordination.k8s.io"} {
		if got := canI(Namespace, "create", what); got != "no" {
			t.Errorf("after attach was run again, may the agent create %s? %s", what, got)
		}
	}

	// The comparison can fail: attached, the cluster differs from before.
	attachedFacts, err := a.readFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unexpected, _ := compare(before, takeSnapshot(t, a, attachedFacts))
	if !contains(unexpected, "added: namespaces /"+Namespace) || len(unexpected) < 10 {
		t.Fatalf("attached, the comparison with the snapshot before finds only: %v", unexpected)
	}
	t.Logf("attached, the comparison finds %d differences (it must)", len(unexpected))

	if pl.has(plantLabel) {
		mustKubectl(t, a, nil, "label", "namespace", "default", "minosd.io/planted=by-the-stand-check")
		t.Cleanup(func() { a.kubectl(ctx, nil, "label", "namespace", "default", "minosd.io/planted-") })
		t.Log("planted a label on the namespace default: this run must fail")
	}
	if pl.has(plantConfig) {
		// The record is made to lie about the form the configuration held
		// the feature in before attach. Detach holds the record against
		// the owner's file, so the lie changes no machine: detach refuses
		// every one, and that refusal catches the plant. The genuine record
		// is then put back, and the rest of the run detaches as it would.
		lie := forgedPrior(prior)
		forged := &Record{Version: recordVersion}
		for _, r := range st.Record.Machines {
			r.Prior = lie
			forged.Machines = append(forged.Machines, r)
		}
		manifest, err := forged.manifest()
		if err != nil {
			t.Fatal(err)
		}
		mustKubectl(t, a, manifest, "apply", "--server-side", "--force-conflicts", "--field-manager="+FieldManager, "-f", "-")
		t.Logf("planted a record that says the feature was %s; it was %s: this run must fail", lie, prior)
		lied, err := a.BuildPlan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		refused := len(lied.Config) > 0
		for _, c := range lied.Config {
			refused = refused && c.Blocked && !c.Remove
		}
		if refused {
			pl.fail(t, checkRefusal, "with the planted record detach refuses to change any machine, as it must: %s", lied.Config[0].Reason)
		} else {
			t.Errorf("with the planted record detach would change a machine: %+v", lied.Config)
		}
		genuine, err := st.Record.manifest()
		if err != nil {
			t.Fatal(err)
		}
		mustKubectl(t, a, genuine, "apply", "--server-side", "--force-conflicts", "--field-manager="+FieldManager, "-f", "-")
		t.Log("put the genuine record back")
	}

	// Attached and at rest, no object of the inventory carries a finalizer
	// or is being deleted: neither attach, Talos nor Kubernetes puts one
	// there. What detach removes below is what this test plants.
	settled, err := a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range append(append([]Entry{}, settled.Ours...), settled.Followers...) {
		if len(e.Finalizers) > 0 || e.Terminating {
			t.Errorf("attached, %s%s: a finalizer that this test did not plant", e.object().ref(), held(e))
		}
	}
	// What bounds the agent is, in the cluster, exactly what agent.yaml
	// says: the comparison attach makes itself, on what a real API server
	// returns after a forced apply.
	if bounds, _, _, err := splitAgentManifest(m.file(FileAgent)); err != nil {
		t.Error(err)
	} else if ns, err := a.readNamespace(ctx); err != nil {
		t.Error(err)
	} else if err := checkBounds(bounds, ns.Entries); err != nil {
		t.Errorf("attached, the bounds read back: %v", err)
	}
	if settled.RecordEntry == nil || len(settled.RecordEntry.Finalizers) > 0 {
		t.Errorf("attached, the record as an object: %+v", settled.RecordEntry)
	}

	// Everything "update" lets the agent's account do to its three objects,
	// done with its rights: a finalizer on each, which makes a delete never
	// end; next to it the two finalizers of the garbage collector; labels
	// that are not attach's; a Secret marked immutable and holding a large
	// value; and, with two of the prior forms, an owner reference that
	// makes the delete of the agent's Deployment wait for a Secret that a
	// finalizer holds. Detach must remove all three and leave nothing.
	const planted = "stand.minosd.io/planted"
	ownedByDeployment := ""
	if priorName == priorAbsent || priorName == priorLists {
		uid := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "deployments.apps", AgentName, "--namespace", Namespace, "-o", "jsonpath={.metadata.uid}")))
		if uid == "" {
			t.Fatal("the Deployment has no uid")
		}
		ownedByDeployment = `,"ownerReferences":[{"apiVersion":"apps/v1","kind":"Deployment","name":"` + AgentName + `","uid":"` + uid + `","blockOwnerDeletion":true}]`
	}
	large := strings.Repeat("c3RhbmQtY2hlY2sK", 40000) // 640 kB of base64
	// The victims, made by the owner; and, on the agent's Secret, with the
	// agent's rights, an owner reference whose name is lines of a listing
	// that call them attach's.
	mustKubectl(t, a, nil, "create", "clusterrole", victimClusterRole, "--verb=get", "--resource=configmaps")
	mustKubectl(t, a, nil, "create", "namespace", victimNamespace)
	mustKubectl(t, a, nil, "create", "configmap", victimConfigMap, "--namespace", Namespace)
	forged, err := json.Marshal(forgedOwner)
	if err != nil {
		t.Fatal(err)
	}
	mustKubectl(t, a, []byte(`{"apiVersion":"v1","kind":"Secret","type":"Opaque","immutable":true,"metadata":{"name":"`+LinkSecret+`","namespace":"`+Namespace+
		`","labels":{"`+LabelPartOf+`":"someone-else"},"finalizers":["`+planted+`","foregroundDeletion"],`+
		`"ownerReferences":[{"apiVersion":"example.invalid/v1","kind":"Nope","name":`+string(forged)+`,"uid":"00000000-0000-0000-0000-000000000001"}]},`+
		`"data":{"stand":"Y2hlY2s=","large":"`+large+`"}}`),
		"replace", "-f", "-", as)
	if got := string(mustKubectl(t, a, nil, "get", "secret", LinkSecret, "--namespace", Namespace, "-o", "jsonpath={.metadata.ownerReferences[0].name}")); got != forgedOwner {
		t.Fatalf("the agent's account could not write the forged owner reference: the test tests nothing (%q)", got)
	}
	if got := victims(t, a); len(got) != 3 {
		t.Fatalf("the victims are not all there before detach: %v", got)
	}
	// And a hub of someone's in the agent's namespace: its objects carry
	// the label attach uses, and are not attach's.
	plantHub(t, a)
	hubBefore := hubState(t, a)
	if strings.Count(hubBefore, "//"+PartOf) != len(hubObjects) {
		t.Fatalf("the objects of the hub are not there with the label attach uses: the test tests nothing:\n%s", hubBefore)
	}
	// And two workloads of the owner's with names that begin like the
	// agent's.
	plantLookalikes(t, a)
	alike := lookalikes(t, a)
	if len(alike) != 4 || strings.Count(strings.Join(alike, "\n")+"\n", "/\n") != 4 {
		t.Fatalf("the owner's Deployment %s with its ReplicaSet and pod, and the pod %s, are not all there and at rest: the test tests nothing:\n%s", proxyName, debugPod, strings.Join(alike, "\n"))
	}
	mustKubectl(t, a, []byte(`{"apiVersion":"v1","kind":"Secret","type":"Opaque","metadata":{"name":"`+DigestKeySecret+`","namespace":"`+Namespace+`",`+labels+
		`,"finalizers":["`+planted+`"]`+ownedByDeployment+`},"data":{"key":"c3RhbmQtY2hlY2s=","generation":"c3RhbmQ="}}`),
		"replace", "-f", "-", as)
	mustKubectl(t, a, []byte(`{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"`+AgentName+`","namespace":"`+Namespace+
		`","finalizers":["orphan","`+planted+`"]},"spec":{"holderIdentity":"stand-check"}}`),
		"replace", "-f", "-", as)
	if got := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "secret", LinkSecret, "--namespace", Namespace, "-o", "jsonpath={.immutable}"))); got != "true" {
		t.Fatalf("the agent's account could not mark its Secret immutable: %q", got)
	}
	// What the documentation says of such a Secret: it cannot be filled
	// again, by the agent or by anyone.
	_, err = a.kubectl(ctx, []byte(`{"apiVersion":"v1","kind":"Secret","type":"Opaque","immutable":true,"metadata":{"name":"`+LinkSecret+`","namespace":"`+Namespace+`"},"data":{"other":"Y2hlY2s="}}`),
		"replace", "-f", "-")
	var immutable *ToolError
	if err == nil || !errors.As(err, &immutable) || !strings.Contains(immutable.Stderr, "immutable") {
		t.Errorf("a Secret marked immutable was filled again, or refused for another reason: %v", err)
	}
	t.Logf("planted with the agent's rights: a finalizer on its two Secrets and its Lease; an immutable Secret with a large value and a label that is not attach's; an owner reference to the Deployment: %v", ownedByDeployment != "")

	if between != nil {
		a = between(t, a, attachedFacts)
		rec = a.Runner.(*recorder)
	}

	// The dry run lists exactly the inventory.
	mark := len(rec.cmds)
	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var listing bytes.Buffer
	plan.Print(&listing, true)
	t.Logf("dry run:\n%s", listing.String())
	for _, cmd := range rec.cmds[mark:] {
		if !readOnly(cmd) {
			t.Errorf("the dry run ran a command that is not a read: %s", cmd)
		}
	}
	var listed, want []string
	for _, e := range plan.Ours {
		listed = append(listed, e.object().ref())
	}
	for _, o := range Objects {
		want = append(want, o.ref())
	}
	if strings.Join(listed, "\n") != strings.Join(want, "\n") {
		t.Errorf("the dry run lists\n%s\nand the inventory is\n%s", strings.Join(listed, "\n"), strings.Join(want, "\n"))
	}
	// What is in the namespace and is not attach's are the test's own
	// ConfigMap and the hub's objects, with the ReplicaSet Kubernetes made
	// for the hub's Deployment: they are left alone, and the namespace with
	// them.
	var foreign, alikeListed []string
	for _, e := range plan.Foreign {
		if e.Kind == "ReplicaSet" && strings.HasPrefix(e.Name, hubName+"-") {
			continue
		}
		if e.Name == debugPod || e.Name == proxyName || strings.HasPrefix(e.Name, proxyName+"-") {
			alikeListed = append(alikeListed, e.Kind+"/"+e.Name)
			if (e.Kind == "Pod" || e.Kind == "ReplicaSet") && !strings.Contains(listing.String(), "  "+e.ref()+" (its name begins with "+AgentName+"-; it does not have the name Kubernetes makes for attach's Deployment together with the labels of the agent's pods: not the agent's)\n") {
				t.Errorf("the dry run does not say why %s is not the agent's", e.ref())
			}
			continue
		}
		foreign = append(foreign, e.Kind+"/"+e.Name)
	}
	// The owner's two workloads are not attach's: all four objects.
	if len(alikeListed) != len(alike) {
		t.Errorf("the dry run lists as not attach's %v; the owner's objects are\n%s", alikeListed, strings.Join(alike, "\n"))
	}
	if strings.Contains(listing.String(), "NOTHING IN THE NAMESPACE OWNS IT") {
		t.Errorf("the dry run says of an object that nothing owns it, and the agent's Deployment and the owner's are there")
	}
	if got, want := strings.Join(foreign, " "), "ConfigMap/"+hubName+" ConfigMap/"+victimConfigMap+" Deployment/"+hubName+" Secret/"+hubName; got != want ||
		plan.NamespaceRemove || !plan.RecordExists || plan.RecordStays {
		t.Errorf("foreign objects %q, want %q; the namespace would be removed: %v (%s); the record: there %v, stays %v", got, want, plan.NamespaceRemove, plan.NamespaceReason, plan.RecordExists, plan.RecordStays)
	}
	for _, kind := range []string{"ConfigMap", "Secret", "Deployment.apps"} {
		if says := "  " + kind + " " + Namespace + "/" + hubName + " (it carries the label " + LabelPartOf + "=" + PartOf + ", and the attach inventory does not name it)\n"; !strings.Contains(listing.String(), says) {
			t.Errorf("the dry run does not say %q", says)
		}
	}
	for _, f := range plan.Followers {
		if f.Kind != "Pod" && f.Kind != "ReplicaSet" && f.Name != "kube-root-ca.crt" && f.Name != "default" {
			t.Errorf("an unexpected object goes with attach's: %s", f.object().ref())
		}
		if len(attachs([]string{f.Name})) == 0 {
			t.Errorf("an object of the owner's goes with attach's: %s", f.object().ref())
		}
	}
	// The ReplicaSet and the pod Kubernetes made for the agent's Deployment
	// on this cluster are the agent's by the rule: one of each.
	agents := 0
	for _, f := range plan.Followers {
		if f.agentsOwn() {
			agents++
		}
	}
	if agents != 2 {
		t.Errorf("of what Kubernetes made for the agent's Deployment the dry run knows %d objects as the agent's, not a ReplicaSet and a pod: %v", agents, plan.Followers)
	}
	for _, c := range plan.Config {
		if !c.Remove {
			t.Errorf("the Talos configuration of %s would not be put back: %s", c.Node, c.Reason)
		}
	}
	for _, r := range plan.Remains {
		if !r.Present {
			t.Errorf("attached, and Talos has not created: %s", r.What)
		}
	}

	// The dry run names each planted finalizer, on the object it is on.
	for _, o := range []string{"Secret " + Namespace + "/" + LinkSecret, "Secret " + Namespace + "/" + DigestKeySecret, "Lease.coordination.k8s.io " + Namespace + "/" + AgentName} {
		says := "CARRIES THE FINALIZER " + planted + ": detach would remove it from this object"
		if !strings.Contains(listing.String(), "  "+o+"\n      "+says) && !strings.Contains(listing.String(), "  "+o+"\n      is already being deleted, and is still there\n      "+says) {
			t.Errorf("the dry run does not name the finalizer on %s", o)
		}
	}
	// Nothing of the forged owner reference is in the listing: not a victim
	// as an object of attach's, and no tab.
	for _, e := range append(append([]Entry{}, plan.Ours...), plan.Followers...) {
		if strings.Contains(e.Name, "victim") || e.Kind == "ClusterRole" || e.Kind == "Namespace" {
			t.Errorf("the dry run takes %s %s for attach's", e.Kind, e.Name)
		}
	}
	if strings.Contains(listing.String(), "\t") || strings.Contains(listing.String(), "ClusterRole") || strings.Contains(listing.String(), victimNamespace) {
		t.Errorf("the dry run carries the forged lines")
	}

	// The agent's two pods, when nothing owns them any more: each is held
	// by a finalizer of the owner's, and their Deployment and their
	// ReplicaSet go without them, in one of two ways, by the prior form.
	mustKubectl(t, a, nil, "--namespace", Namespace, "rollout", "status", "deployment/"+AgentName, "--timeout=300s")
	pods, sets := attachs(namesOf(t, a, "pods")), attachs(namesOf(t, a, "replicasets.apps"))
	if len(pods) != 2 || len(sets) != 1 || !strings.HasPrefix(pods[0], AgentName+"-") || !strings.HasPrefix(pods[1], AgentName+"-") {
		t.Fatalf("attached, the agent has the pods %v and the ReplicaSets %v", pods, sets)
	}
	for _, p := range pods {
		mustKubectl(t, a, nil, "patch", "pods", p, "--namespace", Namespace, "--type=merge", "-p", `{"metadata":{"finalizers":["`+podHold+`"]}}`)
	}
	if priorName == priorDisabled || priorName == priorLists {
		// Deleted without their dependents, as the commands of an earlier
		// detach let an owner do: the pod runs on, and names no owner.
		mustKubectl(t, a, nil, "delete", "deployments.apps", AgentName, "--namespace", Namespace, "--cascade=orphan", "--wait=true", "--timeout=120s")
		mustKubectl(t, a, nil, "delete", "replicasets.apps", sets[0], "--namespace", Namespace, "--cascade=orphan", "--wait=true", "--timeout=120s")
		for _, p := range pods {
			if state := string(mustKubectl(t, a, nil, "get", "pods", p, "--namespace", Namespace, "-o", "jsonpath={.status.phase}/{.metadata.deletionTimestamp}")); state != "Running/" {
				t.Fatalf("the orphaned pod %s is not running: %q: the test tests nothing", p, state)
			}
		}
		t.Logf("orphaned the agent's pods %v: they run, a finalizer holds each, and their Deployment and ReplicaSet were deleted without them", pods)
	} else {
		// A plain "kubectl delete deployment": the ReplicaSet goes with it,
		// and the pod is being deleted, held, and names a ReplicaSet that is
		// no longer there.
		mustKubectl(t, a, nil, "delete", "deployments.apps", AgentName, "--namespace", Namespace, "--wait=true", "--timeout=120s")
		gone := time.Now().Add(2 * time.Minute)
		for len(attachs(namesOf(t, a, "replicasets.apps"))) != 0 {
			if time.Now().After(gone) {
				t.Fatal("the ReplicaSet did not go with the Deployment")
			}
			time.Sleep(time.Second)
		}
		for _, p := range pods {
			if state := string(mustKubectl(t, a, nil, "get", "pods", p, "--namespace", Namespace, "-o", "jsonpath={.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}/{.metadata.finalizers[0]}")); state != "ReplicaSet/"+sets[0]+"/"+podHold {
				t.Fatalf("the pod %s is not left as the test needs it: %q", p, state)
			}
		}
		t.Logf("orphaned the agent's pods %v: a finalizer holds each, and the ReplicaSet they name as their owner went with the Deployment", pods)
	}
	if left := attachs(append(namesOf(t, a, "deployments.apps"), namesOf(t, a, "replicasets.apps")...)); len(left) != 0 {
		t.Fatalf("the Deployment or the ReplicaSet is still there: %v", left)
	}

	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range plan.Foreign {
		if e.Kind == "Pod" && slices.Contains(pods, e.Name) {
			t.Errorf("the dry run calls the agent's pod %s, which nothing owns, someone else's", e.Name)
		}
	}
	// The first run of detach: it must leave the pod, say that the agent
	// may be running, and end with an error. It does not wait two minutes
	// for a pod that a finalizer holds for good.
	report.Reset()
	longWait := waitFor
	waitFor = 20 * time.Second
	err = a.Detach(ctx, plan, &report)
	waitFor = longWait
	t.Logf("detach, with the agent's pod held:\n%s", report.String())
	var objects *ObjectsLeftError
	if !errors.As(err, &objects) || !objects.AgentMayRun {
		t.Errorf("detach with the agent's pod still in the cluster ended with: %v", err)
	}
	if strings.Count(report.String(), "THE AGENT MAY STILL BE RUNNING") < 2 {
		t.Error("detach does not say, at the step and at its end, that the agent may still be running")
	}
	if got := attachs(namesOf(t, a, "pods")); !slices.Equal(got, pods) {
		t.Errorf("the pods after detach: %v", got)
	}
	// What is left of attach's is the agent's pod and nothing of the
	// owner's, and no command is printed for an object of the owner's.
	if objects != nil {
		for _, e := range objects.Objects {
			if len(attachs([]string{e.Name})) == 0 {
				t.Errorf("detach reports %s of the owner's as an object of attach's that is left", e.ref())
			}
		}
		if by := objects.ByHand(); strings.Contains(by, proxyName) || strings.Contains(by, debugPod) {
			t.Errorf("detach prints a command for an object of the owner's:\n%s", by)
		}
	}
	if got := lookalikes(t, a); strings.Join(got, "\n") != strings.Join(alike, "\n") {
		t.Errorf("AFTER DETACH THE OWNER'S WORKLOADS ARE NOT AS THEY WERE:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(alike, "\n"))
	}
	for _, o := range []string{"Secret " + Namespace + "/" + LinkSecret, "Secret " + Namespace + "/" + DigestKeySecret, "Lease.coordination.k8s.io " + Namespace + "/" + AgentName} {
		if !strings.Contains(report.String(), "removed the finalizer "+planted+" from "+o) {
			t.Errorf("detach does not say that it removed the finalizer from %s", o)
		}
	}
	if got := strings.Count(report.String(), "COULD NOT"); got != 0 {
		t.Errorf("detach reports %d failures on its way", got)
	}
	// What the agent works with is gone although its pod is not: the Talos
	// configuration is back, and no Secret, Role or record is left.
	if left := attachs(append(append(namesOf(t, a, "secrets"), namesOf(t, a, "roles.rbac.authorization.k8s.io")...), namesOf(t, a, "serviceaccounts.talos.dev")...)); len(left) != 0 {
		t.Errorf("with the agent's pod left, still in the namespace: %v", left)
	}
	if p, err := a.BuildPlan(ctx); err != nil {
		t.Error(err)
	} else {
		for _, c := range p.Config {
			if !c.Feature.equal(prior) || c.State.Enabled {
				t.Errorf("with the agent's pod left, the configuration of %s holds the feature as %s; before attach: %s", c.Node, c.Feature, prior)
			}
		}
		if p.RecordExists {
			t.Error("with the agent's pod left, the record is still there")
		}
	}
	// The objects the forged owner reference named are untouched.
	if got := victims(t, a); len(got) != 3 {
		t.Errorf("AFTER DETACH ONLY THESE OF THE OWNER'S OBJECTS ARE LEFT: %v (a ClusterRole, a Namespace and a ConfigMap were there)", got)
	}
	// So are the objects of the hub, for all their label.
	if got := hubState(t, a); got != hubBefore {
		t.Errorf("AFTER DETACH THE OBJECTS OF THE HUB ARE NOT AS THEY WERE:\n%s\nbefore:\n%s", got, hubBefore)
	}

	// The pod is let go, and the test takes its own ConfigMap out of the
	// namespace. The hub is still in it: the second run removes what is
	// left of attach, touches nothing of the hub, keeps the namespace, and
	// does not end as if it were done.
	for _, p := range pods {
		mustKubectl(t, a, nil, "patch", "pods", p, "--namespace", Namespace, "--type=merge", "-p", `{"metadata":{"finalizers":null}}`)
	}
	for _, p := range pods {
		mustKubectl(t, a, nil, "wait", "--for=delete", "pods/"+p, "--namespace", Namespace, "--timeout=120s")
	}
	mustKubectl(t, a, nil, "delete", "configmaps", victimConfigMap, "--namespace", Namespace)
	mustKubectl(t, a, nil, "delete", "clusterroles.rbac.authorization.k8s.io", victimClusterRole)
	mustKubectl(t, a, nil, "delete", "namespaces", victimNamespace, "--wait=true", "--timeout=120s")
	report.Reset()
	mark = len(rec.cmds)
	err = detachAgain(ctx, a, &report)
	t.Logf("detach, with a hub of someone's in the namespace:\n%s\nit ended with: %v", report.String(), err)
	var kept *NamespaceLeftError
	if !errors.As(err, &kept) || kept.LabelLost || kept.RecordStays || len(kept.Dependents) != 0 || errors.As(err, &objects) {
		t.Errorf("detach with objects of someone else in the namespace ended with: %v", err)
	} else {
		t.Logf("what it tells the owner to do:\n%s", kept.WayOut())
		if cmd := "\n  " + a.command("label", "namespaces.v1.", Namespace, LabelPartOf+"-", LabelManagedBy+"-") + "\n"; !strings.Contains(kept.WayOut(), cmd) {
			t.Errorf("the way out does not print %q", cmd)
		}
	}
	if got := hubState(t, a); got != hubBefore {
		t.Errorf("AFTER THE SECOND DETACH THE OBJECTS OF THE HUB ARE NOT AS THEY WERE:\n%s\nbefore:\n%s", got, hubBefore)
	}
	// Nor of the owner's workloads with the agent's names: nothing of the
	// agent is in the cluster now, and detach must not say otherwise.
	if got := lookalikes(t, a); strings.Join(got, "\n") != strings.Join(alike, "\n") {
		t.Errorf("AFTER THE SECOND DETACH THE OWNER'S WORKLOADS ARE NOT AS THEY WERE:\n%s\nbefore:\n%s", strings.Join(got, "\n"), strings.Join(alike, "\n"))
	}
	for _, said := range []string{"THE AGENT MAY STILL BE RUNNING", "objects of attach are still in it"} {
		if strings.Contains(report.String(), said) || (err != nil && strings.Contains(err.Error(), said)) {
			t.Errorf("with only objects of the owner's left, detach says %q", said)
		}
	}
	if kept != nil {
		for _, line := range strings.Split(kept.WayOut(), "\n") {
			if strings.Contains(line, "kubectl ") && (strings.Contains(line, " delete ") || strings.Contains(line, " patch ") || strings.Contains(line, "--force")) {
				t.Errorf("the way out of a kept namespace prints a command that deletes or changes an object: %q", line)
			}
		}
	}
	for _, cmd := range rec.cmds[mark:] {
		if !readOnly(cmd) && (strings.Contains(cmd, hubName) || strings.Contains(cmd, proxyName) || strings.Contains(cmd, debugPod)) {
			t.Errorf("detach ran a command on an object of the owner's: %s", cmd)
		}
	}
	if label := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "namespaces", Namespace, "-o", `jsonpath={.metadata.labels.app\.kubernetes\.io/part-of}/{.metadata.deletionTimestamp}`))); label != PartOf+"/" {
		t.Errorf("with the hub in it, the namespace is not there as attach left it: %q", label)
	}
	if p, err := a.BuildPlan(ctx); err != nil {
		t.Error(err)
	} else if len(p.Ours) != 0 || p.RecordExists || !p.NamespaceExists {
		t.Errorf("with the hub in the namespace, after detach: attach's objects %v, the record %v, the namespace %v", p.Ours, p.RecordExists, p.NamespaceExists)
	}

	// The hub goes, and the owner's two workloads, with the owner's rights:
	// the third run ends clean.
	if err := removeHub(ctx, a); err != nil {
		t.Fatalf("the objects of the hub could not be removed: %v", err)
	}
	if err := removeLookalikes(ctx, a); err != nil {
		t.Fatalf("the owner's workloads could not be removed: %v", err)
	}
	report.Reset()
	if err := detachAgain(ctx, a, &report); err != nil {
		t.Fatalf("detach, after the hub went: %v\n%s", err, report.String())
	}
	detached = true
	t.Logf("detach, after the hub went:\n%s", report.String())
	if strings.Contains(report.String(), "THE AGENT MAY STILL BE RUNNING") {
		t.Error("detach says the agent may still be running")
	}

	// The cluster is healthy by Talos's own check. It is the last health
	// check of the run unless an upgrade follows, and only the last one
	// takes the "health" plant.
	last := after == nil
	if err := health(a, plan.Facts, last && pl.has(plantHealth)); err != nil && last {
		pl.fail(t, checkHealth, "talosctl health after detach: %v", err)
	} else if err != nil {
		t.Errorf("talosctl health after detach: %v", err)
	}

	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ours) != 0 || plan.NamespaceExists || plan.RecordExists {
		t.Errorf("after detach: objects %v, namespace %v, record %v", plan.Ours, plan.NamespaceExists, plan.RecordExists)
	}
	for _, c := range plan.Config {
		if !c.Feature.equal(prior) || c.State.Enabled {
			pl.fail(t, checkForm, "after detach the configuration of %s holds the feature as %s; before attach: %s", c.Node, c.Feature, prior)
		}
	}
	detachedSnap := takeSnapshot(t, a, plan.Facts)
	if between == nil {
		unexpected, remains := compare(before, detachedSnap)
		for _, r := range remains {
			t.Logf("stays, as the inventory says: %s", r)
		}
		for _, u := range unexpected {
			pl.fail(t, checkCompare, "after detach the cluster differs from the snapshot before attach: %s", u)
		}
		t.Logf("after: %d kinds, %d objects; %d differences beyond what Talos leaves", len(detachedSnap.resources), len(detachedSnap.objects), len(unexpected))
	}
	// After an upgrade the snapshots cannot be compared whole; no object may
	// carry a mark of minosd all the same.
	left := marks(detachedSnap)
	for _, m := range left {
		pl.fail(t, checkMarks, "after detach an object carries a mark of minosd: %s", m)
	}
	t.Logf("after detach: %d objects, %d marks of minosd on them", len(detachedSnap.objects), len(left))

	// No command of the whole run carried the token.
	for _, cmd := range rec.cmds {
		if strings.Contains(cmd, token) {
			t.Error("a command carried the join token")
		}
	}

	if after != nil && !t.Failed() {
		a = after(t, a, plan.Facts)
	}
}

// upgradeStand reads the settings of the two upgrade tests: the stand on
// Talos 1.13, the installer image of Talos 1.14, both talosctl, and the one
// prior form of the run.
func upgradeStand(t *testing.T) (dir, image, t13, t14, prior string) {
	t.Helper()
	dir, image = os.Getenv("MINOSD_STAND_UPGRADE"), os.Getenv("MINOSD_STAND_UPGRADE_IMAGE")
	t13, t14 = os.Getenv("MINOSD_TALOSCTL_113"), os.Getenv("MINOSD_TALOSCTL_114")
	if dir == "" || image == "" || t13 == "" || t14 == "" {
		if os.Getenv("MINOSD_STAND_REQUIRED") != "" {
			t.Fatal("STAND_UPGRADE, STAND_UPGRADE_IMAGE, TALOSCTL_113 and TALOSCTL_114 are all needed")
		}
		t.Skip("no stand to upgrade: set MINOSD_STAND_UPGRADE, MINOSD_STAND_UPGRADE_IMAGE and both talosctl")
	}
	if !imageRE.MatchString(image) && !strings.HasPrefix(image, "ghcr.io/siderolabs/installer:v1.14.") && !strings.HasPrefix(image, "factory.talos.dev/") {
		t.Fatalf("refused: %q is not an installer image of Talos 1.14", image)
	}
	// The harder of the two forms unless another is asked for: a field that
	// says "enabled: false" has to come back as a field on Talos 1.14.
	prior = strings.TrimSpace(strings.Split(os.Getenv("MINOSD_STAND_PRIOR"), ",")[0])
	if prior == "" {
		prior = priorDisabled
	}
	if _, ok := priorFeature(prior); !ok {
		t.Fatalf("STAND_PRIOR: %q", prior)
	}
	return dir, image, t13, t14, prior
}

// upgrade runs "talosctl upgrade" on one machine and waits for it. Talos's
// upgrade guide asks for the client of the running version: a names it.
func upgrade(t *testing.T, a *Access, n Node, image string) {
	t.Helper()
	long := *a
	long.Runner = ExecRunner{Timeout: 25 * time.Minute}
	t.Logf("upgrading %s (%s) from Talos %s", n.Address, n.Name, n.Talos)
	if _, err := long.talosctl(context.Background(), []string{n.Address}, "upgrade", "--image", image, "--wait", "--timeout", "20m"); err != nil {
		t.Fatalf("talosctl upgrade of %s: %v", n.Address, err)
	}
}

// TestStandUpgrade is the path a cluster takes when it is upgraded while
// attached: attach on Talos 1.13, "talosctl upgrade" of every control plane
// machine to Talos 1.14, detach on 1.14. The configuration must hold the
// feature afterwards as it did before attach, in the form it had then, and
// no object may carry a mark of minosd. It needs a cluster that can be
// upgraded (virtual machines, not containers) and does not go back: the
// control plane is on Talos 1.14 afterwards, the workers stay on 1.13.
func TestStandUpgrade(t *testing.T) {
	dir, image, t13, t14, prior := upgradeStand(t)
	pl := standPlants(t, false)
	a, rec := standAt(t, dir, t13)
	ctx := context.Background()
	standAttachDetach(t, a, rec, Line113, prior, pl, func(t *testing.T, a *Access, facts *Facts) *Access {
		for _, n := range facts.controlPlaneNodes() {
			upgrade(t, a, n, image)
		}
		after, _ := standAt(t, dir, t14)
		after.OwnersRecord = a.OwnersRecord
		if err := health(after, facts, false); err != nil {
			t.Fatalf("talosctl health after the upgrade: %v", err)
		}
		for _, n := range facts.controlPlaneNodes() {
			m, err := after.readMachine(ctx, n)
			if err != nil || !m.Known {
				t.Fatalf("%s after the upgrade: %v %s", n.Address, err, m.Problem)
			}
			if m.Line != Line114 {
				t.Fatalf("%s is on Talos %s after the upgrade", n.Address, m.Version)
			}
			// What the upgrade did to the form of attach's change.
			t.Logf("after the upgrade %s is on Talos %s and holds the feature as: %s", n.Address, m.Version, m.Feature)
			if !m.Feature.isOurs() {
				t.Errorf("after the upgrade the feature on %s is no longer what attach wrote", n.Address)
			}
		}
		return after
	}, nil)
}

// TestStandUpgradeAfterDetach is the path of an owner who leaves minosd and
// then upgrades: attach and detach on Talos 1.13, with every check of
// TestStandAttachDetach, then "talosctl upgrade" of every machine to Talos
// 1.14, the control plane first, with talosctl alone: no minosctl, no hub,
// and nothing of minosd in the cluster. The cluster must then pass
// "talosctl health", every machine must be on Talos 1.14, the feature must
// be in the form the owner gave it, and nothing of minosd may be there. It
// does not go back: the cluster is on Talos 1.14 afterwards.
//
// MINOSD_STAND_PLANT=same-version installs the version each machine runs
// instead of Talos 1.14: the run must then fail at the check of the
// versions, and the cluster stays on Talos 1.13. "health" here plants in
// the talosctl health after the upgrade; "same-version,health" sees that
// check fail without leaving Talos 1.13.
func TestStandUpgradeAfterDetach(t *testing.T) {
	dir, image, t13, t14, prior := upgradeStand(t)
	want, _ := priorFeature(prior)
	pl := standPlants(t, true)
	a, rec := standAt(t, dir, t13)
	ctx := context.Background()
	standAttachDetach(t, a, rec, Line113, prior, pl, nil, func(t *testing.T, a *Access, _ *Facts) *Access {
		// The plan of detach knows the version of the control plane only:
		// every machine is asked for its own.
		facts, err := a.readFacts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var workers []Node
		for _, n := range facts.Nodes {
			if !n.ControlPlane && n.Address != "" {
				workers = append(workers, n)
			}
		}
		for _, n := range append(facts.controlPlaneNodes(), workers...) {
			to := image
			if pl.has(plantSameVersion) {
				i := strings.LastIndex(image, ":")
				if strings.Contains(image, "@") || i < 0 || !strings.HasPrefix(n.Talos, "v1.13.") {
					t.Fatalf("refused: the plant needs an installer image by tag and a machine on Talos 1.13, not %s", n.Talos)
				}
				to = image[:i+1] + n.Talos
				t.Logf("planted: %s is given the installer of the version it runs: this run must fail", n.Address)
			}
			upgrade(t, a, n, to)
		}

		// Read with the client of the line the machines are on now; each
		// client refuses a cluster of the other line.
		after, _ := standAt(t, dir, t14)
		if line, err := after.DetectLine(ctx); err != nil || line != Line114 {
			if l, err13 := a.DetectLine(ctx); err13 != nil || l != Line113 {
				t.Fatalf("the line read from the nodes after the upgrade: %q, %v; with talosctl 1.13: %q, %v", line, err, l, err13)
			}
			after = a
		}
		if err := health(after, facts, pl.has(plantHealth)); err != nil {
			pl.fail(t, checkHealth, "talosctl health after the upgrade: %v", err)
		}
		now, err := after.readFacts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range now.Nodes {
			t.Logf("after the upgrade %s (%s) is on Talos %s", n.Address, n.Name, n.Talos)
			if !strings.HasPrefix(n.Talos, "v1.14.") {
				pl.fail(t, checkVersions, "%s is on Talos %s after the upgrade, not on 1.14", n.Address, n.Talos)
			}
		}
		if len(now.Nodes) != len(facts.Nodes) {
			t.Errorf("%d machines after the upgrade, %d before", len(now.Nodes), len(facts.Nodes))
		}

		// The owner's form of the feature came through the owner's upgrade,
		// and nothing of minosd appeared.
		plan, err := after.BuildPlan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Ours) != 0 || plan.NamespaceExists || plan.RecordExists {
			t.Errorf("after the upgrade: objects %v, namespace %v, record %v", plan.Ours, plan.NamespaceExists, plan.RecordExists)
		}
		for _, c := range plan.Config {
			t.Logf("after the upgrade %s holds the feature as: %s", c.Node, c.Feature)
			if !c.Feature.equal(want) || c.State.Enabled {
				t.Errorf("after the upgrade the configuration of %s holds the feature as %s; before attach: %s", c.Node, c.Feature, want)
			}
		}
		for _, m := range marks(takeSnapshot(t, after, plan.Facts)) {
			t.Errorf("after the upgrade an object carries a mark of minosd: %s", m)
		}
		return after
	})
}

// detachAgain builds a plan and carries it out.
func detachAgain(ctx context.Context, a *Access, w io.Writer) error {
	p, err := a.BuildPlan(ctx)
	if err != nil {
		return err
	}
	return a.Detach(ctx, p, w)
}
