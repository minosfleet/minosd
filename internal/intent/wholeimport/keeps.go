package wholeimport

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	configconfig "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// A removal (!remove) that leaves the field on the machine: the settings
// cannot be given to it, and a report that names nothing there would say
// it matches. Talos keeps a field the settings remove in two ways.
//
//   - It puts it back: the rendering, after Talos's patcher and the fields
//     upgrades own taken from the machine, still holds the path.
//   - It takes the setting from another document. From the 1.14 contract
//     Talos generates several settings of the machine configuration as
//     documents of their own (the kubelet's as KubeletConfig, the host
//     name as HostnameConfig, ...) and refuses the old field beside such a
//     document (each document's V1Alpha1ConflictValidate, Talos machinery
//     config/container). On such a machine
//     `machine.kubelet.defaultRuntimeSeccompProfileEnabled: !remove`
//     removes nothing: the machine configuration does not hold the field,
//     and the kubelet keeps the default seccomp profile KubeletConfig sets
//     (machinery config/generate/kubernetes.go). The removal is said in
//     the other document.

// errKeepsUnknown says that what Talos does with a removal is not decided.
var errKeepsUnknown = errors.New("wholeimport: whether Talos keeps a field the settings remove is not known")

// settingsRemovals are the settings' removals: a !remove at a path, or a document
// deleted whole (Path "").
func settingsRemovals(leaves []settingsmerge.Leaf) []settingsmerge.Leaf {
	var out []settingsmerge.Leaf
	for _, l := range leaves {
		n := l.Node()
		switch {
		case l.Made():
		case len(l.Names) == 1 && l.Names[0] == "$patch":
			if n.Kind == yaml.ScalarNode && n.Value == "delete" {
				out = append(out, l)
			}
		case n.Kind == yaml.ScalarNode && n.Tag == talosbase.RemoveTag:
			out = append(out, l)
		}
	}
	return out
}

// KeptInRendering are the removals whose path, or document, the rendering
// still holds.
func KeptInRendering(leaves []settingsmerge.Leaf, r Rendering) []intent.Path {
	var out []intent.Path
	for _, l := range settingsRemovals(leaves) {
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			if slices.Contains(r.Documents, l.Document) {
				out = append(out, intent.Path{Document: l.Document})
			}
			continue
		}
		lp := intent.RenderNames(l.Names)
		if slices.ContainsFunc(r.Sources, func(s Source) bool {
			return s.Path.Document == l.Document && (s.Path.Path == lp || strings.HasPrefix(s.Path.Path, lp+".") || strings.HasPrefix(s.Path.Path, lp+"["))
		}) {
			out = append(out, intent.Path{Document: l.Document, Path: lp})
		}
	}
	return out
}

// KeptElsewhere are the removals of the machine configuration's fields
// that another document of out governs: Talos's own check of that
// document (V1Alpha1ConflictValidate) refuses out with the field set again
// in its machine configuration, and takes out as it is. The field is set
// to the first of a few values (probes) that Talos decodes into it; a
// field none of them decodes into, or a check that cannot be run, is an
// error: what Talos does with the removal is not decided.
//
// Such a removal is not in vain where it makes room for a document the
// settings bring (node labels moved from machine.nodeLabels to a
// KubeNodeConfig on a cluster brought from Talos 1.13): base, the
// configuration before the settings, does not hold the document and holds
// the field, beside which Talos refuses the document. Nor where the part
// that removes brings the document too, or a narrower one does: whoever
// removes the field there says the setting in its place, and on the
// machines whose base holds no such field the text is the same. A document
// a broader part brings, to a base without the field, stays as it was:
// that removal turns nothing off. order are the parts that reach the
// machine, broader first.
func KeptElsewhere(leaves []settingsmerge.Leaf, order []string, base, out config.Provider) ([]intent.Path, error) {
	by, undecided, err := Governed(context.Background(), leaves, order, base, out)
	if err != nil {
		return nil, err
	}
	if len(undecided) > 0 {
		return nil, errKeepsUnknown
	}
	var kept []intent.Path
	for _, g := range by {
		kept = append(kept, g.Path)
	}
	return kept, nil
}

// Govern is a field of the machine configuration the settings remove, and
// the kinds of the documents that govern it.
type Govern struct {
	Path  intent.Path
	Names []string
	Kinds []string
}

