package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/cosi-project/runtime/pkg/state/impl/namespaced"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
)

// The empty schematic is the factory's schematic without customizations:
// the SHA-256 of its canonical form, never a string typed from memory.
func TestTheEmptySchematicIsTheFactorys(t *testing.T) {
	sum := sha256.Sum256([]byte("customization: {}\n"))
	if got := hex.EncodeToString(sum[:]); got != EmptySchematic {
		t.Fatalf("the empty schematic is %s, the constant says %s", got, EmptySchematic)
	}
}

// A machine with no schematic and no extension was installed from Talos's
// own installer: it is upgraded with the factory's installer of the empty
// schematic for its platform, resolved to a digest and verified as any
// other. One with extensions, or whose list was not read, is refused
// before any machine changes.
func TestAMachineWithoutASchematic(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  Source
		why  Reason
	}{
		{"no schematic, no extension", Source{NoSchematic: true, Platform: "metal"}, ""},
		{"no schematic, extensions", Source{NoSchematic: true, Extensions: 2, Platform: "metal"}, ReasonExtensionsNoSchematic},
		{"no schematic, its extensions not read", Source{Platform: "metal"}, ReasonSchematic},
		{"no schematic said, with a schematic", Source{NoSchematic: true, Schematic: empty, Platform: "metal"}, ReasonSchematic},
		{"no schematic said, with a factory", Source{NoSchematic: true, Factory: FactoryURL, Platform: "metal"}, ReasonSchematic},
		{"no schematic, no extension, secure boot", Source{NoSchematic: true, Platform: "metal", SecureBoot: true}, ReasonSecureBoot},
		{"no schematic, no extension, no platform", Source{NoSchematic: true}, ReasonPlatform},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			// One stock worker among machines of the empty schematic.
			c.machines[2].src = tc.src
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
			if tc.why != "" {
				if rep.End != EndRefused || rep.Refused != tc.why {
					t.Fatalf("ended %q, %q; want refused, %q", rep.End, rep.Refused, tc.why)
				}
				if len(c.writes) != 0 {
					t.Errorf("written: %v", c.writes)
				}
				return
			}
			if rep.End != "" {
				t.Fatalf("ended %q, %q: %v", rep.End, rep.Refused, states(rep))
			}
			pulled := false
			for _, w := range c.writes {
				if kindOf(w) != "pull" || !containsAddr(w, "10.0.1.11") {
					continue
				}
				pulled = true
				if !regexp.MustCompile(` factory\.talos\.dev/metal-installer/` + EmptySchematic + `@` + regexp.QuoteMeta(digest) + `$`).MatchString(w) {
					t.Errorf("not the empty schematic's installer by the verified digest: %s", w)
				}
			}
			if !pulled {
				t.Errorf("the stock machine was not pulled: %v", c.writes)
			}
		})
	}
}

// What the Talos side says of a machine's schematic and extensions, read
// from Talos's own resources: on 1.14 the ExtensionStatus list is read only
// when ImageFactorySchematic is absent, and a list that fails leaves the
// machine without a source the engine takes; on 1.13 the list is the one
// read, and a list that fails fails the read.
func TestTheSourceFromTalossResources(t *testing.T) {
	ext := func(name, version, author string) *runtime.ExtensionStatus {
		r := runtime.NewExtensionStatus(runtime.NamespaceName, name)
		r.TypedSpec().Metadata.Name, r.TypedSpec().Metadata.Version, r.TypedSpec().Metadata.Author = name, version, author
		return r
	}
	schematic := func() *runtime.ImageFactorySchematic {
		r := runtime.NewImageFactorySchematic(runtime.NamespaceName, runtime.ImageFactorySchematicID)
		r.TypedSpec().SchematicID, r.TypedSpec().APIURL = empty, FactoryURL
		return r
	}
	for _, tc := range []struct {
		name     string
		tag      string
		res      []resource.Resource
		listFail bool
		want     Source
		fails    bool
	}{
		{"1.14, a schematic", "v1.14.6", []resource.Resource{schematic()}, false, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.14, a schematic, the list not read", "v1.14.6", []resource.Resource{schematic()}, true, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.14, none, no extension", "v1.14.6", nil, false, Source{NoSchematic: true}, false},
		{"1.14, none, an extension", "v1.14.6", []resource.Resource{ext("iscsi-tools", "v0.2.0", "Sidero Labs")}, false, Source{NoSchematic: true, Extensions: 1}, false},
		{"1.14, none, the list fails", "v1.14.6", nil, true, Source{}, false},
		{"1.13, the schematic extension", "v1.13.13", []resource.Resource{ext("schematic", empty, "Image Factory (https://factory.talos.dev)")}, false, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.13, none, no extension", "v1.13.13", nil, false, Source{NoSchematic: true}, false},
		{"1.13, none, an extension", "v1.13.13", []resource.Resource{ext("iscsi-tools", "v0.2.0", "Sidero Labs")}, false, Source{NoSchematic: true, Extensions: 1}, false},
		{"1.13, the list fails", "v1.13.13", nil, true, Source{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := state.WrapCore(namespaced.NewState(inmem.Build))
			pm := runtime.NewPlatformMetadataSpec(runtime.NamespaceName, runtime.PlatformMetadataID)
			pm.TypedSpec().Platform = "metal"
			for _, r := range append(tc.res, pm, runtime.NewSecurityStateSpec(runtime.NamespaceName)) {
				if err := st.Create(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			if tc.listFail {
				st = listFails{st}
			}
			got, err := (&talos{c: &client.Client{COSI: st}}).Source(ctx, "10.0.0.10", tc.tag)
			if tc.fails {
				if err == nil {
					t.Fatalf("read %+v, want a failure", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.want.Platform = "metal"
			if got != tc.want {
				t.Errorf("read %+v, want %+v", got, tc.want)
			}
		})
	}
}

// listFails is a state whose List of ExtensionStatus fails.
type listFails struct{ state.State }

func (s listFails) List(ctx context.Context, kind resource.Kind, opts ...state.ListOption) (resource.List, error) {
	if kind.Type() == runtime.ExtensionStatusType {
		return resource.List{}, errors.New("unavailable")
	}
	return s.State.List(ctx, kind, opts...)
}
