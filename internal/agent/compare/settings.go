package compare

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// An intent of the settings form is the difference from Talos's generated
// base: its text and its layers are settings texts (talosbase.Compile:
// Talos patches with !replace, !remove and !kept). A machine's
// configuration is the base of the intent's contract, made from the
// machine's own inputs and the cluster's secrets bundle, with the parts
// that reach it merged narrower over broader and patched in, and the
// fields upgrades own taken from the machine. Rendered, it is read as a
// config import reads a machine (intent.ReadWhole: Talos's redaction first,
// every secret `!kept`), so that it is compared and applied on the whole
// form's path: what is compared and what leaves is never a secret, and an
// apply takes every secret from the machine.
//
// The text reaches every machine, an empty one included: a machine no
// layer reaches is held to the base and the text.

// SettingsParts reads an intent of the settings form: its text and its
// layers, in the order they take effect. A part that intent.CheckSettings
// refuses, a contract this agent makes no base for, or a removal (which
// that form does not take) refuses the whole intent, as Parts does.
func SettingsParts(in linkclient.Intent) ([]Part, error) {
	if !in.Settings || talosbase.ContractNamed(in.Contract) == nil || len(in.Removals) > 0 {
		return nil, ErrParts
	}
	check := func(text string) error {
		if text == "" {
			return nil
		}
		if _, why := intent.CheckSettings(text, intent.TalosRedaction); why != "" {
			return ErrParts
		}
		return nil
	}
	if err := check(in.Patches); err != nil {
		return nil, err
	}
	out := []Part{{Settings: true, Text: in.Patches, contract: in.Contract}}
	layers := slices.Clone(in.Layers)
	slices.SortStableFunc(layers, func(a, b linkclient.Layer) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	})
	for _, l := range layers {
		if l.ID == "" || len(l.Removals) > 0 {
			return nil, ErrParts
		}
		if err := check(l.Patches); err != nil {
			return nil, err
		}
		out = append(out, Part{Layer: l.ID, Settings: true, Text: l.Patches, contract: in.Contract, target: l})
	}
	return out, nil
}

// IsSettings says whether parts are of the settings form.
func IsSettings(parts []Part) bool { return len(parts) > 0 && parts[0].Settings }

// Cluster is what every machine's base is made from besides its own
// inputs: the contract and the cluster's secrets bundle. The bundle never
// leaves the agent, and nothing built from it leaves unredacted.
type Cluster struct {
	contract *config.VersionContract
	bundle   *secrets.Bundle
}

// ErrNoCluster says that the cluster's secrets bundle could not be read
// from the configuration given (not a control plane's, or unreadable).
var ErrNoCluster = errors.New("compare: the cluster's secrets bundle cannot be read from the configuration")

// ClusterOf is the Cluster of an intent of the settings form, the bundle
// read from a control plane's configuration (raw, as the machine holds
// it). Nothing of raw is kept besides the bundle.
func ClusterOf(parts []Part, controlPlane []byte) (*Cluster, error) {
	if !IsSettings(parts) {
		return nil, ErrParts
	}
	c := talosbase.ContractNamed(parts[0].contract)
	if c == nil {
		return nil, ErrParts
	}
	if cp, known := Role(controlPlane); !known || !cp {
		return nil, ErrNoCluster
	}
	live, err := talosbase.Load(controlPlane)
	if err != nil {
		return nil, ErrNoCluster
	}
	b, err := talosbase.BundleOf(live)
	if err != nil {
		return nil, ErrNoCluster
	}
	return &Cluster{contract: c, bundle: b}, nil
}

// ErrSettingsRender says that a machine's configuration cannot be
// rendered from the settings: its inputs cannot be read, Talos's
// generator or patcher refused, or the rendering cannot be read in the
// whole form. The error never quotes a value.
var ErrSettingsRender = errors.New("compare: the machine's configuration cannot be rendered from the settings")

