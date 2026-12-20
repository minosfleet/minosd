package compare

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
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
	if ok, err := keptHeld(leaves, raw); err != nil || !ok {
		return wholeimport.Rendering{}, nil, ErrKeptAbsent
	}
	rendered, err := renderSettings(m, texts, f.ControlPlane, c, raw)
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
	out := base
	for _, text := range []string{m.merged, m.made} {
		if text == "" {
			continue
		}
		s, err := talosbase.Compile([]byte(text))
		if err != nil {
			return "", ErrSettingsRender
		}
		if out, err = talosbase.Render(out, s); err != nil {
			return "", ErrSettingsRender
		}
	}
	if err := crossCheck(base, out, texts, m.lists); err != nil {
		return "", err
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

// UnmergedError says that the merged settings do not give what Talos's
// patcher gives applying the parts one after another, at Paths (field
// names, never a value; a name that may hold a key is left out), or that
// Talos refuses the parts applied in turn (no path). It is
// ErrSettingsUnmerged.
type UnmergedError struct{ Paths []string }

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
	inTurn := base
	for _, text := range texts {
		s, err := talosbase.Compile([]byte(text))
		if err != nil {
			return &UnmergedError{}
		}
		if inTurn, err = talosbase.Render(inTurn, s); err != nil {
			return &UnmergedError{}
		}
	}
	d, err := talosbase.Diffs(inTurn, out)
	if err != nil {
		return ErrSettingsRender
	}
	var paths []string
	for _, p := range d {
		if !acceptedPath(lists, p) {
			paths = append(paths, safePath(p))
		}
	}
	if len(paths) > 0 {
		return &UnmergedError{Paths: paths}
	}
	return nil
}

// acceptedPath says whether the difference d is one taken by design: d
// is exactly at a path where a narrower list replaced a broader one whole
// (lists, listKey), not above it or under it.
func acceptedPath(lists []string, d talosbase.Diff) bool {
	return d.Only == "" && slices.Contains(lists, listKey(d.ID, d.Names))
}

// listKey names a path of a document by the document's id (as
// talosbase.Diff has it) and its field names.
func listKey(id string, names []string) string {
	return id + "\x00" + strings.Join(names, "\x00")
}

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

