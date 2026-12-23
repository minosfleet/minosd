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
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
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
// inputs: the contract, the cluster's name and its secrets bundle. The bundle never
// leaves the agent, and nothing built from it leaves unredacted.
type Cluster struct {
	contract *config.VersionContract
	bundle   *secrets.Bundle
	name     string
}

// clusterNameOf is the cluster's name as a control plane holds it.
func clusterNameOf(controlPlane config.Provider) string {
	if cc := controlPlane.K8sClusterConfig(); cc != nil {
		return cc.ClusterName()
	}
	return ""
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
	return &Cluster{contract: c, bundle: b, name: clusterNameOf(live)}, nil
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
	m, err := mergeSettings(parts, f)
	if err != nil {
		return wholeimport.Rendering{}, nil, err
	}
	leaves, reached := m.leaves, m.reached
	var texts []string
	for _, p := range parts {
		if ok, err := p.reaches(f); err != nil {
			return wholeimport.Rendering{}, nil, err
		} else if ok {
			texts = append(texts, p.Text)
		}
	}
	// A value the settings keep is the machine's: where the machine holds
	// none there is nothing to keep, and the settings cannot be met.
	if missing, err := keptMissing(leaves, raw); err != nil {
		return wholeimport.Rendering{}, nil, ErrKeptAbsent
	} else if len(missing) > 0 {
		return wholeimport.Rendering{}, reached, &KeptAbsentError{At: missing}
	}
	rendered, err := renderSettings(m, texts, f.ControlPlane, c, raw)
	var u *UnmergedError
	var k *TalosKeepsError
	switch {
	case errors.As(err, &u):
		u.At = unmergedAt(leaves, u.diffs)
		return wholeimport.Rendering{}, reached, u
	case errors.As(err, &k):
		return wholeimport.Rendering{}, reached, k
	case err != nil:
		return wholeimport.Rendering{}, nil, err
	}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: rendered}})
	if err != nil {
		return wholeimport.Rendering{}, nil, ErrSettingsRender
	}
	if kept := keptInRendering(leaves, r); len(kept) > 0 {
		return wholeimport.Rendering{}, reached, &TalosKeepsError{At: kept}
	}
	for i := range r.Sources {
		r.Sources[i].Layer = sourceOf(leaves, r.Sources[i].Path)
	}
	// What the machine holds and the settings take away (a removal, a
	// value replaced whole, a document deleted) is named under the part
	// that takes it, as the hub holds the report to (settingsmerge.ExtraAt).
	r.TakenBy = func(p intent.Path) string {
		if layer, kind := settingsmerge.ExtraAt(leaves, p); kind == settingsmerge.ExtraTaken {
			return layer
		}
		return ""
	}
	return r, reached, nil
}

// renderSettings is the base of the machine's role with the merged
// settings patched in, then the made text (the maps a removal emptied),
// and the fields upgrades own taken from the machine, read as a config
// import reads a machine. The result must be what the parts' texts give
// applied one after another by Talos's patcher (crossCheck), but at
// m.lists, the paths where a narrower list replaced a broader one whole.
func renderSettings(m merge, texts []string, controlPlane bool, c *Cluster, raw []byte) (string, error) {
	role := machine.TypeWorker
	if controlPlane {
		role = machine.TypeControlPlane
	}
	live, err := talosbase.Load(raw)
	if err != nil {
		return "", ErrSettingsRender
	}
	in, err := talosbase.InputsIn(live, c.contract, c.name)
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
	out, err := inTurn(base, m.merged, m.made)
	if err != nil {
		return "", ErrSettingsRender
	}
	if err := crossCheck(base, out, texts, m.lists); err != nil {
		return "", err
	}
	if out, err = talosbase.Own(out, live, intent.SettingsOwned); err != nil {
		return "", ErrSettingsRender
	}
	if kept, err := keptElsewhere(m.leaves, out); err != nil {
		return "", ErrSettingsRender
	} else if len(kept) > 0 {
		return "", &TalosKeepsError{At: kept}
	}
	b, err := out.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return "", ErrSettingsRender
	}
	text, err := intent.ReadRendered(b, talosbase.Marker)
	if err != nil {
		return "", ErrSettingsRender
	}
	// A kept value lands where Talos redacts (CheckSettings holds each
	// part to that), so it reads `!kept`: the marker left in the text
	// would be written to the machine as a value.
	if strings.Contains(text, talosbase.Marker) {
		return "", ErrSettingsRender
	}
	return text, nil
}

