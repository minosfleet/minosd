// Package agentdocs knows the agent's own documents in a machine
// configuration: on Talos 1.15 the agent is a container Talos runs, made of
// a ContainerConfig and a UserVolumeConfig, and in the manage mode a second
// pair beside it. The list of their names is closed and held here.
//
// Any document, of any kind, whose name starts with Prefix, compared
// without regard to case, is reserved: Talos holds volume names unique
// across the kinds of volumes and refuses conflicting documents of
// different kinds, so a same-named document of another kind would either
// fail in Talos or stand where ours does. A reserved document that is not
// one of the four is not ours and is never touched: it is reported.
//
// The package judges parsed documents by their kind and name, never the
// text of a configuration.
package agentdocs

import (
	"crypto/sha256"
	"errors"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/siderolabs/talos/pkg/machinery/config"
	cfg "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"
)

// Prefix starts the name of every reserved document.
const Prefix = "minosd-agent"

// The names of the agent's documents: the observing pair is Observe, the
// managing pair Manage, each a ContainerConfig and a UserVolumeConfig.
const (
	Observe = "minosd-agent"
	Manage  = "minosd-agent-manage"
)

// The kinds of the agent's documents.
const (
	ContainerConfig  = "ContainerConfig"
	UserVolumeConfig = "UserVolumeConfig"
)

// ID is a document by its kind and name; the machine configuration
// (v1alpha1) has the kind "v1alpha1" and no name.
type ID struct {
	Kind string
	Name string
}

// ours is the closed list.
var ours = []ID{
	{ContainerConfig, Observe}, {UserVolumeConfig, Observe},
	{ContainerConfig, Manage}, {UserVolumeConfig, Manage},
}

// Names are the agent's documents, the closed list.
func Names() []ID { return slices.Clone(ours) }

// Reserved says whether a document of that kind and name is the agent's or
// stands where the agent's may: its name starts with Prefix, without regard
// to case, whatever its kind.
func Reserved(kind, name string) bool {
	_ = kind // any kind: volume names are unique across kinds
	return hasFoldPrefix(name, Prefix)
}

// Ours says whether a document is one of the four of the closed list,
// exactly.
func Ours(kind, name string) bool { return slices.Contains(ours, ID{kind, name}) }

// hasFoldPrefix says whether s starts with prefix under Unicode's simple
// case folding, rune by rune: "MINOSD-Agent" and a long s (U+017F) for the
// s both count.
func hasFoldPrefix(s, prefix string) bool {
	for _, want := range prefix {
		if s == "" {
			return false
		}
		got, size := utf8.DecodeRuneInString(s)
		if got == utf8.RuneError && size <= 1 {
			return false
		}
		if !sameFold(got, want) {
			return false
		}
		s = s[size:]
	}
	return true
}

// sameFold says whether two runes are one under simple case folding.
func sameFold(a, b rune) bool {
	if a == b {
		return true
	}
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}

// Errors of a split. None carries a value of the configuration.
var (
	// ErrUnreadable: the configuration could not be read as Talos
	// documents.
	ErrUnreadable = errors.New("agentdocs: the configuration is not Talos documents this library reads")
	// ErrPatch: the configuration holds a patch's directive (a document
	// removed), which no machine configuration holds.
	ErrPatch = errors.New("agentdocs: the configuration holds a patch's directive")
	// ErrReserved: an owner's part holds a reserved document.
	ErrReserved = errors.New("agentdocs: the owner's part holds a document of a reserved name")
	// ErrDuplicate: a document stands twice, or the parts conflict.
	ErrDuplicate = errors.New("agentdocs: the parts do not join into one configuration")
	// ErrNotSplit: a Machine that Split did not make (its zero value):
	// nothing is known of its documents, not even that it holds none of ours.
	ErrNotSplit = errors.New("agentdocs: a machine that was not split")
	// ErrNoKey: a summary was asked for without the cluster's digest key.
	ErrNoKey = errors.New("agentdocs: no digest key")
)

// Machine is a machine configuration split in two: the owner's documents
// and the reserved ones, each in the order the configuration holds them.
// The whole is not given out: a consumer gets Owner, the reserved part is
// known by its summary (Ours), and only Join puts the two together.
type Machine struct {
	owner    []cfg.Document
	reserved []cfg.Document
	// split says that Split made it; every use of a Machine refuses one
	// without, so that the zero value never reads as "none of ours".
	split bool
	// raw is the configuration as it was read, when it was read as text:
	// given out by Bytes only when it holds no reserved document, so that
	// a machine without one reads byte for byte as before.
	raw []byte
}

// Left is what a read leaves out of the owner's part: the agent's
// documents (of the closed list) and the other documents of a reserved
// name. It is a count only: what they hold is never said.
type Left struct {
	Agent, Foreign int
}

// Total is every document left out.
func (l Left) Total() int { return l.Agent + l.Foreign }