// keptHeld says whether the machine (raw) holds a value at every place
// the merged settings write !kept, also inside a value replaced whole and
// inside a list element: there the machine must hold the same element
// (sameListElement) with a value at that place. A !kept the machine does
// not hold would be left out of what is applied, not kept.
func keptHeld(leaves []SettingsLeaf, raw []byte) (bool, error) {
	if !slices.ContainsFunc(leaves, func(l SettingsLeaf) bool { return holdsKeptNode(l.node) }) {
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
	for _, l := range leaves {
		if !holdsKeptNode(l.node) {
			continue
		}
		at := have[l.Document]
		for _, k := range l.Names {
			at = valueAt(at, k)
		}
		if !keptUnder(l.node, at) {
			return false, nil
		}
	}
	return true, nil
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

// SettingsLeaf is one value of the merged settings: the document's id
// ("v1alpha1", the kind, or "kind/name"), the field names from its top
// (["$patch"] for a document removed whole), and the part that set it.
type SettingsLeaf struct {
	Document string
	Names    []string
	Layer    string
	node     *yaml.Node
	key      string
	// inside says the value was set inside a broader one replaced whole
	// (setUnder): it is written there, not on its own.
	inside bool
	// empty says the value is an empty map or a null (noValue): it only
	// states the path, and gives way to any other value.
	empty bool
	// made says the value is a map a broader part made and a narrower
	// !remove emptied: Talos's patcher leaves it there, empty. It is
	// written in the made text, not in the merged one (a map that holds
	// only removals gives no value in Compile). It is empty too.
	made bool
}

// MergeSettings merges the settings texts of the parts that reach a
// machine, broader first, into one settings text: what applying them one
// after another with talosctl gives, but that a narrower list replaces a
// broader one whole where talosctl appends it. The merge has no types;
// RenderSettings holds its result to Talos's patcher applying the parts
// in turn, and refuses the machine where the two differ elsewhere than at
// such a list (UnmergedError).
//
// A value is a scalar, a list (an empty one too), a tagged value
// (!replace, !remove, !kept) or a map that holds `$patch`; maps merge key
// by key. An empty map, an empty string or a null, none of them tagged,
// changes nothing: it is kept only where no other part holds a value at
// its path, under it or above it (there it states the path, as a document
// that holds only `installer: {}` states the document), and a later value
// at or under it replaces it.
//
// A narrower part's value replaces what a broader part holds at its path
// and under it. A narrower !remove of a value a broader part set leaves
// the map that held it in place, empty, as Talos's patcher does applying
// the parts in turn (the made text); Talos's validation then judges that
// map as it would talosctl's result. Under a broader map replaced whole (!replace) it is set
// inside that map, which keeps its other keys and stays replaced: a
// narrower !remove takes the key out of it, a narrower !replace is set
// there untagged. Under a broader !remove a narrower value makes the path
// a map replaced whole that holds it alone, and a narrower !remove changes
// nothing. Under any other broader value (a scalar, a list, !kept, a map
// that holds `$patch`, a document removed whole), and for a `$patch`
// under a replaced map, the parts are refused (ErrParts). A document
// removed whole (`$patch: delete` at its top) is one value at the
// document. It gives the merged text, its values with the part that set
// each, and the role and label layers that reached the machine, as Render
// gives them.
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
func mergeSettings(parts []Part, f Facts) (_ merge, err error) {
	defer func() {
		if recover() != nil {
			err = ErrParts
		}
	}()
	var reached, lists []string
	listOver := map[string]bool{}
	type docOf struct {
		id     string
		header []*yaml.Node
	}
	var docs []*docOf
	byID := map[string]*docOf{}
	var have []SettingsLeaf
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
		ds, err := settingsDocs(p.Text)
		if err != nil {
			return merge{}, ErrParts
		}
		for _, d := range ds {
			id, header := settingsDocID(d)
			if old := byID[id]; old == nil {
				byID[id] = &docOf{id: id, header: header}
				docs = append(docs, byID[id])
			} else if !sameHeader(old.header, header) {
				return merge{}, ErrParts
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
				if l.empty {
					// An empty map or a null changes nothing held.
					if slices.ContainsFunc(have, func(h SettingsLeaf) bool {
						return h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00") || strings.HasPrefix(l.key, h.key+"\x00")
					}) {
						continue
					}
					have = append(have, l)
					continue
				}
				// A narrower value replaces what a broader part held at
				// the path and under it, and an empty value above it. A
				// removal of what a broader part made leaves the map it
				// was in, empty, as Talos's patcher does: the parent of
				// the path when a value was at it or under it, or the
				// empty map above it (a null above it makes no map).
				var made [][]string
				if isRemoval(l.node) {
					for _, h := range have {
						switch {
						case (h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00")) && !isRemoval(h.node):
							if len(l.Names) > 1 {
								made = append(made, l.Names[:len(l.Names)-1])
							}
						case isEmptyMap(h.node) && strings.HasPrefix(l.key, h.key+"\x00"):
							made = append(made, h.Names)
						}
					}
				}
				kept := have[:0]
				delete(listOver, l.key)
				for _, h := range have {
					if h.key == l.key && isList(h.node) && isList(l.node) {
						listOver[l.key] = true
					}
					if h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00") || h.empty && strings.HasPrefix(l.key, h.key+"\x00") {
						continue
					}
					kept = append(kept, h)
				}
				have = kept
				// Above it, it is set inside the nearest broader value.
				above := -1
				for i, h := range have {
					if strings.HasPrefix(l.key, h.key+"\x00") && (above < 0 || len(h.key) > len(have[above].key)) {
						above = i
					}
				}
				if above >= 0 {
					over, err := setUnder(have[above], l)
					if err != nil {
						return merge{}, err
					}
					if over {
						listOver[l.key] = true
					}
					if isRemoval(l.node) {
						// Nothing is written: the key is out of the map.
						continue
					}
					l.inside = true
				}
				// A made map is left out where the merge already holds it
				// or a value under it: the result is the same (an empty map
				// merged into a map changes nothing, and a made map at a
				// path is dropped by any removal that would make it again),
				// the text is shorter.
				for _, names := range made {
					key := l.Document + "\x00" + strings.Join(names, "\x00")
					if slices.ContainsFunc(have, func(h SettingsLeaf) bool {
						return h.key == key || strings.HasPrefix(h.key, key+"\x00") && !isRemoval(h.node)
					}) {
						continue
					}
					have = append(have, SettingsLeaf{Document: l.Document, Names: names, Layer: l.Layer,
						node: &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, key: key, empty: true, made: true})
				}
				have = append(have, l)
			}
		}
	}
	var out, madeOut []*yaml.Node
	for _, d := range docs {
		root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, d.header...)
		madeRoot := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		madeRoot.Content = append(madeRoot.Content, d.header...)
		for _, l := range have {
			switch {
			case l.Document != d.id || l.inside:
			case l.made:
				putAt(madeRoot, l.Names, l.node)
			default:
				putAt(root, l.Names, l.node)
			}
		}
		out = append(out, root)
		if len(madeRoot.Content) > len(d.header) {
			madeOut = append(madeOut, madeRoot)
		}
	}
	merged, err := encodeSettings(out)
	if err != nil {
		return merge{}, err
	}
	made, err := encodeSettings(madeOut)
	if err != nil {
		return merge{}, err
	}
	// A list replaced whole stays so only while a list of a narrower part
	// is the value at its path: every later value at the path clears the
	// mark, and one above it drops the leaf.
	for _, h := range have {
		if listOver[h.key] {
			lists = append(lists, listKey(listID(byID[h.Document].header, h.Document), h.Names))
		}
	}
	return merge{merged: merged, made: made, leaves: have, reached: reached, lists: lists}, nil
}

