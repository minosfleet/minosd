package intentview

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Settings that place an odd part on one machine (a document of its header
// alone, an empty map, a list written in flow style): the proposal is one a save takes, and gives each machine its settings.
func TestAProposalOfSettingsIsOneASaveTakes(t *testing.T) {
	const common = "machine:\n  sysctls:\n    a: \"1\"\n"
	for name, own := range map[string]string{
		"nothing of its own":            "",
		"a document's header":           "---\napiVersion: v1alpha1\nkind: KubeAPIServerConfig\n",
		"an empty map":                  "  network: {}\n",
		"a map in a list in flow style": "  kubelet:\n    extraMounts:\n      - {destination: /var/x, source: /var/x, type: bind}\n",
	} {
		r := ImportReading{Machines: []ImportMachine{
			{ID: "cp-1", Role: "controlplane", Contract: "1.14", Settings: common},
			{ID: "w-1", Role: "worker", Contract: "1.14", Settings: common + own},
			{ID: "w-2", Role: "worker", Contract: "1.14", Settings: common},
		}}
		view, parts, err := ProposeImport("ci-1", "cl-1", time.Unix(1_800_000_000, 0), r)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := 1
		if own != "" {
			want = 2
		}
		if len(parts) != want {
			t.Errorf("%s: %d parts, want %d: %+v", name, len(parts), want, parts)
		}
		for _, rp := range view.RefusedParts {
			t.Errorf("%s: a refused part: %+v", name, rp)
		}
		// Saved and applied, the proposal changes nothing: it is its read.
		if c := view.Check; c.Unchanged != 3 || len(c.Changing) != 0 || len(c.NotChecked) != 0 {
			t.Errorf("%s: the check against its own read: %+v", name, c)
		}
	}
}

// A settings text the hub refuses names the field that is wrong, a secret's
// and the identity's too, and nothing of a value.
func TestCheckSettingsTextNamesTheField(t *testing.T) {
	const key = "-----BEGIN PRIVATE KEY-----\n      MC4CAQAwBQYDK2VwBCIEIA==\n      -----END PRIVATE KEY-----\n"
	for name, c := range map[string]struct {
		text string
		want []string // line, path, reason of each part
	}{
		"a mistyped field":              {"machine:\n  nosuchfield: 1\n", []string{"2 machine.nosuchfield unknownField"}},
		"a secret beside one":           {"machine:\n  nosuchfield: 1\n  token: abc\n", []string{"3 machine.token redactedPath"}},
		"beside a directive":            {"machine:\n  sysctls: !replace\n    a: \"1\"\n  token: abc\n", []string{"4 machine.token redactedPath"}},
		"two, one in a second document": {"cluster:\n  secretboxEncryptionSecret: abc\n---\napiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\npeers:\n  - publicKey: abc\n    presharedKey: abc\n", []string{"2 cluster.secretboxEncryptionSecret redactedPath", "9 peers[0].presharedKey redactedPath"}},
		"beside one the machine keeps":  {"apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: !kept\npeers:\n  - presharedKey: abc\n", []string{"6 peers[0].presharedKey redactedPath"}},
		"a registry's password":         {"apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: ghcr.io\nusername: a\npassword: abc\n", []string{"5 password redactedPath"}},
		"a removal of one":              {"cluster:\n  token: !remove\n", []string{"2 cluster.token redactedPath"}},
		"a private key":                 {"machine:\n  env:\n    A: |\n      " + key, []string{"4  keyMaterial"}},
		"the identity":                  {"machine:\n  sysctls: !replace\n    a: \"1\"\n  type: worker\ncluster:\n  id: abc\n", []string{"4 machine.type identityValue", "6 cluster.id identityValue"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := []string{}
			for _, p := range CheckSettingsText(c.text) {
				path := ""
				if p.Path != nil {
					path = *p.Path
				}
				got = append(got, fmt.Sprintf("%d %s %s", p.Line, path, p.Reason))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("refused as %q, want %q", got, c.want)
			}
		})
	}
}
