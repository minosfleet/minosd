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

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
	"github.com/minosfleet/minosd/internal/talostest"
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
	in, err := generate.NewInput("minosd-settings", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest),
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
		{[]string{"10.0.0.1", "10.0.0.2"}, "1.13", linkclient.SettingsNoCleanContract, ""},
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
	text, why := machineSettings(live, "controlplane", "", bundle, talosbase.ContractNamed("1.14"))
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

// madeCluster is a control plane and two workers made with the contract of
// a Talos version of any age, as a cluster upgraded since then holds them,
// every machine with the same patch of the owner's.
func madeCluster(t *testing.T, made, patch string) [][]byte {
	t.Helper()
	c, err := config.ParseContractFromVersion(made)
	if err != nil {
		t.Fatal(err)
	}
	in, err := talostest.NewInput("minosd-old", "https://10.255.0.1:6443", talostest.Kubernetes, c)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		if patch != "" {
			pt, err := configpatcher.LoadPatch([]byte(patch))
			if err != nil {
				t.Fatal(err)
			}
			o, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{pt})
			if err != nil {
				t.Fatal(err)
			}
			if raw, err = o.Bytes(); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, raw)
	}
	return out
}

// A contract asked for by name that lays the cluster's secrets out
// another way is refused for the contract, and the closest one is not.
func TestImportSettingsOfANamedContract(t *testing.T) {
	p := settingsPass(madeCluster(t, "v1.10.0", ""), "v1.14.5")
	for contract, reason := range map[string]string{"1.14": linkclient.SettingsNoCleanContract, "1.13": ""} {
		read, _ := p.ReadImport(context.Background(), settingsAddrs, contract, nil)
		for _, m := range read {
			if m.SettingsReason != reason {
				t.Errorf("%s asked, %s: reason %q, not %q", contract, m.Role, m.SettingsReason, reason)
			}
		}
	}
}

// otherAuthority is the certificate of another cluster's authority, as a
// machine's text holds one.
func otherAuthority(t *testing.T) string {
	t.Helper()
	p, err := talosbase.Load(madeCluster(t, "v1.13.0", "")[0])
	if err != nil {
		t.Fatal(err)
	}
	b, err := talosbase.BundleOf(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b.Certs.K8s.Crt)
}

// An authority accepted besides the cluster's own, in each place of the old
// form, is no setting and is no reason to refuse the machine.
func TestImportSettingsWithAcceptedAuthorities(t *testing.T) {
	crt := base64.StdEncoding.EncodeToString([]byte(otherAuthority(t)))
	for _, at := range []string{"machine", "cluster"} {
		p := settingsPass(madeCluster(t, "v1.13.0", at+":\n  acceptedCAs:\n    - crt: "+crt+"\n"), "v1.14.5")
		read, _ := p.ReadImport(context.Background(), settingsAddrs, "", nil)
		for _, m := range read {
			if m.SettingsReason != "" || strings.Contains(m.Settings, "acceptedCAs") {
				t.Errorf("%s.acceptedCAs, %s: reason %q, settings:\n%s", at, m.Role, m.SettingsReason, m.Settings)
			}
		}
	}
}

// A worker that trusts another cluster's Kubernetes authority gets no
// settings, in the form of 1.14 (its document KubeAPIServerCAConfig) as in
// the older one (cluster.ca).
func TestImportSettingsRefusesAnotherAPIServersAuthority(t *testing.T) {
	for _, made := range []string{"v1.13.0", "v1.14.0"} {
		machines, others := madeCluster(t, made, ""), madeCluster(t, made, "")
		own, other := apiServerCA(t, made, machines[1]), apiServerCA(t, made, others[1])
		swapped := strings.Replace(string(machines[1]), own, other, 1)
		if own == other || swapped == string(machines[1]) {
			t.Fatalf("%s: the authority was not swapped", made)
		}
		machines[1] = []byte(swapped)
		read, _ := settingsPass(machines, "v1.14.5").ReadImport(context.Background(), settingsAddrs, "", nil)
		if len(read) != 3 || read[1].SettingsReason == "" || read[1].Settings != "" || read[2].SettingsReason != "" {
			t.Errorf("%s: %q for the worker of another authority, %q for its neighbour", made, read[1].SettingsReason, read[2].SettingsReason)
		}
	}
}