// UnmergedError says that the merged settings do not give what Talos's
// patcher gives applying the parts one after another, at Paths (field
// names, never a value; a name that may hold a key is left out), or that
// Talos refuses the parts applied in turn (no path). It is
// ErrSettingsUnmerged. At are the same places as a report names them
// (unmergedAt), set by RenderSettings.
type UnmergedError struct {
	Paths []string
	At    []intent.Path
	diffs []talosbase.Diff
}

func (e *UnmergedError) Error() string {
	if len(e.Paths) == 0 {
		return "compare: Talos refuses the settings' parts applied one after another"
	}
	return "compare: the settings' parts merge otherwise than Talos applies them one after another at " +
		strings.Join(e.Paths, ", ") + "; say the value exactly with !replace or !remove"
}

func (e *UnmergedError) Is(target error) bool {
	return target == ErrSettingsUnmerged || target == ErrParts
}

// crossCheck compares out, the base with the merged settings, with the
// base with each text patched in after the other by Talos's patcher. A
// difference is allowed only at lists, the paths where a narrower list
// replaced a broader one whole (talosctl would append it); any other one,
// or a text Talos refuses in turn, is an UnmergedError: the merge has no
// types, Talos's merger has (pointer or value, a list replaced or
// appended), and only the two agreeing is taken.
func crossCheck(base, out config.Provider, texts, lists []string) error {
	each, err := inTurn(base, texts...)
	if err != nil {
		return &UnmergedError{}
	}
	d, err := talosbase.Diffs(each, out)
	if err != nil {
		return ErrSettingsRender
	}
	var (
		paths []string
		diffs []talosbase.Diff
	)
	for _, p := range d {
		if !acceptedPath(lists, p) {
			paths, diffs = append(paths, safePath(p)), append(diffs, p)
		}
	}
	if len(paths) > 0 {
		return &UnmergedError{Paths: paths, diffs: diffs}
	}
	return nil
}