// Governed is KeptElsewhere with the documents that govern each field, and
// with the removals it cannot decide. The context bounds the work.
func Governed(ctx context.Context, leaves []settingsmerge.Leaf, order []string, base, out config.Provider) (_ []Govern, undecided []intent.Path, err error) {
	defer func() {
		if recover() != nil {
			err = errKeepsUnknown
		}
	}()
	// The documents that refuse the machine configuration beside them, by
	// kind and name, each with its kind.
	refusing := func(p config.Provider, cfg *v1alpha1.Config) map[string]string {
		got := map[string]string{}
		if cfg == nil {
			return got
		}
		for _, d := range p.Documents() {
			v, ok := d.(container.V1Alpha1ConflictValidator)
			if !ok {
				continue
			}
			id := d.Kind()
			if n, ok := d.(configconfig.NamedDocument); ok {
				id += "/" + n.Name()
			}
			if v.V1Alpha1ConflictValidate(cfg) != nil {
				got[id] = d.Kind()
			}
		}
		return got
	}
	if out.RawV1Alpha1() == nil {
		return nil, nil, nil
	}
	before := refusing(out, out.RawV1Alpha1())
	room := slices.Collect(maps.Values(refusing(out, base.RawV1Alpha1())))
	fields, err := machineFields(base)
	if err != nil {
		return nil, nil, errKeepsUnknown
	}
	// brought is the broadest part that sets something in a document of the
	// kind; -1 when none does.
	brought := func(kind string) int {
		at := -1
		for _, l := range leaves {
			if l.Document != kind && !strings.HasPrefix(l.Document, kind+"/") {
				continue
			}
			if i := slices.Index(order, l.Layer); at < 0 || i < at {
				at = i
			}
		}
		return at
	}
	inVain := func(l settingsmerge.Leaf, kind string) bool {
		if slices.ContainsFunc(base.Documents(), func(d configconfig.Document) bool { return d.Kind() == kind }) {
			return true
		}
		if slices.Contains(room, kind) && holds(fields, l.Names) {
			return false
		}
		by := brought(kind)
		return by < 0 || by < slices.Index(order, l.Layer)
	}
	var kept []Govern
	for _, l := range settingsRemovals(leaves) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if l.Document != "v1alpha1" || len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		at := intent.Path{Document: l.Document, Path: intent.RenderNames(l.Names)}
		probed := false
		for _, value := range probeValues {
			s, err := talosbase.Compile(probeText(l.Names, value))
			if err != nil {
				continue
			}
			p, err := talosbase.Render(out, s)
			if err != nil {
				continue
			}
			probed = true
			var kinds []string
			for id, kind := range refusing(p, p.RawV1Alpha1()) {
				if _, was := before[id]; !was && !slices.Contains(kinds, kind) && inVain(l, kind) {
					kinds = append(kinds, kind)
				}
			}
			if len(kinds) > 0 {
				slices.Sort(kinds)
				kept = append(kept, Govern{Path: at, Names: l.Names, Kinds: kinds})
			}
			break
		}
		if !probed {
			undecided = append(undecided, at)
		}
	}
	return kept, undecided, nil
}

// machineFields is the machine configuration of p as a tree; nil when it
// has none.
func machineFields(p config.Provider) (*yaml.Node, error) {
	cfg := p.RawV1Alpha1()
	if cfg == nil {
		return nil, nil
	}
	c, err := container.New(cfg)
	if err != nil {
		return nil, err
	}
	b, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil || len(doc.Content) != 1 {
		return nil, errKeepsUnknown
	}
	return doc.Content[0], nil
}

// holds says whether the tree holds a value at the names.
func holds(n *yaml.Node, names []string) bool {
	for _, name := range names {
		if n == nil || n.Kind != yaml.MappingNode {
			return false
		}
		n = settingsmerge.ValueAt(n, name)
	}
	return n != nil && n.Tag != "!!null" && (n.Kind == yaml.ScalarNode || len(n.Content) > 0)
}

// probeValues are the values a field is set to to ask Talos's checks
// about it, in turn: each that decodes is not empty, but the last two,
// which state a map or a list item.
var probeValues = []*yaml.Node{
	{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
	{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"},
	{Kind: yaml.ScalarNode, Tag: "!!str", Value: "x"},
	{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "x"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "x"}}},
	{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "x"}}},
	{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}},
	{Kind: yaml.MappingNode, Tag: "!!map"},
}

// probeText is a settings text that sets the field names to value.
func probeText(names []string, value *yaml.Node) []byte {
	n := value
	for i := len(names) - 1; i >= 0; i-- {
		n = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: names[i]}, n}}
	}
	b, err := yaml.Marshal(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{n}})
	if err != nil {
		return nil
	}
	return b
}
