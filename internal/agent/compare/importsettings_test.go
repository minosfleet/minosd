package compare

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// settingsCluster is a control plane and two workers of one cluster, as
// the machines hold them; the second worker carries an owner's sysctl and
// the control plane an owner's certSAN.
func settingsCluster(t *testing.T) (cp, w1, w2 []byte, secrets []string) {
	t.Helper()
	return settingsClusterWith(t, "machine:\n  certSANs: [owner.example]\n", "", "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n")
}

// settingsClusterWith is settingsCluster with each machine's own patch
// ("" for none).
func settingsClusterWith(t *testing.T, cpPatch, w1Patch, w2Patch string) (cp, w1, w2 []byte, secrets []string) {
	t.Helper()
	in, err := generate.NewInput("minosd-settings", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion,
		generate.WithInstallDisk("/dev/vda"), generate.WithInstallImage("ghcr.io/siderolabs/installer:v1.14.5"))
	if err != nil {
		t.Fatal(err)
	}
	encode := func(mt machine.Type, patch string) ([]byte, config.Provider) {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		if patch != "" {
			pt, err := configpatcher.LoadPatch([]byte(patch))
			if err != nil {
				t.Fatal(err)
			}
			out, err := configpatcher.Apply(configpatcher.WithConfig(p), []configpatcher.Patch{pt})
			if err != nil {
				t.Fatal(err)
			}
			if p, err = out.Config(); err != nil {
				t.Fatal(err)
			}
		}
		b, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		return b, p
	}
	cp, cpc := encode(machine.TypeControlPlane, cpPatch)
	w1, _ = encode(machine.TypeWorker, w1Patch)
	w2, _ = encode(machine.TypeWorker, w2Patch)
	b, err := talosbase.BundleOf(cpc)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		string(b.Certs.K8s.Key), string(b.Certs.K8sAggregator.Key), string(b.Certs.K8sServiceAccount.Key), string(b.Certs.Etcd.Key), string(b.Certs.OS.Key),
		b.Secrets.BootstrapToken, b.Secrets.SecretboxEncryptionSecret, b.Secrets.AESCBCEncryptionSecret, b.TrustdInfo.Token, b.Cluster.Secret,
	} {
		if s != "" {
			secrets = append(secrets, s, base64.StdEncoding.EncodeToString([]byte(s)))
		}
	}
	return cp, w1, w2, secrets
}