// inTurn is the base with each text patched in after the other by Talos's
// patcher; an empty text says nothing.
func inTurn(base config.Provider, texts ...string) (config.Provider, error) {
	var all []talosbase.Settings
	for _, text := range texts {
		if text == "" {
			continue
		}
		s, err := talosbase.Compile([]byte(text))
		if err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return talosbase.RenderInTurn(base, all...)
}

// acceptedPath says whether the difference d is one taken by design: d
// is exactly at a path where a narrower list replaced a broader one whole
// (lists, listKey), not above it or under it.
func acceptedPath(lists []string, d talosbase.Diff) bool {
	return d.Only == "" && slices.Contains(lists, listKey(d.ID, d.Names))
}

// listKey names a path of a document by the document's id (as
// talosbase.Diff has it) and its field names.
func listKey(id string, names []string) string { return settingsmerge.ListKey(id, names) }

// safePath is a difference as the agent may name it: the document's kind
// and the field names, a name that may hold a key left out. A document's
// own name is never named.
func safePath(d talosbase.Diff) string {
	if len(d.Names) == 0 {
		return d.Kind
	}
	return d.Kind + " " + intent.RenderNames(d.Names)
}

// ErrKeptAbsent says that the settings keep a value (!kept) where the
// machine holds none: the machine cannot be given its settings.
var ErrKeptAbsent = errors.New("compare: the settings keep a value the machine does not hold")

// KeptAbsentError is ErrKeptAbsent with the places: the paths of the
// settings' values that hold the !kept the machine does not hold.
type KeptAbsentError struct{ At []intent.Path }

func (e *KeptAbsentError) Error() string { return ErrKeptAbsent.Error() }

func (e *KeptAbsentError) Is(target error) bool { return target == ErrKeptAbsent }

// unmergedAt names the places of an UnmergedError as the hub takes them:
// each at the value of the settings (a leaf) at or above it, or at itself
// when it is above a value of the settings, or else at its document
// alone. A name below a value of the settings, or of the base only, is
// never named. With no place (Talos refused the parts in turn), the
// machine configuration's document.
func unmergedAt(leaves []SettingsLeaf, diffs []talosbase.Diff) []intent.Path {
	var out []intent.Path
	add := func(p intent.Path) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, d := range diffs {
		doc := reportDocument(d)
		at := intent.RenderNames(d.Names)
		best, depth, above := "", -1, false
		for _, l := range leaves {
			if l.Document != doc || len(l.Names) == 1 && l.Names[0] == "$patch" {
				continue
			}
			lp := intent.RenderNames(l.Names)
			switch {
			case d.Only == "" && underOrAt(at, lp) && len(l.Names) > depth:
				best, depth = lp, len(l.Names)
			case d.Only == "" && underOrAt(lp, at):
				above = true
			}
		}
		switch {
		case depth >= 0:
			add(intent.Path{Document: doc, Path: best})
		case above:
			add(intent.Path{Document: doc, Path: at})
		default:
			add(intent.Path{Document: doc})
		}
	}
	if len(out) == 0 {
		out = append(out, intent.Path{Document: "v1alpha1"})
	}
	return out
}

// underOrAt says whether the path p is at q or under it.
func underOrAt(p, q string) bool {
	return p == q || strings.HasPrefix(p, q+".") || strings.HasPrefix(p, q+"[")
}

// reportDocument is a difference's document as a report names it: its
// kind, "kind/name" for a named one, "v1alpha1" for the machine
// configuration.
func reportDocument(d talosbase.Diff) string {
	if d.Kind == "v1alpha1" {
		return d.Kind
	}
	if s := strings.SplitN(d.ID, "/", 3); len(s) == 3 && s[2] != "" && s[2] != "<nil>" {
		return d.Kind + "/" + s[2]
	}
	return d.Kind
}

// keptMissing are the paths of the values of the merged settings that
// write a !kept the machine (raw) does not hold, also inside a value
// replaced whole and inside a list element: there the machine must hold
// the same element (sameListElement) with a value at that place. A !kept
// the machine does not hold would be left out of what is applied, not
// kept.
func keptMissing(leaves []SettingsLeaf, raw []byte) ([]intent.Path, error) {
	if !slices.ContainsFunc(leaves, func(l SettingsLeaf) bool { return holdsKeptNode(l.Node()) }) {
		return nil, nil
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
			return nil, ErrSettingsRender
		}
		id, _ := settingsmerge.DocID(d.Content[0])
		have[id] = d.Content[0]
	}
	var missing []intent.Path
	for _, l := range leaves {
		if !holdsKeptNode(l.Node()) {
			continue
		}
		at := have[l.Document]
		for _, k := range l.Names {
			at = valueAt(at, k)
		}
		if !keptUnder(l.Node(), at) {
			missing = append(missing, intent.Path{Document: l.Document, Path: intent.RenderNames(l.Names)})
		}
	}
	return missing, nil
}

func isKeptNode(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == talosbase.KeptTag }

func holdsKeptNode(n *yaml.Node) bool {
	return isKeptNode(n) || slices.ContainsFunc(n.Content, holdsKeptNode)
}

// keptUnder says whether m, the machine's value where the settings hold n,
// holds a value at every !kept under n.
func keptUnder(n, m *yaml.Node) bool {
	switch {
	case isKeptNode(n):
		return m != nil && !(m.Kind == yaml.ScalarNode && (m.Value == "" || m.Tag == "!!null"))
	case n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if v := n.Content[i+1]; holdsKeptNode(v) && !keptUnder(v, valueAt(m, n.Content[i].Value)) {
				return false
			}
		}
	case n.Kind == yaml.SequenceNode:
		for i, e := range n.Content {
			if !holdsKeptNode(e) {
				continue
			}
			if m == nil || m.Kind != yaml.SequenceNode || i >= len(m.Content) {
				return false
			}
			if me := m.Content[i]; !sameListElement(e, me) || !keptUnder(e, me) {
				return false
			}
		}
	}
	return true
}

// listElementKeys name the element of a list Talos keeps secrets in: a
// link by its name or its selector, a VLAN by its id, a WireGuard peer by
// its public key. As the apply does, the machine's element is the one at
// the same index, and it must be the same element.
var listElementKeys = []string{"interface", "deviceSelector", "vlanId", "publicKey"}

