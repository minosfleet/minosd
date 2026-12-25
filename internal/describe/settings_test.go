package describe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

// layered is a description of one worker, w-1, over a generated base, with
// the texts as its layers, broader first.
func layered(texts ...string) *Description {
	d := &Description{Name: "example", Endpoint: "https://10.9.0.10:6443", Base: BaseGenerated,
		Versions: Versions{Talos: "v1.14.7", Kubernetes: "v1.36.3", Contract: "v1.14"},
		Machines: []Machine{{Name: "w-1", Match: Match{Key: "hostname", Value: "w-1"}, Role: "worker"}}}
	to := []Target{{All: true}, {Role: "worker"}, {Machine: "w-1"}}
	for i, text := range texts {
		d.Layers = append(d.Layers, Layer{To: to[i], File: "layer.yaml", Text: text})
	}
	return d
}

func addresses(t *testing.T, config []byte) (out []string) {
	t.Helper()
	l, _ := docField(t, config, "ResolverConfig", "nameservers").([]any)
	for _, x := range l {
		out = append(out, x.(map[string]any)["address"].(string))
	}
	return out
}

// Over a generated base the layers are settings, as the hub keeps them: a
// narrower layer's list replaces a broader one's whole, with no `replace`,
// where Talos's patcher would append it. `replace` in the file says no
// more, and gives the same bytes.
func TestAGeneratedRenderReplacesAListAsTheHubDoes(t *testing.T) {
	b := bundle(t)
	with, err := Render(example(t, nil), Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	d := example(t, nil)
	for i := range d.Layers {
		d.Layers[i].Replace = nil
	}
	rs, err := Render(d, Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	if got := addresses(t, byName(t, rs, "w-1").Config); !slices.Equal(got, []string{"1.1.1.1"}) {
		t.Errorf("w-1 nameservers %v, want its own layer's alone", got)
	}
	for i := range rs {
		if rs[i].Digest != with[i].Digest {
			t.Errorf("%s: another configuration with `replace` than without", rs[i].Machine)
		}
	}
}

// A layer over a generated base says !replace and !remove, against a
// broader layer and against Talos's base, and is checked with them.
func TestTheSettingsTagsAreRendered(t *testing.T) {
	d := layered(
		"machine:\n  sysctls:\n    vm.a: \"1\"\n    vm.b: \"1\"\n",
		"machine:\n  sysctls: !replace\n    vm.c: \"1\"\n  features:\n    diskQuotaSupport: !remove\n",
		"machine:\n  sysctls:\n    vm.c: !remove\n    vm.d: \"1\"\n")
	problems, _, err := Check(context.Background(), d)
	if err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
	b := bundle(t)
	rs, err := Render(d, Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	r := rs[0]
	if got, _ := docField(t, r.Config, "", "machine", "sysctls").(map[string]any); len(got) != 1 || got["vm.d"] != "1" {
		t.Errorf("sysctls %v, want vm.d alone", got)
	}
	if docField(t, r.Base, "", "machine", "features", "diskQuotaSupport") == nil {
		t.Fatal("the base does not hold what the layer removes: the test shows nothing")
	}
	if got := docField(t, r.Config, "", "machine", "features", "diskQuotaSupport"); got != nil {
		t.Errorf("diskQuotaSupport %v, want it removed", got)
	}
	got, err := ApplySteps(r.Base, r.Steps)
	if err != nil || string(got) != string(r.Config) {
		t.Errorf("the patches give another configuration: %v", err)
	}
}

// What the merge cannot say, or Talos applies otherwise, is a problem of
// the machine, as the agent refuses it.
func TestLayersThatDoNotMergeAreAProblem(t *testing.T) {
	for name, c := range map[string]struct {
		texts []string
		want  string
	}{
		"a value under a removal's map":  {[]string{"machine:\n  baseRuntimeSpecOverrides:\n    process: one\n", "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      a: b\n"}, "sets a value under one a broader layer set"},
		"a fraction over a whole number": {[]string{"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      x: 1\n", "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      x: 2.5\n"}, "Talos refuses its layers applied one after another"},
		"a zero over a value": {[]string{"cluster:\n  controlPlane:\n    localAPIServerPort: 7443\n", "cluster:\n  controlPlane:\n    localAPIServerPort: 0\n"},
			"merge otherwise than Talos applies them one after another at v1alpha1 cluster.controlPlane.localAPIServerPort"},
		// A document of its own holds the host name, and the kubelet's fields.
		"a host name removed":                 {[]string{"machine:\n  network:\n    hostname: !remove\n"}, "Talos keeps what its layers remove at machine.network.hostname"},
		"a field of a document's own removed": {[]string{"machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n"}, "Talos keeps what its layers remove at machine.kubelet.defaultRuntimeSeccompProfileEnabled"},
	} {
		_, err := Render(layered(c.texts...), Inputs{Bundle: bundle(t)})
		if err == nil || !strings.Contains(err.Error(), "machine w-1") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// On the 1.13 contract Talos writes machine.install.wipe back however it is
// removed: the render still holds it.
func TestARemovalTalosWritesBackIsAProblem(t *testing.T) {
	d := layered("machine:\n  install:\n    wipe: !remove\n")
	d.Versions.Contract = "v1.13"
	if _, err := Render(d, Inputs{Bundle: bundle(t)}); err == nil || !strings.Contains(err.Error(), "Talos keeps what its layers remove at machine.install.wipe") {
		t.Errorf("the render: %v", err)
	}
}

// On the 1.13 contract the node labels of a control plane are a field Talos
// writes: the layers move them to their document, in one text or in two, and
// the machine is rendered. A layer that removes an old field Talos did not
// write, beside a broader layer's document, turns nothing off: a problem.
func TestAFieldMovedToItsDocumentIsRendered(t *testing.T) {
	const (
		labels   = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"
		noLabels = "machine:\n  nodeLabels: !remove\n"
	)
	for name, c := range map[string]struct {
		role  string
		texts []string
		want  string
	}{
		"one layer":                       {"controlplane", []string{noLabels + "---\n" + labels}, ""},
		"the broader layer removes":       {"controlplane", []string{noLabels, labels}, ""},
		"the narrower layer makes room":   {"controlplane", []string{labels, noLabels}, ""},
		"none to remove, one layer":       {"worker", []string{noLabels + "---\n" + labels}, ""},
		"none to remove, the narrower":    {"worker", []string{noLabels, labels}, ""},
		"the narrower has none to remove": {"worker", []string{labels, noLabels}, "Talos keeps what its layers remove at machine.nodeLabels"},
	} {
		d := layered(c.texts...)
		d.Versions.Contract = "v1.13"
		d.Machines[0].Role = c.role
		for i := range d.Layers {
			d.Layers[i].To, d.Layers[i].File = []Target{{Role: c.role}, {Machine: "w-1"}}[i], fmt.Sprintf("layer-%d.yaml", i)
		}
		d.Layers = append(d.Layers, Layer{To: Target{All: true}, File: "disk.yaml", Text: "machine:\n  install:\n    disk: /dev/sda\n"})
		rs, err := Render(d, Inputs{Bundle: bundle(t)})
		if c.want != "" {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v, want %q", name, err, c.want)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, _ := docField(t, rs[0].Config, "KubeNodeConfig", "labels").(map[string]any); got["tier"] != "web" {
			t.Errorf("%s: labels %v", name, got)
		}
	}
}

// A value kept on the machine is taken from its configuration in --base;
// without one, or where the machine holds none, the render says where.
func TestAKeptValueComesFromTheMachinesOwnConfiguration(t *testing.T) {
	const text = "machine:\n  registries:\n    config:\n      registry.example.com:\n        auth:\n          username: robot\n          password: !kept\n"
	d := layered(text)
	problems, _, err := Check(context.Background(), d)
	if err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
	b := bundle(t)
	render := func(dir string) ([]Rendered, error) { return Render(d, Inputs{Bundle: b, BaseDir: dir}) }
	if _, err := render(""); err == nil || !strings.Contains(err.Error(), "machine.registries.config") || !strings.Contains(err.Error(), "--base DIR") {
		t.Errorf("with no machine's configuration: %v", err)
	}
	// The machine as it runs: the same base with a password of its own.
	own := layered(strings.Replace(text, "!kept", "MARK-password", 1))
	if problems, _, err := Check(context.Background(), own); err != nil || len(problems) == 0 {
		t.Fatalf("a password in a layer is not refused: %v", err)
	} else if s := problems.Error(); strings.Contains(s, "MARK") {
		t.Fatalf("the refusal says the value: %s", s)
	}
	live, err := Render(own, Inputs{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(config []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "w-1.yaml"), config, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(live[0].Config)
	rs, err := render(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Digest != live[0].Digest {
		t.Error("the render with the kept password is not the machine's own configuration")
	}
	// Another cluster's configuration would give this machine its secret.
	write([]byte(strings.Replace(string(live[0].Config), "clusterName: example", "clusterName: other", 1)))
	if _, err := render(dir); err == nil || !strings.Contains(err.Error(), "cluster \"other\"") {
		t.Errorf("a configuration of another cluster: %v", err)
	}
	write(rs[0].Base)
	if _, err := render(dir); err == nil || !strings.Contains(err.Error(), "does not hold") || !strings.Contains(err.Error(), "machine.registries.config") {
		t.Errorf("a machine that holds no password: %v", err)
	}
}

// A kept value inside a list is the same element's of the machine's own
// list, and no other's.
func TestAValueKeptInAListIsTheSameElements(t *testing.T) {
	const (
		eth  = "      - interface: eth0\n        dhcp: true\n"
		wg   = "      - interface: wg0\n        wireguard:\n          privateKey: !kept\n          listenPort: 51820\n"
		key  = "MARKMARKMARKMARKMARKMARKMARKMARKMARKMARKMAA="
		head = "machine:\n  network:\n    interfaces:\n"
	)
	b := bundle(t)
	render := func(own string) ([]Rendered, []byte, error) {
		live, err := Render(layered(own), Inputs{Bundle: b})
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "w-1.yaml"), live[0].Config, 0o600); err != nil {
			t.Fatal(err)
		}
		rs, err := Render(layered(head+eth+wg), Inputs{Bundle: b, BaseDir: dir})
		return rs, live[0].Config, err
	}
	held := strings.Replace(wg, "!kept", key, 1)
	if rs, live, err := render(head + eth + held); err != nil || string(rs[0].Config) != string(live) {
		t.Errorf("the machine's own key: %v", err)
	}
	if _, _, err := render(head + held + eth); err == nil || !strings.Contains(err.Error(), "machine.network.interfaces") || strings.Contains(err.Error(), "MARK") {
		t.Errorf("another element at its place: %v", err)
	}
}

// A map a narrower layer empties is left empty, not away, as the agent
// configures the machine: the patches say so in a step of their own.
func TestAMapARemovalEmptiesStays(t *testing.T) {
	d := layered("machine:\n  baseRuntimeSpecOverrides:\n    process:\n      a: b\n", "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      a: !remove\n")
	rs, err := Render(d, Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := docField(t, rs[0].Config, "", "machine", "baseRuntimeSpecOverrides", "process").(map[string]any); !ok || len(got) != 0 {
		t.Errorf("process: %v, want an empty map", got)
	}
}

// `replace` on a map over a generated base replaces it whole: what a
// broader layer set there goes.
func TestReplaceOfAMapOverAGeneratedBase(t *testing.T) {
	d := layered("machine:\n  sysctls:\n    vm.a: \"1\"\n", "machine:\n  sysctls:\n    vm.b: \"1\"\n")
	d.Layers[1].Replace = []string{"machine.sysctls"}
	rs, err := Render(d, Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := docField(t, rs[0].Config, "", "machine", "sysctls").(map[string]any); len(got) != 1 || got["vm.b"] != "1" {
		t.Errorf("sysctls %v, want vm.b alone", got)
	}
}

// The identity and an image are for a render alone; beside them a secret is
// refused and a bound holds as in any layer, also in a list, where the
// settings' check looks last.
func TestNothingIsWaivedBesideAnImageOrTheIdentity(t *testing.T) {
	const (
		image    = "machine:\n  install:\n    image: ghcr.io/x/installer:v1.14.7\n"
		endpoint = "cluster:\n  controlPlane:\n    endpoint: https://10.9.0.10:6443\n"
		key      = "MARKMARKMARKMARKMARKMARKMARKMARKMARKMARKMAA="
		list     = "  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: " + key + "\n"
	)
	for _, text := range []string{image, endpoint, image + endpoint} {
		if _, refused := checkSettings(text); len(refused) != 0 {
			t.Errorf("%s\nrefused: %+v", text, refused)
		}
	}
	for name, text := range map[string]string{
		"an image":         image + list,
		"the endpoint":     endpoint + "machine:\n" + list,
		"another document": image + "---\napiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: " + key + "\n",
		"the cluster's CA": "cluster:\n  ca:\n    crt: TUFSSw==\n    key: TUFSSw==\n",
	} {
		d := layered(text)
		problems, _, err := Check(context.Background(), d)
		if err != nil || len(problems) != 1 || strings.Contains(problems.Error(), "MARK") || strings.Contains(problems.Error(), "TUFS") {
			t.Errorf("beside %s: %v %v, want the secret refused", name, problems, err)
		}
	}
	var big strings.Builder
	big.WriteString(endpoint + "machine:\n  baseRuntimeSpecOverrides:\n")
	for i := range 9 {
		big.WriteString("    m" + strconv.Itoa(i) + ":\n")
		for j := range 1900 {
			big.WriteString("      k" + strconv.Itoa(j) + ": 1\n")
		}
	}
	if _, refused := checkSettings(big.String()); len(refused) != 1 || refused[0].Part.Reason != intent.ReasonLimit {
		t.Errorf("17,100 values beside the endpoint: %+v, want the bound", refused)
	}
}

// Only a render needs the endpoint: a hub's export names none, and its
// push is taken; the check says so, and the render says where to find it.
func TestADescriptionWithoutAnEndpointIsPushedAndNotRendered(t *testing.T) {
	u := exampleUpload(t)
	for i, f := range u.Files {
		if f.Path == u.File {
			u.Files[i].Text = strings.Replace(f.Text, "  endpoint: https://10.9.0.10:6443\n", "", 1)
			if u.Files[i].Text == f.Text {
				t.Fatal("the example names no endpoint: the test shows nothing")
			}
		}
	}
	d, problems, err := CheckUpload(context.Background(), u)
	if err != nil || d == nil {
		t.Fatalf("the push: %v %v", problems, err)
	}
	_, warnings, err := Check(context.Background(), d)
	if err != nil || !slices.ContainsFunc(warnings, func(p Problem) bool { return p.Where == "spec.endpoint" }) {
		t.Errorf("the check does not say that a render needs it: %v %v", warnings, err)
	}
	if _, err := Render(d, Inputs{Bundle: bundle(t)}); err == nil || !strings.Contains(err.Error(), "set spec.endpoint") {
		t.Errorf("the render: %v", err)
	}
}

// The labels of a cluster first configured on Talos 1.13 move to their
// document once its machines run 1.14: the file keeps the contract and names
// the version. Under a version that does not know the document the file is
// refused.
func TestAFileOfAnOlderContractCarriesADocumentOfItsTalos(t *testing.T) {
	d := layered("machine:\n  install:\n    disk: /dev/sda\n  nodeLabels: !remove\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n")
	d.Versions.Contract = "v1.13"
	ps, _, err := Check(context.Background(), d)
	if err != nil || len(ps) != 0 {
		t.Fatalf("%v, %v", ps, err)
	}
	rs, err := Render(d, Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got := docField(t, rs[0].Config, "KubeNodeConfig", "labels"); fmt.Sprint(got) != "map[tier:web]" {
		t.Errorf("rendered labels %v", got)
	}
	d.Versions.Talos = "v1.13.12"
	if ps, _, err = Check(context.Background(), d); err != nil || len(ps) != 1 || !strings.Contains(ps[0].What, "Talos 1.13 does not know the document kind KubeNodeConfig") {
		t.Errorf("on Talos 1.13: %v, %v", ps, err)
	}
	// A version newer than this build knows is said, and the newest it knows
	// is checked instead.
	d.Versions.Talos = "v1.99.0"
	ps, warnings, err := Check(context.Background(), d)
	if err != nil || len(ps) != 0 {
		t.Errorf("on a version not validated for: %v, %v", ps, err)
	}
	if !slices.ContainsFunc(warnings, func(w Problem) bool {
		return w.Where == "spec.versions.talos" && strings.Contains(w.What, "v1.99.0") && strings.HasSuffix(w.What, "for Talos 1.14")
	}) {
		t.Errorf("the version is not said: %v", warnings)
	}
}
