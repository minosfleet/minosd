package talosbase

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// owner's changes, per contract, as a cluster's owner would have patched
// them in: a list replaced, a value set, a key or a document removed, a
// list inside a separate document replaced.
var owner = map[string][]string{
	"v1.13": {
		"machine:\n  certSANs:\n    $patch: delete\n",
		"machine:\n  certSANs: [api.example.internal, 10.0.0.10]\n  sysctls:\n    vm.max_map_count: \"262144\"\n  kubelet:\n    extraArgs:\n      max-pods: \"250\"\ncluster:\n  discovery:\n    $patch: delete\n",
	},
	"v1.14": {
		"apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\n---\napiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: PodSecurity\n$patch: delete\n",
		"machine:\n  certSANs: [api.example.internal, 10.0.0.10]\n  sysctls:\n    vm.max_map_count: \"262144\"\n---\napiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  max-pods: \"250\"\n---\n" + podSecurity("monitoring"),
	},
}

// podSecurity is the PodSecurity admission document of a 1.14 base with
// its exempt namespaces replaced by ns (the base exempts kube-system).
func podSecurity(ns string) string {
	return `apiVersion: v1alpha1
kind: KubeAdmissionControlConfig
name: PodSecurity
configuration:
  apiVersion: pod-security.admission.config.k8s.io/v1alpha1
  kind: PodSecurityConfiguration
  defaults:
    audit: restricted
    audit-version: latest
    enforce: restricted
    enforce-version: latest
    warn: restricted
    warn-version: latest
  exemptions:
    namespaces: [` + ns + `]
    runtimeClasses: []
    usernames: []
`
}

// cluster is a generated cluster of the contract: its control plane's and
// worker's configurations, as created with the installer options
// `talosctl cluster create` passes, then with the owner's changes when
// patched is set.
func cluster(t *testing.T, contract *config.VersionContract, patched bool) (cp, w config.Provider) {
	t.Helper()
	bundle, err := secrets.NewBundle(secrets.NewClock(), contract)
	if err != nil {
		t.Fatal(err)
	}
	in, err := generate.NewInput("demo", "https://10.5.0.2:6443", "1.36.3",
		generate.WithVersionContract(contract), generate.WithSecretsBundle(bundle),
		generate.WithInstallDisk("/dev/vda"), generate.WithInstallImage("ghcr.io/siderolabs/installer:v1.14.5"))
	if err != nil {
		t.Fatal(err)
	}
	make := func(role machine.Type) config.Provider {
		p, err := in.Config(role)
		if err != nil {
			t.Fatal(err)
		}
		if !patched {
			return p
		}
		var ps []configpatcher.Patch
		for _, text := range owner[contract.String()] {
			pt, err := configpatcher.LoadPatch([]byte(text))
			if err != nil {
				t.Fatalf("owner's patch: %v", err)
			}
			ps = append(ps, pt)
		}
		out, err := configpatcher.Apply(configpatcher.WithConfig(p), ps)
		if err != nil {
			t.Fatalf("owner's patch: %v", err)
		}
		c, err := out.Config()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return make(machine.TypeControlPlane), make(machine.TypeWorker)
}

var created = []*config.VersionContract{config.TalosVersion1_13, config.TalosVersion1_14}

// TestFixpoint: for a cluster created on 1.13 or 1.14, with and without
// the owner's changes, on both roles, and with the base of every contract
// (the right one and the wrong ones), the base patched with the difference
// is the live configuration, every document equal. The worker's base is
// made with the control plane's bundle.
func TestFixpoint(t *testing.T) {
	for _, made := range created {
		for _, patched := range []bool{false, true} {
			cp, w := cluster(t, made, patched)
			bundle, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range []struct {
				role machine.Type
				live config.Provider
			}{{machine.TypeControlPlane, cp}, {machine.TypeWorker, w}} {
				for _, c := range Contracts() {
					name := made.String() + "/" + c.String() + "/" + m.role.String()
					if patched {
						name += "/patched"
					}
					t.Run(name, func(t *testing.T) {
						in, err := InputsOf(m.live, c)
						if err != nil {
							t.Fatal(err)
						}
						base, err := Base(in, bundle, m.role)
						if err != nil {
							t.Fatal(err)
						}
						s, err := Difference(base, m.live)
						if err != nil {
							t.Fatal(err)
						}
						r, err := Render(base, s)
						if err != nil {
							t.Fatal(err)
						}
						diffs, err := Equal(r, m.live)
						if err != nil {
							t.Fatal(err)
						}
						if len(diffs) > 0 {
							t.Fatalf("base + settings differs from live: %v", diffs)
						}
						if c == made && !patched && m.role == machine.TypeControlPlane {
							// A fresh cluster's settings on its own contract are only
							// the installer's options.
							if s.Lines() > 12 {
								t.Fatalf("settings of a fresh cluster on its own contract: %d lines", s.Lines())
							}
						}
					})
				}
			}
		}
	}
}

// TestDeletionsAreNeeded: without the deletions, the render is not the
// live configuration, and Equal names what differs. This is the fixpoint
// check seen red: a list appended to instead of replaced, a document kept.
func TestDeletionsAreNeeded(t *testing.T) {
	cases := map[string][]string{
		// certSANs is empty in a base: appending to it is replacing it, so
		// it needs no deletion and is not among these.
		"v1.13": {"v1alpha1 .cluster.discovery"},
		"v1.14": {"+v1alpha1/DiscoveryServiceConfig/default",
			"v1alpha1/KubeAdmissionControlConfig/PodSecurity .configuration.exemptions.namespaces"},
	}
	for _, made := range created {
		t.Run(made.String(), func(t *testing.T) {
			cp, _ := cluster(t, made, true)
			bundle, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			in, err := InputsOf(cp, made)
			if err != nil {
				t.Fatal(err)
			}
			base, err := Base(in, bundle, machine.TypeControlPlane)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Difference(base, cp)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Deletions) == 0 {
				t.Fatal("no deletions for a cluster whose owner removed and replaced things")
			}
			r, err := Render(base, Settings{Sets: s.Sets})
			if err != nil {
				t.Fatal(err)
			}
			diffs, err := Equal(cp, r)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range cases[made.String()] {
				if !slices.Contains(diffs, want) {
					t.Errorf("without the deletions, %q should differ; got %v", want, diffs)
				}
			}
		})
	}
}

