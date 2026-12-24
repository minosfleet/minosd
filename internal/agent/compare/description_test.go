package compare

import (
	"context"
	"io"
	"log/slog"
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

// The export of an import is a description that renders each machine as it
// is: the agent's read of three machines is proposed as settings, written
// as description files over a generated base and rendered. The image fields
// upgrades own are left out of both.
func TestADescriptionOfAnImportRendersTheMachines(t *testing.T) {
	const common = "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n  registries:\n    mirrors:\n      docker.io:\n        endpoints: [https://mirror.example]\n---\napiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: 10.9.0.2\n"
	const worker = common + "---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: work\n---\nmachine:\n  sysfs:\n    devices.system.cpu.cpu0.cpufreq.scaling_governor: performance\n"
	cp, w1, w2, _ := settingsClusterWith(t, common, worker, worker+"---\nmachine:\n  sysctls:\n    vm.max_map_count: \"524288\"\n    net.core.somaxconn: \"1024\"\n")
	addresses := map[string]string{"cp-1": "10.0.0.1", "w-1": "10.0.0.2", "w-2": "10.0.0.3"}
	runs := map[string][]byte{"cp-1": cp, "w-1": w1, "w-2": w2}
	r := &reader{configs: map[string][]byte{}}
	for n, a := range addresses {
		r.configs[a] = runs[n]
	}
	if !strings.Contains(string(w2), "524288") {
		t.Fatal("the machine's own value is not in its configuration")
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
	prop, _, err := intentview.ProposeImport("ci-1", "cl-1", time.Now(), reading)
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
	described, err := describe.ParseWith([]byte(texts[intentview.ExportFile]), func(n string) ([]byte, error) { return []byte(texts[n]), nil }, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, texts[intentview.ExportFile])
	}
	if described.Base != describe.BaseGenerated {
		t.Errorf("the base is %q", described.Base)
	}
	problems, _, err := describe.Check(context.Background(), described)
	if err != nil || len(problems) != 0 {
		t.Fatalf("a push would refuse the files: %v %v", err, problems)
	}
	described.Endpoint = "https://10.255.0.1:6443"
	live, err := configloader.NewFromBytes(cp)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := talosbase.BundleOf(live)
	if err != nil {
		t.Fatal(err)
	}
	gives, err := describe.Render(described, describe.Inputs{Bundle: bundle})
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
			t.Fatalf("%s: %v", m.Machine, err)
		}
		if a, err = talosbase.Strip(a, intent.SettingsOwned); err != nil {
			t.Fatal(err)
		}
		if b, err = talosbase.Strip(b, intent.SettingsOwned); err != nil {
			t.Fatal(err)
		}
		diff, err := talosbase.Equal(a, b)
		if err != nil || len(diff) != 0 {
			t.Errorf("%s: %v differs from the machine: %v", m.Machine, err, diff)
		}
	}
}
