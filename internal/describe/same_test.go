package describe

import (
	"fmt"
	"slices"
	"testing"
)

func sameRef() *Description {
	return &Description{
		Name:     "c",
		Versions: Versions{Talos: "v1.14.7", Kubernetes: "v1.36.3", Contract: "v1.14"},
		Base:     BaseImported,
		Machines: []Machine{
			{Name: "cp-1", Match: Match{Key: "hostname", Value: "cp-1"}, Role: "controlplane"},
			{Name: "w-1", Match: Match{Key: "address", Value: "10.0.0.21"}, Role: "worker", Groups: []string{"edge"}},
		},
		Layers: []Layer{
			{To: Target{All: true}, File: "layers/all.yaml", Text: "machine: {}\n"},
			{To: Target{Group: "edge"}, File: "layers/edge.yaml", Text: "machine:\n  nodeLabels: {edge: \"true\"}\n"},
		},
	}
}

func TestDifferencesNamesWhatAVersionChanges(t *testing.T) {
	if d := Differences(sameRef(), sameRef()); d != nil {
		t.Fatalf("the same: %v", d)
	}
	// What is the writer's own counts for nothing: names, files, a group
	// written as the machine it reaches.
	own := sameRef()
	own.Name = "other"
	own.Machines[0].Name = "first"
	own.Machines[1].Name, own.Machines[1].Groups = "second", nil
	own.Layers[0].File = "all.yaml"
	own.Layers[1] = Layer{To: Target{Machine: "second"}, File: "patches/second.yaml", Text: own.Layers[1].Text}
	if d := Differences(sameRef(), own); d != nil {
		t.Fatalf("the writer's own: %v", d)
	}
	if Fingerprint(own) != Fingerprint(sameRef()) {
		t.Error("the writer's own changed the fingerprint")
	}
	for _, c := range []struct {
		name string
		edit func(*Description)
		want string
	}{
		{"a stale Kubernetes", func(d *Description) { d.Versions.Kubernetes = "v1.35.1" }, "versions.kubernetes is v1.36.3 in the hub, v1.35.1 in the version sent"},
		{"another contract", func(d *Description) { d.Versions.Contract = "v1.13" }, "versions.contract is v1.14 in the hub, v1.13 in the version sent"},
		{"another base", func(d *Description) { d.Base = BaseGenerated }, "base is imported in the hub, generated in the version sent"},
		{"another text", func(d *Description) { d.Layers[0].Text = "machine: {}  # a comment\n" }, "layer 1 (role controlplane) has another text"},
		{"another target", func(d *Description) { d.Layers[0].To = Target{Role: "controlplane"} }, "layer 2 reaches role worker in the hub, machine address 10.0.0.21 in the version sent"},
		{"a layer gone", func(d *Description) { d.Layers = d.Layers[:1] }, "layer 3 (machine address 10.0.0.21) is in the hub and not in the version sent"},
		{"a layer more", func(d *Description) { d.Layers = append(d.Layers, Layer{To: Target{Role: "worker"}, Text: "x: 1\n"}) }, "layer 3 reaches machine address 10.0.0.21 in the hub, role worker in the version sent"},
		{"another role", func(d *Description) { d.Machines[1].Role = "controlplane" }, "layer 3 (machine address 10.0.0.21) is for a machine described as worker in the hub, as controlplane in the version sent"},
		{"replace", func(d *Description) { d.Layers[0].Replace = []string{"machine.network"} }, "the version sent does not render: the hub does not apply replace yet: render this description offline, or write the layer without it"},
	} {
		got := sameRef()
		c.edit(got)
		if d := Differences(sameRef(), got); !slices.Contains(d, c.want) {
			t.Errorf("%s: %v", c.name, d)
		}
		if Fingerprint(got) == Fingerprint(sameRef()) {
			t.Errorf("%s: the same fingerprint", c.name)
		}
	}
}

func TestDifferencesAreBounded(t *testing.T) {
	got := sameRef()
	for i := range 20 {
		got.Layers = append(got.Layers, Layer{To: Target{Role: "worker"}, Text: fmt.Sprintf("n: %d\n", i)})
	}
	d := Differences(sameRef(), got)
	if len(d) != maxDifferences+1 || d[maxDifferences] != "and 11 more" {
		t.Fatalf("%d: %v", len(d), d)
	}
}

// A field's length goes before it, so that text moved from one field into
// the next is another fingerprint.
func TestFingerprintKeepsFieldsApart(t *testing.T) {
	a, b := sameRef(), sameRef()
	a.Versions.Talos, a.Versions.Kubernetes = "v1.14.7v", "1.36.3"
	b.Versions.Talos, b.Versions.Kubernetes = "v1.14.7", "v1.36.3"
	if Fingerprint(a) == Fingerprint(b) {
		t.Error("fields ran into each other")
	}
}

// With a generated base the intent covers the machines described, so they
// are compared, by key and role; with an imported one the layers reach
// every machine of a role, and a machine no layer names is no difference.
// Their names and order are the writer's own with either.
func TestTheMachinesOfAGeneratedBaseAreCompared(t *testing.T) {
	more := func(base string) *Description {
		d := sameRef()
		d.Base = base
		d.Machines = append(d.Machines, Machine{Name: "w-2", Match: Match{Key: "hostname", Value: "w-2"}, Role: "worker"})
		return d
	}
	ref := func(base string) *Description {
		d := sameRef()
		d.Base = base
		return d
	}
	if d := Differences(ref(BaseImported), more(BaseImported)); d != nil || Fingerprint(ref(BaseImported)) != Fingerprint(more(BaseImported)) {
		t.Errorf("a machine no layer names, base imported: %v", d)
	}
	for _, c := range []struct {
		name      string
		hub, sent *Description
		want      string
	}{
		{"a machine more", ref(BaseGenerated), more(BaseGenerated), "machine hostname w-2 (worker) is described in the version sent and not in the hub"},
		{"a machine less", more(BaseGenerated), ref(BaseGenerated), "machine hostname w-2 (worker) is described in the hub and not in the version sent"},
	} {
		if d := Differences(c.hub, c.sent); !slices.Equal(d, []string{c.want}) {
			t.Errorf("%s: %v, want %q", c.name, d, c.want)
		}
		if Fingerprint(c.hub) == Fingerprint(c.sent) {
			t.Errorf("%s: the same fingerprint", c.name)
		}
	}
	own := more(BaseGenerated)
	slices.Reverse(own.Machines)
	own.Machines[0].Name = "third"
	if d := Differences(more(BaseGenerated), own); d != nil || Fingerprint(own) != Fingerprint(more(BaseGenerated)) {
		t.Errorf("the machines' names and order: %v", d)
	}
}
