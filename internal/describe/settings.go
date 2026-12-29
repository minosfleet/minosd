package describe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// checkSettings judges a layer over a generated base, which a hub keeps as
// settings: Talos's patches with !replace, !remove and !kept. paths are
// what it sets. An image upgrades own and the cluster's identity are not
// refused here: a render offline takes them, a hub does not
// (SettingsProblems).
func checkSettings(text string) (paths []intent.Path, refused []intent.Refusal) {
	one := func(p intent.Part) []intent.Refusal { return []intent.Refusal{{Part: p}} }
	switch why := intent.CheckSettingsOffline(text, intent.TalosRedaction); why {
	case "":
	case intent.SettingsSecret:
		// The patches' check names the place, where it reads the text.
		_, all := intent.CheckDetailed(text)
		for _, r := range all {
			switch r.Part.Reason {
			case intent.ReasonSecretField, intent.ReasonRedactedPath, intent.ReasonKeyMaterial:
				refused = append(refused, r)
			}
		}
		if len(refused) == 0 {
			refused = one(intent.Part{Line: 1, Reason: intent.ReasonSecretField})
		}
		return nil, refused
	case intent.SettingsAgentDocument:
		// A document of a name kept for the minosd agent: a hub refuses it
		// too, and a render offline has no use for it.
		parts := validate.AgentDocuments(text)
		if len(parts) == 0 {
			parts = []intent.Part{{Line: 1, Reason: intent.ReasonAgentDocument}}
		}
		for _, p := range parts {
			refused = append(refused, intent.Refusal{Part: p})
		}
		return nil, refused
	default:
		p := validate.SettingsRefused(text)
		if p.Reason == intent.ReasonOwnedByUpgrades || p.Reason == intent.ReasonIdentityValue {
			// What a render takes: another part is refused.
			p = intent.Part{Line: 1, Reason: intent.ReasonNotYaml}
			if _, all := intent.CheckDetailed(text); len(all) > 0 {
				p = all[0].Part
			}
		}
		return nil, one(p)
	}
	r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: text}})
	if err != nil {
		return nil, one(intent.Part{Line: 1, Reason: intent.ReasonNotYaml})
	}
	for _, l := range r.Leaves {
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		paths = append(paths, intent.Path{Document: l.Document, Path: intent.RenderNames(l.Names)})
	}
	return paths, nil
}

// settingsSteps are a machine's patches over a generated base: the layers
// that reach it merged into one settings text, as the agent merges them (a
// narrower list replaces a broader one whole), then as Talos's two patches,
// what is removed and what is set. The merge is held to Talos's patcher
// applying the layers one after another, as the agent holds it. A value
// kept on the machine is taken from its own configuration, live (nil: none
// was given).
func (d *Description) settingsSteps(m Machine, base []byte, live func() ([]byte, error)) ([]Step, error) {
	var parts []settingsmerge.Part
	var texts []string
	for _, i := range d.reaching(m) {
		l := d.Layers[i]
		text := l.Text
		if len(l.Replace) > 0 {
			var err error
			if text, err = tagReplaced(l.Text, l.Replace); err != nil {
				return nil, fmt.Errorf("%s: %w", l.File, err)
			}
		}
		parts, texts = append(parts, settingsmerge.Part{Layer: l.File, Text: text}), append(texts, text)
	}
	r, err := settingsmerge.Merge(parts)
	switch {
	case errors.Is(err, settingsmerge.ErrUnder):
		return nil, errors.New("a patch sets a value under one a broader patch set, which holds no such value (a scalar, a list, !remove or !kept)")
	case err != nil:
		return nil, errors.New("the patches do not merge: a document has another header in one of them")
	}
	b, err := talosbase.Load(base)
	if err != nil {
		return nil, err
	}
	out, err := settingsmerge.InTurn(b, r.Merged, r.Made)
	if err != nil {
		return nil, errors.New("Talos refuses its layers over the generated base")
	}
	diffs, err := settingsmerge.CrossCheck(b, out, texts, r.Lists)
	if err != nil {
		return nil, errors.New("Talos refuses its layers applied one after another over the generated base")
	}
	if len(diffs) > 0 {
		at := make([]string, 0, len(diffs))
		for _, f := range diffs {
			at = append(at, strings.TrimSpace(f.Kind+" "+intent.RenderNames(f.Names)))
		}
		return nil, fmt.Errorf("its layers merge otherwise than Talos applies them one after another at %s; say the value exactly with !replace or !remove", strings.Join(at, ", "))
	}
	if at, err := removedInVain(r.Leaves, parts, b, out); err != nil {
		return nil, err
	} else if len(at) > 0 {
		return nil, fmt.Errorf("Talos keeps what its layers remove at %s: it writes the field back, or has it in a document of its own; say it there", strings.Join(at, ", "))
	}
	merged := r.Merged
	if kept := keptPaths(r.Leaves); len(kept) > 0 {
		raw, err := live()
		if err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, fmt.Errorf("its layers keep what the machine holds at %s: give the machines' configurations with --base DIR", strings.Join(kept, ", "))
		}
		var missing []intent.Path
		if merged, missing, err = settingsmerge.FillKept(r.Merged, raw); err != nil {
			return nil, errors.New("the values its layers keep are not read from the machine's configuration")
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("its layers keep a value the machine's configuration does not hold: %s", strings.Join(pathNames(missing), ", "))
		}
	}
	var steps []Step
	add := func(what string, patch []byte) {
		if len(patch) > 0 {
			steps = append(steps, Step{Name: fmt.Sprintf("%03d-%s.yaml", len(steps)+1, what), Patch: patch})
		}
	}
	s, err := compiled(b, merged)
	if err != nil {
		return nil, err
	}
	add("removed", s.Deletions)
	add("settings", s.Sets)
	if r.Made != "" {
		if s, err = compiled(b, r.Made); err != nil {
			return nil, err
		}
		add("emptied", s.Sets)
	}
	return steps, nil
}

