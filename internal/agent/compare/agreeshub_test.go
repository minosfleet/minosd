package compare

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// agreeTexts are settings a save takes, right ones and wrong ones: values,
// removals, replaced lists, documents of both lines, and what Talos refuses.
var agreeTexts = map[string]string{
	"a sysctl":                             "machine:\n  sysctls:\n    a.b: \"1\"\n",
	"a sysctl removed":                     "machine:\n  sysctls:\n    a.b: !remove\n",
	"a node label":                         "machine:\n  nodeLabels:\n    tier: web\n",
	"a node label no node may have":        "machine:\n  nodeLabels:\n    tier: \"not a label!\"\n",
	"a node label removed":                 "machine:\n  nodeLabels:\n    tier: !remove\n",
	"a node taint":                         "machine:\n  nodeTaints:\n    dedicated: web:NoSchedule\n",
	"a node taint of no effect":            "machine:\n  nodeTaints:\n    dedicated: web:Never\n",
	"a KubeNodeConfig":                     "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n",
	"both forms of a label":                "machine:\n  nodeLabels:\n    tier: web\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n",
	"the labels moved to a KubeNodeConfig": "machine:\n  nodeLabels: !remove\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n",
	"the kubelet's arguments":              "machine:\n  kubelet:\n    extraArgs:\n      v: \"2\"\n",
	"the kubelet's profile removed":        "machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n",
	"a KubeletConfig":                      "apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  v: \"2\"\n",
	"the API server's arguments":           "cluster:\n  apiServer:\n    extraArgs:\n      audit-log-maxage: \"7\"\n",
	"a KubeAPIServerConfig":                "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nextraArgs:\n  audit-log-maxage: \"7\"\n",
	"the scheduler's arguments":            "cluster:\n  scheduler:\n    extraArgs:\n      v: \"2\"\n",
	"no kube-proxy":                        "cluster:\n  proxy:\n    disabled: true\n",
	"no CNI":                               "cluster:\n  network:\n    cni:\n      name: none\n",
	"a CNI by addresses":                   "cluster:\n  network:\n    cni:\n      name: custom\n      urls: [https://cni.example/a.yaml]\n",
	"a CNI of no such name":                "cluster:\n  network:\n    cni:\n      name: weave\n",
	"the pods' network":                    "cluster:\n  network:\n    podSubnets: [10.9.0.0/16]\n",
	"the pods' network replaced":           "cluster:\n  network:\n    podSubnets: !replace [10.9.0.0/16]\n",
	"a kernel log":                         "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: udp://10.0.0.9:514/\n",
	"a kernel log to nowhere":              "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n",
	"a kernel log removed":                 "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n",
	"a dummy link":                         "apiVersion: v1alpha1\nkind: DummyLinkConfig\nname: d0\nmtu: 1350\n",
	"certificate names":                    "machine:\n  certSANs: [a.example]\n",
	"time servers":                         "machine:\n  time:\n    servers: [time.example]\n",
	"a file":                               "machine:\n  files:\n    - path: /var/lib/a\n      permissions: 0o644\n      op: create\n      content: a\n",
	"a file outside what Talos writes":     "machine:\n  files:\n    - path: /etc/a\n      permissions: 0o644\n      op: create\n      content: a\n",
	"a file of no operation":               "machine:\n  files:\n    - path: /var/lib/a\n      permissions: 0o644\n      op: move\n      content: a\n",
	"an inline manifest":                   "cluster:\n  inlineManifests:\n    - name: a\n      contents: |\n        apiVersion: v1\n        kind: Namespace\n        metadata:\n          name: a\n",
	"an inline manifest without a name":    "cluster:\n  inlineManifests:\n    - contents: |\n        apiVersion: v1\n        kind: Namespace\n        metadata:\n          name: a\n",
	"workloads on control planes":          "cluster:\n  allowSchedulingOnControlPlanes: true\n",
	"a feature":                            "machine:\n  features:\n    kubePrism:\n      enabled: true\n      port: 7445\n",
	"KubePrism without a port":             "machine:\n  features:\n    kubePrism:\n      enabled: true\n      port: 0\n",
	"a volume":                             "apiVersion: v1alpha1\nkind: VolumeConfig\nname: EPHEMERAL\nprovisioning:\n  maxSize: 50GiB\n",
	"a volume of no such name":             "apiVersion: v1alpha1\nkind: VolumeConfig\nname: SCRATCH\nprovisioning:\n  maxSize: 50GiB\n",
	"a watchdog":                           "apiVersion: v1alpha1\nkind: WatchdogTimerConfig\ndevice: /dev/watchdog0\ntimeout: 2m0s\n",
	"a watchdog faster than Talos resets":  "apiVersion: v1alpha1\nkind: WatchdogTimerConfig\ndevice: /dev/watchdog0\ntimeout: 1s\n",
	"an environment":                       "apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  A: b\n",
	"a kernel module":                      "machine:\n  kernel:\n    modules:\n      - name: br_netfilter\n",
	"etcd's subnets":                       "cluster:\n  etcd:\n    advertisedSubnets: [10.0.0.0/8]\n",
	"etcd's subnets that are none":         "cluster:\n  etcd:\n    advertisedSubnets: [ten]\n",
	"admission's configuration set to one": "cluster:\n  apiServer:\n    admissionControl:\n      - name: PodSecurity\n        configuration:\n          a: b\n",
}

