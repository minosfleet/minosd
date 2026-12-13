package observe

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// namesConfig is a worker's configuration with kernel parameters, registry
// documents and an environment whose key has the form of a kernel
// parameter's name.
func namesConfig(t *testing.T) []byte {
	t.Helper()
	raw := string(generatedConfig(t, machine.TypeWorker))
	legacy := "machine:\n" +
		"    sysctls:\n        net.core.somaxconn: \"8192\"\n        Owner Text: \"1\"\n" +
		"    sysfs:\n        devices.system.cpu.cpu0.cpufreq.scaling_governor: performance\n" +
		"    env:\n        no_proxy: owner-env-value\n" +
		"    registries:\n        mirrors:\n            ghcr.io:\n                endpoints:\n                    - https://mirror.example.com\n" +
		"    type:"
	if !strings.Contains(raw, "machine:\n    type:") {
		t.Fatal("the generated configuration does not start its machine section with its type")
	}
	raw = strings.Replace(raw, "machine:\n    type:", legacy, 1)
	return []byte(raw + "---\napiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n    vm.nr_hugepages: \"64\"\n    net.ipv4.tcp_fastopen_key: owner-secret-value\n" +
		"---\napiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: docker.io\nendpoints:\n    - url: https://mirror.example.com\n" +
		"---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: registry.example.com\nusername: owner-user\npassword: owner-password\n")
}

// Kernel parameter names and a registry mirror's name come out in clear
// only when the hub takes them, at the named rows only, and every value
// stays what it was: a digest. A map key of another map stays a digest
// even when it has the same form.
func TestConfigNamesOnlyForAHubThatTakesThem(t *testing.T) {
	list, err := allowlist.Load("1.14")
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	raw := namesConfig(t)
	paths := func(names bool) (map[string]Value, map[string]Value) {
		objects, err := ConfigObjects("10.0.0.2", raw, list, key, names)
		if err != nil {
			t.Fatal(err)
		}
		fields, docs := map[string]Value{}, map[string]Value{}
		for _, o := range objects {
			for _, f := range o.Fields {
				fields[o.Kind+" "+f.Path] = f.Value
			}
			docs[o.Kind] = o.Name
		}
		return fields, docs
	}

	without, withoutDocs := paths(false)
	for p := range without {
		if strings.Contains(p, "{=") {
			t.Errorf("LEAK: a map key in clear to a hub that does not take it: %s", templateOf(p))
		}
	}
	if n := withoutDocs["config/RegistryMirrorConfig"]; n.Kind != KindDigest {
		t.Errorf("a registry mirror's name to a hub that does not take it is %v, want a digest", n.Kind)
	}

	with, withDocs := paths(true)
	for _, p := range []string{
		"config/v1alpha1 machine.sysctls{=net.core.somaxconn}",
		"config/v1alpha1 machine.sysfs{=devices.system.cpu.cpu0.cpufreq.scaling_governor}",
		"config/v1alpha1 machine.registries.mirrors{=ghcr.io}.endpoints[0]",
		"config/SysctlConfig params{=vm.nr_hugepages}",
		"config/SysctlConfig params{=net.ipv4.tcp_fastopen_key}",
	} {
		v, ok := with[p]
		switch {
		case !ok:
			t.Errorf("no field %s", p)
		case v.Kind != KindDigest:
			t.Errorf("the value at %s is %v, want a digest", p, v.Kind)
		}
	}
	if n := withDocs["config/RegistryMirrorConfig"]; n.Kind != KindClear || n.Clear != "docker.io" {
		t.Errorf("a registry mirror's name is %v %q, want docker.io in clear", n.Kind, n.Clear)
	}
	if n := withDocs["config/RegistryAuthConfig"]; n.Kind != KindDigest {
		t.Errorf("LEAK: the name of a registry's credentials is %v, want a digest", n.Kind)
	}
	clearKeys := 0
	for p, v := range with {
		if strings.Contains(p, "{=") {
			clearKeys++
		}
		for _, owner := range []string{"Owner Text", "no_proxy", "owner-", "registry.example.com"} {
			if strings.Contains(p, owner) || (v.Kind == KindClear && strings.Contains(v.Clear, owner)) {
				t.Errorf("LEAK: owner text %q at %s", owner, templateOf(p))
			}
		}
	}
	if clearKeys != 5 {
		t.Errorf("%d fields have a map key in clear, want 5", clearKeys)
	}
	if len(with) != len(without) {
		t.Errorf("the hub that takes names is sent %d fields, the other %d", len(with), len(without))
	}
}

// Equal values under two clear names have two digests: a value shown
// beside one kernel parameter tells nothing of the value beside another.
// Under keys sent as digests nothing changes.
func TestEqualValuesUnderClearNamesHaveTheirOwnDigests(t *testing.T) {
	list, err := allowlist.Load("1.14")
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	worker := string(generatedConfig(t, machine.TypeWorker))
	const mirrors = "machine:\n    registries:\n        mirrors:\n            ghcr.io:\n                endpoints:\n                    - https://mirror.example.com\n" +
		"            quay.io:\n                endpoints:\n                    - https://mirror.example.com\n    type:"
	if !strings.Contains(worker, "machine:\n    type:") {
		t.Fatal("the generated configuration does not start its machine section with its type")
	}
	raw := []byte(strings.Replace(worker, "machine:\n    type:", mirrors, 1) +
		"---\napiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n    net.ipv4.ip_forward: \"1\"\n    vm.overcommit_memory: \"1\"\n" +
		"---\napiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: docker.io\nendpoints:\n    - url: https://mirror.example.com\n" +
		"---\napiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: registry.corp.example\nendpoints:\n    - url: https://mirror.example.com\n")
	// Equal values in each group: the two kernel parameters, the two
	// mirror documents' endpoints, the two legacy mirrors' endpoints.
	group := func(kind, path string) string {
		switch {
		case kind == "config/SysctlConfig" && strings.HasPrefix(path, "params{"):
			return "sysctls"
		case kind == "config/RegistryMirrorConfig" && strings.HasPrefix(path, "endpoints[0].url"):
			return "mirror documents"
		case kind == "config/v1alpha1" && strings.HasPrefix(path, "machine.registries.mirrors{") && strings.HasSuffix(path, ".endpoints[0]"):
			return "legacy mirrors"
		}
		return ""
	}
	digests := func(names bool) map[string]map[[32]byte]int {
		objects, err := ConfigObjects("10.0.0.2", raw, list, key, names)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]map[[32]byte]int{}
		for _, o := range objects {
			for _, f := range o.Fields {
				g := group(o.Kind, f.Path)
				if g == "" {
					continue
				}
				if f.Value.Kind != KindDigest {
					t.Fatalf("%s: a value is %v, want a digest", g, f.Value.Kind)
				}
				if out[g] == nil {
					out[g] = map[[32]byte]int{}
				}
				out[g][f.Value.Digest]++
			}
		}
		return out
	}
	with, without := digests(true), digests(false)
	for _, g := range []string{"sysctls", "mirror documents", "legacy mirrors"} {
		if n := len(with[g]); n != 2 {
			t.Errorf("%s: two equal values under clear names have %d distinct digests, want 2", g, n)
		}
		if n := len(without[g]); n != 1 {
			t.Errorf("%s: under names sent as digests, two equal values have %d distinct digests, want 1 as before", g, n)
		}
	}
}