// Doc is one reserved document as a summary: its kind and name, whether it
// is one of the closed list, and the keyed digest of its encoding (Talos's
// encoder, without comments) with the generation of the key that made it.
type Doc struct {
	ID
	Ours   bool
	KeyGen string
	Digest [sha256.Size]byte
}

// Keyed is the cluster's digest key, as the agent holds it: the keyed
// digest of a canonical text of a kind at a place, and the key's
// generation. The key never leaves the cluster, so a summary tells the hub
// only which documents are equal, never what they hold.
type Keyed func(kind, place string, canonical []byte) (keyGen string, digest [sha256.Size]byte)

// digestKind separates the digests of the agent's documents from the
// others made with the same key.
const digestKind = "AgentDocument"

// Summary is the reserved part of a machine, sorted by kind then name.
type Summary struct {
	Docs []Doc
}

// Foreign are the reserved documents that are not of the closed list.
func (s Summary) Foreign() []ID {
	var out []ID
	for _, d := range s.Docs {
		if !d.Ours {
			out = append(out, d.ID)
		}
	}
	return out
}

// Present are the documents of the closed list that the machine holds.
func (s Summary) Present() []ID {
	var out []ID
	for _, d := range s.Docs {
		if d.Ours {
			out = append(out, d.ID)
		}
	}
	return out
}

// selector is a patch's deletion, as Talos's loader gives one.
type selector interface{ ApplyTo(cfg.Document) error }

// idOf is a document's kind and name.
func idOf(d cfg.Document) ID {
	kind := d.Kind()
	if kind == "" || d.APIVersion() == "" {
		kind = "v1alpha1"
	}
	id := ID{Kind: kind}
	if n, ok := d.(cfg.NamedDocument); ok {
		id.Name = n.Name()
	}
	return id
}

// Split splits a parsed machine configuration into the owner's documents
// and the reserved ones, each a copy: what the caller does with p later
// never changes the Machine.
func Split(p config.Provider) (Machine, error) { return split(p, true) }

// split is Split; with own false the Machine takes the documents of p
// over, for a provider nobody else holds (Parse, Read). Talos's library
// panics on copying some documents (a YAML date in an owner's field): a
// configuration read without a copy is still read, and only what would
// copy it (Owner of a machine with a reserved document) refuses it.
func split(p config.Provider, own bool) (m Machine, err error) {
	defer func() {
		if recover() != nil {
			m, err = Machine{}, ErrUnreadable
		}
	}()
	if p == nil {
		return Machine{}, ErrUnreadable
	}
	m.split = true
	for _, d := range p.Documents() {
		if _, ok := d.(selector); ok {
			return Machine{}, ErrPatch
		}
		if own {
			d = d.Clone()
		}
		id := idOf(d)
		if Reserved(id.Kind, id.Name) {
			m.reserved = append(m.reserved, d)
		} else {
			m.owner = append(m.owner, d)
		}
	}
	return m, nil
}

// Parse reads a machine configuration as Talos's loader does, without
// validation (a machine's own configuration is Talos's to judge), and
// splits it.
func Parse(raw []byte) (Machine, error) {
	p, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return Machine{}, ErrUnreadable
	}
	m, err := split(p, false)
	if err != nil {
		return Machine{}, err
	}
	m.raw = slices.Clone(raw)
	return m, nil
}

// Read splits a configuration as a machine gives it (the provider of its
// MachineConfig resource, which the Machine takes over: the caller does not
// use it again) and keeps its text, so that Bytes of a machine without a
// reserved document is the text Talos gave, byte for byte.
func Read(p config.Provider) (m Machine, err error) {
	if m, err = split(p, false); err != nil {
		return Machine{}, err
	}
	defer func() {
		// A provider without its text panics in Talos's library: the
		// owner's part is then written by Talos's encoder.
		if recover() != nil {
			m.raw = nil
		}
	}()
	if raw, err := p.Bytes(); err == nil {
		m.raw = slices.Clone(raw)
	}
	return m, nil
}

// Bytes is the owner's part as text: the configuration as it was read,
// byte for byte, when it holds no reserved document; otherwise the owner's
// documents in the order read, as Talos's encoder writes them without
// comments.
func (m Machine) Bytes() ([]byte, error) {
	if !m.split {
		return nil, ErrNotSplit
	}
	if len(m.reserved) == 0 && m.raw != nil {
		return slices.Clone(m.raw), nil
	}
	p, err := m.Owner()
	if err != nil {
		return nil, err
	}
	return encodeAll(p)
}

// Left counts the documents the owner's part leaves out. A machine that
// was not split has no count: nothing is known of it.
func (m Machine) Left() (Left, error) {
	if !m.split {
		return Left{}, ErrNotSplit
	}
	var l Left
	for _, d := range m.reserved {
		id := idOf(d)
		if Ours(id.Kind, id.Name) {
			l.Agent++
		} else {
			l.Foreign++
		}
	}
	return l, nil
}

