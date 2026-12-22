package apply

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/talosbase"
	"github.com/minosfleet/minosd/internal/talostest"
)

// settingsMachines are a control plane and a worker of one cluster of the
// line, each with the owner's patch on top ("" for none).
func settingsMachines(t *testing.T, line, cpPatch, wPatch string) (cp, w []byte) {
	t.Helper()
	in, err := talostest.NewInput("minosd-settings", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, contracts[line])
	if err != nil {
		t.Fatal(err)
	}
	encode := func(mt machine.Type, patch string) []byte {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		if patch == "" {
			return raw
		}
		return patched(t, raw, patch)
	}
	return encode(machine.TypeControlPlane, cpPatch), encode(machine.TypeWorker, wPatch)
}

// importedSettings is a machine's settings as the import sends them: the
// difference from the base of the line, the fields upgrades own away on
// both sides, the owner's redacted values kept.
func importedSettings(t *testing.T, line string, cpRaw, raw []byte) string {
	t.Helper()
	cp, err := talosbase.Load(cpRaw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := talosbase.BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	live, err := talosbase.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	role := machine.TypeWorker
	if live.Machine().Type().IsControlPlane() {
		role = machine.TypeControlPlane
	}
	in, err := talosbase.InputsIn(live, contracts[line], cp.K8sClusterConfig().ClusterName())
	if err != nil {
		t.Fatal(err)
	}
	base, err := talosbase.Base(in, b, role)
	if err != nil {
		t.Fatal(err)
	}
	if base, err = talosbase.Strip(base, intent.SettingsOwned); err != nil {
		t.Fatal(err)
	}
	stripped, err := talosbase.Strip(live, intent.SettingsOwned)
	if err != nil {
		t.Fatal(err)
	}
	if stripped, err = talosbase.Keep(base, stripped); err != nil {
		t.Fatal(err)
	}
	d, err := talosbase.Difference(base, stripped)
	if err != nil {
		t.Fatal(err)
	}
	if d.HoldsSecret {
		t.Fatal("the settings hold a secret")
	}
	if d.Sets, err = intent.WithoutIdentityNulls(d.Sets); err != nil {
		t.Fatal(err)
	}
	text, err := talosbase.Text(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// settingsWantOf is the want of an intent of the settings form for a
// machine, the bundle read from cpRaw.
func settingsWantOf(t *testing.T, line, common string, layers []linkclient.Layer, cpRaw, raw []byte) want {
	t.Helper()
	parts, err := compare.SettingsParts(linkclient.Intent{Settings: true, Contract: line, Patches: common, Layers: layers})
	if err != nil {
		t.Fatalf("the intent is refused: %v", err)
	}
	c, err := compare.ClusterOf(parts, cpRaw)
	if err != nil {
		t.Fatal(err)
	}
	cp, known := compare.Role(raw)
	if !known {
		t.Fatal("no role")
	}
	w, err := wantOf(parts, compare.Facts{Address: "10.0.0.9", ControlPlane: cp, RoleKnown: true}, c)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func machineLayer(text string) []linkclient.Layer {
	return []linkclient.Layer{{ID: "m", Rank: linkclient.RankMachine, Machine: "10.0.0.9", Patches: text}}
}

// The owner's patches the tests run on, per line.
var settingsOwner = map[string]string{
	"1.13": "machine:\n  certSANs: [owner.example]\n  sysctls:\n    net.core.somaxconn: \"4096\"\n  nodeLabels:\n    minosd.io/own: x\n",
	"1.14": "machine:\n  certSANs: [owner.example]\n  sysctls:\n    net.core.somaxconn: \"4096\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/own: x\n",
}

// Settings that seal a disk by another kind of key are a change, compared
// and built: an empty map names the kind (`tpm: {}`, `nodeID: {}`).
func TestBuildSettingsOfAnotherKindOfDiskKeyIsAChange(t *testing.T) {
	for name, doc := range map[string]string{
		"a volume's document": "apiVersion: v1alpha1\nkind: VolumeConfig\nname: STATE\nencryption:\n  provider: luks2\n  keys:\n    - slot: 0\n      KEY: {}\n",
		"the machine's field": "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          KEY: {}\n",
	} {
		cp, w := settingsMachines(t, "1.14", "", strings.ReplaceAll(doc, "KEY", "nodeID"))
		text := importedSettings(t, "1.14", cp, w)
		if _, why := settingsWantOf(t, "1.14", "", machineLayer(text), cp, w).build(w, tags["1.14"], nil); why != ReasonNoChange {
			t.Errorf("%s: the machine's own settings give %q", name, why)
		}
		out, why := settingsWantOf(t, "1.14", "", machineLayer(replaceOnce(t, text, "nodeID: {}", "tpm: {}")), cp, w).build(w, tags["1.14"], livelist.Words)
		if why != "" {
			t.Errorf("%s: a key by the TPM is not built: %q", name, why)
			continue
		}
		if !bytes.Contains(out, []byte("tpm: {}")) || bytes.Contains(out, []byte("nodeID: {}")) {
			t.Errorf("%s: the build does not hold the TPM's key alone", name)
		}
	}
}

// A machine's own settings, as the import sends them, build no change on
// both lines and both roles: the base with the settings is the machine
// (the fixpoint), its secrets and the images upgrades own included.
func TestBuildSettingsOfTheImportIsNoChange(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		cp, w := settingsMachines(t, line, settingsOwner[line], settingsOwner[line])
		for name, raw := range map[string][]byte{"controlplane": cp, "worker": w} {
			text := importedSettings(t, line, cp, raw)
			if !strings.Contains(text, "somaxconn") {
				t.Fatalf("%s %s: the import lacks the owner's sysctl:\n%s", line, name, text)
			}
			wt := settingsWantOf(t, line, "", machineLayer(text), cp, raw)
			if _, why := wt.build(raw, tags[line], nil); why != ReasonNoChange {
				t.Errorf("%s %s: the machine's own settings give %q, want %q", line, name, why, ReasonNoChange)
			}
		}
	}
}

// A cluster made before Talos 1.8 and upgraded since, whose owner gave every
// machine the same patch: a worker holds no cluster name, etcd's settings
// put a null at its CA there, and an authority of the owner's is accepted
// besides the cluster's. Its settings name none of the three, build no
// change, and one value more is the only change.
func TestBuildSettingsOfAnOldClusterIsNoChange(t *testing.T) {
	made, err := config.ParseContractFromVersion("v1.7.0")
	if err != nil {
		t.Fatal(err)
	}
	in, err := talostest.NewInput("minosd-settings", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, made)
	if err != nil {
		t.Fatal(err)
	}
	owner := "machine:\n  acceptedCAs:\n    - crt: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCk1JSUI=\ncluster:\n  etcd:\n    extraArgs:\n      listen-metrics-urls: http://0.0.0.0:2381\n"
	raws := map[machine.Type][]byte{}
	for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		raws[mt] = patched(t, raw, owner)
	}
	cp := raws[machine.TypeControlPlane]
	for mt, raw := range raws {
		text := importedSettings(t, "1.13", cp, raw)
		if !strings.Contains(text, "listen-metrics-urls") || strings.Contains(text, "acceptedCAs") || strings.Contains(text, "clusterName") || strings.Contains(text, "ca:") {
			t.Errorf("%s: the settings:\n%s", mt, text)
		}
		if _, why := settingsWantOf(t, "1.13", "", machineLayer(text), cp, raw).build(raw, tags["1.13"], nil); why != ReasonNoChange {
			t.Errorf("%s: the machine's own settings give %q, want %q", mt, why, ReasonNoChange)
		}
		built, why := settingsWantOf(t, "1.13", "machine:\n  sysctls:\n    vm.one: \"1\"\n", machineLayer(text), cp, raw).build(raw, tags["1.13"], nil)
		if why != "" {
			t.Errorf("%s: one value more gives %q", mt, why)
			continue
		}
		want, err := talosbase.Load(patched(t, raw, "machine:\n  sysctls:\n    vm.one: \"1\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		have, err := talosbase.Load(built)
		if err != nil {
			t.Fatal(err)
		}
		if d, err := talosbase.Equal(want, have); err != nil || len(d) != 0 {
			t.Errorf("%s: one value more changes besides it: %v %v", mt, d, err)
		}
	}
}

// The settings of control planes and workers imported together are split
// into the text, a layer of each role and a machine's own. Merged back
// they build no change on any machine, wherever it holds the documents a
// role's layer gives; and one value changed is written alone, in the
// machine's own order of documents and keys.
func TestBuildSettingsOfAnImportSplitByRoleIsNoChange(t *testing.T) {
	const (
		line     = "1.14"
		common   = "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n"
		watchdog = "---\napiVersion: v1alpha1\nkind: WatchdogTimerConfig\ndevice: /dev/watchdog0\ntimeout: 5m0s\n"
		kmsg     = "---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: far\nurl: tcp://10.0.0.1:514\n"
	)
	cp, w := settingsMachines(t, line, common+watchdog, common+kmsg)
	// The role's document second, before those of Talos's base.
	second := func(raw []byte, kind string) []byte {
		docs := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n---\n")
		i := slices.IndexFunc(docs, func(d string) bool { return strings.Contains(d, "\nkind: "+kind+"\n") })
		if i < 1 || len(docs) < 3 {
			t.Fatalf("%s is not among the machine's %d documents after the first", kind, len(docs))
		}
		d := docs[i]
		return []byte(strings.Join(slices.Insert(slices.Delete(docs, i, i+1), 1, d), "\n---\n") + "\n")
	}
	cp, w = second(cp, "WatchdogTimerConfig"), second(w, "KmsgLogConfig")
	if !bytes.Contains(cp, []byte("kind: KubeAPIServerCAConfig\n")) {
		t.Fatal("the control plane holds no KubeAPIServerCAConfig: the test shows less than it says")
	}
	own := patched(t, w, "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n")
	machines := []struct {
		id   string
		role wholeimport.Role
		raw  []byte
	}{{"cp-1", wholeimport.ControlPlane, cp}, {"cp-2", wholeimport.ControlPlane, cp}, {"w-1", wholeimport.Worker, w}, {"w-2", wholeimport.Worker, own}}
	var read []wholeimport.SettingsMachine
	for _, m := range machines {
		read = append(read, wholeimport.SettingsMachine{ID: m.id, Role: m.role, Contract: line, Settings: importedSettings(t, line, cp, m.raw)})
	}
	p, err := wholeimport.ProposeSettings(read)
	if err != nil || p.State != wholeimport.SettingsReady {
		t.Fatalf("no proposal: %q %v", p.State, err)
	}
	layersFor := func(id string, edit func(string) string) (text string, layers []linkclient.Layer) {
		for _, part := range p.Parts {
			switch tg := part.Target; tg.Kind {
			case wholeimport.All:
				text = edit(part.Text)
			case wholeimport.OfRole:
				layers = append(layers, linkclient.Layer{ID: "r-" + string(tg.Role), Rank: linkclient.RankRole, Role: string(tg.Role), Patches: edit(part.Text)})
			case wholeimport.OneMachine:
				if tg.MachineID == id {
					layers = append(layers, machineLayer(edit(part.Text))...)
				}
			}
		}
		return text, layers
	}
	if _, ls := layersFor("w-2", func(s string) string { return s }); len(ls) != 3 {
		t.Fatalf("the import is split into %d layers for w-2, want one of each role and its own", len(ls))
	}
	for _, m := range machines {
		text, layers := layersFor(m.id, func(s string) string { return s })
		if _, why := settingsWantOf(t, line, text, layers, cp, m.raw).build(m.raw, tags[line], nil); why != ReasonNoChange {
			t.Errorf("%s: the settings imported give %q, want %q", m.id, why, ReasonNoChange)
		}
		text, layers = layersFor(m.id, func(s string) string { return strings.ReplaceAll(s, `"4096"`, `"8192"`) })
		out, why := settingsWantOf(t, line, text, layers, cp, m.raw).build(m.raw, tags[line], livelist.Words)
		if why != "" {
			t.Errorf("%s: one sysctl changed is refused: %q", m.id, why)
			continue
		}
		if ch := changedKeys(t, m.raw, out); len(ch) != 1 || !strings.Contains(ch[0], "somaxconn") {
			t.Errorf("%s: the result changes %q, want the sysctl alone", m.id, ch)
		}
		if got, want := keyOrder(t, out), keyOrder(t, m.raw); !slices.Equal(got, want) {
			t.Errorf("%s: the result is not in the machine's order:\n%s\nwant:\n%s", m.id, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// A setting taken out of the settings goes back to Talos's default: the
// result lacks the owner's sysctl and changes nothing else, and built
// again is no change.
func TestBuildSettingsDeletedSettingGoesBackToTheDefault(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		cp, w := settingsMachines(t, line, settingsOwner[line], settingsOwner[line])
		for name, raw := range map[string][]byte{"controlplane": cp, "worker": w} {
			text := importedSettings(t, line, cp, raw)
			edited := dropLine(t, text, "somaxconn")
			wt := settingsWantOf(t, line, "", machineLayer(edited), cp, raw)
			out, why := wt.build(raw, tags[line], livelist.Words)
			if why != "" {
				t.Fatalf("%s %s: refused: %s\n%s", line, name, why, edited)
			}
			ch := changedKeys(t, raw, out)
			if len(ch) != 1 || !strings.Contains(ch[0], "somaxconn") {
				t.Errorf("%s %s: the result changes %q, want the sysctl alone", line, name, ch)
			}
			if bytes.Contains(out, []byte("somaxconn")) {
				t.Errorf("%s %s: the result still holds the sysctl", line, name)
			}
			if _, why := wt.build(out, tags[line], nil); why != ReasonNoChange {
				t.Errorf("%s %s: the result built again gives %q", line, name, why)
			}
		}
	}
}

// The built step of the settings form names a path the change takes back
// to Talos's base (the machine holds it, the rendering does not) only
// where the owner allows config imports, as the comparison names it; the
// owner's other paths are named either way.
func TestTheBuiltStepOfTheSettingsFormNamesAPathBackToTheDefault(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		cp, w := settingsMachines(t, line, settingsOwner[line], settingsOwner[line])
		raw := w
		text := importedSettings(t, line, cp, raw)
		edited := dropLine(t, text, "somaxconn")
		wt := settingsWantOf(t, line, "", machineLayer(edited), cp, raw)
		names := func(ps []PathName) bool {
			return slices.ContainsFunc(ps, func(p PathName) bool { return strings.Contains(p.Path, "somaxconn") })
		}
		if got := wt.touched(raw, tags[line], true); !names(got) {
			t.Errorf("%s: the step does not name the sysctl back to the default: %v", line, got)
		}
		if got := wt.touched(raw, tags[line], false); names(got) {
			t.Errorf("%s: the step names the sysctl where config imports are forbidden: %v", line, got)
		}
	}
}

// !replace of certSANs replaces the list whole, also over the list a
// broader part states: the narrower part's list is the machine's.
func TestBuildSettingsReplacesCertSANs(t *testing.T) {
	cp, _ := settingsMachines(t, "1.14", settingsOwner["1.14"], "")
	sans := func(out []byte) []string {
		p, err := talosbase.Load(out)
		if err != nil {
			t.Fatal(err)
		}
		return p.Machine().Security().CertSANs()
	}
	if got := sans(cp); len(got) != 1 || got[0] != "owner.example" {
		t.Fatalf("the machine's certSANs: %q", got)
	}
	rest := "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/own: x\n"
	common := "machine:\n  certSANs: !replace [common.example]\n"
	role := []linkclient.Layer{{ID: "cp", Rank: linkclient.RankRole, Role: "controlplane", Patches: "machine:\n  certSANs: !replace [role.example]\n"}, machineLayer(rest)[0]}
	wt := settingsWantOf(t, "1.14", common, role, cp, cp)
	out, why := wt.build(cp, tags["1.14"], livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if got := sans(out); len(got) != 1 || got[0] != "role.example" {
		t.Errorf("certSANs %q, want the role layer's list alone", got)
	}
	for _, k := range changedKeys(t, cp, out) {
		if !strings.Contains(k, "certSANs") {
			t.Errorf("the result also changes %q", k)
		}
	}
}

// A value Talos redacts that the owner wrote, written !kept, is the
// machine's in the result: the change of another setting keeps it.
func TestBuildSettingsKeepsAKeptValue(t *testing.T) {
	registry := "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n          password: hunter2\n"
	cp, _ := settingsMachines(t, "1.14", settingsOwner["1.14"]+"---\n"+registry, "")
	text := importedSettings(t, "1.14", cp, cp)
	if !strings.Contains(text, "password: !kept") || strings.Contains(text, "hunter2") {
		t.Fatalf("the import does not keep the password:\n%s", text)
	}
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	wt := settingsWantOf(t, "1.14", "", machineLayer(edited), cp, cp)
	out, why := wt.build(cp, tags["1.14"], livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if !bytes.Contains(out, []byte("password: hunter2")) {
		t.Errorf("the result lost the machine's password")
	}
	ch := changedKeys(t, cp, out)
	if len(ch) != 1 || !strings.Contains(ch[0], "minosd.io/own") {
		t.Errorf("the result changes %q, want the label alone", ch)
	}
}

// SideroLink's address, whose token alone Talos redacts, is kept whole: the
// machine's own settings are no change, and a change of another setting
// leaves the address as the machine holds it.
func TestBuildSettingsKeepsTheLinksAddress(t *testing.T) {
	const address = "https://link.example/?jointoken=not-a-real-one"
	cp, _ := settingsMachines(t, "1.14", settingsOwner["1.14"]+"---\napiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: "+address+"\n", "")
	text := importedSettings(t, "1.14", cp, cp)
	if !strings.Contains(text, "apiUrl: !kept") {
		t.Fatalf("the import does not keep the address:\n%s", text)
	}
	if _, why := settingsWantOf(t, "1.14", "", machineLayer(text), cp, cp).build(cp, tags["1.14"], nil); why != ReasonNoChange {
		t.Errorf("the machine's own settings give %q", why)
	}
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	out, why := settingsWantOf(t, "1.14", "", machineLayer(edited), cp, cp).build(cp, tags["1.14"], livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if !bytes.Contains(out, []byte("apiUrl: "+address+"\n")) {
		t.Error("the result lost the machine's address")
	}
	if ch := changedKeys(t, cp, out); len(ch) != 1 || !strings.Contains(ch[0], "minosd.io/own") {
		t.Errorf("the result changes %q, want the label alone", ch)
	}
}

// The images upgrades own, and the installer's image of 1.14's own
// document, are the machine's in the result, whatever the base of the
// contract says.
func TestBuildSettingsTakesTheImagesUpgradesOwnFromTheMachine(t *testing.T) {
	const old = "registry.k8s.io/kube-apiserver:v1.30.0"
	cp, _ := settingsMachines(t, "1.13", settingsOwner["1.13"]+"---\ncluster:\n  apiServer:\n    image: "+old+"\n", "")
	text := importedSettings(t, "1.13", cp, cp)
	if strings.Contains(text, "kube-apiserver") {
		t.Fatalf("the import holds the API server's image:\n%s", text)
	}
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	wt := settingsWantOf(t, "1.13", "", machineLayer(edited), cp, cp)
	out, why := wt.build(cp, tags["1.13"], livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if !bytes.Contains(out, []byte(old)) {
		t.Errorf("the result does not run the machine's API server image")
	}
	ch := changedKeys(t, cp, out)
	if len(ch) != 1 || !strings.Contains(ch[0], "minosd.io/own") {
		t.Errorf("the result changes %q, want the label alone", ch)
	}
}

// The installer's image in 1.14's UnattendedInstallConfig is the
// machine's: the base of the contract holds another, and the settings
// never carry it.
func TestBuildSettingsKeepsTheInstallerImageOfItsOwnDocument(t *testing.T) {
	const image = "ghcr.io/siderolabs/installer:v1.14.1"
	doc := "apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: " + image + "\n"
	cp, w := settingsMachines(t, "1.14", settingsOwner["1.14"]+"---\n"+doc, settingsOwner["1.14"]+"---\n"+doc)
	for name, raw := range map[string][]byte{"controlplane": cp, "worker": w} {
		text := importedSettings(t, "1.14", cp, raw)
		if strings.Contains(text, "siderolabs/installer") {
			t.Fatalf("%s: the import holds the installer's image:\n%s", name, text)
		}
		wt := settingsWantOf(t, "1.14", "", machineLayer(text), cp, raw)
		if _, why := wt.build(raw, tags["1.14"], nil); why != ReasonNoChange {
			t.Errorf("%s: the machine's own settings give %q, want %q", name, why, ReasonNoChange)
		}
		edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
		wt = settingsWantOf(t, "1.14", "", machineLayer(edited), cp, raw)
		out, why := wt.build(raw, tags["1.14"], livelist.Words)
		if why != "" {
			t.Fatalf("%s: refused: %s", name, why)
		}
		if !bytes.Contains(out, []byte(image)) {
			t.Errorf("%s: the result does not keep the machine's installer image", name)
		}
		if ch := changedKeys(t, raw, out); len(ch) != 1 || !strings.Contains(ch[0], "minosd.io/own") {
			t.Errorf("%s: the result changes %q, want the label alone", name, ch)
		}
	}
	// A machine without the installer's image keeps none: the base's is
	// not put in its place.
	none := patched(t, w, "apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image:\n    $patch: delete\n")
	if bytes.Contains(none, []byte("siderolabs/installer")) {
		t.Fatalf("the image is still there:\n%s", none)
	}
	text := importedSettings(t, "1.14", cp, none)
	wt := settingsWantOf(t, "1.14", "", machineLayer(text), cp, none)
	if _, why := wt.build(none, tags["1.14"], nil); why != ReasonNoChange {
		t.Errorf("a machine without the installer's image: %q, want %q", why, ReasonNoChange)
	}
}

// A settings text that sets a cluster secret is refused before anything
// is built: the agent's own check of each part.
func TestSettingsPartsRefuseASecret(t *testing.T) {
	for _, text := range []string{
		"cluster:\n  token: abcdef.0123456789abcdef\n",
		"machine:\n  token: abcdef.0123456789abcdef\n",
	} {
		if _, err := compare.SettingsParts(linkclient.Intent{Settings: true, Contract: "1.14", Layers: machineLayer(text)}); err == nil {
			t.Errorf("a secret in the settings is taken: %q", text)
		}
	}
}

// A control plane whose secrets are not the bundle the base is made from
// keeps its own: the result never holds another cluster's secret, and
// changes none of the machine's.
func TestBuildSettingsNeverWritesAnotherBundlesSecret(t *testing.T) {
	cp, _ := settingsMachines(t, "1.14", settingsOwner["1.14"], "")
	other, _ := settingsMachines(t, "1.14", "", "")
	text := importedSettings(t, "1.14", cp, cp)
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	wt := settingsWantOf(t, "1.14", "", machineLayer(edited), other, cp)
	out, why := wt.build(cp, tags["1.14"], livelist.Words)
	if why != "" {
		t.Fatalf("the build is refused (%s): the test would prove nothing", why)
	}
	ob, err := talosbase.Load(other)
	if err != nil {
		t.Fatal(err)
	}
	b, err := talosbase.BundleOf(ob)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{b.Secrets.BootstrapToken, b.TrustdInfo.Token, b.Cluster.Secret, b.Secrets.SecretboxEncryptionSecret} {
		if s != "" && bytes.Contains(out, []byte(s)) {
			t.Errorf("the result holds the other bundle's secret")
		}
	}
	for _, k := range changedKeys(t, cp, out) {
		if !strings.Contains(k, "minosd.io/own") {
			t.Errorf("the result also changes %q", k)
		}
	}
}

// A value the settings keep where the machine holds none cannot be kept:
// the machine is refused, never given a value made up or left out.
func TestBuildSettingsRefusesAKeptValueTheMachineLacks(t *testing.T) {
	cp, _ := settingsMachines(t, "1.14", settingsOwner["1.14"], "")
	text := importedSettings(t, "1.14", cp, cp)
	kept := strings.Replace(text, "machine:\n", "machine:\n    registries:\n        config:\n            r.example:\n                auth:\n                    password: !kept\n", 1)
	if !strings.Contains(kept, "password: !kept") {
		t.Fatalf("the text:\n%s", kept)
	}
	wt := settingsWantOf(t, "1.14", "", machineLayer(kept), cp, cp)
	if _, why := wt.build(cp, tags["1.14"], livelist.Words); why != ReasonNotJudged {
		t.Errorf("a kept value the machine lacks: %q, want %q", why, ReasonNotJudged)
	}
}

// settingsShown is the digest of the differences a machine of raw holds
// from its rendering of an intent of the settings form: what a request is
// judged on.
func settingsShown(t *testing.T, parts []compare.Part, cpRaw []byte, addr string, controlPlane bool, raw []byte) string {
	t.Helper()
	c, err := compare.ClusterOf(parts, cpRaw)
	if err != nil {
		t.Fatal(err)
	}
	w, err := wantOf(parts, compare.Facts{Address: addr, ControlPlane: controlPlane, RoleKnown: true}, c)
	if err != nil {
		t.Fatal(err)
	}
	r, why := w.rendering(raw)
	if why != "" {
		t.Fatalf("no rendering for %s: %s", addr, why)
	}
	diffs, err := wholeDifferences(raw, *r)
	if err != nil {
		t.Fatal(err)
	}
	var named []intent.Shown
	for _, d := range diffs {
		named = append(named, intent.Shown{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Layer: d.Layer})
	}
	return intent.ShownDigest(named)
}

// An intent of the settings form, the import of the cluster's machines as
// role layers with one value changed for the workers, is applied as one of
// the whole form is: bound to what it was judged on, each worker changes
// the one value, and the control plane, which it reaches unchanged, is no
// change. A cluster without a control plane gives no bundle: no machine is
// changed.
func TestASettingsIntentIsApplied(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker", "worker")
	cpRaw, wRaw := settingsMachines(t, "1.14", settingsOwner["1.14"], settingsOwner["1.14"])
	for _, n := range c.nodes {
		raw := wRaw
		if n.cp {
			raw = cpRaw
		}
		n.active, n.stored = raw, raw
		n.other = patched(t, raw, "machine:\n  nodeAnnotations:\n    by-another: \"1\"\n")
	}
	workers := replaceOnce(t, importedSettings(t, "1.14", cpRaw, wRaw), "net.core.somaxconn: \"4096\"", "net.core.somaxconn: \"1024\"")
	in := linkclient.Intent{Settings: true, Contract: "1.14", Version: 3, Digest: "sha256:" + strings.Repeat("0", 64), Layers: []linkclient.Layer{
		{ID: "cps", Rank: linkclient.RankRole, Role: "controlplane", Patches: importedSettings(t, "1.14", cpRaw, cpRaw)},
		{ID: "workers", Rank: linkclient.RankRole, Role: "worker", Patches: workers},
	}}
	parts, err := compare.SettingsParts(in)
	if err != nil {
		t.Fatal(err)
	}
	shown := map[string]string{}
	for _, n := range c.nodes {
		shown[n.addr] = settingsShown(t, parts, cpRaw, n.addr, n.cp, n.stored)
	}
	e := c.engineWith(t, &events{}, long)
	r := e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words}, nil)
	if got := hosts(c, r, Confirmed, ""); len(got) != 0 {
		t.Fatalf("confirmed without what the request was judged on: %v", got)
	}
	r = e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words, Shown: shown}, nil)
	if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-b", "worker-c"}) {
		t.Fatalf("confirmed: %v; the rollout: %v", got, outcome(c, r))
	}
	if got := hosts(c, r, Refused, ReasonNoChange); !slices.Equal(got, []string{"cp-a"}) {
		t.Errorf("no change: %v; the rollout: %v", got, outcome(c, r))
	}
	for _, h := range []string{"worker-b", "worker-c"} {
		n := c.byHost(h)
		ch := changedKeys(t, wRaw, n.stored)
		if len(ch) != 1 || !strings.Contains(ch[0], "somaxconn") {
			t.Errorf("%s: the apply changed %q, want the one sysctl", h, ch)
		}
	}
	if !bytes.Equal(c.byHost("cp-a").stored, cpRaw) {
		t.Error("the control plane was changed")
	}

	w := newCluster(t, "1.14", "worker", "worker")
	for _, n := range w.nodes {
		n.active, n.stored = wRaw, wRaw
	}
	r = w.engineWith(t, &events{}, long).RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words, Shown: shown}, nil)
	if got := hosts(w, r, Confirmed, ""); len(got) != 0 {
		t.Errorf("confirmed without a control plane: %v", got)
	}
	if got := hosts(w, r, Refused, ReasonNotJudged); len(got) != 1 {
		t.Errorf("without a control plane: %v", outcome(w, r))
	}
	for _, n := range w.nodes {
		if !bytes.Equal(n.stored, wRaw) {
			t.Errorf("%s changed without a control plane", n.hostname)
		}
	}
}

// wgLink is a WireGuard link of the settings or of a machine: its private
// key kept (the settings) or the one given (a machine).
func wgLink(key string) string {
	if key == "" {
		key = "!kept"
	}
	return "machine:\n  network:\n    interfaces: !replace\n      - interface: wg0\n        wireguard:\n          privateKey: " + key + "\n          listenPort: 51820\n"
}

// A value kept inside a list element is the machine's only when the
// machine holds that element with a value there: a machine without the
// link, or with another link, is refused, never given the link without
// its key; a machine with the link keeps its own key.
func TestBuildSettingsRefusesAKeptValueInAListTheMachineLacks(t *testing.T) {
	cp, w := settingsMachines(t, "1.14", "", "")
	_, held := settingsMachines(t, "1.14", "", strings.Replace(wgLink(wgKey(3)), " !replace", "", 1))
	for name, raw := range map[string][]byte{"no link": w, "another link": patched(t, w, "machine:\n  network:\n    interfaces:\n      - interface: eth9\n        mtu: 1400\n")} {
		wt := settingsWantOf(t, "1.14", "", machineLayer(wgLink("")), cp, raw)
		if out, why := wt.build(raw, tags["1.14"], livelist.Words); why != ReasonNotJudged {
			t.Errorf("%s: %q, want %q; the result holds the link: %v", name, why, ReasonNotJudged, bytes.Contains(out, []byte("wg0")))
		}
	}
	// The machine's link at another index than the settings' is not
	// theirs: refused, never built with the key left out.
	second := strings.Replace(wgLink(""), "      - interface: wg0", "      - interface: eth9\n        mtu: 1400\n      - interface: wg0", 1)
	if _, why := settingsWantOf(t, "1.14", "", machineLayer(second), cp, held).build(held, tags["1.14"], livelist.Words); why != ReasonNotJudged {
		t.Errorf("the link at another index: %q, want %q", why, ReasonNotJudged)
	}
	wt := settingsWantOf(t, "1.14", "", machineLayer(wgLink("")), cp, held)
	out, why := wt.build(held, tags["1.14"], livelist.Words)
	if why != "" && why != ReasonNoChange {
		t.Fatalf("the machine that holds the link: %q", why)
	}
	if why == "" {
		for _, k := range changedKeys(t, held, out) {
			if strings.Contains(k, "privateKey") {
				t.Errorf("the link's key changed: %q", k)
			}
		}
	}
}

// What a run held ends with it: the targets of a layer that names its
// machine by keys carry each machine's want, and a want of the settings
// form the cluster's secrets bundle.
func TestASettingsRunHoldsNothingAfterItEnds(t *testing.T) {
	resetSerials(t)
	c := newCluster(t, "1.14", "cp", "worker", "worker")
	cpRaw, wRaw := settingsMachines(t, "1.14", settingsOwner["1.14"], settingsOwner["1.14"])
	for _, n := range c.nodes {
		raw := wRaw
		if n.cp {
			raw = cpRaw
		}
		n.active, n.stored = raw, raw
	}
	b := c.byHost("worker-b")
	keys := machinekeys.Keys{Hostname: "worker-b"}
	in := linkclient.Intent{Settings: true, Contract: "1.14", Version: 3, Digest: "sha256:" + strings.Repeat("0", 64), Layers: []linkclient.Layer{
		{ID: "ly-k", Rank: linkclient.RankMachine, Match: &keys, Machine: b.addr, Patches: importedSettings(t, "1.14", cpRaw, wRaw)},
	}}
	parts, err := compare.SettingsParts(in)
	if err != nil {
		t.Fatal(err)
	}
	e := c.engineWith(t, &events{}, long)
	e.RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words}, nil)
	if e.keyedTargets != nil || e.keyedParts != nil || e.keyed != nil {
		t.Errorf("the run's keyed targets outlive it: %d targets, %d parts", len(e.keyedTargets), len(e.keyedParts))
	}
}

// A machine whose configuration ends with a document marker (an empty
// document, which Talos skips) is built as the same one without it.
func TestBuildSettingsTakesAConfigurationThatEndsWithAMarker(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		cp, w := settingsMachines(t, line, settingsOwner[line], settingsOwner[line])
		edited := strings.Replace(importedSettings(t, line, cp, w), "4096", "8192", 1)
		wt := settingsWantOf(t, line, "", machineLayer(edited), cp, w)
		plain, why := wt.build(w, tags[line], livelist.Words)
		if why != "" {
			t.Fatalf("%s: refused: %s", line, why)
		}
		marked, why := wt.build(append(bytes.Clone(w), "---\n"...), tags[line], livelist.Words)
		if why != "" || !bytes.Equal(marked, plain) {
			t.Errorf("%s: with a marker at its end: refused %q, the same result: %v", line, why, bytes.Equal(marked, plain))
		}
	}
}

// An image upgrades own that the machine's text writes as an alias stays
// what the machine runs: the value is written out in the result.
func TestBuildSettingsKeepsAnImageWrittenAsAnAlias(t *testing.T) {
	cp, w := settingsMachines(t, "1.13", settingsOwner["1.13"], settingsOwner["1.13"])
	img, err := ImageOf(w, ImageKubelet)
	if err != nil || img == "" {
		t.Fatalf("no kubelet image: %v", err)
	}
	raw := []byte(strings.Replace(string(w), "    kubelet:\n        image: "+img+"\n",
		"    nodeAnnotations:\n        own/image: &img "+img+"\n    kubelet:\n        image: *img\n", 1))
	if bytes.Equal(raw, w) {
		t.Fatal("the alias was not written")
	}
	edited := strings.Replace(importedSettings(t, "1.13", cp, raw), "4096", "8192", 1)
	out, why := settingsWantOf(t, "1.13", "", machineLayer(edited), cp, raw).build(raw, tags["1.13"], livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if got, err := ImageOf(out, ImageKubelet); err != nil || got != img {
		t.Errorf("the kubelet's image went from %q to %q (%v)", img, got, err)
	}
}