// apiServerCA is the text a worker's configuration names its Kubernetes
// authority by.
func apiServerCA(t *testing.T, made string, worker []byte) string {
	t.Helper()
	text := string(worker)
	if made == "v1.14.0" {
		for _, d := range strings.Split(text, "\n---\n") {
			if strings.Contains(d, "kind: KubeAPIServerCAConfig\n") {
				return d
			}
		}
		t.Fatal("no KubeAPIServerCAConfig on the worker")
	}
	_, cluster, _ := strings.Cut(text, "\ncluster:\n")
	_, ca, ok := strings.Cut(cluster, "    ca:\n        crt: ")
	if !ok {
		t.Fatal("no cluster.ca on the worker")
	}
	crt, _, _ := strings.Cut(ca, "\n")
	return crt
}

// Every machine of a cluster gives settings that compare equal with it,
// whatever Talos version it was made with and with the patches owners give
// to all machines alike: a worker made before Talos 1.8 holds no cluster
// name; etcd's settings on a worker put a null at its CA; an authority of
// the owner's is accepted besides the cluster's.
func TestImportSettingsOfClustersOfAnyAge(t *testing.T) {
	for patch, holds := range map[string]string{
		"": "",
		"cluster:\n  etcd:\n    extraArgs:\n      listen-metrics-urls: http://0.0.0.0:2381\n  apiServer:\n    certSANs: [a.example]\n":       "listen-metrics-urls",
		"machine:\n  acceptedCAs:\n    - crt: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCk1JSUI=\n  sysctls:\n    vm.one: \"1\"\n":                 "vm.one",
		"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n          password: hunter2hunter2\n": "password: !kept",
	} {
		for _, made := range []string{"v1.2.0", "v1.5.0", "v1.7.0", "v1.8.0", "v1.10.0", "v1.12.0", "v1.13.0", "v1.14.0"} {
			machines := madeCluster(t, made, patch)
			p := settingsPass(machines, "v1.14.5")
			read, _ := p.ReadImport(context.Background(), settingsAddrs, "", nil)
			if len(read) != 3 {
				t.Fatalf("%s: %d machines", made, len(read))
			}
			var texts []string
			for _, m := range read {
				if m.SettingsReason != "" || !strings.Contains(m.Settings, holds) || strings.Contains(m.Settings, "acceptedCAs") {
					t.Errorf("%s with %q, %s: reason %q, settings:\n%s", made, patch, m.Role, m.SettingsReason, m.Settings)
				}
				texts = append(texts, m.Settings)
			}
			if t.Failed() {
				continue
			}
			for _, rep := range p.Compare(context.Background(), settingsIntent(read[0].Contract, "", texts), settingsAddrs) {
				if rep.NotCompared || len(rep.Paths) != 0 || rep.Unnamed != 0 {
					t.Errorf("%s with %q: %s differs from its own settings: %+v", made, patch, rep.Machine, rep)
				}
			}
		}
	}
}

// A machine that already holds a document of the owner's under a name kept
// for the agent (here a volume of Talos 1.13's kind) gives no settings, with
// its own reason: the settings could never be saved, and the document is
// not left out unsaid. The other machines of the read keep theirs.
func TestImportSettingsOfAMachineWithAnAgentsName(t *testing.T) {
	volume := "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent-data\nvolumeType: directory\n"
	cp, w1, w2, _ := settingsClusterWith(t, "machine:\n  certSANs: [owner.example]\n", "", volume)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
	if len(got) != 3 {
		t.Fatalf("%d machines", len(got))
	}
	for _, m := range got[:2] {
		if m.Settings == "" || m.SettingsReason != "" {
			t.Errorf("%s: settings %q, reason %q", m.Machine, m.Settings, m.SettingsReason)
		}
	}
	if m := got[2]; m.SettingsReason != linkclient.SettingsAgentDocument || m.Settings != "" || m.Contract != "" || m.Reason != "" {
		t.Errorf("the machine with the volume: %+v", m)
	}
}
