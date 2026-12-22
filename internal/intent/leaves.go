package intent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Leaf is one field path of an accepted intent, with what the agent needs to
// compare it: the names of its steps, the value the intent sets there, and
// the identity of its document. It is named exactly as Check names it, so
// that the hub and the agent speak of the same paths.
type Leaf struct {
	Path
	// Kind is the document's kind, "" for the machine configuration
	// (v1alpha1). Name is a named document's name.
	Kind, Name string
	// Names are the field names from the document's root to the leaf. A
	// path of the intent never goes into a list element: a list is a leaf.
	Names []string
	// Value is what the intent sets at the path, as YAML decodes it: a
	// scalar, a list, or an empty map.
	Value any
	// Node is the value as the text writes it, nil for a removal: what a
	// patch is made of. Decoded and written again, a number or a date in a
	// field of text is another text (1.10 becomes 1.1).
	Node *yaml.Node
	// Identity are the document's identity fields as written: version for
	// the machine configuration, apiVersion, kind and name for the others.
	Identity map[string]string
	// Remove says that the leaf is a removal's (removal.go): the intent
	// says the machine does not have the field, and Value is the delete
	// marker. Only RemovalLeaf makes one: for a removal the hub keeps
	// beside the text, or for a node label or taint the text removes
	// (delete.go).
	Remove bool
}

// ErrRefused says that a text is not one the hub would keep: the agent
// compares nothing against it.
var ErrRefused = errors.New("intent: the text is refused by this program's checks")

// Leaves reads an intent's text as Check does and returns its paths with
// their values, in the order of the text. A text that Check refuses gives
// ErrRefused and no leaf.
func Leaves(text string) ([]Leaf, error) {
	c := checker{}
	c.scanRaw(text)
	if len(c.refused) == 0 {
		c.run(text)
	}
	if len(c.refused) > 0 || len(c.paths) == 0 || len(c.paths) > MaxPaths {
		return nil, ErrRefused
	}
	return c.leaves, nil
}

// LeavesOfForm is Leaves for a text of either form: whole says the text is
// of the whole form (a value marked `!kept` stays on the machine and is no
// leaf), layer that it is a layer's, which may also remove. A text its
// form's check refuses gives ErrRefused. A text of the whole form that
// only keeps or removes has no leaf and is not refused.
func LeavesOfForm(text string, whole, layer bool) ([]Leaf, error) {
	if !whole {
		return Leaves(text)
	}
	c := checker{whole: true, layer: layer}
	c.scanRaw(text)
	if len(c.refused) == 0 {
		c.run(text)
	}
	empty := len(c.paths) == 0 && c.kept == 0 && c.deletes == 0 && len(c.docs) == 0
	if len(c.refused) > 0 || empty || len(c.paths) > MaxPaths {
		return nil, ErrRefused
	}
	return c.leaves, nil
}

func newLeaf(p Path, root *yaml.Node, identity map[string]bool, l leaf) Leaf {
	out := Leaf{Path: p, Kind: scalarAt(root, "kind"), Name: scalarAt(root, "name"), Identity: map[string]string{}}
	for k := range identity {
		if v := scalarAt(root, k); v != "" {
			out.Identity[k] = v
		}
	}
	for _, s := range l.segs {
		out.Names = append(out.Names, s.name)
	}
	if l.node != nil {
		var v any
		if l.node.Decode(&v) == nil {
			out.Value, out.Node = v, l.node
		}
	}
	return out
}

// SameValue says whether two leaves set the same value whatever the type of
// their field is (ValueWords).
func (l Leaf) SameValue(o Leaf) bool { return l.ValueWords() == o.ValueWords() }

// ValueWords is the leaf's value as words that are equal only for values
// every field of Talos reads alike: each scalar with its type in YAML and as
// the text spells it. A field of text keeps a number's spelling (1.10 is not
// 1.1), a field without a type whether it was quoted (1.10 is not "1.10").
// They are for comparing, never shown: ValueJSON is.
func (l Leaf) ValueWords() string {
	if l.Node == nil {
		return "removed"
	}
	var b strings.Builder
	valueWords(&b, l.Node)
	return b.String()
}

func valueWords(b *strings.Builder, n *yaml.Node) {
	switch n.Kind {
	case yaml.MappingNode:
		var keys []string
		at := map[string]*yaml.Node{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			keys = append(keys, n.Content[i].Value)
			at[n.Content[i].Value] = n.Content[i+1]
		}
		slices.Sort(keys)
		b.WriteString("{")
		for _, k := range keys {
			b.WriteString(strconv.Quote(k) + ":")
			valueWords(b, at[k])
			b.WriteString(",")
		}
		b.WriteString("}")
	case yaml.SequenceNode:
		b.WriteString("[")
		for _, e := range n.Content {
			valueWords(b, e)
			b.WriteString(",")
		}
		b.WriteString("]")
	default:
		b.WriteString(n.ShortTag())
		if n.ShortTag() != "!!null" {
			b.WriteString(strconv.Quote(n.Value))
		}
	}
}

// ValueJSON is the leaf's value as JSON, to show it. A number, a boolean or
// a date that JSON would spell otherwise than the text does (1.10, 010,
// True) is given as a string of what the text says: in a field of text Talos
// takes it as written.
func (l Leaf) ValueJSON() ([]byte, error) {
	if l.Node == nil {
		return json.Marshal(l.Value)
	}
	return json.Marshal(asWritten(l.Node))
}

