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
)

// Machine is a machine configuration split in two: the owner's documents
// and the reserved ones, each in the order the configuration holds them.
// The whole is not given out: a consumer gets Owner, the reserved part is
// known by its summary (Ours), and only Join puts the two together.
type Machine struct {
	owner    []cfg.Document
	reserved []cfg.Document
}

// Doc is one reserved document as a summary: its kind and name, whether it
// is one of the closed list, and the digest of its encoding (Talos's
// encoder, without comments).
type Doc struct {
	ID
	Ours   bool
	Digest [sha256.Size]byte
}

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
// and the reserved ones.
func Split(p config.Provider) (m Machine, err error) {
	defer func() {
		if recover() != nil {
			m, err = Machine{}, ErrUnreadable
		}
	}()
	if p == nil {
		return Machine{}, ErrUnreadable
	}
	for _, d := range p.Documents() {
		if _, ok := d.(selector); ok {
			return Machine{}, ErrPatch
		}
		id := idOf(d)
		if Reserved(id.Kind, id.Name) {
			m.reserved = append(m.reserved, d.Clone())
		} else {
			m.owner = append(m.owner, d.Clone())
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
	return Split(p)
}

// Owner is the owner's part as a configuration of its own.
func (m Machine) Owner() (config.Provider, error) {
	return provider(m.owner)
}

// Ours is the reserved part as a summary.
func (m Machine) Ours() (Summary, error) {
	var s Summary
	for _, d := range m.reserved {
		b, err := encode(d)
		if err != nil {
			return Summary{}, err
		}
		id := idOf(d)
		s.Docs = append(s.Docs, Doc{ID: id, Ours: Ours(id.Kind, id.Name), Digest: sha256.Sum256(b)})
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
func Join(owner config.Provider, from Machine) (config.Provider, error) {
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
func OwnerOnly(before, after Machine) bool {
	b, err := before.Ours()
	if err != nil {
		return false
	}
	a, err := after.Ours()
	if err != nil {
		return false
	}
	return slices.Equal(b.Docs, a.Docs)
}

// OursOnly says that between two reads only the reserved part may have
// changed: the owner's parts are equal parsed, document by document by
// kind and name, whatever their order and layout.
func OursOnly(before, after Machine) bool {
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
func encode(d cfg.Document) (b []byte, err error) {
	defer func() {
		if recover() != nil {
			b, err = nil, ErrUnreadable
		}
	}()
	c, err := container.New(d)
	if err != nil {
		return nil, ErrUnreadable
	}
	b, err = c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, ErrUnreadable
	}
	return b, nil
}
