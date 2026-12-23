package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// idOf is the id the factory gives a schematic text: its SHA-256.
func idOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Texts the real factory serves (GET /schematics/<id>, read 2026-12-04 from
// factory.talos.dev, Image Factory v1.8.0): the id is the SHA-256 of the
// text, and each holds official extensions only.
func TestTheFactorysTextsAreTaken(t *testing.T) {
	for id, text := range map[string]string{
		empty: "customization: {}\n",
		other: "customization:\n    systemExtensions:\n        officialExtensions:\n            - siderolabs/qemu-guest-agent\n",
		"077514df2c1b6436460bc60faabc976687b16193b8a1290fda4366c69024fec2": "customization:\n    systemExtensions:\n        officialExtensions:\n" +
			"            - siderolabs/iscsi-tools\n            - siderolabs/qemu-guest-agent\n            - siderolabs/tailscale\n            - siderolabs/util-linux-tools\n",
		"613e1592b2da41ae5e265e8789429f22e121aab91cb4deb6bc3c0b6262961245": "customization:\n    systemExtensions:\n        officialExtensions:\n" +
			"            - siderolabs/iscsi-tools\n            - siderolabs/util-linux-tools\n",
	} {
		if _, ok := extensionsOf(id, []byte(text)); !ok {
			t.Errorf("%s: refused", id)
		}
	}
}

// A schematic in the factory's canonical form that holds anything but
// official system extensions is refused; so is a text whose SHA-256 is not
// the id, a second document, and an extension out of its form.
func TestOnlyOfficialExtensionsAreTaken(t *testing.T) {
	const head = "customization:\n"
	const ext = "    systemExtensions:\n        officialExtensions:\n            - siderolabs/qemu-guest-agent\n"
	for name, text := range map[string]string{
		"extra kernel arguments":      head + "    extraKernelArgs:\n        - talos.experimental.wipe=system\n" + ext,
		"META":                        head + "    meta:\n        - key: 10\n          value: '{}'\n" + ext,
		"an embedded configuration":   head + "    embeddedMachineConfiguration: |\n        apiVersion: v1alpha1\n        kind: HostnameConfig\n" + ext,
		"a bootloader":                head + ext + "    bootloader: grub\n",
		"secure boot options":         head + ext + "    secureboot:\n        enrollKeys: force\n",
		"disk image options":          head + ext + "    diskImage:\n        sectorSize: 4096\n",
		"an overlay":                  "overlay:\n    image: ghcr.io/siderolabs/sbc-raspberry-pi\n    name: rpi_generic\n" + head + ext,
		"an owner":                    "owner: someone\n" + head + ext,
		"a field nobody knows":        head + ext + "    future: true\n",
		"a field nobody knows at top": "future: true\n" + head + ext,
		"a second document":           head + ext + "---\n" + head + "    extraKernelArgs:\n        - console=ttyS0\n",
		"an extension out of form":    head + "    systemExtensions:\n        officialExtensions:\n            - ../../etc\n",
		"an extension that is a map":  head + "    systemExtensions:\n        officialExtensions:\n            - name: x\n",
		"not YAML":                    "{{{",
		"empty":                       "",
	} {
		if _, ok := extensionsOf(idOf(text), []byte(text)); ok {
			t.Errorf("%s: taken", name)
		}
	}
	// The id is the factory's, the text another's.
	if _, ok := extensionsOf(other, []byte(factoryTexts[empty])); ok {
		t.Error("a text whose SHA-256 is not the id was taken")
	}
	many := head + "    systemExtensions:\n        officialExtensions:\n" + strings.Repeat("            - siderolabs/x\n", maxExtensions+1)
	if _, ok := extensionsOf(idOf(many), []byte(many)); ok {
		t.Error("more extensions than the bound were taken")
	}
}

// A named schematic is read once and checked before any machine changes:
// the run is refused when the factory's text is not official extensions
// only or not the id's, when the factory does not have it or cannot be
// read; nothing is read when no machine is to change.
func TestANamedSchematicIsCheckedBeforeAnyMachine(t *testing.T) {
	kernelArgs := "customization:\n    extraKernelArgs:\n        - talos.experimental.wipe=system\n"
	for _, tc := range []struct {
		name  string
		named string
		texts map[string]string
		err   error
		why   Reason
	}{
		{"official extensions", other, nil, nil, ""},
		{"extra kernel arguments", idOf(kernelArgs), map[string]string{idOf(kernelArgs): kernelArgs}, nil, ReasonNotExtensionsOnly},
		{"another text than the id's", other, map[string]string{other: factoryTexts[empty]}, nil, ReasonNotExtensionsOnly},
		{"not at the factory", other, map[string]string{}, nil, ReasonNoInstaller},
		{"larger than its bound", other, nil, ErrSchematicTooLarge, ReasonNotExtensionsOnly},
		{"the factory not reached", other, nil, ErrRegistryUnreachable, ReasonRegistry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			for _, m := range c.machines {
				m.src = Source{Schematic: tc.named, Factory: FactoryURL, Platform: "metal"}
			}
			c.schematics, c.schematicErr = tc.texts, tc.err
			var images []string
			rq := req()
			rq.Schematic, rq.SchematicOverride = tc.named, true
			rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Verifier = namedVerifier{c, tc.named, &images} }).Run(context.Background(), rq, Control{})
			reads := 1
			if tc.why == ReasonRegistry {
				// Asked again within ReadRetry: the factory said nothing.
				reads = int(DefaultReadRetry / DefaultPoll)
			}
			if c.schematicReads != reads {
				t.Errorf("the schematic was read %d times", c.schematicReads)
			}
			if tc.why == "" {
				if rep.End != "" {
					t.Fatalf("ended %q, %q: %v", rep.End, rep.Refused, states(rep))
				}
				return
			}
			if rep.End != EndRefused || rep.Refused != tc.why {
				t.Fatalf("ended %q, %q; want refused, %q", rep.End, rep.Refused, tc.why)
			}
			if len(c.writes) != 0 || c.resolves != 0 {
				t.Errorf("written %v, resolved %d", c.writes, c.resolves)
			}
		})
	}
	t.Run("no machine to change", func(t *testing.T) {
		c := newCluster(1, 1)
		for _, m := range c.machines {
			m.version = target
		}
		rq := req()
		rq.Schematic, rq.SchematicOverride = other, true
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), rq, Control{})
		if rep.End != "" || c.schematicReads != 0 || len(c.writes) != 0 {
			t.Errorf("ended %q (%v), read %d, written %v", rep.End, states(rep), c.schematicReads, c.writes)
		}
	})
}

