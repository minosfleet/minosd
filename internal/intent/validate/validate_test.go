package validate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"
)

func problems(t *testing.T, text, line string, roles ...machine.Type) []Problem {
	t.Helper()
	ps, err := Text(context.Background(), text, line, roles)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func show(ps []Problem) string {
	var b strings.Builder
	for _, p := range ps {
		fmt.Fprintf(&b, "\n  %s %s doc=%q path=%q line=%d: %s [hint %q]", p.Severity, p.Kind, p.Document, p.Path, p.Line, p.Message, p.Hint)
	}
	return b.String()
}

func errorsOf(ps []Problem) (out []Problem) {
	for _, p := range ps {
		if p.Severity == Error {
			out = append(out, p)
		}
	}
	return out
}

func find(ps []Problem, f func(Problem) bool) bool {
	for _, p := range ps {
		if f(p) {
			return true
		}
	}
	return false
}

const nodeLabels = "machine:\n  nodeLabels:\n    tier: web\n"

const kubeNodeConfig = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"

func TestNodeLabelsMovedOn114AndPlainOn113(t *testing.T) {
	ps := problems(t, nodeLabels, "1.14")
	if e := errorsOf(ps); len(e) != 0 {
		t.Errorf("1.14: errors for a field Talos 1.14 takes:%s", show(ps))
	}
	if !find(ps, func(p Problem) bool {
		return p.Severity == Warning && p.Kind == Moved && p.Document == "v1alpha1" && p.Path == "machine.nodeLabels" &&
			p.Line == 2 && strings.Contains(p.Hint, "labels of a KubeNodeConfig")
	}) {
		t.Errorf("1.14: no moved warning with its hint:%s", show(ps))
	}
	if ps := problems(t, nodeLabels, "1.13"); len(ps) != 0 {
		t.Errorf("1.13: %s", show(ps))
	}
}

func TestKubeNodeConfigIsUnknownOn113(t *testing.T) {
	ps := problems(t, kubeNodeConfig, "1.13")
	if len(ps) != 1 || ps[0].Severity != Error || ps[0].Kind != UnknownDocument || ps[0].Document != "KubeNodeConfig" || ps[0].Line != 1 {
		t.Errorf("1.13:%s", show(ps))
	}
	// On 1.14 it is known; a control plane first configured on 1.13 holds
	// machine.nodeLabels, which Talos refuses beside it: only there.
	ps = problems(t, kubeNodeConfig, "1.14")
	if e := errorsOf(ps); len(e) != 0 {
		t.Errorf("1.14: errors:%s", show(ps))
	}
	if !find(ps, func(p Problem) bool {
		return p.Kind == Conflict && strings.Contains(p.Message, "only on a control plane") && strings.Contains(p.Message, "1.13 and upgraded")
	}) {
		t.Errorf("1.14: no warning for the control plane upgraded from 1.13:%s", show(ps))
	}
}

func TestAnUnknownFieldIsAnErrorOnBothLines(t *testing.T) {
	text := "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n  notAField: 1\n"
	for _, line := range Lines() {
		ps := problems(t, text, line)
		if !find(ps, func(p Problem) bool {
			return p.Severity == Error && p.Kind == UnknownField && p.Path == "machine.notAField" && p.Line == 4 && p.Document == "v1alpha1"
		}) {
			t.Errorf("%s: no error for the unknown field:%s", line, show(ps))
		}
	}
}

func TestAnInvalidLabelIsAnErrorFromValidate(t *testing.T) {
	for _, c := range []struct{ line, text, doc string }{
		{"1.13", "machine:\n  nodeLabels:\n    tier: \"not a label value!\"\n", "v1alpha1"},
		{"1.14", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: \"not a label value!\"\n", "KubeNodeConfig"},
	} {
		line := c.line
		ps := problems(t, c.text, line)
		if !find(ps, func(p Problem) bool {
			return p.Severity == Error && p.Kind == InvalidValue && p.Document == c.doc && p.Line == 1
		}) {
			t.Errorf("%s: no error for the label's value:%s", line, show(ps))
		}
	}
}

func TestNodeLabelsBesideKubeNodeConfigConflictOn114(t *testing.T) {
	ps := problems(t, nodeLabels+"---\n"+kubeNodeConfig, "1.14")
	if !find(ps, func(p Problem) bool {
		return p.Severity == Error && p.Kind == Conflict && p.Path == "machine.nodeLabels" && p.Line == 2 &&
			strings.Contains(p.Message, "already set") && !strings.Contains(p.Message, "only")
	}) {
		t.Errorf("no conflict error on every configuration:%s", show(ps))
	}
}

func TestOneRoleOnly(t *testing.T) {
	// A worker first configured on 1.13 has no machine.nodeLabels.
	if ps := problems(t, kubeNodeConfig, "1.14", machine.TypeWorker); len(ps) != 0 {
		t.Errorf("a worker: %s", show(ps))
	}
}

func TestADeprecatedFieldIsAWarningWithoutAHint(t *testing.T) {
	ps := problems(t, "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n", "1.14")
	if len(errorsOf(ps)) != 0 || !find(ps, func(p Problem) bool {
		return p.Severity == Warning && p.Kind == Deprecated && p.Path == "machine.sysctls" && p.Line == 2 && p.Hint == ""
	}) {
		t.Errorf("1.14:%s", show(ps))
	}
	if ps := problems(t, "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n", "1.13"); len(ps) != 0 {
		t.Errorf("1.13:%s", show(ps))
	}
}

func TestAnEndedContextEndsTheValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Text(ctx, nodeLabels, "1.14", nil); err == nil {
		t.Error("a validation ran on an ended context")
	}
	if _, err := Text(context.Background(), nodeLabels, "1.12", nil); err == nil {
		t.Error("a line the hub does not validate for was validated")
	}
}

