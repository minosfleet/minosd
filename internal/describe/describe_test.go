package describe

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"go.yaml.in/yaml/v3"
)

// bundle is a secrets bundle drawn for one test: never a file of the
// repository.
func bundle(t *testing.T) *secrets.Bundle {
	t.Helper()
	b, err := secrets.NewBundle(secrets.NewFixedClock(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)), config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func example(t *testing.T, values map[string]string) *Description {
	t.Helper()
	d, err := Load(filepath.Join("testdata", "example", "cluster.yaml"), values)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func byName(t *testing.T, rs []Rendered, name string) Rendered {
	t.Helper()
	for _, r := range rs {
		if r.Machine == name {
			return r
		}
	}
	t.Fatalf("no render of %s", name)
	return Rendered{}
}

func TestTheExampleIsCheckedAndRendered(t *testing.T) {
	d := example(t, nil)
	problems, _, err := Check(context.Background(), d)
	if err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
	b := bundle(t)
	rs, err := Render(d, Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 {
		t.Fatalf("%d renders, want 3", len(rs))
	}
	labels := func(r Rendered) map[string]any {
		m, _ := docField(t, r.Config, "KubeNodeConfig", "labels").(map[string]any)
		return m
	}
	// Narrower wins whatever the file's order: the machine layer of w-1 is
	// listed first and goes last.
	for name, want := range map[string]string{"cp-1": "all", "w-1": "w-1", "w-2": "worker"} {
		if got := labels(byName(t, rs, name))["example.com/tier"]; got != any(want) {
			t.Errorf("%s: tier %q, want %q", name, got, want)
		}
	}
	if got := labels(byName(t, rs, "w-1"))["example.com/gpu"]; got != any("true") {
		t.Errorf("w-1 is in group gpu: gpu label %q", got)
	}
	if got := labels(byName(t, rs, "w-2"))["topology.kubernetes.io/zone"]; got != any("eu-1") {
		t.Errorf("the variable zone: %q", got)
	}
	// The replace: w-1 holds only its own nameserver; w-2 has both of the
	// all layer's.
	ns := func(name string) []string {
		var out []string
		l, _ := docField(t, byName(t, rs, name).Config, "ResolverConfig", "nameservers").([]any)
		for _, x := range l {
			out = append(out, x.(map[string]any)["address"].(string))
		}
		return out
	}
	if got := ns("w-1"); !slices.Equal(got, []string{"1.1.1.1"}) {
		t.Errorf("w-1 nameservers %v, want only 1.1.1.1", got)
	}
	if got := ns("w-2"); !slices.Equal(got, []string{"10.9.0.1", "10.9.0.2"}) {
		t.Errorf("w-2 nameservers %v", got)
	}
	// The Kubernetes version reaches the image fields.
	cp := byName(t, rs, "cp-1").Config
	if got, _ := docField(t, cp, "KubeAPIServerConfig", "image").(string); got != "registry.k8s.io/kube-apiserver:v1.36.3" {
		t.Errorf("apiserver image %q", got)
	}
	if _, err := configloader.NewFromBytes(cp); err != nil {
		t.Fatal(err)
	}
}

// The same inputs give the same configurations, byte for byte.
// docField is the value at a path of a configuration's document of a kind
// ("" for the machine document).
func docField(t *testing.T, cfg []byte, kind string, path ...string) any {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(cfg))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("no document %q: %v", kind, err)
		}
		if (kind == "" && doc["version"] != "v1alpha1") || (kind != "" && doc["kind"] != kind) {
			continue
		}
		var v any = doc
		for _, p := range path {
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[p]
		}
		return v
	}
}