// The hub judges a text of settings by asking Talos about it over
// configurations it generates itself; the agent builds the machine's own
// configuration from the text, and the machine's Talos judges the result.
// Two pieces of code over one question: here every text is put to both, for
// both roles, on a cluster of each line and on one brought from 1.13 to
// 1.14. Where the hub finds no error the configuration is built and Talos
// takes it; where the hub finds one it is not, or Talos refuses it.
func TestTheHubJudgesATextAsTheAgentBuildsIt(t *testing.T) {
	texts := maps.Clone(agreeTexts)
	corpus, err := filepath.Glob("../../intent/testdata/corpus/patch-*.yaml")
	if err != nil || len(corpus) < 8 {
		t.Fatalf("the corpus: %d patches, %v", len(corpus), err)
	}
	for _, f := range corpus {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		texts["corpus "+filepath.Base(f)] = string(b)
	}
	// It sets the installer's image, a field upgrades own: no save takes it.
	delete(texts, "corpus patch-network.yaml")
	seen := map[string]bool{}
	for _, c := range []struct{ line, contract string }{{"1.13", "1.13"}, {"1.14", "1.14"}, {"1.14", "1.13"}} {
		machines := lineCluster(t, c.contract, "", "")
		for i, role := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			t.Run(fmt.Sprintf("%s of %s, %s", c.line, c.contract, role), func(t *testing.T) {
				held := []validate.Held{{Role: role, Kinds: kindsOf(t, machines[i])}}
				took, refused := 0, 0
				for _, name := range slices.Sorted(maps.Keys(texts)) {
					text := texts[name]
					if _, why := intent.CheckSettings(text, intent.TalosRedaction); why != "" {
						t.Errorf("%s: a save refuses it (%s): it says nothing here", name, why)
						continue
					}
					ps, err := validate.SettingsOn(context.Background(), text, c.line, []machine.Type{role}, held)
					if err != nil {
						t.Fatal(err)
					}
					var hub, warned []string
					for _, p := range ps {
						if p.Severity != validate.Error {
							warned = append(warned, strings.TrimSpace(p.Document+" "+p.Path)+": "+p.Message)
						}
						if p.Severity == validate.Error {
							hub = append(hub, strings.TrimSpace(p.Document+" "+p.Path)+": "+p.Message)
						}
					}
					agent := builtAndTaken(t, text, c.contract, role, machines[0], machines[i])
					if len(hub) == 0 {
						took++
					} else {
						refused++
					}
					if why := meantToDiffer(c.line, c.contract, hub, warned, agent); why != "" {
						seen[why] = true
						continue
					}
					if (len(hub) == 0) != (len(agent) == 0) {
						t.Errorf("%s\n    the hub:   %q\n    the agent: %q\n    warned: %q", name, hub, agent, warned)
					}
				}
				if took < 15 || refused < 8 {
					t.Errorf("the hub takes %d texts and refuses %d: the table says little", took, refused)
				}
			})
		}
	}
	// A reason no text needs any more is a reason to take out.
	for _, why := range []string{oldTalos, fieldUnkn} {
		if !seen[why] {
			t.Errorf("no text differs for: %s", why)
		}
	}
}