// removedInVain names the removals that leave the field on the machine,
// configured as out over base: the agent refuses the settings for them
// (wholeimport.KeptElsewhere, KeptInRendering).
func removedInVain(leaves []settingsmerge.Leaf, parts []settingsmerge.Part, base, out config.Provider) ([]string, error) {
	unknown := errors.New("what Talos does with what its layers remove cannot be told")
	order := make([]string, len(parts))
	for i, p := range parts {
		order[i] = p.Layer
	}
	kept, err := wholeimport.KeptElsewhere(leaves, order, base, out)
	if err != nil {
		return nil, unknown
	}
	b, err := out.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, unknown
	}
	text, err := intent.ReadRendered(b, talosbase.Marker)
	if err != nil {
		return nil, unknown
	}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: text}})
	if err != nil {
		return nil, unknown
	}
	return pathNames(append(kept, wholeimport.KeptInRendering(leaves, r)...)), nil
}

// compiled is a settings text as Talos's patches over the base.
func compiled(base config.Provider, text string) (talosbase.Settings, error) {
	s, err := talosbase.Compile([]byte(text))
	if err != nil {
		return s, err
	}
	return talosbase.Present(base, s)
}

// keptPaths names the values the merged layers keep on the machine.
func keptPaths(leaves []settingsmerge.Leaf) []string {
	var at []intent.Path
	for _, l := range leaves {
		if settingsmerge.HoldsKept(l.Node()) {
			at = append(at, intent.Path{Document: l.Document, Path: intent.RenderNames(l.Names)})
		}
	}
	return pathNames(at)
}

// pathNames are paths as a `replace` writes them.
func pathNames(at []intent.Path) []string {
	out := make([]string, 0, len(at))
	for _, p := range at {
		name := p.Path
		if name == "" {
			name = p.Document // a document whole
		} else if p.Document != "v1alpha1" {
			name = p.Document + ":" + p.Path
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// tagReplaced is a layer's text with !replace on the value at each of its
// `replace` paths: the same said in the settings' own form. Check has said
// that the layer sets a value at or under each; a path above the values it
// sets is the map that holds them.
func tagReplaced(text string, paths []string) (string, error) {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", errors.New("it is not YAML")
		}
		if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
			docs = append(docs, n.Content[0])
		}
	}
	for _, p := range paths {
		doc, names, ok := replacePath(p)
		if !ok {
			return "", fmt.Errorf("replace %q is not a path of field names", p)
		}
		for _, d := range docs {
			if id, _ := settingsmerge.DocID(d); id != doc {
				continue
			}
			n := d
			for _, name := range names {
				if n = settingsmerge.ValueAt(n, name); n == nil {
					break
				}
			}
			if n != nil && (n.Tag == "" || strings.HasPrefix(n.Tag, "!!")) {
				n.Tag, n.Style = talosbase.ReplaceTag, n.Style|yaml.TaggedStyle
			}
		}
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, d := range docs {
		talosbase.KeepText(d)
		if err := enc.Encode(d); err != nil {
			return "", errors.New("it cannot be written again")
		}
	}
	if err := enc.Close(); err != nil {
		return "", errors.New("it cannot be written again")
	}
	return b.String(), nil
}
