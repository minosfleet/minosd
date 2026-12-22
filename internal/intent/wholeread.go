package intent

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// Errors of ReadWhole. None of them names a value of the configuration.
var (
	// ErrWholeUnreadable: the configuration cannot be read, or what the
	// read gives is not a text the hub would keep.
	ErrWholeUnreadable = errors.New("intent: the configuration cannot be read in the whole form")
	// ErrWholeKeyMaterial: the configuration holds a private key where
	// Talos does not redact it (a file, a manifest, a free-form field).
	ErrWholeKeyMaterial = errors.New("intent: the configuration holds a private key Talos does not redact")
	// ErrWholeSecretElsewhere: a value Talos redacts in its own field is
	// also written in a field Talos does not redact.
	ErrWholeSecretElsewhere = errors.New("intent: a value Talos redacts is also written where Talos does not redact it")
)

// minTakenValue is the shortest value redactedValues looks for elsewhere:
// a shorter one (a user name, a flag) would match by chance.
const minTakenValue = 8

// redactedValues are the values the redaction took from the configuration
// (plain, encoded unredacted; red, the same redacted with marker), as
// they could be written elsewhere: each whole, the part a marker replaced
// inside a longer value (a token in a URL), its base64 decoding, and its
// key-like words (a key inside a configuration held as one text). Each is
// at least minTakenValue bytes.
func redactedValues(plain, red []byte, marker string) ([]string, error) {
	p, err := flatScalars(plain)
	if err != nil {
		return nil, err
	}
	r, err := flatScalars(red)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if len(v) >= minTakenValue && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for path, v := range p {
		rv, ok := r[path]
		if v == "" || (ok && rv == v) {
			continue
		}
		if !ok {
			// A scalar of a subtree the redaction replaced whole (an
			// encryption configuration): only its key-like words, not
			// the names and versions beside them.
			if len(v) >= 16 && keyLike(v) {
				add(v)
			}
			continue
		}
		taken := v
		if i := strings.Index(rv, marker); i >= 0 {
			pre, suf := rv[:i], rv[i+len(marker):]
			if len(v) >= len(pre)+len(suf) && strings.HasPrefix(v, pre) && strings.HasSuffix(v, suf) {
				taken = v[len(pre) : len(v)-len(suf)]
			}
		}
		addForms(add, taken)
		for _, w := range strings.Fields(taken) {
			w = strings.Trim(w, `"',;:`)
			if len(w) >= 16 && keyLike(w) {
				add(w)
			}
		}
	}
	return out, nil
}

// addForms adds a taken value in the forms it could be written in
// elsewhere (secretElsewhere decodes the base64 of the text from each
// of four starts): whole, base64-encoded, base64-decoded,
// the password of a decoded "user:password", the token-like parts
// between '.', ':', '&' and '=' (a bootstrap token's secret), and the
// values of a URL's query (a join token).
func addForms(add func(string), v string) {
	var parts func(s string, depth int)
	parts = func(s string, depth int) {
		add(s)
		// Its base64 too: decoding finds two layers, and this a third
		// of a whole value (its letters matched in the second decoding).
		add(base64.RawStdEncoding.EncodeToString([]byte(s)))
		if depth == 0 {
			if d, err := base64.StdEncoding.DecodeString(squeeze(s)); err == nil {
				parts(string(d), depth+1)
			}
		}
		if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
			// A URL: its query's values, not its host's words.
			for _, vs := range u.Query() {
				for _, q := range vs {
					if depth == 0 {
						parts(q, depth+1)
					}
				}
			}
			return
		}
		if depth == 1 {
			// A registry's auth decodes to "user:password".
			if _, pw, ok := strings.Cut(s, ":"); ok {
				add(pw)
			}
		}
		for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == ':' || r == '&' || r == '=' }) {
			// Only a token's part: a word of a JSON key file or a user
			// name would match the configuration's own names.
			if w != s && len(w) >= 16 && keyLike(w) {
				add(w)
			}
		}
	}
	parts(v, 0)
}