// The settings of an import: each machine read gets the difference from
// the base of one contract inferred on the control plane, the owner's
// changes in it, no secret of the cluster and no image field upgrades own.
func TestReadImportSettings(t *testing.T) {
	cp, w1, w2, secrets := settingsCluster(t)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.2", "10.0.0.1", "10.0.0.3", "10.0.0.9"}, "", nil)
	if tooLarge || len(got) != 4 {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	for _, m := range got[:3] {
		if m.Settings == "" || m.SettingsReason != "" || m.Contract == "" || len(m.Contracts) != len(talosbase.Contracts()) {
			t.Fatalf("%s: settings %q reason %q contract %q sizes %v", m.Machine, m.Settings, m.SettingsReason, m.Contract, m.Contracts)
		}
		if m.Contract != got[0].Contract {
			t.Errorf("%s: contract %s, another machine %s", m.Machine, m.Contract, got[0].Contract)
		}
		for _, s := range secrets {
			if strings.Contains(m.Settings, s) {
				t.Errorf("%s: a secret of the cluster is in the settings", m.Machine)
			}
		}
		for _, f := range []string{"siderolabs/installer", "kubelet:v", "kube-apiserver:v", "kube-proxy:v"} {
			if strings.Contains(m.Settings, f) {
				t.Errorf("%s: an image upgrades own is in the settings (%s)", m.Machine, f)
			}
		}
		if _, err := talosbase.Compile([]byte(m.Settings)); err != nil {
			t.Errorf("%s: the settings do not compile: %v", m.Machine, err)
		}
	}
	if !strings.Contains(got[1].Settings, "owner.example") || strings.Contains(got[0].Settings, "owner.example") {
		t.Errorf("the control plane's certSAN is not in its settings alone:\n%s", got[1].Settings)
	}
	if !strings.Contains(got[2].Settings, "net.core.somaxconn") || strings.Contains(got[0].Settings, "somaxconn") {
		t.Errorf("the worker's sysctl is not in its settings alone:\n%s", got[2].Settings)
	}
	if got[3].Reason == "" || got[3].Settings != "" || got[3].SettingsReason != "" {
		t.Errorf("an unread machine: %+v", got[3])
	}
}

// Without a control plane in the read there is no bundle, and no settings;
// an unknown contract gives none; a contract named is used.
func TestReadImportSettingsReasons(t *testing.T) {
	cp, w1, _, _ := settingsCluster(t)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, c := range []struct {
		machines []string
		contract string
		reason   string
		use      string
	}{
		{[]string{"10.0.0.2"}, "", linkclient.SettingsNoControlPlane, ""},
		{[]string{"10.0.0.1", "10.0.0.2"}, "1.99", linkclient.SettingsUnknownContract, ""},
		{[]string{"10.0.0.1", "10.0.0.2"}, "1.14", "", "1.14"},
		// The cluster is laid out as 1.14 makes one: 1.13's base would put
		// its secrets in the settings.
		{[]string{"10.0.0.1", "10.0.0.2"}, "1.13", linkclient.SettingsSecretInSettings, ""},
	} {
		got, _ := p.ReadImport(context.Background(), c.machines, c.contract, nil)
		for _, m := range got {
			if m.SettingsReason != c.reason || m.Contract != c.use || (c.reason != "") != (m.Settings == "") {
				t.Errorf("%v %q, %s: reason %q contract %q settings %d bytes", c.machines, c.contract, m.Machine, m.SettingsReason, m.Contract, len(m.Settings))
			}
		}
	}
}

// Settings of clusters as owners make them: discovery switched off (a
// document of the base removed whole) gives settings that remove it; a
// worker that holds another machine token than the bundle gives none for
// that worker; a registry password on the control plane and a WireGuard
// key on a worker, values Talos redacts in fields the owner writes, are
// kept on their machines (!kept) and every machine has settings that hold
// neither; a control plane whose
// text and settings together pass the bound gives none, and the read
// still goes.
func TestReadImportSettingsOfOwnersClusters(t *testing.T) {
	discoveryOff := "apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\n"
	read := func(cp, w1, w2 []byte) []linkclient.ConfigImportMachine {
		r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
		p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
		if tooLarge || len(got) != 3 {
			t.Fatalf("too large %v, %d machines", tooLarge, len(got))
		}
		return got
	}

	cp, w1, w2, _ := settingsClusterWith(t, discoveryOff, discoveryOff, discoveryOff)
	for _, m := range read(cp, w1, w2) {
		if m.SettingsReason != "" || !strings.Contains(m.Settings, "DiscoveryServiceConfig") {
			t.Errorf("discovery off, %s: reason %q settings %q", m.Machine, m.SettingsReason, m.Settings)
		}
	}

	cp, w1, w2, _ = settingsClusterWith(t, "", "", "machine:\n  token: zzzzzz.zzzzzzzzzzzzzzzz\n")
	got := read(cp, w1, w2)
	if got[0].SettingsReason != "" || got[1].SettingsReason != "" || got[2].SettingsReason != linkclient.SettingsSecretInSettings || got[2].Settings != "" {
		t.Errorf("another token on a worker: %q %q %q", got[0].SettingsReason, got[1].SettingsReason, got[2].SettingsReason)
	}

	wireguard := "machine:\n  network:\n    interfaces:\n      - interface: wg0\n        addresses: [10.9.0.2/24]\n        wireguard:\n          privateKey: yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=\n"
	cp, w1, w2, _ = settingsClusterWith(t, "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: hunter2\n", wireguard, "")
	got = read(cp, w1, w2)
	for i, m := range got {
		if m.SettingsReason != "" || strings.Contains(m.Settings, "hunter2") || strings.Contains(m.Settings, "yAnz5TF") {
			t.Errorf("owner's secrets, %s: reason %q settings %q", m.Machine, m.SettingsReason, m.Settings)
		}
		want := []string{"password: !kept", "privateKey: !kept", ""}[i]
		if want != "" && !strings.Contains(m.Settings, want) {
			t.Errorf("owner's secrets, %s: settings lack %q:\n%s", m.Machine, want, m.Settings)
		}
	}

	big := "machine:\n  files:\n    - path: /var/big\n      op: create\n      content: " + strings.Repeat("x", 600<<10) + "\n"
	cp, w1, w2, _ = settingsClusterWith(t, big, "", "")
	got = read(cp, w1, w2)
	if got[0].Text == "" || got[0].SettingsReason != linkclient.SettingsTooLarge || got[0].Settings != "" || got[1].SettingsReason != "" {
		t.Errorf("a large control plane: text %d bytes, reason %q; a worker %q", len(got[0].Text), got[0].SettingsReason, got[1].SettingsReason)
	}
}

// A cluster without a CNI of Talos's (Cilium and the like): a contract
// whose base settings cannot turn into the machine is no choice, and the
// others still are.
func TestReadImportSettingsWithoutACNI(t *testing.T) {
	none := "cluster:\n  network:\n    cni:\n      name: none\n"
	cp, w1, w2, _ := settingsClusterWith(t, none+"  allowSchedulingOnControlPlanes: true\n", none, none)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
	for _, m := range got {
		if m.SettingsReason != "" || !strings.Contains(m.Settings, "none") {
			t.Errorf("%s: reason %q settings %q", m.Machine, m.SettingsReason, m.Settings)
		}
	}
}

// What is sent must render the machine back: a text that renders another
// machine is not sent.
func TestRendersBack(t *testing.T) {
	cp, _, _, _ := settingsCluster(t)
	live, err := talosbase.Load(cp)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := talosbase.BundleOf(live)
	if err != nil {
		t.Fatal(err)
	}
	in, err := talosbase.InputsOf(live, talosbase.ContractNamed("1.14"))
	if err != nil {
		t.Fatal(err)
	}
	base, err := talosbase.Base(in, bundle, machine.TypeControlPlane)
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
	text, why := machineSettings(live, "controlplane", bundle, talosbase.ContractNamed("1.14"))
	if why != "" || !rendersBack(base, stripped, text) {
		t.Fatalf("the honest settings do not render back (%s)", why)
	}
	if rendersBack(base, stripped, strings.Replace(text, "owner.example", "other.example", 1)) {
		t.Error("a text that renders another machine renders back")
	}
}

// A text that does not render the machine back is not sent, whatever the
// other checks said.
func TestReadImportSendsOnlyWhatRendersBack(t *testing.T) {
	defer func(f func(config.Provider, config.Provider, string) bool) { renders = f }(renders)
	renders = func(config.Provider, config.Provider, string) bool { return false }
	cp, w1, w2, _ := settingsCluster(t)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
	for _, m := range got {
		if m.Settings != "" || m.SettingsReason != linkclient.SettingsNotFixpoint {
			t.Errorf("%s: settings %q, reason %q", m.Machine, m.Settings, m.SettingsReason)
		}
	}
}
