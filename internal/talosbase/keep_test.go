package talosbase

import (
	"errors"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// The owner's secrets of keepCluster, none of which a base holds.
const (
	registryPassword = "hunter2-registry"
	wireguardKey     = "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk="
	diskPassphrase   = "hunter2-disk"
)

// keepCluster is a cluster of the contract whose machines hold values
// Talos redacts that the owner wrote: a registry password, a WireGuard key
// inside the list of interfaces, a disk passphrase inside the list of keys.
func keepCluster(t *testing.T, contract *config.VersionContract, extra string) (cp, w config.Provider) {
	t.Helper()
	cp, w = cluster(t, contract, true)
	text := `machine:
  registries:
    config:
      registry.example:
        auth:
          username: pull
          password: ` + registryPassword + `
  network:
    interfaces:
      - interface: wg0
        addresses: [10.9.0.1/24]
        wireguard:
          privateKey: ` + wireguardKey + `
          listenPort: 51820
  systemDiskEncryption:
    state:
      provider: luks2
      keys:
        - slot: 0
          static:
            passphrase: ` + diskPassphrase + `
` + extra
	add := func(c config.Provider) config.Provider {
		pt, err := configpatcher.LoadPatch([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		out, err := configpatcher.Apply(configpatcher.WithConfig(c), []configpatcher.Patch{pt})
		if err != nil {
			t.Fatal(err)
		}
		p, err := out.Config()
		if err != nil {
			t.Fatal(err)
		}
		return reread(t, p)
	}
	return add(cp), add(w)
}

// TestKeep: the owner's secrets become !kept in the settings, which hold
// none of them and no secret; the text compiled and rendered on the base is
// the kept configuration, so an apply that fills the marker from the
// machine gives the machine back.
func TestKeep(t *testing.T) {
	for _, made := range created {
		cp, w := keepCluster(t, made, "")
		bundle, err := BundleOf(cp)
		if err != nil {
			t.Fatal(err)
		}
		for role, live := range map[machine.Type]config.Provider{machine.TypeControlPlane: cp, machine.TypeWorker: w} {
			ch, err := InferContract(live, bundle, role, imageFields)
			if err != nil {
				t.Fatalf("%s %s: InferContract: %v", made, role, err)
			}
			in, err := InputsOf(live, ch.Contract)
			if err != nil {
				t.Fatal(err)
			}
			base, err := Base(in, bundle, role)
			if err != nil {
				t.Fatal(err)
			}
			kept, err := Keep(base, live)
			if err != nil {
				t.Fatalf("%s %s: Keep: %v", made, role, err)
			}
			s, err := Difference(base, kept)
			if err != nil {
				t.Fatalf("%s %s: Difference: %v", made, role, err)
			}
			if s.HoldsSecret {
				t.Fatalf("%s %s: the kept settings hold a secret", made, role)
			}
			text, err := Text(s)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{registryPassword, wireguardKey, diskPassphrase, Marker} {
				if strings.Contains(string(text), secret) {
					t.Errorf("%s %s: the text holds %q:\n%s", made, role, secret, text)
				}
			}
			if n := strings.Count(string(text), KeptTag); n != 3 {
				t.Errorf("%s %s: %d values kept, want 3:\n%s", made, role, n, text)
			}
			back, err := Compile(text)
			if err != nil {
				t.Fatal(err)
			}
			r, err := Render(base, back)
			if err != nil {
				t.Fatal(err)
			}
			if diff, err := Equal(r, kept); err != nil || len(diff) > 0 {
				t.Errorf("%s %s: the text renders otherwise: %v %v", made, role, diff, err)
			}
			// Without Keep the same machine's settings hold the secrets.
			raw, err := Difference(base, live)
			if err != nil || !raw.HoldsSecret {
				t.Errorf("%s %s: the difference without Keep holds no secret (%v); the test proves nothing", made, role, err)
			}
		}
	}
}

// TestKeepLeavesTheClustersOwn: a secret the base holds (from the bundle)
// is never kept: a machine whose token differs from the bundle's still
// gives settings that hold a secret.
func TestKeepLeavesTheClustersOwn(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, true)
	bundle, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := configpatcher.LoadPatch([]byte("machine:\n  token: abcdef.0123456789abcdef\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := configpatcher.Apply(configpatcher.WithConfig(cp), []configpatcher.Patch{pt})
	if err != nil {
		t.Fatal(err)
	}
	c, err := out.Config()
	if err != nil {
		t.Fatal(err)
	}
	live := reread(t, c)
	in, err := InputsOf(live, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	base, err := Base(in, bundle, machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := Keep(base, live)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Difference(base, kept)
	if err != nil {
		t.Fatal(err)
	}
	if !s.HoldsSecret {
		t.Error("a token other than the bundle's was kept")
	}
}

// TestKeepLeavesOtherLayouts: a machine laid out by one contract, kept
// against the base of another, has nothing marked: the cluster's own keys
// are PEM in one layout and base64 in the other, and both are its own.
func TestKeepLeavesOtherLayouts(t *testing.T) {
	for _, made := range []*config.VersionContract{config.TalosVersion1_13, config.TalosVersion1_14} {
		cp, _ := cluster(t, made, false)
		bundle, err := BundleOf(cp)
		if err != nil {
			t.Fatal(err)
		}
		for _, other := range []*config.VersionContract{config.TalosVersion1_13, config.TalosVersion1_14} {
			in, err := InputsOf(cp, other)
			if err != nil {
				t.Fatal(err)
			}
			base, err := Base(in, bundle, machine.TypeControlPlane)
			if err != nil {
				t.Fatal(err)
			}
			kept, err := Keep(base, cp)
			if err != nil {
				t.Fatalf("made %s, base %s: %v", made, other, err)
			}
			if diff, err := Equal(cp, kept); err != nil || len(diff) > 0 {
				t.Errorf("made %s, base %s: marked %v %v", made, other, diff, err)
			}
		}
	}
}

// TestKeepChecksItsOwnResult: a configuration that comes back from Keep's
// round trip otherwise than where Keep marked is refused, not given.
func TestKeepChecksItsOwnResult(t *testing.T) {
	cp, _ := keepCluster(t, config.TalosVersion1_14, "")
	bundle, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InputsOf(cp, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	base, err := Base(in, bundle, machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	defer func(f func([]byte) (config.Provider, error)) { reload = f }(reload)
	reload = func(b []byte) (config.Provider, error) {
		// A round trip that loses a value beside the marks.
		return Load([]byte(strings.Replace(string(b), "vm.max_map_count", "vm.max_map_counts", 1)))
	}
	if _, err := Keep(base, cp); !errors.Is(err, ErrNotFixpoint) {
		t.Errorf("Keep: %v, want ErrNotFixpoint", err)
	}
}

// FillKept takes from the machine the values that are marked and that Talos
// redacts there, SideroLink's address with its token among them, and nothing
// else: not a mark where Talos does not redact, not a value beside a mark,
// not one inside a list, not one the machine does not hold.
func TestFillKept(t *testing.T) {
	const address = "https://link.example/?jointoken=hunter2-link&grpc_tunnel=true"
	link := func(url, unique string) string {
		return "  sysctls:\n    a: one\n---\napiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: " + url + "\nuniqueToken: " + unique + "\n"
	}
	live, _ := keepCluster(t, created[0], link(address, "hunter2-unique"))
	marked, _ := keepCluster(t, created[0], strings.Replace(link(Marker, "another"), "a: one", "a: "+Marker, 1))
	b, err := marked.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer(registryPassword, Marker, diskPassphrase, Marker).Replace(string(b))
	if marked, err = Load([]byte(text)); err != nil {
		t.Fatal(err)
	}
	filled, err := FillKept(marked, live)
	if err != nil {
		t.Fatal(err)
	}
	if got := filled.SideroLink().APIUrl().String(); got != address {
		t.Errorf("the address is %q", got)
	}
	if got := filled.SideroLink().UniqueToken(); got != "another" {
		t.Errorf("a value without a mark is %q", got)
	}
	m := filled.RawV1Alpha1().MachineConfig
	if got := m.MachineRegistries.RegistryConfig["registry.example"].RegistryAuth.RegistryPassword; got != registryPassword {
		t.Errorf("the password is %q", got)
	}
	if got := m.MachineSysctls["a"]; got != Marker {
		t.Errorf("a mark where Talos does not redact is %q", got)
	}
	if got := m.MachineSystemDiskEncryption.StatePartition.EncryptionKeys[0].KeyStatic.KeyData; got != Marker {
		t.Errorf("a mark inside a list is %q", got)
	}
	bare, _ := cluster(t, created[0], true)
	none, err := FillKept(marked, bare)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := Equal(marked, none); err != nil || len(d) > 0 {
		t.Errorf("a machine that holds none of them gives %v, %v", d, err)
	}
}