const (
	oldTalos  = "a document Talos 1.13 does not know"
	fieldUnkn = "a field the hub does not know of"
)

// meantToDiffer names the reason a text is judged apart on purpose, "" when
// there is none:
//
//   - oldTalos: the agent builds with the libraries of the newest line, which
//     know the document. The hub refuses by the schema of the machine's line,
//     and the machine's own Talos would too, at the apply's try.
//   - fieldUnkn: a machine brought from 1.13 to 1.14 holds the old field a
//     new document stands against. The hub knows the kinds of the machine's
//     documents and not its fields, and warns with Talos's words.
func meantToDiffer(line, contract string, hub, warned, agent []string) string {
	switch {
	case line == "1.13" && len(agent) == 0 && len(hub) == 1 && strings.Contains(hub[0], "Talos 1.13 does not know the document kind"):
		return oldTalos
	case line == "1.14" && contract == "1.13" && len(hub) == 0 && len(agent) > 0:
		for _, a := range agent {
			if !slices.ContainsFunc(warned, func(w string) bool { return strings.Contains(w, a) }) {
				return ""
			}
		}
		return fieldUnkn
	}
	return ""
}

// kindsOf are the kinds of the documents of a configuration, as the agent
// reports them to the hub.
func kindsOf(t *testing.T, raw []byte) []string {
	t.Helper()
	p, err := talosbase.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range p.Documents() {
		kind := d.Kind()
		if kind == "" {
			kind = "v1alpha1"
		}
		if !slices.Contains(out, kind) {
			out = append(out, kind)
		}
	}
	return out
}

// builtAndTaken is why a machine does not get the text: the agent does not
// build its configuration, or Talos finds in what is built an error the
// machine's own configuration does not have. Empty: it gets it.
func builtAndTaken(t *testing.T, text, contract string, role machine.Type, controlPlane, raw []byte) []string {
	t.Helper()
	part := settingsPart("", 0, "", text)
	part.contract = contract
	f := Facts{Address: "10.0.0.1", ControlPlane: role == machine.TypeControlPlane, RoleKnown: true}
	c, err := ClusterOf([]Part{part}, controlPlane)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := RenderSettings([]Part{part}, f, c, raw); err != nil {
		return []string{"not built: " + err.Error()}
	}
	live, err := talosbase.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	in, err := talosbase.InputsIn(live, c.contract, c.name)
	if err != nil {
		t.Fatal(err)
	}
	base, err := talosbase.Base(in, c.bundle, role)
	if err != nil {
		t.Fatal(err)
	}
	m, err := mergeSettings([]Part{part}, f)
	if err != nil {
		t.Fatal(err)
	}
	out, err := settingsmerge.InTurn(base, m.merged, m.made)
	if err != nil {
		t.Fatal(err)
	}
	return added(problems(base), problems(out))
}

// Node labels move from the machine configuration to a KubeNodeConfig in
// one text: the old field taken off, the document set. On a cluster brought
// from Talos 1.13 that is the only way to use the document, which Talos
// refuses beside the old field, and the machine gets it. The agent took the
// text's own document for one that keeps the field, and refused. On a
// cluster of the 1.14 contract the document was there before the text, the
// field was not, and the removal is said to do nothing.
//
// Apart from the table above, since the hub's check and the agent share the
// rule: wrong in both, they would agree.
func TestLabelsMoveFromTheOldFieldToTheirDocument(t *testing.T) {
	const text = "machine:\n  nodeLabels: !remove\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"
	for _, c := range []struct {
		contract string
		want     []string
	}{
		{"1.13", nil},
		{"1.14", []string{"not built: compare: Talos keeps a field the settings remove"}},
	} {
		machines := lineCluster(t, c.contract, "", "")
		for i, role := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			if got := builtAndTaken(t, text, c.contract, role, machines[0], machines[i]); !slices.Equal(got, c.want) {
				t.Errorf("a %s of a cluster of the %s contract: %q, want %q", role, c.contract, got, c.want)
			}
		}
	}
}