func asWritten(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[n.Content[i].Value] = asWritten(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, e := range n.Content {
			s = append(s, asWritten(e))
		}
		return s
	}
	var v any
	if n.Decode(&v) != nil {
		return n.Value
	}
	if _, text := v.(string); text || v == nil {
		return v
	}
	if b, err := json.Marshal(v); err != nil || string(b) != n.Value {
		return n.Value
	}
	return v
}

// Line is a Talos line, "1.14", read from a version tag such as "v1.14.5".
// ok is false for anything else.
func Line(tag string) (major, minor int, ok bool) {
	t, found := strings.CutPrefix(tag, "v")
	if !found {
		return 0, 0, false
	}
	parts := strings.SplitN(t, ".", 3)
	if len(parts) != 3 {
		return 0, 0, false
	}
	for _, p := range parts[:2] {
		if len(p) == 0 || len(p) > 3 || strings.Trim(p, "0123456789") != "" {
			return 0, 0, false
		}
	}
	var err1, err2 error
	major, err1 = strconv.Atoi(parts[0])
	minor, err2 = strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 0 || minor < 0 || parts[2] == "" {
		return 0, 0, false
	}
	return major, minor, true
}

// The oldest and the newest line the table of kinds speaks for. A machine
// of a line above the newest may know kinds the table does not, and its
// configuration is read with a machinery older than its own: it is not
// compared.
const (
	earliestMajor, earliestMinor = 1, 13
	newestMajor, newestMinor     = 1, 14
)

// KnownTo says whether a machine of the Talos version tag knows a document
// kind ("" or "v1alpha1" for the machine configuration). decided is false
// when the table cannot say: a version it cannot read, a line older or newer
// than the table, or a kind the table does not list. A comparison that cannot
// decide reports nothing for the machine.
func KnownTo(kind, tag string) (known, decided bool) {
	major, minor, ok := Line(tag)
	if !ok || major < earliestMajor || (major == earliestMajor && minor < earliestMinor) ||
		major > newestMajor || (major == newestMajor && minor > newestMinor) {
		return false, false
	}
	if kind == "" {
		kind = "v1alpha1"
	}
	since, ok := kindsSince[kind]
	if !ok {
		return false, false
	}
	smaj, smin, _ := Line("v" + since + ".0")
	return major > smaj || (major == smaj && minor >= smin), true
}

// Kinds are the document kinds of the table, "v1alpha1" for the machine
// configuration, sorted.
func Kinds() []string {
	out := make([]string, 0, len(kindsSince))
	for k := range kindsSince {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// The messages of an invalid state. They are fixed texts: one names a
// document kind of the intent and a Talos line, one a field path of the
// intent that is the entry's own path or a part of it. Nothing else is ever
// put into a message, so it cannot carry a value of a machine.
const (
	msgKindPrefix  = "the machine's Talos "
	msgKindMiddle  = " does not know the document kind "
	MsgNotApplied  = "Talos cannot apply this part of the intent to the machine's configuration"
	MsgInvalid     = "the patched configuration fails Talos validation"
	msgInvalidAt   = MsgInvalid + " at "
	MsgWholeIntent = "the intent as a whole fails Talos validation on this machine"
	// The settings form's three: its parts merge otherwise than Talos
	// applies them in turn, a value it keeps (!kept) is not on the
	// machine, and Talos keeps a field it removes (!remove). Each stands
	// at a path of the settings or a document.
	MsgSettingsUnmerged   = "the settings' parts merge otherwise than Talos applies them one after another; say the value exactly with !replace or !remove"
	MsgSettingsKeptAbsent = "the settings keep (!kept) a value the machine does not hold"
	MsgSettingsTalosKeeps = "Talos keeps this field: it puts it back, or takes it from another document of the configuration; remove it there"
)

// MsgUnknownKind is the message of a document the machine's line does not
// know.
func MsgUnknownKind(line, kind string) string { return msgKindPrefix + line + msgKindMiddle + kind }

// MsgInvalidAt is the message of a validation that names a field: at is
// the entry's own path or a part of it.
func MsgInvalidAt(at string) string { return msgInvalidAt + at }

// ValidMessage says whether a message of an invalid entry has one of the
// fixed forms, for the entry's document and path and the Talos version tag
// of the machine the report is of.
func ValidMessage(msg, document, path, tag string) bool {
	switch msg {
	case MsgNotApplied, MsgInvalid, MsgWholeIntent:
		return true
	}
	if at, ok := strings.CutPrefix(msg, msgInvalidAt); ok {
		return at != "" && (at == path || strings.HasPrefix(path, at+".") || strings.HasPrefix(path, at+"["))
	}
	if rest, ok := strings.CutPrefix(msg, msgKindPrefix); ok {
		line, kind, ok := strings.Cut(rest, msgKindMiddle)
		if !ok {
			return false
		}
		major, minor, ok := Line(tag)
		if !ok || line != strconv.Itoa(major)+"."+strconv.Itoa(minor) {
			return false
		}
		docKind, _, _ := strings.Cut(document, "/")
		return kind == docKind
	}
	return false
}

// RenderNames writes a path of field names as Check names paths.
func RenderNames(names []string) string {
	segs := make([]seg, len(names))
	for i, n := range names {
		segs[i] = seg{name: n}
	}
	return render(segs)
}

// Digest is the digest of an intent's text as the contract states it:
// "sha256:" and the hex SHA-256 of its UTF-8 bytes.
func Digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}
