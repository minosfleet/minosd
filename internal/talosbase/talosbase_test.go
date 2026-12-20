package talosbase

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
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
			return reread(t, p)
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
		return reread(t, c)
	}
	return make(machine.TypeControlPlane), make(machine.TypeWorker)
}

// reread is the configuration as a machine returns it: encoded, then read
// with Load, as the agent will read it.
func reread(t *testing.T, p config.Provider) config.Provider {
	t.Helper()
	b, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return c
}

var created = []*config.VersionContract{config.TalosVersion1_12, config.TalosVersion1_13, config.TalosVersion1_14}

// A 1.12 cluster is laid out as a 1.13 one: the owner's changes are the
// same.
func init() { owner["v1.12"] = owner["v1.13"] }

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
		"v1.12": {"v1alpha1 .cluster.discovery"},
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
				ch, err := InferContract(live, bundle, role, nil)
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

// TestChoose: the rule alone, on sizes where a contract whose settings
// hold a secret has the fewest lines (an owner who moved documents by
// hand): it is passed over while another holds none.
func TestChoose(t *testing.T) {
	cs := Contracts()
	v12, v13, v14 := cs[0], cs[1], cs[2]
	for _, c := range []struct {
		name   string
		lines  map[string]int
		secret map[string]bool
		want   *config.VersionContract
	}{
		{"fewest", map[string]int{"v1.12": 9, "v1.13": 3, "v1.14": 200}, nil, v13},
		{"tie to the newer", map[string]int{"v1.12": 3, "v1.13": 3, "v1.14": 200}, nil, v13},
		{"secret passed over", map[string]int{"v1.12": 40, "v1.13": 30, "v1.14": 5}, map[string]bool{"v1.14": true}, v13},
		{"all secret: fewest", map[string]int{"v1.12": 40, "v1.13": 30, "v1.14": 5}, map[string]bool{"v1.12": true, "v1.13": true, "v1.14": true}, v14},
		{"only the oldest clean", map[string]int{"v1.12": 50, "v1.13": 3, "v1.14": 2}, map[string]bool{"v1.13": true, "v1.14": true}, v12},
	} {
		if got := choose(cs, c.lines, c.secret); got != c.want {
			t.Errorf("%s: chose %s, want %s", c.name, got, c.want)
		}
	}
}

// TestNotFixpointRefused: a value Talos's merge does not take (an empty
// string over a set one, in a free-form part) makes the render differ from
// live; Difference refuses rather than gives settings that do not give it
// back. This is the self-check of Difference seen red.
func TestNotFixpointRefused(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	text := strings.Replace(podSecurity("kube-system"), "enforce-version: latest", `enforce-version: ""`, 1)
	var ps []configpatcher.Patch
	for _, p := range []string{"apiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: PodSecurity\n$patch: delete\n", text} {
		pt, err := configpatcher.LoadPatch([]byte(p))
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, pt)
	}
	out, err := configpatcher.Apply(configpatcher.WithConfig(cp), ps)
	if err != nil {
		t.Fatal(err)
	}
	c, err := out.Config()
	if err != nil {
		t.Fatal(err)
	}
	live := reread(t, c)
	bundle, err := BundleOf(live)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InputsOf(live, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	base, err := Base(in, bundle, machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Difference(base, live); !errors.Is(err, ErrNotFixpoint) {
		t.Fatalf("Difference: %v, want ErrNotFixpoint", err)
	}
}

// TestNoCleanContract: a control plane whose etcd encryption uses an aescbc
// secret, which no base holds: every contract's settings would carry it,
// so no contract is given.
func TestNoCleanContract(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_13, false)
	// A token other than the bundle's: every base holds the bundle's.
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
	// The bundle of another control plane of the cluster, which holds the
	// cluster's token.
	bundle, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := InferContract(live, bundle, machine.TypeControlPlane, nil)
	if !errors.Is(err, ErrNoCleanContract) || ch.Contract != nil {
		t.Fatalf("InferContract: %v, contract %v; want ErrNoCleanContract and none", err, ch.Contract)
	}
}