// TestInferContract: the contract a cluster was created on is the one
// whose base needs the fewest settings, with or without the owner's
// changes, on both roles.
func TestInferContract(t *testing.T) {
	for _, made := range created {
		for _, patched := range []bool{false, true} {
			cp, w := cluster(t, made, patched)
			bundle, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			for role, live := range map[machine.Type]config.Provider{machine.TypeControlPlane: cp, machine.TypeWorker: w} {
				ch, err := InferContract(live, bundle, role)
				if err != nil {
					t.Fatal(err)
				}
				if ch.Contract != made {
					t.Errorf("created on %s (patched %v, %s): inferred %s from %v", made, patched, role, ch.Contract, ch.Lines)
				}
				if len(ch.Lines) != len(Contracts()) {
					t.Errorf("sizes for %d contracts, want %d", len(ch.Lines), len(Contracts()))
				}
			}
		}
	}
}

// TestWorkerHoldsNoBundle: a worker's configuration has no CA keys, so it
// gives no bundle; a control plane's does.
func TestWorkerHoldsNoBundle(t *testing.T) {
	for _, made := range created {
		cp, w := cluster(t, made, false)
		if _, err := BundleOf(w); !errors.Is(err, ErrNoBundle) {
			t.Errorf("%s: a worker's bundle: %v, want ErrNoBundle", made, err)
		}
		if _, err := BundleOf(cp); err != nil {
			t.Errorf("%s: a control plane's bundle: %v", made, err)
		}
	}
}

// TestBaseRefusesOtherRoles: only control planes and workers have a base.
func TestBaseRefusesOtherRoles(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	bundle, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InputsOf(cp, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []machine.Type{machine.TypeUnknown, machine.TypeInit} {
		if _, err := Base(in, bundle, r); !errors.Is(err, ErrRole) {
			t.Errorf("role %s: %v, want ErrRole", r, err)
		}
	}
}

// TestSecretsComeFromTheBundle: a base made with another cluster's bundle
// is not this cluster's: the difference then holds key material, which a
// right bundle never puts there.
func TestSecretsComeFromTheBundle(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	other, _ := cluster(t, config.TalosVersion1_14, false)
	own, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := BundleOf(other)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InputsOf(cp, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]*secrets.Bundle{"own": own, "foreign": foreign} {
		base, err := Base(in, b, machine.TypeControlPlane)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Difference(base, cp)
		if err != nil {
			t.Fatal(err)
		}
		holds := strings.Contains(string(s.Sets), "key:") || strings.Contains(string(s.Sets), "token:")
		if holds != (name == "foreign") {
			t.Errorf("%s bundle: settings hold key material: %v", name, holds)
		}
	}
}

// TestSettingsAreStable: the same configuration gives the same text, so
// that a difference can be compared and digested.
func TestSettingsAreStable(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, true)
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
	a, err := Difference(base, cp)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		b, err := Difference(base, cp)
		if err != nil {
			t.Fatal(err)
		}
		if string(a.Deletions) != string(b.Deletions) || string(a.Sets) != string(b.Sets) {
			t.Fatal("the same configuration gave two texts of settings")
		}
	}
}