// RenderSettings is a machine's configuration (raw: as the machine holds
// it, secrets included) as the parts of an intent of the settings form
// that reach it render it over Talos's base, in the whole form's terms:
// its text redacted and every secret written `!kept` (intent.ReadWhole),
// and each path's source, the part whose setting gives it ("" also for a
// path the base gives). reached are the role and label layers among those
// parts, as Render gives them. The machine's role in raw must be the one
// f says. ErrUnknownFacts: which parts reach it cannot be told.
func RenderSettings(parts []Part, f Facts, c *Cluster, raw []byte) (_ wholeimport.Rendering, reached []string, err error) {
	defer func() {
		if recover() != nil {
			err = ErrSettingsRender
		}
	}()
	if !IsSettings(parts) || c == nil {
		return wholeimport.Rendering{}, nil, ErrParts
	}
	if !f.RoleKnown {
		return wholeimport.Rendering{}, nil, ErrUnknownFacts
	}
	if cp, known := Role(raw); !known || cp != f.ControlPlane {
		return wholeimport.Rendering{}, nil, ErrSettingsRender
	}
	merged, leaves, reached, err := MergeSettings(parts, f)
	if err != nil {
		return wholeimport.Rendering{}, nil, err
	}
	// A value the settings keep is the machine's: where the machine holds
	// none there is nothing to keep, and the settings cannot be met.
	if ok, err := keptHeld(leaves, raw); err != nil || !ok {
		return wholeimport.Rendering{}, nil, ErrKeptAbsent
	}
	rendered, err := renderSettings(merged, f.ControlPlane, c, raw)
	if err != nil {
		return wholeimport.Rendering{}, nil, err
	}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: rendered}})
	if err != nil {
		return wholeimport.Rendering{}, nil, ErrSettingsRender
	}
	for i := range r.Sources {
		r.Sources[i].Layer = sourceOf(leaves, r.Sources[i].Path)
	}
	return r, reached, nil
}

// renderSettings is the base of the machine's role with the merged
// settings patched in and the fields upgrades own taken from the machine,
// read as a config import reads a machine.
func renderSettings(merged string, controlPlane bool, c *Cluster, raw []byte) (string, error) {
	role := machine.TypeWorker
	if controlPlane {
		role = machine.TypeControlPlane
	}
	live, err := talosbase.Load(raw)
	if err != nil {
		return "", ErrSettingsRender
	}
	in, err := talosbase.InputsOf(live, c.contract)
	if err != nil {
		return "", ErrSettingsRender
	}
	base, err := talosbase.Base(in, c.bundle, role)
	if err != nil {
		return "", ErrSettingsRender
	}
	if base, err = talosbase.Strip(base, intent.SettingsOwned); err != nil {
		return "", ErrSettingsRender
	}
	s, err := talosbase.Compile([]byte(merged))
	if err != nil {
		return "", ErrSettingsRender
	}
	out, err := talosbase.Render(base, s)
	if err != nil {
		return "", ErrSettingsRender
	}
	if out, err = talosbase.Own(out, live, intent.SettingsOwned); err != nil {
		return "", ErrSettingsRender
	}
	b, err := out.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return "", ErrSettingsRender
	}
	text, _, err := intent.ReadWhole(b)
	if err != nil {
		return "", ErrSettingsRender
	}
	// A kept value lands where Talos redacts (CheckSettings holds each
	// part to that), so the redaction took it: the marker left in the
	// text would be written to the machine as a value.
	if strings.Contains(text, talosbase.Marker) {
		return "", ErrSettingsRender
	}
	return text, nil
}

// ErrKeptAbsent says that the settings keep a value (!kept) where the
// machine holds none: the machine cannot be given its settings.
var ErrKeptAbsent = errors.New("compare: the settings keep a value the machine does not hold")