// Owner is the owner's part as a configuration of its own: a copy, so that
// what a caller does with it never changes the Machine that later reads
// and joins compare.
func (m Machine) Owner() (p config.Provider, err error) {
	if !m.split {
		return nil, ErrNotSplit
	}
	defer func() {
		if recover() != nil {
			p, err = nil, ErrUnreadable
		}
	}()
	docs := make([]cfg.Document, 0, len(m.owner))
	for _, d := range m.owner {
		docs = append(docs, d.Clone())
	}
	return provider(docs)
}

// Ours is the reserved part as a summary, each document's digest keyed
// with the cluster's key: no digest of ours that leaves the agent can be
// matched against a guess without it.
func (m Machine) Ours(key Keyed) (Summary, error) {
	if !m.split {
		return Summary{}, ErrNotSplit
	}
	if key == nil {
		return Summary{}, ErrNoKey
	}
	return m.summary(func(id ID, b []byte) (string, [sha256.Size]byte) {
		return key(digestKind, id.Kind+"/"+id.Name, b)
	})
}

// plain is the reserved part as a summary with unkeyed digests, for the
// comparisons inside the agent; it never leaves the package.
func (m Machine) plain() (Summary, error) {
	if !m.split {
		return Summary{}, ErrNotSplit
	}
	return m.summary(func(_ ID, b []byte) (string, [sha256.Size]byte) { return "", sha256.Sum256(b) })
}

func (m Machine) summary(digest func(ID, []byte) (string, [sha256.Size]byte)) (Summary, error) {
	var s Summary
	for _, d := range m.reserved {
		b, err := encode(d)
		if err != nil {
			return Summary{}, err
		}
		id := idOf(d)
		doc := Doc{ID: id, Ours: Ours(id.Kind, id.Name)}
		doc.KeyGen, doc.Digest = digest(id, b)
		s.Docs = append(s.Docs, doc)
	}
	slices.SortFunc(s.Docs, func(a, b Doc) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return s, nil
}

// Join is an owner's part with the reserved part of a machine as it was
// read, the latter document for document. An owner's part that holds a
// reserved document is refused (ErrReserved): the owner's part never
// carries one, so that the agent's documents come only from the machine.
func Join(owner config.Provider, from Machine) (p config.Provider, err error) {
	if !from.split {
		return nil, ErrNotSplit
	}
	defer func() {
		if recover() != nil {
			p, err = nil, ErrUnreadable
		}
	}()
	o, err := Split(owner)
	if err != nil {
		return nil, err
	}
	if len(o.reserved) > 0 {
		return nil, ErrReserved
	}
	docs := make([]cfg.Document, 0, len(o.owner)+len(from.reserved))
	docs = append(docs, o.owner...)
	for _, d := range from.reserved {
		docs = append(docs, d.Clone())
	}
	return provider(docs)
}

// OwnerOnly says that between two reads only the owner's part may have
// changed: the reserved parts are the same documents, each byte for byte
// as Talos's encoder writes it.
// A machine that was not split is never the same.
func OwnerOnly(before, after Machine) bool {
	b, err := before.plain()
	if err != nil {
		return false
	}
	a, err := after.plain()
	if err != nil {
		return false
	}
	return slices.Equal(b.Docs, a.Docs)
}

// OursOnly says that between two reads only the reserved part may have
// changed: the owner's parts are equal parsed, document by document by
// kind and name, whatever their order and layout.
// A machine that was not split is never the same.
func OursOnly(before, after Machine) bool {
	if !before.split || !after.split {
		return false
	}
	b, err := parsed(before.owner)
	if err != nil {
		return false
	}
	a, err := parsed(after.owner)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// parsed is a part as its documents by kind and name, each its encoding
// read back as YAML.
func parsed(docs []cfg.Document) (map[ID]any, error) {
	out := make(map[ID]any, len(docs))
	for _, d := range docs {
		b, err := encode(d)
		if err != nil {
			return nil, err
		}
		var v any
		if err := yaml.Unmarshal(b, &v); err != nil {
			return nil, ErrUnreadable
		}
		id := idOf(d)
		if _, twice := out[id]; twice {
			return nil, ErrDuplicate
		}
		out[id] = v
	}
	return out, nil
}

// provider is documents as one configuration, as Talos joins them.
func provider(docs []cfg.Document) (config.Provider, error) {
	c, err := container.New(docs...)
	if err != nil {
		return nil, ErrDuplicate
	}
	return c, nil
}

// encode is one document as Talos's encoder writes it, without comments.
func encode(d cfg.Document) ([]byte, error) {
	c, err := container.New(d)
	if err != nil {
		return nil, ErrUnreadable
	}
	return encodeAll(c)
}

// encodeAll is a configuration as Talos's encoder writes it, without
// comments.
func encodeAll(c config.Encoder) (b []byte, err error) {
	defer func() {
		if recover() != nil {
			b, err = nil, ErrUnreadable
		}
	}()
	b, err = c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, ErrUnreadable
	}
	return b, nil
}
