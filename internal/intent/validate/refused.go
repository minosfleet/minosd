package validate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// maxPath is the longest path a refusal names, as the contract bounds it.
const maxPath = 1024

// yamlLine is the line a YAML parser names in its error; the rest of the
// message may quote the text and is not kept.
var yamlLine = regexp.MustCompile(`line (\d+)`)

// SettingsRefused says which part of a settings text its check called
// unreadable (intent.SettingsUnreadable) and why: the first part found, by
// its line and, when known, its path. It explains a refusal and decides
// none: a text it finds nothing in is called not YAML at its first line.
// A text that holds a secret or the identity never comes here
// (SettingsHeld), so a path named is no secret.
func SettingsRefused(text string) (part intent.Part) {
	none := intent.Part{Line: 1, Reason: intent.ReasonNotYaml}
	defer func() {
		if recover() != nil {
			part = none
		}
	}()
	// The check refused such a text unread. The search for the field decodes
	// it again at every level: 4 kB nested deep held a processor for seconds,
	// 18 kB for minutes.
	if line := intent.TooLarge(text); line > 0 {
		return intent.Part{Line: int32(line), Reason: intent.ReasonLimit}
	}
	if _, err := talosbase.Compile([]byte(text)); err != nil {
		none.Line = brokenLine(text)
		return none
	}
	lines := Lines()
	newest := lines[len(lines)-1]
	for _, d := range split(text) {
		if !intent.TalosDocument(d.kind, d.api) {
			return intent.Part{Line: int32(max(d.line, 1)), Reason: intent.ReasonNotConfigDocument}
		}
		if d.bare {
			continue
		}
		if p, ok := refusedIn(d, newest); ok {
			return p
		}
	}
	return none
}

// SettingsHeld are the fields a settings text may not hold as its check
// found them: the ones Talos redacts (intent.SettingsSecret), or the
// cluster's identity (intent.SettingsIdentity), by the line and the path of
// each. It explains a refusal and decides none; nil when it finds none. A
// path is made of Talos's field names and of map keys, never of a value.
func SettingsHeld(text string, secret bool) (parts []intent.Part) {
	defer func() {
		if recover() != nil {
			parts = nil
		}
	}()
	fields, reason := intent.IdentityFields, intent.ReasonIdentityValue
	if secret {
		fields, reason = intent.RedactedFields, intent.ReasonRedactedPath
	}
	var walk func(n *yaml.Node, line int, want, at []string)
	walk = func(n *yaml.Node, line int, want, at []string) {
		switch {
		case len(parts) == intent.MaxRefused:
		case n.Kind == yaml.SequenceNode && len(want) > 0:
			for i, e := range n.Content {
				walk(e, e.Line, want, append(slices.Clone(at), strconv.Itoa(i)))
			}
		case len(want) == 0:
			if secret && n.Tag == "!kept" {
				return // a value the machine keeps is no secret written
			}
			p := intent.Part{Line: int32(max(line, 1)), Reason: reason}
			if name := render(at); len(name) <= maxPath {
				p.Path = &name
			}
			parts = append(parts, p)
		case n.Kind == yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				if k := n.Content[i]; want[0] == "*" || want[0] == k.Value {
					walk(n.Content[i+1], k.Line, want[1:], append(slices.Clone(at), k.Value))
				}
			}
		}
	}
	for _, d := range documents(text) {
		for _, f := range fields(d.kind) {
			walk(d.root, d.line, f, nil)
		}
	}
	slices.SortStableFunc(parts, func(a, b intent.Part) int { return int(a.Line - b.Line) })
	return parts
}

// AgentDocuments are the documents of a settings text whose names are kept
// for the minosd agent (agentdocs.Reserved), each at its first line, as its
// check refused them (intent.SettingsAgentDocument). It explains a refusal
// and decides none; nil when it finds none. The name is not given: the
// line is enough to find it.
func AgentDocuments(text string) (parts []intent.Part) {
	defer func() {
		if recover() != nil {
			parts = nil
		}
	}()
	for _, d := range documents(text) {
		if len(parts) == intent.MaxRefused {
			break
		}
		if agentdocs.Reserved(d.kind, d.name) {
			parts = append(parts, intent.Part{Line: int32(max(d.line, 1)), Reason: intent.ReasonAgentDocument})
		}
	}
	return parts
}

// LineAt is the line of a text at which a field of a document stands, or as
// near above it as the text goes: the document's own line when it holds the
// document and not the field, 0 when it does not hold the document. id and
// path are as a Problem's.
func LineAt(text, id, path string) int { return linesOf(text)(id, path) }

// linesOf is LineAt for many places of one text, read once.
func linesOf(text string) func(id, path string) int {
	docs := documents(text)
	return func(id, path string) int {
		names, ok := intent.PathNames(path)
		if !ok {
			names = nil
		}
		for _, d := range docs {
			if d.id == id {
				return max(keyLine(d.root, names), 1)
			}
		}
		return 0
	}
}

// KindLines are the kinds of a text's documents beside the machine
// configuration, each with the line its first document starts at.
func KindLines(text string) map[string]int {
	out := map[string]int{}
	for _, d := range documents(text) {
		if _, ok := out[d.kind]; !ok && d.kind != "v1alpha1" {
			out[d.kind] = d.line
		}
	}
	return out
}