func TestTheSchemasAreTheCopiesTheReadmeNames(t *testing.T) {
	readme, err := os.ReadFile("schemas/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for line, raw := range schemaFiles {
		sum := sha256.Sum256(raw)
		if !strings.Contains(string(readme), "`talos-"+line+".schema.json` | ") || !strings.Contains(string(readme), hex.EncodeToString(sum[:])) {
			t.Errorf("the schema of %s (sha256 %x) is not the one schemas/README.md names", line, sum)
		}
		if _, err := schemaOf(line); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	if len(schemaFiles) != len(Lines()) {
		t.Errorf("%d schemas for %d lines", len(schemaFiles), len(Lines()))
	}
}

func TestSplitKeepsTheTextsLines(t *testing.T) {
	ds := split("# a comment\nmachine:\n  type: worker\n---\n# only a comment\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n...\n", false)
	if len(ds) != 2 || ds[0].line != 2 || ds[0].id != "v1alpha1" || ds[1].line != 7 || ds[1].id != "KubeNodeConfig" {
		t.Fatalf("documents: %+v", ds)
	}
}

// Warm generates every base, and every base of a line shares that line's
// one secrets bundle: a generation draws keys, an RSA key among them, and
// six of them inside the first request's time limit were too slow under
// load.
func TestWarmSharesOneBundlePerLine(t *testing.T) {
	Warm()
	generated.Lock()
	defer generated.Unlock()
	if len(generated.bundles) != len(Lines()) {
		t.Fatalf("%d secrets bundles for %d lines", len(generated.bundles), len(Lines()))
	}
	for b, c := range generated.m {
		want := generated.bundles[b.origin].Certs.OS.Crt
		if !bytes.Contains(c.raw, []byte(base64.StdEncoding.EncodeToString(want))) {
			t.Errorf("the base %v does not carry its line's bundle", b)
		}
	}
	n := 0
	for _, l := range Lines() {
		n += len(basesOf(l, []machine.Type{machine.TypeControlPlane, machine.TypeWorker}))
	}
	if len(generated.m) < len(Lines())*2 {
		t.Errorf("%d bases after Warm, want every base (%d listed)", len(generated.m), n)
	}
}

// A control plane with neither machine.nodeLabels nor a KubeNodeConfig gets
// its role label and taint from Talos itself; a KubeNodeConfig without the
// label is used as written, and Talos says so there.
func TestABareControlPlaneLosesItsRoleLabelToAKubeNodeConfig(t *testing.T) {
	warns := func(text string) []string {
		t.Helper()
		ps, err := OnBareControlPlane(context.Background(), text, "1.14")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			if strings.Contains(p.Message, "node-role.kubernetes.io/control-plane") {
				out = append(out, p.Message)
			}
		}
		return out
	}
	if got := warns("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  team: x\n"); len(got) != 1 {
		t.Errorf("a KubeNodeConfig without the role label: %q", got)
	}
	// Bare: neither machine.nodeLabels (it would conflict with the
	// document) nor a KubeNodeConfig of its own.
	ps, err := OnBareControlPlane(context.Background(), "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  team: x\n", "1.14")
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsOf(ps); len(errs) != 0 {
		t.Errorf("the bare control plane refuses a KubeNodeConfig: %s", show(errs))
	}
	if got := warns("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  team: x\n  node-role.kubernetes.io/control-plane: \"\"\n"); len(got) != 0 {
		t.Errorf("a KubeNodeConfig with the role label: %q", got)
	}
	if got := warns("machine:\n  nodeLabels:\n    team: x\n"); len(got) != 0 {
		t.Errorf("the old field, which Talos amends: %q", got)
	}
}