// TestKeepAnOldEncryptionSecret: etcd encrypted with an aescbc secret
// (Talos made one before it moved to secretbox) is a value no base holds:
// it stays on the machine, and the cluster has settings.
func TestKeepAnOldEncryptionSecret(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_13, false)
	secret := strings.Repeat("QUJD", 11)
	pt, err := configpatcher.LoadPatch([]byte("cluster:\n  aescbcEncryptionSecret: " + secret + "\n"))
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
	bundle, err := BundleOf(live)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := InferContract(live, bundle, machine.TypeControlPlane, nil)
	if err != nil {
		t.Fatalf("InferContract: %v", err)
	}
	in, err := InputsOf(live, ch.Contract)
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
	text, err := Text(s)
	if err != nil {
		t.Fatal(err)
	}
	if s.HoldsSecret || strings.Contains(string(text), secret) || !strings.Contains(string(text), "aescbcEncryptionSecret: "+KeptTag) {
		t.Errorf("secret %v:\n%s", s.HoldsSecret, text)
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

// TestHoldsSecret: settings against the cluster's own contract and
// bundle hold no secret, on both lines and roles; against a base of the
// other layout of documents, or made with another cluster's bundle, they
// do, and HoldsSecret says so. InferContract then never picks such a
// contract.
func TestHoldsSecret(t *testing.T) {
	other := map[string]*config.VersionContract{"v1.12": config.TalosVersion1_14, "v1.13": config.TalosVersion1_14, "v1.14": config.TalosVersion1_13}
	for _, made := range created {
		for _, patched := range []bool{false, true} {
			cp, w := cluster(t, made, patched)
			foreignCP, _ := cluster(t, made, false)
			own, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			foreign, err := BundleOf(foreignCP)
			if err != nil {
				t.Fatal(err)
			}
			for role, live := range map[machine.Type]config.Provider{machine.TypeControlPlane: cp, machine.TypeWorker: w} {
				for _, c := range []struct {
					name     string
					contract *config.VersionContract
					bundle   *secrets.Bundle
					want     bool
				}{
					{"own", made, own, false},
					{"other layout", other[made.String()], own, true},
					{"foreign bundle", made, foreign, true},
				} {
					in, err := InputsOf(live, c.contract)
					if err != nil {
						t.Fatal(err)
					}
					base, err := Base(in, c.bundle, role)
					if err != nil {
						t.Fatal(err)
					}
					s, err := Difference(base, live)
					if err != nil {
						t.Fatalf("%s %s %s: %v", made, role, c.name, err)
					}
					if s.HoldsSecret != c.want {
						t.Errorf("created on %s (patched %v), %s, %s: HoldsSecret %v, want %v", made, patched, role, c.name, s.HoldsSecret, c.want)
					}
				}
				ch, err := InferContract(live, own, role, nil)
				if err != nil {
					t.Fatal(err)
				}
				if ch.Secret[ch.Contract.String()] {
					t.Errorf("created on %s, %s: inferred %s, whose settings hold a secret", made, role, ch.Contract)
				}
			}
		}
	}
}

// TestPanicsAreNotRefusals: a configuration read with the loader meant for
// patches lacks the machine's accessors; the machinery's failure on it is
// ErrInternal, never "not a control plane".
func TestPanicsAreNotRefusals(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	b, err := cp.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	patchLike, err := configloader.NewFromBytes(b, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BundleOf(patchLike); !errors.Is(err, ErrInternal) {
		t.Errorf("BundleOf on a patch-loaded configuration: %v, want ErrInternal", err)
	}
}

// TestDigestPinnedKubelet: the Kubernetes version is read from a kubelet
// image pinned by digest too.
func TestDigestPinnedKubelet(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	pt, err := configpatcher.LoadPatch([]byte("apiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.36.3@sha256:" + strings.Repeat("ab", 32) + "\n"))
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
	in, err := InputsOf(reread(t, c), config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	if in.Kubernetes != "1.36.3" {
		t.Errorf("Kubernetes %q, want 1.36.3", in.Kubernetes)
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

// Diffs names what Equal names: an empty map differs from a missing one,
// also when it holds nothing but empty maps (an evictionHard of `{}` is
// no thresholds, a missing one the kubelet's defaults).
func TestDiffsIsEqual(t *testing.T) {
	cp, _ := cluster(t, ContractNamed("1.13"), false)
	pt, err := configpatcher.LoadPatch([]byte("machine:\n  kubelet:\n    extraConfig:\n      evictionHard: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := configpatcher.Apply(configpatcher.WithConfig(cp), []configpatcher.Patch{pt})
	if err != nil {
		t.Fatal(err)
	}
	emptied, err := out.Config()
	if err != nil {
		t.Fatal(err)
	}
	emptied = reread(t, emptied)
	want, err := Equal(cp, emptied)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Diffs(cp, emptied)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range d {
		got = append(got, x.String())
	}
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("Diffs %q, Equal %q", got, want)
	}
}