// encodeSettings writes documents as one settings text.
func encodeSettings(docs []*yaml.Node) (string, error) {
	var b bytes.Buffer
	for i, d := range docs {
		if i > 0 {
			b.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(d); err != nil {
			return "", ErrParts
		}
		if err := enc.Close(); err != nil {
			return "", ErrParts
		}
	}
	return b.String(), nil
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
	return append(out, SettingsLeaf{Document: id, Names: names, node: v, key: id + "\x00" + strings.Join(names, "\x00"), empty: noValue(v)})
}

// noValue says whether v is an empty map, an empty string or a null, none
// tagged: no value of Talos's patcher's merge over a field of a value
// type. A list, empty or not, is a value: it replaces a list whole. Where
// a field is of another type, the cross-check of renderSettings refuses
// what the merge would get wrong.
func noValue(v *yaml.Node) bool {
	switch v.Kind {
	case yaml.MappingNode:
		return (v.Tag == "" || v.Tag == "!!map") && len(v.Content) == 0
	case yaml.ScalarNode:
		return v.Tag == "!!null" || v.Tag == "!!str" && v.Value == ""
	}
	return false
}

// isEmptyMap says whether n is an empty map, untagged.
func isEmptyMap(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && (n.Tag == "" || n.Tag == "!!map") && len(n.Content) == 0
}

func isRemoval(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == talosbase.RemoveTag }

// isList says whether n is a list that is merged (untagged): Talos's
// patcher appends such a list to one already there, where the merge
// takes it whole.
func isList(n *yaml.Node) bool {
	return n.Kind == yaml.SequenceNode && (n.Tag == "" || n.Tag == "!!seq")
}

// listID is a document's id of the merge as talosbase.Diff has it:
// "v1alpha1", or "apiVersion/kind/name".
func listID(header []*yaml.Node, id string) string {
	if id == "v1alpha1" {
		return id
	}
	var version, kind, name any
	if v := valueAtPairs(header, "apiVersion"); v != nil {
		version = v.Value
	}
	if k := valueAtPairs(header, "kind"); k != nil {
		kind = k.Value
	}
	if n := valueAtPairs(header, "name"); n != nil {
		name = n.Value
	}
	return fmt.Sprintf("%v/%v/%v", version, kind, name)
}

// ErrSettingsUnmerged says that a narrower part sets a value under a
// broader value it cannot be set in (a scalar, a list, !kept, a map that
// holds `$patch`, a document removed whole).
var ErrSettingsUnmerged = errors.Join(ErrParts, errors.New("compare: a narrower setting is under a broader value it cannot be set in"))

// setUnder sets l, a narrower value, inside h, the broader value above its
// path: inside a map replaced whole (or a plain map set inside one), or in
// place of a !remove as a map replaced whole that holds it alone. Inside a
// replaced map a !remove takes the key out and a !replace is set untagged
// (Talos takes no tag inside a replaced value). Nodes are changed in
// place, so that a value set inside one set inside h is changed where it
// is written.
// over says that a list of l replaced a list there.
func setUnder(h SettingsLeaf, l SettingsLeaf) (over bool, err error) {
	n := h.node
	if len(h.Names) == 1 && h.Names[0] == "$patch" || len(l.Names) <= len(h.Names) {
		return false, ErrSettingsUnmerged
	}
	// A directive inside a replaced value is not Talos's to read there.
	if valueAt(l.node, "$patch") != nil {
		return false, ErrSettingsUnmerged
	}
	switch {
	case isRemoval(n):
		if isRemoval(l.node) {
			return false, nil
		}
		*n = yaml.Node{Kind: yaml.MappingNode, Tag: talosbase.ReplaceTag}
	case n.Kind == yaml.MappingNode && n.Tag == talosbase.ReplaceTag:
	case h.inside && n.Kind == yaml.MappingNode && (n.Tag == "" || n.Tag == "!!map"):
	default:
		return false, ErrSettingsUnmerged
	}
	rel := l.Names[len(h.Names):]
	if isRemoval(l.node) {
		return false, removeInside(n, rel)
	}
	list := isList(l.node)
	if l.node.Tag == talosbase.ReplaceTag {
		switch l.node.Kind {
		case yaml.MappingNode:
			l.node.Tag = "!!map"
		case yaml.SequenceNode:
			l.node.Tag = "!!seq"
		default:
			return false, ErrSettingsUnmerged
		}
	}
	return setInside(n, rel, l.node, list)
}

// removeInside takes the field names out from under m, a map; a path that
// is not there is already out. A value on the way that is not a plain map
// cannot be taken from.
func removeInside(m *yaml.Node, names []string) error {
	for i, k := range names {
		if m.Kind != yaml.MappingNode || valueAt(m, "$patch") != nil {
			return ErrSettingsUnmerged
		}
		at := -1
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				at = j
				break
			}
		}
		if at < 0 {
			return nil
		}
		if i == len(names)-1 {
			m.Content = slices.Delete(m.Content, at, at+2)
			return nil
		}
		m = m.Content[at+1]
	}
	return ErrSettingsUnmerged
}