// keptHeld says whether the machine (raw) holds a value at every path the
// merged settings write !kept, also inside a value replaced whole.
func keptHeld(leaves []SettingsLeaf, raw []byte) (bool, error) {
	var kept [][]string
	var walk func(names []string, n *yaml.Node)
	walk = func(names []string, n *yaml.Node) {
		switch {
		case n.Kind == yaml.ScalarNode && n.Tag == talosbase.KeptTag:
			kept = append(kept, names)
		case n.Kind == yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(append(slices.Clone(names), n.Content[i].Value), n.Content[i+1])
			}
		}
	}
	docs := map[string][][]string{}
	for _, l := range leaves {
		kept = nil
		walk(l.Names, l.node)
		docs[l.Document] = append(docs[l.Document], kept...)
	}
	if len(docs) == 0 {
		return true, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	have := map[string]*yaml.Node{}
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || d.Kind != yaml.DocumentNode || len(d.Content) != 1 {
			return false, ErrSettingsRender
		}
		id, _ := settingsDocID(d.Content[0])
		have[id] = d.Content[0]
	}
	for id, paths := range docs {
		for _, names := range paths {
			at := have[id]
			for _, k := range names {
				at = valueAt(at, k)
			}
			if at == nil || (at.Kind == yaml.ScalarNode && at.Value == "") {
				return false, nil
			}
		}
	}
	return true, nil
}

// SettingsLeaf is one value of the merged settings: the document's id
// ("v1alpha1", the kind, or "kind/name"), the field names from its top
// (["$patch"] for a document removed whole), and the part that set it.
type SettingsLeaf struct {
	Document string
	Names    []string
	Layer    string
	node     *yaml.Node
	key      string
}

// MergeSettings merges the settings texts of the parts that reach a
// machine, broader first, into one settings text, the rule the hub's
// check of an import proposal holds parts to: a value is a scalar, a list,
// an empty map, a tagged value (!replace, !remove, !kept) or a map that
// holds `$patch`; a narrower part's value replaces what a broader part
// holds at its path, under it or above it (a list whole); maps merge key
// by key. A document removed whole (`$patch: delete` at its top) is one
// value at the document. It gives the merged text, its values with the
// part that set each, and the role and label layers that reached the
// machine, as Render gives them.
func MergeSettings(parts []Part, f Facts) (merged string, leaves []SettingsLeaf, reached []string, err error) {
	defer func() {
		if recover() != nil {
			merged, leaves, reached, err = "", nil, nil, ErrParts
		}
	}()
	type docOf struct {
		id     string
		header []*yaml.Node
	}
	var docs []*docOf
	byID := map[string]*docOf{}
	var have []SettingsLeaf
	for _, p := range parts {
		if !p.Settings {
			return "", nil, nil, ErrParts
		}
		ok, err := p.reaches(f)
		if err != nil {
			return "", nil, nil, err
		}
		if !ok {
			continue
		}
		if p.Layer != "" && p.target.Rank != linkclient.RankMachine {
			reached = append(reached, p.Layer)
		}
		ds, err := settingsDocs(p.Text)
		if err != nil {
			return "", nil, nil, ErrParts
		}
		for _, d := range ds {
			id, header := settingsDocID(d)
			if old := byID[id]; old == nil {
				byID[id] = &docOf{id: id, header: header}
				docs = append(docs, byID[id])
			} else if !sameHeader(old.header, header) {
				return "", nil, nil, ErrParts
			}
			var add []SettingsLeaf
			for i := 0; i+1 < len(d.Content); i += 2 {
				k, v := d.Content[i], d.Content[i+1]
				if isHeaderKey(k.Value) && d.Kind == yaml.MappingNode && valueAt(d, "kind") != nil {
					continue
				}
				if k.Value == "$patch" {
					add = append(add, SettingsLeaf{Document: id, Names: []string{k.Value}, node: v, key: id})
					continue
				}
				add = settingsLeaves(add, id, []string{k.Value}, v)
			}
			for _, l := range add {
				l.Layer = p.Layer
				// A narrower value replaces what a broader part held at
				// the path, under it or above it.
				kept := have[:0]
				for _, h := range have {
					if h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00") || strings.HasPrefix(l.key, h.key+"\x00") {
						continue
					}
					kept = append(kept, h)
				}
				have = append(kept, l)
			}
		}
	}
	var out []*yaml.Node
	for _, d := range docs {
		root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, d.header...)
		for _, l := range have {
			if l.Document == d.id {
				putAt(root, l.Names, l.node)
			}
		}
		out = append(out, root)
	}
	var b bytes.Buffer
	for i, d := range out {
		if i > 0 {
			b.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(d); err != nil {
			return "", nil, nil, ErrParts
		}
		if err := enc.Close(); err != nil {
			return "", nil, nil, ErrParts
		}
	}
	return b.String(), have, reached, nil
}