// brokenLine is the line at which a text stops being YAML, or 1.
func brokenLine(text string) int32 {
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if err == nil {
			continue
		}
		if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
			if n, err := strconv.ParseInt(m[1], 10, 32); err == nil && n > 0 {
				return int32(n)
			}
		}
		return 1
	}
}

// refusedIn is the refused part of one document's values.
func refusedIn(d doc, line string) (intent.Part, bool) {
	at := func(path []string, reason intent.Reason) (intent.Part, bool) {
		n := d.line
		if len(path) > 0 {
			n = keyLine(d.root, path)
		}
		p := intent.Part{Line: int32(max(n, 1)), Reason: reason}
		if name := render(path); name != "" && len(name) <= maxPath {
			p.Path = &name
		}
		return p, true
	}
	if known, decided := intent.KnownTo(d.kind, "v"+line+".0"); decided && !known {
		return at(nil, intent.ReasonNotConfigDocument)
	}
	for _, f := range intent.ImagesOwned(d.kind) {
		if holds(d.root, f) {
			return at(f, intent.ReasonOwnedByUpgrades)
		}
	}
	for _, f := range intent.SettingsOwned(d.kind) {
		if holds(d.root, f) {
			return at(f, intent.ReasonIdentityValue)
		}
	}
	if _, err := configloader.NewFromBytes([]byte(d.chunk), configloader.WithNoValidation()); err != nil {
		if d.kind != "v1alpha1" && !headerTaken(d) {
			return at(nil, intent.ReasonNotConfigDocument)
		}
		path, unknown := refusedField(d, d.root, nil)
		switch {
		case unknown:
			return at(path, intent.ReasonUnknownField)
		case len(path) > 0:
			return at(path, intent.ReasonInvalidValue)
		}
		return at(nil, intent.ReasonNotConfigDocument)
	}
	// What the values' own check refuses, by its path in this document: the
	// line it gives is of the text written again.
	_, refused := intent.CheckDetailed(d.chunk)
	for _, r := range refused {
		if r.Part.Reason == intent.ReasonSecretField {
			continue // a document of a registry's credentials, which settings take
		}
		var path []string
		if r.Part.Path != nil {
			path, _ = intent.PathNames(*r.Part.Path)
		}
		return at(path, r.Part.Reason)
	}
	return intent.Part{}, false
}

// headerKeys are the keys decodesAlone gives with every field.
var headerKeys = []string{"apiVersion", "kind", "name", "version"}

// headerTaken says whether Talos decodes the document's header alone: it
// does not when it knows no such kind.
func headerTaken(d doc) bool {
	header := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(d.root.Content); i += 2 {
		if slices.Contains(headerKeys, d.root.Content[i].Value) {
			header.Content = append(header.Content, d.root.Content[i], d.root.Content[i+1])
		}
	}
	b, err := talosbase.MarshalKeepingText(header)
	if err != nil {
		return false
	}
	_, err = configloader.NewFromBytes(b, configloader.WithNoValidation())
	return err == nil
}

// refusedField is the path of the first field at or under n that Talos's
// decoder refuses with the document's header alone, as deep as it can be
// named, and whether the decoder does not know the field (else it refuses
// its value). The published schema is not asked: it leaves out fields Talos
// deprecated and still takes. It is empty when no field is refused alone.
func refusedField(d doc, n *yaml.Node, path []string) (found []string, unknown bool) {
	try := func(name string, v *yaml.Node) bool {
		at := append(slices.Clone(path), name)
		if decodesAlone(d, at) == nil {
			return false
		}
		if err := decodesAlone(emptied(d, at), at); err != nil && strings.Contains(err.Error(), "unknown keys") {
			found, unknown = at, true
			return true
		}
		if found, unknown = refusedField(d, v, at); found == nil {
			found = at
		}
		return true
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if len(path) == 0 && slices.Contains(headerKeys, n.Content[i].Value) {
				continue // the header goes with every field tried
			}
			if try(n.Content[i].Value, n.Content[i+1]) {
				return found, unknown
			}
		}
	case yaml.SequenceNode:
		for i, e := range n.Content {
			if try(strconv.Itoa(i), e) {
				return found, unknown
			}
		}
	}
	return nil, false
}

// emptied is a document with a null in place of the value at the path.
func emptied(d doc, path []string) doc {
	var with func(n *yaml.Node, path []string) *yaml.Node
	with = func(n *yaml.Node, path []string) *yaml.Node {
		if len(path) == 0 {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
		}
		c := *n
		c.Content = slices.Clone(n.Content)
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(c.Content); i += 2 {
				if c.Content[i].Value == path[0] {
					c.Content[i+1] = with(c.Content[i+1], path[1:])
				}
			}
		case yaml.SequenceNode:
			if i, err := strconv.Atoi(path[0]); err == nil && i >= 0 && i < len(c.Content) {
				c.Content[i] = with(c.Content[i], path[1:])
			}
		}
		return &c
	}
	d.root = with(d.root, path)
	return d
}

// holds says whether a document has a field at the path of names.
func holds(n *yaml.Node, path []string) bool {
	for _, name := range path {
		var next *yaml.Node
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == name {
					next = n.Content[i+1]
				}
			}
		}
		if next == nil {
			return false
		}
		n = next
	}
	return true
}
