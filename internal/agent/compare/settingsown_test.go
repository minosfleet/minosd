package compare

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The hub writes the own layer of a machine that joined (SettingsOwn)
// without Talos's types. Given back to the agent, the next version renders,
// the machine differs from it nowhere, and the others render as before.
func TestAnOwnLayerOfTheHubRendersWhatTheMachineHolds(t *testing.T) {
	for name, c := range map[string]struct{ common, joined, own string }{
		"a value, one more and a value gone": {"machine:\n  sysctls:\n    vm.common: \"1\"\n    vm.gone: \"1\"\n",
			"machine:\n  sysctls:\n    vm.common: \"2\"\n    vm.own: \"1\"\n", "machine:\n  sysctls:\n    vm.common: \"2\"\n    vm.gone: !remove\n    vm.own: \"1\"\n"},
		"a zero over a number": {"machine:\n  kubelet:\n    extraConfig:\n      maxPods: 50\n",
			"machine:\n  kubelet:\n    extraConfig:\n      maxPods: 0\n", "machine:\n  kubelet:\n    extraConfig:\n      maxPods: !replace 0\n"},
		"a false over a true": {"machine:\n  install:\n    wipe: true\n",
			"machine:\n  install:\n    wipe: false\n", "machine:\n  install:\n    wipe: !replace false\n"},
		"an argument with an empty value": {"cluster:\n  proxy:\n    extraArgs:\n      x: a\n",
			"cluster:\n  proxy:\n    extraArgs:\n      x: \"\"\n", "cluster:\n  proxy:\n    extraArgs:\n      x: !replace \"\"\n"},
		"a label with an empty value": {"machine:\n  nodeLabels:\n    role.example/x: a\n",
			"machine:\n  nodeLabels:\n    role.example/x: \"\"\n", "machine:\n  nodeLabels:\n    role.example/x: !replace \"\"\n"},
		"what a machine installed on a disk holds": {"machine:\n  sysctls:\n    vm.common: \"1\"\n",
			"apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: ghcr.io/siderolabs/installer:v1.14.5\nprovisioning:\n  diskSelector:\n    match: disk.dev_path == \"/dev/vda\"\n  wipe: false\n---\napiVersion: v1alpha1\nkind: LinkAliasConfig\nname: net0\nselector:\n  match: link.driver == \"virtio_net\"\n---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: net0\n",
			"apiVersion: v1alpha1\nkind: UnattendedInstallConfig\nprovisioning:\n  diskSelector:\n    match: disk.dev_path == \"/dev/vda\"\n  wipe: false\n---\napiVersion: v1alpha1\nkind: LinkAliasConfig\nname: net0\nselector:\n  match: link.driver == \"virtio_net\"\n---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: net0\n---\nmachine:\n  sysctls:\n    vm.common: !remove\n"},
		"a list": {"machine:\n  network:\n    nameservers:\n      - 1.1.1.1\n",
			"machine:\n  network:\n    nameservers:\n      - 9.9.9.9\n", "machine:\n  network:\n    nameservers: !replace\n      - 9.9.9.9\n"},
	} {
		t.Run(name, func(t *testing.T) {
			machines := lineCluster(t, "1.14", "", "", c.joined)
			addrs := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
			r := &reader{configs: map[string][]byte{addrs[0]: machines[0], addrs[1]: machines[1], addrs[2]: machines[2]}}
			p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 7, Patches: c.common}
			before, _ := p.ReadImport(context.Background(), addrs, "", in)
			if len(before) != 3 || before[2].Rendered == "" {
				t.Fatalf("not rendered: %+v", before)
			}
			own, err := wholeimport.SettingsOwn(before[2].Rendered, before[2].Text)
			if err != nil || own != c.own {
				t.Fatalf("its own layer: %v\n%s\nwant\n%s", err, own, c.own)
			}
			// The hub saves no text a save would refuse.
			if _, why := intent.CheckSettings(own, intent.TalosRedaction); why != "" {
				t.Fatalf("a save refuses it: %s", why)
			}
			if _, err := settingsmerge.Merge([]settingsmerge.Part{{Text: c.common}, {Layer: "ly-m", Text: own}}); err != nil {
				t.Fatal(err)
			}
			in.Version = 8
			in.Layers = []linkclient.Layer{{ID: "ly-m", Rank: linkclient.RankMachine, Machine: addrs[2], Patches: own}}
			after, _ := p.ReadImport(context.Background(), addrs, "", in)
			if after[2].Rendered == "" {
				t.Fatalf("the agent does not render the hub's layer: %s", after[2].RenderedReason)
			}
			rendering, err := wholeimport.Render([]wholeimport.Layer{{Text: after[2].Rendered}})
			if err != nil {
				t.Fatal(err)
			}
			if left, err := wholeimport.Compare(rendering, after[2].Text); err != nil || len(left) != 0 {
				t.Errorf("the machine differs from the version with its layer: %v %+v", err, left)
			}
			if after[0].Rendered != before[0].Rendered || after[1].Rendered != before[1].Rendered {
				t.Error("another machine renders otherwise")
			}
		})
	}
}