// A node label or taint the text removes is no error on either line: the
// documents are checked without it, and one of removals alone is not.
func TestARemovedNodeLabelOrTaintIsNoError(t *testing.T) {
	for line, texts := range map[string][]string{
		"1.14": {
			"apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  node-role.kubernetes.io/control-plane:\n    $patch: delete\n",
			"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: {$patch: delete}\n  tier: web\n",
			// A cluster from 1.13 keeps the old field; the map the removal
			// empties stays, empty, which Talos takes beside a KubeNodeConfig.
			"machine:\n  nodeTaints:\n    dedicated: {$patch: delete}\n",
		},
		"1.13": {
			"machine:\n  nodeTaints:\n    dedicated: {$patch: delete}\n",
			"machine:\n  nodeLabels:\n    a: {$patch: delete}\n    tier: web\n",
		},
	} {
		for _, text := range texts {
			if es := errorsOf(problems(t, text, line, machine.TypeControlPlane, machine.TypeWorker)); len(es) > 0 {
				t.Errorf("%s %q: %s", line, text, show(es))
			}
		}
	}
	// The value beside a removal is still checked.
	bad := "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: {$patch: delete}\n  \"-bad-\": x\n"
	if es := errorsOf(problems(t, bad, "1.14")); len(es) == 0 {
		t.Error("an invalid label beside a removal is no error")
	}
}

// A file whose content starts with an empty line, a space or a tab is
// written again for Talos's decoder as it is: beside a removed label, and
// where one field is read alone.
func TestAFilesContentIsWrittenAgainAsItIs(t *testing.T) {
	for _, content := range []string{"|\n\n        [plugins]\n          x = true", "|2\n            a: 1\n          b: 2", `"\tx\n"`} {
		text := "machine:\n  nodeLabels:\n    a: {$patch: delete}\n  files:\n    - path: /var/x\n      op: create\n      permissions: 0o600\n      content: " + content + "\n"
		if es := errorsOf(problems(t, text, "1.13", machine.TypeWorker)); len(es) > 0 {
			t.Errorf("%s beside a removal: %s", content, show(es))
		}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(text), &n); err != nil {
			t.Fatal(err)
		}
		if err := decodesAlone(doc{root: n.Content[0]}, []string{"machine", "files"}); err != nil {
			t.Errorf("%s alone: %v", content, err)
		}
	}
}

