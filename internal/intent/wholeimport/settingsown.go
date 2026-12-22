package wholeimport

import (
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// SettingsOwn is the settings text that, set over what an intent of the
// settings form renders for a machine (rendered: Talos's base and the
// parts that reach it, as the agent rendered it), gives what the machine
// holds (machine: its read, in the same form). It is the machine's own
// part when it is taken into the configuration: a value it holds otherwise
// is set, a list or a map whole (!replace), what it does not hold is taken
// out (!remove), and a value that stays on the machine is `!kept`. "" when
// the machine is as rendered. The text is held to its purpose before it is
// given: set over rendered, it leaves nothing that differs; else ErrEdit.
func SettingsOwn(rendered, machine string) (string, error) {
	r, err := Render([]Layer{{Text: rendered}})
	if err != nil {
		return "", err
	}
	diffs, err := CompareValues(r, machine)
	if err != nil {
		return "", err
	}
	own := ""
	whole := map[string]bool{}         // documents set or taken out whole
	written := map[string][][]string{} // the paths written, by document
	for _, v := range diffs {
		if v.Path.Path != "" {
			continue
		}
		whole[v.Path.Document] = true
		if v.Cluster != "" {
			own, err = AddDocument(own, v.Cluster)
		} else {
			own, err = DeleteDocument(own, v.Path.Document, r.Text)
		}
		if err != nil {
			return "", err
		}
	}
	for _, v := range diffs {
		doc := v.Path.Document
		if v.Path.Path == "" || whole[doc] {
			continue
		}
		names := v.Names
		if len(v.AtNames) > 0 {
			names = v.AtNames
		}
		if slices.ContainsFunc(written[doc], func(at []string) bool { return len(at) <= len(names) && slices.Equal(at, names[:len(at)]) }) {
			continue
		}
		value, source := "!remove\n", r.Text
		if v.Cluster != "" {
			if value, err = settingOf(v.Cluster); err != nil {
				return "", err
			}
			source = machine
		}
		if own, err = SetField(own, doc, names, value, source); err != nil {
			return "", err
		}
		written[doc] = append(written[doc], names)
	}
	if own == "" {
		return "", nil
	}
	if own, err = withoutVersion(own); err != nil {
		return "", err
	}
	if !SettingsGive(r.Text, own, machine) {
		return "", ErrEdit
	}
	return own, nil
}

// SettingsGive says whether settings set over a machine's rendering give
// what the machine holds: nothing then differs.
func SettingsGive(rendered, settings, machine string) bool {
	got, err := setOver(rendered, settings)
	if err != nil {
		return false
	}
	r, err := Render([]Layer{{Text: got}})
	if err != nil {
		return false
	}
	left, err := Compare(r, machine)
	return err == nil && len(left) == 0
}

// withoutVersion takes the version field out of the machine configuration's
// document: a settings text names that document by having no kind.
func withoutVersion(text string) (string, error) {
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	for _, m := range t.docs {
		if keyIndex(m, "kind") < 0 {
			removeKey(m, "version")
		}
	}
	return t.write()
}

// settingOf writes a value as a setting: a list or a map replaces what is
// there whole, where Talos would add to it.
func settingOf(value string) (string, error) {
	var d yaml.Node
	if err := yaml.Unmarshal([]byte(value), &d); err != nil || len(d.Content) != 1 {
		return "", ErrEdit
	}
	n := d.Content[0]
	if n.Kind != yaml.MappingNode && n.Kind != yaml.SequenceNode {
		return value, nil
	}
	n.Tag = talosbase.ReplaceTag
	b, err := yaml.Marshal(n)
	return string(b), err
}

// setOver is text with settings set over it, node by node: what SettingsOwn
// holds its result to.
func setOver(text, settings string) (string, error) {
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	s, err := readTexts(settings)
	if err != nil {
		return "", err
	}
	for _, from := range s.docs {
		id, _ := settingsmerge.DocID(from)
		i, err := t.find(id)
		switch {
		case err != nil:
			return "", err
		case keyIndex(from, "$patch") >= 0:
			if i >= 0 {
				t.docs = slices.Delete(t.docs, i, i+1)
			}
		case i < 0:
			t.docs = append(t.docs, from)
		default:
			setNode(t.docs[i], from)
		}
	}
	return t.write()
}

func setNode(m, from *yaml.Node) {
	for i := 0; i+1 < len(from.Content); i += 2 {
		k, v := from.Content[i], from.Content[i+1]
		at := keyIndex(m, k.Value)
		switch {
		case v.Tag == talosbase.RemoveTag:
			removeKey(m, k.Value)
		case v.Kind == yaml.MappingNode && v.Tag != talosbase.ReplaceTag && at >= 0 && m.Content[at+1].Kind == yaml.MappingNode:
			setNode(m.Content[at+1], v)
		default:
			c := *v
			if c.Tag == talosbase.ReplaceTag {
				c.Tag = ""
			}
			if at >= 0 {
				m.Content[at+1] = &c
			} else {
				m.Content = append(m.Content, scalarKey(k.Value), &c)
			}
		}
	}
}
