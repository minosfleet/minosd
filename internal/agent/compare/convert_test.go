package compare

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/talosbase"
)

const importedDescription = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata: {name: minosd-settings}
spec:
  base: imported
  versions: {talos: v1.14.5, kubernetes: v1.36.3, contract: v1.14}
  machines:
    - {name: cp-1, match: {hostname: cp-1}, role: controlplane}
    - {name: w-1, match: {hostname: w-1}, role: worker, groups: [disks]}
    - {name: w-2, match: {hostname: w-2}, role: worker, groups: [disks]}
  layers:
    - to: all
      file: all.yaml
    - to: {role: worker}
      file: workers.yaml
    - to: {group: disks}
      file: disks.yaml
    - to: {machine: w-2}
      file: w-2.yaml
`

var importedLayers = map[string]string{
	"all.yaml":     "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n  registries:\n    mirrors:\n      docker.io:\n        endpoints: [https://mirror.example]\n---\napiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: 10.9.0.2\n",
	"workers.yaml": "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: work\n",
	"disks.yaml":   "machine:\n  sysfs:\n    devices.system.cpu.cpu0.cpufreq.scaling_governor: performance\n",
	"w-2.yaml":     "machine:\n  sysctls:\n    vm.max_map_count: \"524288\"\n    net.core.somaxconn: \"1024\"\n",
}

// A description over an imported base, converted, renders what it gave,
// machine by machine: its render is what the machines run, the agent's
// read of them is proposed as settings, written as description files over
// a generated base and rendered again. The image fields upgrades own are
// left out of both.
func TestAConvertedDescriptionRendersWhatTheOldOneGave(t *testing.T) {
	cp, w1, w2, _ := settingsCluster(t)
	was, now := t.TempDir(), t.TempDir()
	files := map[string][]byte{"cp-1.yaml": cp, "w-1.yaml": w1, "w-2.yaml": w2}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(was, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old, err := describe.ParseWith([]byte(importedDescription), func(n string) ([]byte, error) { return []byte(importedLayers[n]), nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	gave, err := describe.Render(old, describe.Inputs{BaseDir: was})
	if err != nil {
		t.Fatal(err)
	}
	addresses := map[string]string{"cp-1": "10.0.0.1", "w-1": "10.0.0.2", "w-2": "10.0.0.3"}
	r := &reader{configs: map[string][]byte{}}
	runs := map[string][]byte{}
	for _, m := range gave {
		r.configs[addresses[m.Machine]], runs[m.Machine] = m.Config, m.Config
		if err := os.WriteFile(filepath.Join(now, m.Machine+".yaml"), m.Config, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(runs) != 3 || !strings.Contains(string(runs["w-2"]), "524288") {
		t.Fatalf("the old description's render: %d machines", len(runs))
	}

	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	read, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
	var reading intentview.ImportReading
	var machines []server.Machine
	kubelet := "v1.36.3"
	for _, m := range read {
		if m.SettingsReason != "" || m.Reason != "" {
			t.Fatalf("%s: %q %q", m.Machine, m.Reason, m.SettingsReason)
		}
		host := ""
		for n, a := range addresses {
			if a == m.Machine {
				host = n
			}
		}
		reading.Machines = append(reading.Machines, intentview.ImportMachine{ID: "id-" + host, Role: m.Role, Text: m.Text, Settings: m.Settings, Contract: m.Contract})
		machines = append(machines, server.Machine{Id: "id-" + host, Hostname: host, Role: server.MachineRole(m.Role), Addresses: []string{m.Machine},
			Versions: server.MachineVersions{Talos: "v1.14.5", Kubelet: &kubelet}})
	}
	prop, _, err := intentview.ProposeSettingsImport("ci-1", "cl-1", time.Now(), reading)
	if err != nil {
		t.Fatal(err)
	}
	if prop.Check.Unchanged != 3 {
		t.Errorf("the proposal's own check: %+v", prop.Check)
	}
	ex, err := intentview.ExportOfImport("minosd-settings", prop, 4, machines)
	if err != nil || len(ex.Omitted) != 0 {
		t.Fatalf("the files: %v %+v", err, ex.Omitted)
	}
	texts := map[string]string{}
	for _, f := range ex.Files {
		texts[f.Path] = *f.Text
	}
	converted, err := describe.ParseWith([]byte(texts[intentview.ExportFile]), func(n string) ([]byte, error) { return []byte(texts[n]), nil }, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, texts[intentview.ExportFile])
	}
	if converted.Base != describe.BaseGenerated {
		t.Errorf("the base is %q", converted.Base)
	}
	problems, _, err := describe.Check(context.Background(), converted)
	if err != nil || len(problems) != 0 {
		t.Fatalf("a push would refuse the files: %v %v", err, problems)
	}
	converted.Endpoint = "https://10.255.0.1:6443"
	live, err := configloader.NewFromBytes(cp)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := talosbase.BundleOf(live)
	if err != nil {
		t.Fatal(err)
	}
	gives, err := describe.Render(converted, describe.Inputs{Bundle: bundle, BaseDir: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(gives) != 3 {
		t.Fatalf("%d machines rendered", len(gives))
	}
	for _, m := range gives {
		a, err := configloader.NewFromBytes(m.Config)
		if err != nil {
			t.Fatal(err)
		}
		b, err := configloader.NewFromBytes(runs[m.Machine])
		if err != nil {
			t.Fatalf("%s: the old render: %v", m.Machine, err)
		}
		if a, err = talosbase.Strip(a, intent.SettingsOwned); err != nil {
			t.Fatal(err)
		}
		if b, err = talosbase.Strip(b, intent.SettingsOwned); err != nil {
			t.Fatal(err)
		}
		diff, err := talosbase.Equal(a, b)
		if err != nil || len(diff) != 0 {
			t.Errorf("%s: %v differs from what the old description gave: %v", m.Machine, err, diff)
		}
	}
}