func TestARenderIsTheSameEveryTime(t *testing.T) {
	b := bundle(t)
	first, err := Render(example(t, nil), Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	again, err := Render(example(t, nil), Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	for i := range first {
		if first[i].Digest != again[i].Digest {
			t.Errorf("%s: %s then %s", first[i].Machine, first[i].Digest, again[i].Digest)
		}
	}
	// And a variable changed changes the digest.
	other, err := Render(example(t, map[string]string{"zone": "eu-2"}), Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	if other[0].Digest == first[0].Digest {
		t.Error("a changed variable kept the digest")
	}
}

// The patches written out, applied in their files' order over the base,
// give the render: the way out with talosctl alone, a replace included.
func TestThePatchesWrittenOutGiveTheRender(t *testing.T) {
	rs, err := Render(example(t, nil), Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := WriteSteps(dir, rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		entries, err := os.ReadDir(filepath.Join(dir, r.Machine))
		if err != nil {
			t.Fatal(err)
		}
		var steps []Step
		for _, e := range entries { // ReadDir sorts by name
			b, err := os.ReadFile(filepath.Join(dir, r.Machine, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			steps = append(steps, Step{Name: e.Name(), Patch: b})
		}
		got, err := ApplySteps(r.Base, steps)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, r.Config) {
			t.Errorf("%s: the written patches give another configuration", r.Machine)
		}
	}
	w1 := byName(t, rs, "w-1")
	if len(w1.Steps) != 1 || w1.Steps[0].Name != "001-settings.yaml" {
		t.Errorf("w-1's steps %v: want its merged layers alone, the generated base has nothing to remove", w1.Steps)
	}
}

// Setting a layer's variables changes nothing else the layer says: a file's
// content that starts with spaces, an empty line or a tab stays the text its
// owner wrote.
func TestSettingAVariableKeepsTheOtherTexts(t *testing.T) {
	for _, content := range []string{
		`"    a: 1\n    b: 2\n"`, `"\n[plugins]\n  x = 1\n"`, `"\n# managed by us\n"`, `"\ttab\n x\n"`, `"a: 1\n"`,
		"|\n\n        [plugins]\n          x = 1", "|2\n            a: 1\n          b: 2", ">+\n        a\n\n\n",
	} {
		text := "machine:\n  env:\n    V: !var v\n  files:\n    - path: /var/x\n      content: " + content + "\n"
		got, ps := setVarsIn([]byte(text), map[string]string{"v": "one"}, "layer")
		if len(ps) > 0 {
			t.Fatalf("%s: %v", content, ps)
		}
		var have, want any
		if err := yaml.Unmarshal([]byte(got), &have); err != nil {
			t.Errorf("%s: not YAML any more: %v\n%s", content, err, got)
			continue
		}
		if err := yaml.Unmarshal([]byte(strings.Replace(text, "!var v", "one", 1)), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(have, want) {
			t.Errorf("the layer says %v, the owner wrote %v", have, want)
		}
	}
}

func TestAnUnsetVariableFails(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "example", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "  values:\n    zone: eu-1\n", "", 1)
	_, err = Parse([]byte(text), filepath.Join("testdata", "example"), nil)
	if err == nil || !strings.Contains(err.Error(), `the variable "zone" is not set`) {
		t.Fatalf("got %v", err)
	}
	if _, err := Parse([]byte(text), filepath.Join("testdata", "example"), map[string]string{"zone": "x"}); err != nil {
		t.Fatalf("set from --values: %v", err)
	}
}

// What the file says wrong is said, each with its place.
func TestADescriptionIsRefusedWithItsPlaces(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("machine:\n  token: abc.0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, spec, want string }{
		{"an unknown field", "  surprise: 1\n", "field surprise not found"},
		{"two keys to match", "  machines:\n    - name: a\n      match: {uuid: u, hostname: h}\n      role: worker\n", "needs exactly one of"},
		{"a key matching twice", "  machines:\n    - name: a\n      match: {hostname: h}\n      role: worker\n    - name: b\n      match: {hostname: H}\n      role: worker\n", `"H" also matches a`},
		{"a layer for no group", "  layers:\n    - to: {group: gpu}\n      file: p.yaml\n", `"gpu": no machine is in it`},
		{"a file outside", "  layers:\n    - to: all\n      file: ../p.yaml\n", "not a path inside"},
		{"a role that is not one", "  machines:\n    - name: a\n      match: {hostname: h}\n      role: master\n", `is "master"`},
		{"a placeholder serial", "  machines:\n    - name: a\n      match: {serial: To Be Filled By O.E.M.}\n      role: worker\n", "a placeholder that many machines carry"},
		{"a placeholder uuid", "  machines:\n    - name: a\n      match: {uuid: 00000000-0000-0000-0000-000000000000}\n      role: worker\n", "a placeholder that firmware leaves"},
		{"a mac of no interface", "  machines:\n    - name: a\n      match: {mac: 'ff:ff:ff:ff:ff:ff'}\n      role: worker\n", "names no single interface"},
		{"an address that is not one", "  machines:\n    - name: a\n      match: {address: 10.0.0}\n      role: worker\n", "is an IPv4 or IPv6 address"},
	} {
		text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n" + tc.spec
		if !strings.Contains(tc.spec, "machines:") {
			text += "  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n"
		}
		_, err := Parse([]byte(text), dir, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	// A layer that holds a secret is refused as the hub refuses it, with
	// nothing of its value said.
	text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n  layers:\n    - to: all\n      file: p.yaml\n"
	d, err := Parse([]byte(text), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	problems, _, err := Check(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0].String(), "machine.token: refused (redactedPath)") || strings.Contains(problems[0].String(), "0123456789") {
		t.Errorf("a secret in a layer: %v", problems)
	}
}

func TestAReplaceMustBeAPathTheLayerSets(t *testing.T) {
	d := example(t, nil)
	for i := range d.Layers {
		if d.Layers[i].To.Machine == "w-1" {
			d.Layers[i].Replace = []string{"machine.network.hostname", "ResolverConfig:nameservers[0]", "HostnameConfig:hostname"}
		}
	}
	problems, _, err := Check(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	got := problems.Error()
	if len(problems) != 3 || strings.Count(got, "is not a path the layer sets") != 2 || !strings.Contains(got, "a list element is not replaced alone") {
		t.Errorf("problems: %v", problems)
	}
}

func TestARenderNeedsItsBase(t *testing.T) {
	if _, err := Render(example(t, nil), Inputs{}); err == nil || !strings.Contains(err.Error(), "--secrets") {
		t.Errorf("a generated base without a bundle: %v", err)
	}
}

// A machine named by its UUID is kept offline and said: a hub refuses the
// UUID, since it is the whole secret input of a nodeID disk key.
func TestAUUIDStaysInTheFileAndIsSaid(t *testing.T) {
	text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}\n      role: worker\n    - name: n\n      match: {serial: SN-1}\n      role: worker\n"
	d, err := Parse([]byte(text), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	problems, warnings, err := Check(context.Background(), d)
	if err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
	if len(warnings) != 1 || warnings[0].Where != "spec.machines[0].match.uuid" || !strings.Contains(warnings[0].What, "a hub refuses a machine's UUID") {
		t.Errorf("warnings: %v", warnings)
	}
}

// A layer for every machine or for a role is judged for the machines of
// that role the cluster has, also when the file lists none of them: on
// the hub it reaches them all. Only listed workers here, and a
// KubeNodeConfig that Talos refuses on a control plane first configured
// on 1.13 is still said.
func TestALayerForAllIsJudgedForEveryRole(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{"all", "{role: controlplane}", "{role: worker}"} {
		want := "1.13 and upgraded"
		if to == "{role: worker}" {
			want = ""
		}
		text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n  layers:\n    - to: " + to + "\n      file: p.yaml\n"
		d, err := Parse([]byte(text), dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		problems, warnings, err := Check(context.Background(), d)
		if err != nil || len(problems) != 0 {
			t.Fatal(to, problems, err)
		}
		said := slices.ContainsFunc(warnings, func(w Problem) bool { return strings.Contains(w.What, "1.13 and upgraded") })
		// A condition on a machine, and said to be judged of one file:
		// never a claim about this cluster.
		for _, w := range warnings {
			if strings.Contains(w.What, "1.13 and upgraded") && (!regexp.MustCompile(`only on a (machine|control plane) first configured on Talos 1.13 and upgraded`).MatchString(w.What) ||
				!strings.Contains(w.What, "minosctl reads each file alone")) {
				t.Errorf("to: %s: the warning reads as a claim about the cluster: %s", to, w.What)
			}
		}
		if said != (want != "") {
			t.Errorf("to: %s: judged for a control plane %v: %v", to, said, warnings)
		}
	}
}

// One file alone does not say whether its removal does anything: the 1.14
// contract writes the kubelet's seccomp default as a KubeletConfig (Talos's
// config/generate), which another file may delete, and then the removal is
// taken. Offline it is a warning, for a file with such a neighbour or without.
func TestARemovalInVainIsAWarningOffline(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"remove.yaml": "machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n",
		"delete.yaml": "apiVersion: v1alpha1\nkind: KubeletConfig\n$patch: delete\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, all := range []string{"", "    - to: all\n      file: delete.yaml\n"} {
		text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n  layers:\n" + all + "    - to: {role: worker}\n      file: remove.yaml\n"
		d, err := Parse([]byte(text), dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		problems, warnings, err := Check(context.Background(), d)
		if err != nil || len(problems) != 0 {
			t.Errorf("with %q: refused: %v %v", all, problems, err)
		}
		if !slices.ContainsFunc(warnings, func(w Problem) bool { return strings.Contains(w.What, "removing this field changes nothing") }) {
			t.Errorf("with %q: nothing said: %v", all, warnings)
		}
	}
}