// A named schematic never takes away what a machine's own schematic holds
// besides official extensions: a machine whose own (a public factory's,
// readable) holds an overlay, kernel arguments or anything else is refused
// before any machine changes, also with the acknowledgement. An own of
// official extensions only may be replaced. Each own schematic is read
// once; the machine whose own is the named one is not read.
func TestAMachinesOwnSchematicIsNotTakenAway(t *testing.T) {
	const iscsi = "613e1592b2da41ae5e265e8789429f22e121aab91cb4deb6bc3c0b6262961245"
	kernelArgs := "customization:\n    extraKernelArgs:\n        - console=ttyS1\n    systemExtensions:\n        officialExtensions:\n            - siderolabs/qemu-guest-agent\n"
	overlay := "overlay:\n    image: ghcr.io/siderolabs/sbc-raspberry-pi\n    name: rpi_generic\ncustomization: {}\n"
	texts := map[string]string{
		other: factoryTexts[other], empty: factoryTexts[empty], idOf(kernelArgs): kernelArgs, idOf(overlay): overlay,
		iscsi: "customization:\n    systemExtensions:\n        officialExtensions:\n            - siderolabs/iscsi-tools\n            - siderolabs/util-linux-tools\n",
	}
	for _, tc := range []struct {
		name  string
		owns  []string // the three machines' own schematics
		why   Reason
		reads int
	}{
		{"official extensions only, the same on every machine", []string{iscsi, iscsi, iscsi}, "", 2},
		{"official extensions only, two of them and the named one", []string{iscsi, empty, other}, "", 3},
		{"kernel arguments on one", []string{iscsi, iscsi, idOf(kernelArgs)}, ReasonOwnNotExtensionsOnly, 3},
		{"an overlay on one", []string{other, idOf(overlay), iscsi}, ReasonOwnNotExtensionsOnly, 2},
		{"not at the factory", []string{iscsi, strings.Repeat("ab", 32), iscsi}, ReasonOwnNotExtensionsOnly, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			for i, m := range c.machines {
				m.src = Source{Schematic: tc.owns[i], Factory: FactoryURL, Platform: "metal"}
			}
			c.schematics = texts
			var images []string
			rq := req()
			rq.Schematic, rq.SchematicOverride = other, true
			rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Verifier = namedVerifier{c, other, &images} }).Run(context.Background(), rq, Control{})
			if (tc.why == "" && c.schematicReads != tc.reads) || c.schematicReads > tc.reads {
				// A refusal stops at the machine it is about: fewer reads.
				t.Errorf("read %d schematics, want %d", c.schematicReads, tc.reads)
			}
			if tc.why == "" {
				if rep.End != "" {
					t.Fatalf("ended %q, %q: %v", rep.End, rep.Refused, states(rep))
				}
				return
			}
			if rep.End != EndRefused || rep.Refused != tc.why || len(c.writes) != 0 {
				t.Fatalf("ended %q, %q, written %v; want refused, %q", rep.End, rep.Refused, c.writes, tc.why)
			}
		})
	}
	t.Run("kernel arguments on a machine of another factory", func(t *testing.T) {
		// Ids name content: the public factory's text of that id is the
		// machine's schematic, whichever factory built its image.
		c := newCluster(1, 2)
		for _, m := range c.machines {
			m.src = Source{Schematic: iscsi, Factory: FactoryURL, Platform: "metal"}
		}
		c.machines[2].src = Source{Schematic: idOf(kernelArgs), Factory: "https://factory.example.com", Platform: "metal"}
		c.schematics = texts
		rq := req()
		rq.Schematic, rq.SchematicOverride = other, true
		var images []string
		rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Verifier = namedVerifier{c, other, &images} }).Run(context.Background(), rq, Control{})
		if rep.End != EndRefused || rep.Refused != ReasonOwnNotExtensionsOnly || len(c.writes) != 0 {
			t.Errorf("ended %q, %q, written %v; want refused, %q", rep.End, rep.Refused, c.writes, ReasonOwnNotExtensionsOnly)
		}
	})
	t.Run("the factory not reached", func(t *testing.T) {
		c := newCluster(1, 1)
		for _, m := range c.machines {
			m.src = Source{Schematic: iscsi, Factory: FactoryURL, Platform: "metal"}
		}
		c.schematics = texts
		reg := failingOwn{fr{c}, iscsi}
		rq := req()
		rq.Schematic, rq.SchematicOverride = other, true
		rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Registry = reg }).Run(context.Background(), rq, Control{})
		if rep.End != EndRefused || rep.Refused != ReasonRegistry || len(c.writes) != 0 {
			t.Errorf("ended %q, %q, written %v", rep.End, rep.Refused, c.writes)
		}
	})
}

// failingOwn is the fake registry whose read of one schematic fails.
type failingOwn struct {
	fr
	failing string
}

func (r failingOwn) Schematic(ctx context.Context, id string) ([]byte, error) {
	if id == r.failing {
		return nil, ErrRegistryUnreachable
	}
	return r.fr.Schematic(ctx, id)
}
