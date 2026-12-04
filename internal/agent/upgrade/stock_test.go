package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/cosi-project/runtime/pkg/state/impl/namespaced"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"

	"github.com/minosfleet/minosd/internal/agent/observe"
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
		{"no schematic, no extension", Source{NoSchematic: true, Platform: "metal", Arch: "amd64"}, ""},
		{"no schematic, no extension, arm64", Source{NoSchematic: true, Platform: "metal", Arch: "arm64"}, ReasonStockArch},
		{"no schematic, no extension, arch not read", Source{NoSchematic: true, Platform: "metal"}, ReasonStockArch},
		{"no schematic, no extension, AMD64", Source{NoSchematic: true, Platform: "metal", Arch: "AMD64"}, ReasonStockArch},
		{"no schematic, extensions", Source{NoSchematic: true, Extensions: 2, Platform: "metal", Arch: "amd64"}, ReasonExtensionsNoSchematic},
		{"no schematic, its extensions not read", Source{Platform: "metal"}, ReasonSchematic},
		{"no schematic said, with a schematic", Source{NoSchematic: true, Schematic: empty, Platform: "metal"}, ReasonSchematic},
		{"no schematic said, with a factory", Source{NoSchematic: true, Factory: FactoryURL, Platform: "metal"}, ReasonSchematic},
		{"no schematic, no extension, secure boot", Source{NoSchematic: true, Platform: "metal", SecureBoot: true, Arch: "amd64"}, ReasonSecureBoot},
		{"no schematic, no extension, no platform", Source{NoSchematic: true, Arch: "amd64"}, ReasonPlatform},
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
		arch     string
		res      []resource.Resource
		listFail bool
		want     Source
		fails    bool
	}{
		{"1.14, a schematic", "v1.14.6", "amd64", []resource.Resource{schematic()}, false, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.14, a schematic, the list not read", "v1.14.6", "amd64", []resource.Resource{schematic()}, true, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.14, none, no extension", "v1.14.6", "amd64", nil, false, Source{NoSchematic: true, Arch: "amd64"}, false},
		{"1.14, none, an extension", "v1.14.6", "amd64", []resource.Resource{ext("iscsi-tools", "v0.2.0", "Sidero Labs")}, false, Source{NoSchematic: true, Extensions: 1, Arch: "amd64"}, false},
		{"1.14, none, the list fails", "v1.14.6", "amd64", nil, true, Source{}, false},
		{"1.13, the schematic extension", "v1.13.13", "amd64", []resource.Resource{ext("schematic", empty, "Image Factory (https://factory.talos.dev)")}, false, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.13, none, no extension", "v1.13.13", "amd64", nil, false, Source{NoSchematic: true, Arch: "amd64"}, false},
		{"1.13, none, an extension", "v1.13.13", "amd64", []resource.Resource{ext("iscsi-tools", "v0.2.0", "Sidero Labs")}, false, Source{NoSchematic: true, Extensions: 1, Arch: "amd64"}, false},
		{"1.14, none, the schematic extension without its resource", "v1.14.6", "amd64", []resource.Resource{ext("schematic", "", "Image Factory")}, false, Source{NoSchematic: true, Extensions: 1, Arch: "amd64"}, false},
		{"1.14, none, no extension, arm64", "v1.14.6", "arm64", nil, false, Source{NoSchematic: true, Arch: "arm64"}, false},
		{"1.14, none, no extension, the version not read", "v1.14.6", "", nil, false, Source{NoSchematic: true}, false},
		{"1.14, a schematic, the arch not read for it", "v1.14.6", "arm64", []resource.Resource{schematic()}, false, Source{Schematic: empty, Factory: FactoryURL}, false},
		{"1.13, the list fails", "v1.13.13", "amd64", nil, true, Source{}, true},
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
			got, err := (&talos{TalosReader: archOnly{node: "10.0.0.10", arch: tc.arch}, c: &client.Client{COSI: st}}).Source(ctx, "10.0.0.10", tc.tag)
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

// archOnly is a Talos reader that answers Version of node with arch, ""
// as a version that cannot be read; any other node answers another arch,
// so that a read of the wrong machine goes red.
type archOnly struct {
	observe.TalosReader
	node, arch string
}

func (a archOnly) Version(_ context.Context, node string) (observe.Version, error) {
	if node != a.node {
		// The machine asked about is another: the arch must be its own.
		return observe.Version{Tag: "v1.14.6", Arch: "s390x"}, nil
	}
	if a.arch == "" {
		return observe.Version{}, errors.New("unavailable")
	}
	return observe.Version{Tag: "v1.14.6", Arch: a.arch}, nil
}

// listFails is a state whose List of ExtensionStatus fails.
type listFails struct{ state.State }

func (s listFails) List(ctx context.Context, kind resource.Kind, opts ...state.ListOption) (resource.List, error) {
	if kind.Type() == runtime.ExtensionStatusType {
		return resource.List{}, errors.New("unavailable")
	}
	return s.State.List(ctx, kind, opts...)
}

// other is a schematic of the factory other than the empty one.
const other = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"

// namedVerifier passes a signature of the installer of the named
// schematic only, and records every image it was asked of.
type namedVerifier struct {
	c      *cluster
	named  string
	images *[]string
}

func (v namedVerifier) Check(b []byte, d, image string) string {
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	*v.images = append(*v.images, image)
	if !regexp.MustCompile(`^[a-z0-9-]+-installer/` + v.named + `$`).MatchString(image) {
		return "otherInstaller"
	}
	if string(b) != "signed "+d {
		return "otherDigest"
	}
	return ""
}

// A schematic named in the request replaces each machine's own: the
// installer is the factory's of that schematic, verified for it. Where it
// is not a machine's own (another schematic, extensions without one,
// another factory), the run is refused before any machine changes unless
// the owner acknowledged it; a machine whose own cannot be read is refused
// whatever was acknowledged, and so is secure boot.
func TestANamedSchematic(t *testing.T) {
	for _, tc := range []struct {
		name     string
		src      Source
		named    string
		override bool
		why      Reason
	}{
		{"the machine's own, not acknowledged", Source{Schematic: other, Factory: FactoryURL, Platform: "metal"}, other, false, ""},
		{"the empty one on a stock machine, not acknowledged", Source{NoSchematic: true, Platform: "metal", Arch: "amd64"}, empty, false, ""},
		{"on a stock-looking arm64 machine, not acknowledged", Source{NoSchematic: true, Platform: "metal", Arch: "arm64"}, other, false, ReasonSchematicNotAck},
		{"on a stock-looking arm64 machine, acknowledged", Source{NoSchematic: true, Platform: "metal", Arch: "arm64"}, other, true, ""},
		{"the empty one on a stock-looking arm64 machine, not acknowledged", Source{NoSchematic: true, Platform: "metal", Arch: "arm64"}, empty, false, ReasonSchematicNotAck},
		{"another, not acknowledged", Source{Schematic: empty, Factory: FactoryURL, Platform: "metal"}, other, false, ReasonSchematicNotAck},
		{"another, acknowledged", Source{Schematic: empty, Factory: FactoryURL, Platform: "metal"}, other, true, ""},
		{"extensions without a schematic, not acknowledged", Source{NoSchematic: true, Extensions: 1, Platform: "metal"}, other, false, ReasonSchematicNotAck},
		{"extensions without a schematic, acknowledged", Source{NoSchematic: true, Extensions: 1, Platform: "metal"}, other, true, ""},
		{"another factory's, not acknowledged", Source{Schematic: other, Factory: "https://factory.example.com", Platform: "metal"}, other, false, ReasonSchematicNotAck},
		{"another factory's, acknowledged", Source{Schematic: other, Factory: "https://factory.example.com", Platform: "metal"}, other, true, ""},
		{"not read, acknowledged", Source{Platform: "metal"}, other, true, ReasonSchematic},
		{"secure boot, acknowledged", Source{Schematic: empty, Factory: FactoryURL, Platform: "metal", SecureBoot: true}, other, true, ReasonSecureBoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			for _, m := range c.machines {
				// The others run the named schematic: only the third
				// machine is in question.
				m.src = Source{Schematic: tc.named, Factory: FactoryURL, Platform: "metal"}
			}
			c.machines[2].src = tc.src
			var images []string
			rq := req()
			rq.Schematic, rq.SchematicOverride = tc.named, tc.override
			rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Verifier = namedVerifier{c, tc.named, &images} }).Run(context.Background(), rq, Control{})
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
			for _, w := range c.writes {
				if kindOf(w) == "pull" && !regexp.MustCompile(` factory\.talos\.dev/metal-installer/`+tc.named+`@`+regexp.QuoteMeta(digest)+`$`).MatchString(w) {
					t.Errorf("not the named schematic's installer: %s", w)
				}
			}
			for _, im := range images {
				if im != "metal-installer/"+tc.named {
					t.Errorf("the signature was checked for %s", im)
				}
			}
		})
	}
}

// A request whose schematic is not of its form, or that acknowledges an
// override without naming a schematic, is not valid: refused before any
// machine changes.
func TestANamedSchematicOutOfItsForm(t *testing.T) {
	for name, edit := range map[string]func(*Request){
		"upper case":                    func(r *Request) { r.Schematic = strings.ToUpper(other) },
		"short":                         func(r *Request) { r.Schematic, r.SchematicOverride = other[:63], true },
		"acknowledged, none named":      func(r *Request) { r.SchematicOverride = true },
		"a repository instead of an id": func(r *Request) { r.Schematic = "ghcr.io/x/installer" },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(1, 1)
			rq := req()
			edit(&rq)
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), rq, Control{})
			if rep.End != EndRefused || rep.Refused != ReasonBadRequest || len(c.writes) != 0 {
				t.Errorf("%+v, writes %v", rep, c.writes)
			}
		})
	}
}