// minTakenRun is the shortest base64 run secretElsewhere decodes: the
// base64 of minTakenValue bytes, without its padding (a run stops at
// "=": 8 bytes are 11 letters).
const minTakenRun = (minTakenValue*4 + 2) / 3

// decodedRuns are the base64 runs of s of at least minTakenRun
// characters, decoded from each of four starts; s is read as written and
// with its whitespace removed (base64 wrapped over lines).
func decodedRuns(s string) []string {
	var out []string
	for _, t := range []string{s, squeeze(s)} {
		for start := 0; start < len(t); {
			if !base64Char(t[start]) {
				start++
				continue
			}
			end := start
			for end < len(t) && base64Char(t[end]) {
				end++
			}
			// From each of the four starts: a value's base64 glued
			// after other base64 letters (a URL's path) starts inside
			// the run.
			for a := 0; a < 4 && end-start-a >= minTakenRun; a++ {
				run := t[start+a : end]
				if len(run)%4 == 1 {
					run = run[:len(run)-1]
				}
				if b, err := base64.RawStdEncoding.DecodeString(run); err == nil {
					out = append(out, string(b))
				}
			}
			for end < len(t) && t[end] == '=' {
				end++
			}
			start = end
		}
	}
	return out
}

// secretElsewhere says whether a value of the text (a scalar's value as
// YAML reads it, never a key's name, also inside the base64 runs it
// holds, two layers deep)
// holds a taken value, ASCII case ignored and also with whitespace
// removed.
func secretElsewhere(text string, taken []string) (bool, error) {
	if len(taken) == 0 {
		return false, nil
	}
	// Lowered by ASCII only: strings.ToLower maps every byte that is not
	// UTF-8 to one rune, so that two unrelated binaries (a decoded value,
	// a certificate's DER) would match.
	type form struct{ whole, squeezed string }
	forms := make([]form, len(taken))
	for i, v := range taken {
		l := asciiLower(v)
		forms[i].whole = l
		if q := squeeze(l); len(q) >= minTakenValue {
			forms[i].squeezed = q
		}
	}
	holds := func(s string) bool {
		l := asciiLower(s)
		sq := squeeze(l)
		for _, f := range forms {
			if strings.Contains(l, f.whole) || (f.squeezed != "" && strings.Contains(sq, f.squeezed)) {
				return true
			}
		}
		return false
	}
	found := false
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		switch n.Kind {
		case yaml.DocumentNode, yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(n.Content[i+1])
			}
		case yaml.ScalarNode:
			if n.Tag == KeptTag {
				return
			}
			if holds(n.Value) {
				found = true
				return
			}
			// The base64 a value holds, and the base64 inside that (a
			// pull secret's data holds a JSON whose auth is base64).
			for _, d := range decodedRuns(n.Value) {
				if holds(d) {
					found = true
					return
				}
				for _, dd := range decodedRuns(d) {
					if holds(dd) {
						found = true
						return
					}
				}
			}
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for !found {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, err
		}
		walk(&doc)
	}
	return found, nil
}

