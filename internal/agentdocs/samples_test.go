package agentdocs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	talosresource "github.com/siderolabs/talos/pkg/machinery/resources/config"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/talostest"
)

// samples are the product's sample machine configurations of the lines it
// supports today, which hold none of the agent's documents: the generated
// bases and the gen-config corpus, the corpus's patches over each, and a
// configuration generated now for every contract of 1.13 and 1.14.
func samples(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	read := func(glob string) []string {
		files, err := filepath.Glob(glob)
		if err != nil || len(files) == 0 {
			t.Fatalf("no samples at %s: %v", glob, err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[filepath.Base(f)] = b
		}
		return files
	}
	read("../talosbase/testdata/bases/1.1[34]-*.yaml")
	read("../intent/testdata/corpus/gen-config-*.yaml")
	patches, err := filepath.Glob("../intent/testdata/corpus/patch-*.yaml")
	if err != nil || len(patches) == 0 {
		t.Fatalf("no patches: %v", err)
	}
	for _, base := range []string{"gen-config-1.13-controlplane.yaml", "gen-config-1.14-controlplane.yaml", "gen-config-1.13-worker.yaml", "gen-config-1.14-worker.yaml"} {
		for _, pf := range patches {
			pb, err := os.ReadFile(pf)
			if err != nil {
				t.Fatal(err)
			}
			patch, err := configpatcher.LoadPatch(pb)
			if err != nil {
				t.Fatalf("%s: %v", pf, err)
			}
			o, err := configpatcher.Apply(configpatcher.WithBytes(out[base]), []configpatcher.Patch{patch})
			if err != nil {
				continue // a patch of another line's documents
			}
			b, err := o.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			out[base+"+"+filepath.Base(pf)] = b
		}
	}
	for _, vc := range []*config.VersionContract{config.TalosVersion1_13, config.TalosVersion1_14} {
		in, err := talostest.NewInput("minosd-samples", "https://10.255.0.1:6443", talostest.Kubernetes, vc)
		if err != nil {
			t.Fatal(err)
		}
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			p, err := in.Config(mt)
			if err != nil {
				t.Fatal(err)
			}
			b, err := p.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			out["generated-"+vc.String()+"-"+mt.String()] = b
		}
	}
	return out
}

// throughTalos is a configuration as the agent's Talos client gives it: a
// MachineConfig resource encoded by the machine and decoded by the client,
// with Talos's own codec.
func throughTalos(t *testing.T, raw []byte) config.Provider {
	t.Helper()
	p, err := configloader.NewFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	return throughResource(t, p)
}

func throughResource(t *testing.T, p config.Provider) config.Provider {
	t.Helper()
	sent := talosresource.NewMachineConfig(p)
	b, err := sent.Spec().(interface{ MarshalProto() ([]byte, error) }).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	var got talosresource.MachineConfig
	md := resource.NewMetadata(talosresource.NamespaceName, talosresource.MachineConfigType, talosresource.ActiveID, resource.VersionUndefined)
	if err := got.UnmarshalProto(&md, b); err != nil {
		t.Fatal(err)
	}
	return got.Provider()
}

// Today's clusters, on 1.13 and 1.14, hold none of the agent's documents:
// every reader gives their configuration byte for byte as Talos gives it,
// with nothing left out, so that every report, digest and text made of it
// is what it was before the split.
func TestTodaysConfigurationsReadByteForByte(t *testing.T) {
	all := samples(t)
	names := make([]string, 0, len(all))
	for name := range all {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) < 20 {
		t.Fatalf("only %d samples: %v", len(names), names)
	}
	read := 0
	for _, name := range names {
		raw := all[name]
		first, err := configloader.NewFromBytes(raw)
		if err != nil {
			// A sample with placeholders where Talos has keys: no machine
			// gives it.
			t.Logf("%s: not a configuration Talos's loader reads", name)
			continue
		}
		read++
		given, err := throughResource(t, first).Bytes()
		if err != nil {
			t.Fatal(err)
		}
		for how, read := range map[string]func() (agentdocs.Machine, error){
			"the readers' function":      func() (agentdocs.Machine, error) { return observe.ReadConfig(throughTalos(t, raw)) },
			"the readers' text":          func() (agentdocs.Machine, error) { return observe.ReadConfigBytes(given) },
			"agentdocs, of the text":     func() (agentdocs.Machine, error) { return agentdocs.Parse(given) },
			"agentdocs, of the provider": func() (agentdocs.Machine, error) { return agentdocs.Read(throughTalos(t, raw)) },
		} {
			m, err := read()
			if err != nil {
				t.Errorf("%s, %s: %v", name, how, err)
				continue
			}
			got, err := m.Bytes()
			if err != nil || !bytes.Equal(got, given) {
				t.Errorf("%s, %s: the owner's part is not the configuration as Talos gives it (%v)", name, how, err)
			}
			if l, err := m.Left(); err != nil || l != (agentdocs.Left{}) {
				t.Errorf("%s, %s: left out %+v (%v)", name, how, l, err)
			}
		}
	}
	if read < 20 {
		t.Fatalf("only %d of %d samples read", read, len(names))
	}
	t.Logf("%d sample configurations read through Talos's codec", read)
}