// settingsDocs are the documents of a settings text, each a mapping.
func settingsDocs(text string) ([]*yaml.Node, error) {
	var out []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil || d.Kind != yaml.DocumentNode || len(d.Content) != 1 || d.Content[0].Kind != yaml.MappingNode {
			return nil, ErrParts
		}
		out = append(out, d.Content[0])
	}
}

func isHeaderKey(k string) bool { return k == "apiVersion" || k == "kind" || k == "name" }

// settingsDocID is a settings document's id as a Path names it, and its
// header: none for the machine configuration (a document without a kind).
func settingsDocID(d *yaml.Node) (string, []*yaml.Node) {
	kind := valueAt(d, "kind")
	if kind == nil || kind.Value == "" {
		return "v1alpha1", nil
	}
	var header []*yaml.Node
	for i := 0; i+1 < len(d.Content); i += 2 {
		if isHeaderKey(d.Content[i].Value) {
			header = append(header, d.Content[i], d.Content[i+1])
		}
	}
	id := kind.Value
	if name := valueAt(d, "name"); name != nil && name.Value != "" {
		id += "/" + name.Value
	}
	return id, header
}

func sameHeader(a, b []*yaml.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i+1 < len(a); i += 2 {
		v := valueAtPairs(b, a[i].Value)
		if v == nil || v.Value != a[i+1].Value {
			return false
		}
	}
	return true
}

func valueAtPairs(pairs []*yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i].Value == key {
			return pairs[i+1]
		}
	}
	return nil
}

func valueAt(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	return valueAtPairs(m.Content, key)
}

// settingsLeaves adds the values under v, at names, to out: a map that is
// not a value itself is walked key by key.
func settingsLeaves(out []SettingsLeaf, id string, names []string, v *yaml.Node) []SettingsLeaf {
	if v.Kind == yaml.MappingNode && len(v.Content) > 0 && (v.Tag == "" || v.Tag == "!!map") && valueAt(v, "$patch") == nil {
		for i := 0; i+1 < len(v.Content); i += 2 {
			out = settingsLeaves(out, id, append(slices.Clone(names), v.Content[i].Value), v.Content[i+1])
		}
		return out
	}
	return append(out, SettingsLeaf{Document: id, Names: names, node: v, key: id + "\x00" + strings.Join(names, "\x00")})
}

// putAt puts v at the path of field names under root, making the
// mappings on the way.
func putAt(root *yaml.Node, names []string, v *yaml.Node) {
	at := root
	for i, k := range names {
		next := valueAt(at, k)
		if i == len(names)-1 {
			at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			return
		}
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, next)
		}
		at = next
	}
}

// sourceOf is the part that set a rendering's path: the one whose merged
// value is at the path or above it; "" when the base gives it (or the
// text).
func sourceOf(leaves []SettingsLeaf, p intent.Path) string {
	for _, l := range leaves {
		if l.Document != p.Document {
			continue
		}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		lp := intent.RenderNames(l.Names)
		if p.Path == lp || strings.HasPrefix(p.Path, lp+".") || strings.HasPrefix(p.Path, lp+"[") {
			return l.Layer
		}
	}
	return ""
}