// asciiLower lowers the ASCII letters of s and keeps every other byte.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// keyLike says whether a word has the alphabet of a key or a token:
// base64 (standard or URL) or hex, with no dot, so that a name such as
// apiserver.config.k8s.io/v1 is not taken for one.
func keyLike(w string) bool {
	for i := 0; i < len(w); i++ {
		if c := w[i]; !base64Char(c) && c != '=' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// flatScalars maps each scalar of a stream of YAML documents to its value,
// keyed by the document's index and the scalar's path.
func flatScalars(text []byte) (map[string]string, error) {
	out := map[string]string{}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var walk func(n *yaml.Node, at string)
	walk = func(n *yaml.Node, at string) {
		switch n.Kind {
		case yaml.DocumentNode, yaml.SequenceNode:
			for i, c := range n.Content {
				walk(c, at+"/"+strconv.Itoa(i))
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(n.Content[i+1], at+"/"+strconv.Quote(n.Content[i].Value))
			}
		case yaml.ScalarNode:
			out[at] = n.Value
		}
	}
	for i := 0; ; i++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		walk(&doc, strconv.Itoa(i))
	}
}

// ReadWhole is a machine's configuration (raw, as the machine holds it,
// secrets included) in the whole form, as a config import sends it: the
// configuration redacted by the Talos machinery's own RedactSecrets, every
// field the redaction changed and every field of the cluster's identity
// written `!kept`, and the image fields upgrades own left out and listed.
//
// The redaction puts a fresh random marker in place of each secret, and
// what is sent is built from the redacted copy only. A field holding the
// marker is written `!kept` where the field Talos redacts is listed
// (redactedFields); a marker anywhere else (a field the machinery redacts
// and the list does not know) refuses the whole read, so nothing a later
// machinery redacts can leave in clear. The result is then checked as the
// hub checks a saved text of the whole form, with the same redaction.
func ReadWhole(raw []byte) (text string, owned []Path, err error) {
	return readWholeWith(raw, TalosRedaction)
}

// ReadRendered is ReadWhole of a configuration rendered from settings, in
// which mark stands for each value the machine keeps: at a field Talos
// redacts it is written `!kept`, as the redacted value itself is. The
// redaction alone does not say so of every field: of SideroLink's address it
// takes the token in the query, and mark is an address without one. The
// machine's own value is never put in mark's place: the settings are written
// by the hub, and a value that is also looked for in them (secretElsewhere)
// would answer the hub's guesses.
func ReadRendered(raw []byte, mark string) (text string, err error) {
	text, _, err = readWholeMarked(raw, TalosRedaction, mark)
	return text, err
}

func readWholeWith(raw []byte, redact Redaction) (text string, owned []Path, err error) {
	return readWholeMarked(raw, redact, "")
}

// readWholeMarked is ReadWhole with a mark (ReadRendered), "" for none.
func readWholeMarked(raw []byte, redact Redaction, mark string) (text string, owned []Path, err error) {
	defer func() {
		// A machinery that behaves in a way this code did not foresee
		// decides nothing; its panic may quote the configuration.
		if recover() != nil {
			text, owned, err = "", nil, ErrWholeUnreadable
		}
	}()
	marker, err := newMarker(raw)
	if err != nil {
		return "", nil, ErrWholeUnreadable
	}
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		// The loader's error quotes the lines it could not read.
		return "", nil, ErrWholeUnreadable
	}
	// Redacted at once. The unredacted copy is read once more below, only
	// to learn which values the redaction took, never to build the text.
	red := redact(loaded, marker)
	plain, err := loaded.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return "", nil, ErrWholeUnreadable
	}
	loaded = nil //nolint:ineffassign,wastedassign // the unredacted copy is not used again
	_ = loaded
	encoded, err := red.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return "", nil, ErrWholeUnreadable
	}
	taken, err := redactedValues(plain, encoded, marker)
	if err != nil {
		return "", nil, ErrWholeUnreadable
	}

	r := wholeReader{mark: mark, markers: []string{marker, base64.StdEncoding.EncodeToString([]byte(marker))}}
	var out bytes.Buffer
	dec := yaml.NewDecoder(bytes.NewReader(encoded))
	first := true
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
			return "", nil, ErrWholeUnreadable
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			return "", nil, ErrWholeUnreadable
		}
		kind := scalarAt(root, "kind")
		id := "v1alpha1"
		if kind != "" {
			id = kind
			if name := scalarAt(root, "name"); name != "" {
				id += "/" + name
			}
		}
		r.kind, r.doc = kind, id
		r.mapping(root, nil)
		if !first {
			out.WriteString("---\n")
		}
		first = false
		talosbase.KeepText(root)
		enc := yaml.NewEncoder(&out)
		enc.SetIndent(2)
		if err := enc.Encode(root); err != nil {
			return "", nil, ErrWholeUnreadable
		}
		if err := enc.Close(); err != nil {
			return "", nil, ErrWholeUnreadable
		}
	}
	text = out.String()
	for _, m := range r.markers {
		if strings.Contains(text, m) {
			// The machinery redacted a field this package does not know:
			// it would leave as written.
			return "", nil, ErrWholeUnreadable
		}
	}
	// A value the redaction took may also stand where Talos does not
	// redact (a token copied into an environment variable, a YAML alias):
	// that would leave in clear.
	switch elsewhere, err := secretElsewhere(text, taken); {
	case err != nil:
		return "", nil, ErrWholeUnreadable
	case elsewhere:
		return "", nil, ErrWholeSecretElsewhere
	}
	if _, refused := CheckWholeDetailedWith(text, redact); refused != nil {
		for _, rf := range refused {
			if rf.Part.Reason == ReasonKeyMaterial {
				return "", nil, ErrWholeKeyMaterial
			}
		}
		return "", nil, ErrWholeUnreadable
	}
	return text, r.owned, nil
}