// setInside sets v at the field names under m, a map, replacing what is
// there and making the maps on the way; a value on the way that is not a
// plain map or one replaced whole, or one that holds `$patch`, cannot hold
// it.
// over says that a list v (list) replaced a list there.
func setInside(m *yaml.Node, names []string, v *yaml.Node, list bool) (over bool, err error) {
	for i, k := range names {
		if m.Kind != yaml.MappingNode || !(m.Tag == "" || m.Tag == "!!map" || m.Tag == talosbase.ReplaceTag) || valueAt(m, "$patch") != nil {
			return false, ErrSettingsUnmerged
		}
		at := -1
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				at = j
				break
			}
		}
		if i == len(names)-1 {
			if at >= 0 {
				over = list && isList(m.Content[at+1])
				m.Content[at+1] = v
			} else {
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			}
			return over, nil
		}
		if at < 0 {
			next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, next)
			m = next
			continue
		}
		m = m.Content[at+1]
	}
	return false, ErrSettingsUnmerged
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
// value is nearest at the path or above it; "" when the base gives it (or
// the text).
func sourceOf(leaves []SettingsLeaf, p intent.Path) string {
	source, depth := "", -1
	for _, l := range leaves {
		if l.Document != p.Document {
			continue
		}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		lp := intent.RenderNames(l.Names)
		// A map a removal emptied gives only itself: what is under it is
		// the base's or another part's.
		if l.made && p.Path != lp {
			continue
		}
		if (p.Path == lp || strings.HasPrefix(p.Path, lp+".") || strings.HasPrefix(p.Path, lp+"[")) && len(l.Names) > depth {
			source, depth = l.Layer, len(l.Names)
		}
	}
	return source
}