// sameListElement says whether the machine's list element m is the
// settings' element e: equal at every key of listElementKeys either holds,
// with at least one such key; for elements without one, equal at every
// value but the !kept ones.
func sameListElement(e, m *yaml.Node) bool {
	if e.Kind != yaml.MappingNode || m.Kind != yaml.MappingNode {
		return equalButKept(e, m)
	}
	named := false
	for _, k := range listElementKeys {
		a, b := valueAt(e, k), valueAt(m, k)
		if a == nil && b == nil {
			continue
		}
		if a == nil || b == nil || !equalButKept(a, b) {
			return false
		}
		named = true
	}
	return named || equalButKept(e, m)
}

// equalButKept says whether n and m are equal, a !kept in n equal to any
// value of m.
func equalButKept(n, m *yaml.Node) bool {
	switch {
	case isKeptNode(n):
		return m != nil
	case m == nil || n.Kind != m.Kind:
		return false
	case n.Kind == yaml.ScalarNode:
		return n.Value == m.Value
	case n.Kind == yaml.MappingNode:
		if len(n.Content) != len(m.Content) {
			return false
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !equalButKept(n.Content[i+1], valueAt(m, n.Content[i].Value)) {
				return false
			}
		}
		return true
	case n.Kind == yaml.SequenceNode:
		if len(n.Content) != len(m.Content) {
			return false
		}
		for i := range n.Content {
			if !equalButKept(n.Content[i], m.Content[i]) {
				return false
			}
		}
		return true
	}
	return false
}

// SettingsLeaf is one value of the merged settings (settingsmerge.Leaf).
type SettingsLeaf = settingsmerge.Leaf

// MergeSettings merges the settings texts of the parts that reach a
// machine, broader first, into one settings text, as settingsmerge.Merge
// says: the hub holds proposals and reports to the same merge. The merge
// has no types; RenderSettings holds its result to Talos's patcher
// applying the parts in turn, and refuses the machine where the two differ
// elsewhere than at a list a narrower part replaced whole
// (UnmergedError). A narrower value under a broader one it cannot be set
// in refuses the parts (ErrSettingsUnmerged, which is ErrParts). It gives
// the merged text, its values with the part that set each, and the role
// and label layers that reached the machine, as Render gives them.
func MergeSettings(parts []Part, f Facts) (merged string, leaves []SettingsLeaf, reached []string, err error) {
	m, err := mergeSettings(parts, f)
	return m.merged, m.leaves, m.reached, err
}

// merge is what mergeSettings gives: MergeSettings's results, the made
// text (the maps a narrower !remove emptied, each `{}`, applied after the
// merged text), and the paths (listKey) where a narrower list replaced a
// broader one whole and is the value merged.
type merge struct {
	merged, made   string
	leaves         []SettingsLeaf
	reached, lists []string
}

// mergeSettings is MergeSettings with the made text and the lists.
func mergeSettings(parts []Part, f Facts) (merge, error) {
	var reached []string
	var texts []settingsmerge.Part
	for _, p := range parts {
		if !p.Settings {
			return merge{}, ErrParts
		}
		ok, err := p.reaches(f)
		if err != nil {
			return merge{}, err
		}
		if !ok {
			continue
		}
		if p.Layer != "" && p.target.Rank != linkclient.RankMachine {
			reached = append(reached, p.Layer)
		}
		texts = append(texts, settingsmerge.Part{Layer: p.Layer, Text: p.Text})
	}
	r, err := settingsmerge.Merge(texts)
	switch {
	case errors.Is(err, settingsmerge.ErrUnder):
		return merge{}, ErrSettingsUnmerged
	case err != nil:
		return merge{}, ErrParts
	}
	return merge{merged: r.Merged, made: r.Made, leaves: r.Leaves, reached: reached, lists: r.Lists}, nil
}

// valueAt is the value at key in the mapping m (settingsmerge.ValueAt).
func valueAt(m *yaml.Node, key string) *yaml.Node { return settingsmerge.ValueAt(m, key) }

// ErrSettingsUnmerged says that a narrower part sets a value under a
// broader value it cannot be set in (a scalar, a list, !kept, a map that
// holds `$patch`, a document removed whole).
var ErrSettingsUnmerged = errors.Join(ErrParts, errors.New("compare: a narrower setting is under a broader value it cannot be set in"))

// sourceOf is the part that set a rendering's path: the one whose merged
// value is nearest at the path or above it; "" when the base gives it (or
// the text).
func sourceOf(leaves []SettingsLeaf, p intent.Path) string { return settingsmerge.SourceOf(leaves, p) }