// newMarker is a random marker the raw configuration does not hold, in hex,
// which a URL's query keeps as it is.
func newMarker(raw []byte) (string, error) {
	for range 4 {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		m := "minosd" + hex.EncodeToString(b)
		if !bytes.Contains(raw, []byte(m)) && !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte(m)))) {
			return m, nil
		}
	}
	return "", ErrWholeUnreadable
}

type wholeReader struct {
	markers []string
	mark    string // ReadRendered's, "" for none
	// kind and doc are the document being read: its kind ("" for the
	// machine configuration) and its id as a Path names it.
	kind, doc string
	owned     []Path
}

// kept is a scalar tagged KeptTag, holding nothing.
func kept() *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: KeptTag}
}

// mapping rewrites a mapping of a document in place: identity and redacted
// fields to `!kept`, upgrade-owned images out. A mapping that held entries
// and is left with none goes with them.
func (r *wholeReader) mapping(n *yaml.Node, segs []seg) {
	for i := 0; i+1 < len(n.Content); {
		k, v := n.Content[i], n.Content[i+1]
		at := append(slices.Clone(segs), seg{name: k.Value})
		switch {
		case identityAt(r.kind, at):
			n.Content[i+1] = kept()
		case upgradeOwnedAt(r.kind, at):
			r.owned = append(r.owned, Path{Document: r.doc, Path: render(at)})
			n.Content = slices.Delete(n.Content, i, i+2)
			continue
		case r.redactedAt(at) && (r.holdsMarker(v) || r.mark != "" && v.Kind == yaml.ScalarNode && v.Value == r.mark):
			n.Content[i+1] = kept()
		default:
			if r.value(v, at) {
				n.Content = slices.Delete(n.Content, i, i+2)
				continue
			}
		}
		i += 2
	}
}

// value goes into a value; it says whether the value was a mapping that
// is now empty.
func (r *wholeReader) value(v *yaml.Node, segs []seg) bool {
	switch v.Kind {
	case yaml.MappingNode:
		had := len(v.Content) > 0
		r.mapping(v, segs)
		return had && len(v.Content) == 0
	case yaml.SequenceNode:
		for i, e := range v.Content {
			r.value(e, append(slices.Clone(segs), seg{index: i, list: true}))
		}
	}
	return false
}

// redactedAt says whether a path is one of the fields Talos redacts.
func (r *wholeReader) redactedAt(segs []seg) bool {
	for _, want := range redactedFields[docKind(r.kind)] {
		if match(want, names(segs)) {
			return true
		}
	}
	return false
}

// holdsMarker says whether a value holds the redaction's marker anywhere.
func (r *wholeReader) holdsMarker(n *yaml.Node) bool {
	if n.Kind == yaml.ScalarNode {
		for _, m := range r.markers {
			if strings.Contains(n.Value, m) {
				return true
			}
		}
		return false
	}
	return slices.ContainsFunc(n.Content, r.holdsMarker)
}