func settingsProblems(t *testing.T, text, line string, roles ...machine.Type) []Problem {
	t.Helper()
	ps, err := SettingsOn(context.Background(), text, line, roles, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// A text of settings is judged by its values: its tags are no error, the
// lines are the text's, and a document of its header alone is one.
func TestSettingsAreJudgedByTheirValues(t *testing.T) {
	for name, text := range map[string]string{
		// KernelModuleConfig is a kind of 1.14.
		"a document by its header, 1.14 only": "apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: br_netfilter\n",
		"a list replaced":                     "machine:\n  certSANs: !replace\n    - 10.0.0.1\n",
		"a field removed":                     "machine:\n  sysctls:\n    vm.swappiness: !remove\n",
		"a value kept":                        "machine:\n  registries:\n    config:\n      ghcr.io:\n        auth:\n          password: !kept\n",
		"a document by its header":            "apiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n",
		"a document removed":                  "apiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n$patch: delete\n",
		"a label the machine loses":           "machine:\n  nodeTaints:\n    a: !remove\n",
		"beside a value of the text":          "machine:\n  # why\n\n  sysctls:\n    vm.swappiness: \"10\"\n    vm.nr_hugepages: !remove\n",
	} {
		for _, line := range Lines() {
			if line == "1.13" && strings.HasSuffix(name, "1.14 only") {
				continue
			}
			if e := errorsOf(settingsProblems(t, text, line)); len(e) != 0 {
				t.Errorf("%s, %s:%s", name, line, show(e))
			}
		}
	}

	// What is wrong is said, at its line.
	ps := settingsProblems(t, "machine:\n  # a comment\n  sysctls:\n    a.b: !remove\n\n  sysctlz:\n    a: b\n", "1.14")
	if !find(ps, func(p Problem) bool {
		return p.Severity == Error && p.Kind == UnknownField && p.Path == "machine.sysctlz" && p.Line == 6
	}) {
		t.Errorf("an unknown field beside a removal:%s", show(ps))
	}
	ps = settingsProblems(t, "machine:\n  nodeLabels: !replace\n    \"bad key!\": x\n", "1.13")
	if len(errorsOf(ps)) == 0 {
		t.Errorf("a label Talos refuses, under !replace:%s", show(ps))
	}
}

// A value the machine keeps is not judged, also where Talos asks for it:
// the text says it is there, and the hub does not know it. What stands
// beside it is judged as ever.
func TestAKeptValueIsNotJudged(t *testing.T) {
	for name, text := range map[string]string{
		"a WireGuard key in a list": "machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n          listenPort: 51820\n",
		"a WireGuard document":      "apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: !kept\nlistenPort: 51820\n",
		"a shared key of a peer": "apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: !kept\npeers:\n" +
			"  - publicKey: bWlub3NkOiBhIHZhbHVlIHRoZSBtYWNoaW5lIGtlZXA=\n    presharedKey: !kept\n    allowedIPs: [10.2.0.0/16]\n",
		"a disk's passphrase":              "apiVersion: v1alpha1\nkind: VolumeConfig\nname: STATE\nencryption:\n  provider: luks2\n  keys:\n    - slot: 0\n      static:\n        passphrase: !kept\n",
		"a registry's password, 1.14 only": "apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: ghcr.io\nusername: a\npassword: !kept\n",
		"a registry's client key":          "machine:\n  registries:\n    config:\n      ghcr.io:\n        tls:\n          clientIdentity:\n            crt: !kept\n            key: !kept\n",
		"a certificate and its key":        "machine:\n  ca:\n    crt: !kept\n    key: !kept\n",
		"tokens and keys of a cluster":     "machine:\n  token: !kept\ncluster:\n  token: !kept\n  secret: !kept\n  secretboxEncryptionSecret: !kept\n",
		"a field of no text":               "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n  install:\n    wipe: !kept\n",
	} {
		for _, line := range Lines() {
			if line == "1.13" && strings.HasSuffix(name, "1.14 only") {
				continue
			}
			ps := settingsProblems(t, text, line)
			if e := errorsOf(ps); len(e) != 0 {
				t.Errorf("%s, %s:%s", name, line, show(e))
			}
			for _, p := range ps {
				if strings.Contains(p.Message, keptStandIn) {
					t.Errorf("%s, %s: the stand-in is said: %s", name, line, p.Message)
				}
			}
		}
	}

	ps := settingsProblems(t, "apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: !kept\npeers:\n  - publicKey: short\n    allowedIPs: [10.2.0.0/16]\n", "1.14")
	if len(errorsOf(ps)) == 0 {
		t.Errorf("a peer's key that is none, beside a kept one:%s", show(ps))
	}
}

// What settings remove is gone before their values are set: a conflict
// with a document the text takes off is none, and a removal Talos cannot
// do without is said.
func TestWhatSettingsRemoveIsTakenFirst(t *testing.T) {
	conflict := func(ps []Problem) bool {
		return find(ps, func(p Problem) bool { return p.Kind == Conflict || strings.Contains(p.Message, "already set") })
	}
	labels := "machine:\n  nodeLabels: %s\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels: %s\n"
	if ps := settingsProblems(t, fmt.Sprintf(labels, "{tier: web}", "{tier: web}"), "1.14", machine.TypeWorker); !conflict(ps) {
		t.Fatalf("the two together are no conflict here:%s", show(ps))
	}
	if ps := settingsProblems(t, fmt.Sprintf(labels, "!remove", "{tier: web}"), "1.14", machine.TypeWorker); conflict(ps) {
		t.Errorf("the labels were removed first:%s", show(ps))
	}

	// What a machine has from Talos's generator, and the text takes off.
	api := "%sapiVersion: v1alpha1\nkind: KubeAPIServerConfig\nextraArgs:\n  audit-log-maxage: \"7\"\n"
	if ps := settingsProblems(t, fmt.Sprintf(api, ""), "1.14", machine.TypeControlPlane); !conflict(ps) {
		t.Fatalf("no conflict with a machine first configured on 1.13:%s", show(ps))
	}
	if ps := settingsProblems(t, fmt.Sprintf(api, "cluster:\n  apiServer: !remove\n---\n"), "1.14", machine.TypeControlPlane); conflict(ps) {
		t.Errorf("apiServer was removed first:%s", show(ps))
	}
	// And a document of its own.
	if ps := settingsProblems(t, "machine:\n  nodeLabels:\n    tier: web\n", "1.14", machine.TypeWorker); !conflict(ps) {
		t.Fatalf("no conflict with the KubeNodeConfig of a machine first configured on 1.14:%s", show(ps))
	}
	if ps := settingsProblems(t, "machine:\n  nodeLabels:\n    tier: web\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n$patch: delete\n", "1.14", machine.TypeWorker); conflict(ps) {
		t.Errorf("the document was removed first:%s", show(ps))
	}
}

// Talos's decoder is given the values of settings alone: the lines in its
// own words are not the text's, and are left out.
func TestADecodersLineIsNotSaidOfSettings(t *testing.T) {
	ps := settingsProblems(t, "# one\n# two\nmachine:\n  kubelet:\n    disableManifestsDirectory: [a]\n", "1.14", machine.TypeWorker)
	e := errorsOf(ps)
	if len(e) == 0 || strings.Contains(e[0].Message, "line ") {
		t.Errorf("a list where Talos takes a word:%s", show(ps))
	}
}

// An empty list and a null in patches remove nothing, and it is said; not
// of the field that alone makes a document, nor of a list Talos sets whole.
func TestAnEmptyValueRemovesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []string // path and line
	}{
		{"an empty list", "machine:\n  certSANs: []\n  sysctls:\n    a: b\n", []string{"machine.certSANs 2"}},
		{"a null", "machine:\n  sysctls:\n    a: b\n  nodeTaints: null\n  kubelet:\n    nodeIP:\n", []string{"machine.nodeTaints 4", "machine.kubelet.nodeIP 6"}},
		{"in a document of its own", "apiVersion: v1alpha1\nkind: LinkConfig\nname: eth0\nmtu: 1400\naddresses: []\n", []string{"addresses 5"}},
		{"what makes the document", "apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: br_netfilter\nparameters: []\n", nil},
		{"a list Talos sets whole", "cluster:\n  network:\n    podSubnets: []\n    dnsDomain: a.b\n", nil},
		{"a value", "machine:\n  certSANs:\n    - a.b\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, p := range problems(t, tc.text, "1.14", machine.TypeWorker) {
				if p.Kind == NoEffect {
					if p.Severity != Warning {
						t.Errorf("not a warning:%s", show([]Problem{p}))
					}
					got = append(got, fmt.Sprintf("%s %d", p.Path, p.Line))
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("said of %q, want %q", got, tc.want)
			}
		})
	}
	// Settings take a list as the value it is.
	if ps := settingsProblems(t, "machine:\n  certSANs: !replace []\n  sysctls:\n    a: b\n", "1.14"); find(ps, func(p Problem) bool { return p.Kind == NoEffect }) {
		t.Errorf("settings:%s", show(ps))
	}
}
