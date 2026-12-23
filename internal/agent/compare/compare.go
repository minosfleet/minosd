// Package compare holds a machine's configuration against its cluster's
// intent, inside the cluster. It reads; it never writes to a machine or to
// Kubernetes. What it returns is a state per field path the intent names,
// and the fixed messages of package intent: never a value of the machine's
// configuration, never a path found only on the machine.
//
// The configuration is redacted with the Talos machinery's own
// RedactSecrets before anything else is done with it, and everything after
// works on the redacted copy: a mistake below cannot put a secret Talos
// knows into a result. The intent is applied with Talos's own patcher to see
// whether Talos would take it (validation) and whether a path's patch would
// change anything at all (if not, it matches); otherwise the states are
// decided by reading the field the intent names on the machine, a list by
// whether the intent's elements are present in it (a list merged again would
// double an element, siderolabs/talos#12005). A value that Talos's merge
// takes whole (a field with the struct tag merge:"replace", or a key of a map
// that merges itself, as extraArgs do; read from the machinery's own types)
// is met only by an equal value, since applying the intent would leave
// nothing else of it.
package compare

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	cfgdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/config/validation"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ErrUndecided says that a machine cannot be compared: its version or its
// configuration cannot be read, or the intent names a document kind the
// table of kinds does not speak for. Nothing is reported for it, and it
// stays "not compared". The error names no value.
var ErrUndecided = errors.New("compare: the machine cannot be compared")

// redacted is what the redaction puts in place of a secret.
const redacted = "REDACTED"

// mode is the runtime mode validation is run in: neither an install nor a
// container. Only errors that the intent adds to those of the machine's own
// configuration count, so the mode decides little; this one skips no check
// that the two others would make.
type mode struct{}

func (mode) String() string        { return "compare" }
func (mode) RequiresInstall() bool { return false }
func (mode) InContainer() bool     { return false }

// Machine compares one machine's configuration (raw, as the machine holds
// it, secrets included) with the leaves of an intent, for a machine of the
// Talos version tag. It returns one result per leaf, in their order.
func Machine(raw []byte, tag string, leaves []intent.Leaf) ([]linkclient.PathResult, error) {
	out, _, err := MachineHeld(raw, tag, leaves)
	return out, err
}

// MachineHeld is Machine, and held says what the machine holds, its secrets
// redacted, at each path that does not match (Held). Where the merge
// replaces a field above the path, that is the whole field.
func MachineHeld(raw []byte, tag string, leaves []intent.Leaf) (out []linkclient.PathResult, held []Held, err error) {
	out, held, _, err = machineHeld(raw, tag, leaves)
	return out, held, err
}

// machineHeld is MachineHeld, with the machine's documents, their secrets
// redacted, by kind and name.
func machineHeld(raw []byte, tag string, leaves []intent.Leaf) (out []linkclient.PathResult, held []Held, docs map[string]map[string]any, err error) {
	docs = map[string]map[string]any{}
	if out, err = machineIn(raw, tag, leaves, docs); err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		if recover() != nil {
			out, held, docs, err = nil, nil, nil, ErrUndecided
		}
	}()
	for i, r := range out {
		if r.State == linkclient.Matches {
			continue
		}
		h := Held{Document: r.Document, Path: r.Path, State: fmt.Sprint(r.State)}
		if h.Value, err = heldAt(docs, leaves[i]); err != nil {
			return nil, nil, nil, ErrUndecided
		}
		held = append(held, h)
	}
	return out, held, docs, nil
}

// heldAt is the value docs hold at a leaf's path, "" for none; the whole
// field where the merge replaces one above the path.
func heldAt(docs map[string]map[string]any, l intent.Leaf) (string, error) {
	names := l.Names
	if k, err := replacedAt(l); err == nil && k > 0 {
		names = names[:k]
	}
	v, ok := at(docs[l.Kind+"\x00"+l.Name], names)
	if !ok {
		return "", nil
	}
	b, err := yaml.Marshal(v)
	return string(b), err
}

// machineIn is Machine; it fills docs with the machine's documents, their
// secrets redacted, by kind and name (docKey).
func machineIn(raw []byte, tag string, leaves []intent.Leaf, docs map[string]map[string]any) (out []linkclient.PathResult, err error) {
	defer func() {
		// A machinery that behaves in a way this code did not foresee
		// decides nothing; its panic may quote the configuration.
		if recover() != nil {
			out, err = nil, ErrUndecided
		}
	}()
	major, minor, ok := intent.Line(tag)
	if !ok || len(leaves) == 0 {
		return nil, ErrUndecided
	}
	line := fmt.Sprintf("%d.%d", major, minor)
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		// The loader's error quotes the lines it could not read.
		return nil, ErrUndecided
	}
	// Redacted at once; nothing below sees the configuration otherwise.
	red := loaded.RedactSecrets(redacted)
	loaded = nil //nolint:ineffassign,wastedassign // the unredacted copy is not used again
	_ = loaded

	// The machine's own problems are those of its configuration taken
	// through the patcher by a patch that changes nothing: what a patch
	// returns is checked for the 1.14 conflicts between v1alpha1 fields and
	// their documents, which the read above and an apply of no patch do not
	// check. A problem the machine has already is never the intent's.
	noop, err := configpatcher.LoadPatch([]byte("machine: {}\n"))
	if err != nil {
		return nil, ErrUndecided
	}
	// Every patch is tried on these bytes, never on the loaded
	// configuration (patched).
	held, err := red.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, ErrUndecided
	}
	sameCfg, err := patched(held, noop)
	if err != nil {
		return nil, ErrUndecided
	}
	base := problems(sameCfg)
	for _, d := range red.Documents() {
		m, err := encode(d)
		if err != nil {
			return nil, ErrUndecided
		}
		docs[docKey(d)] = m
	}

	out = make([]linkclient.PathResult, len(leaves))
	absentRemoval := make([]bool, len(leaves))
	byValidation := false
	// aloneInvalid holds, for a part that Talos refuses when it is taken
	// alone, the message it would be refused with: such a part may be valid
	// with the rest of the text (two fields that exclude each other, one
	// turned off as the other is set), so it is judged by its value and
	// called invalid below only when the whole text is refused too.
	aloneInvalid := make([]string, len(leaves))
	for i, l := range leaves {
		r := linkclient.PathResult{Document: l.Document, Path: l.Path.Path}
		known, decided := intent.KnownTo(l.Kind, tag)
		switch {
		case !decided:
			return nil, ErrUndecided
		case !known:
			r.State, r.Message = linkclient.Invalid, intent.MsgUnknownKind(line, l.Kind)
			out[i] = r
			continue
		}
		if l.Remove {
			// A removal (a revert's, or a node label or taint the text
			// removes): met when the machine's configuration does not have
			// the field. Talos's patcher
			// refuses to delete a map key that is not there (a struct field
			// that is not there it sets to its zero value), so a field that
			// is not there is never patched, here or in the whole patch.
			have, found := at(docs[l.Kind+"\x00"+l.Name], l.Names)
			if !found {
				r.State = linkclient.Matches
				out[i] = r
				absentRemoval[i] = true
				continue
			}
			// A removal deletes only a scalar: on a map or a list it would
			// take the machine's own values there besides, whatever the
			// hub says. Only the scalar types the decoder gives pass;
			// anything else (a map of any key type, a list) is refused.
			switch have.(type) {
			case string, bool, int, int64, uint64, float64:
			default:
				r.State, r.Message = linkclient.Invalid, intent.MsgNotApplied
				out[i] = r
				byValidation = true
				continue
			}
		}
		patch, err := leafPatch(l)
		if err != nil {
			return nil, ErrUndecided
		}
		with, err := patched(held, patch)
		if err != nil {
			r.State, r.Message = linkclient.Invalid, intent.MsgNotApplied
			out[i] = r
			byValidation = true
			continue
		}
		if added := added(base, problems(with)); len(added) > 0 {
			aloneInvalid[i] = invalidMessage(l, added)
		}
		// What changes nothing on the machine is met by it, whatever the
		// value: a null or an empty text of a field the machine has, an
		// element the list holds. A value the patch would add (a new map
		// key, even with an empty value) is judged below.
		if l.Remove {
			// The field is there, and deleting it is something Talos takes;
			// a delete that changes nothing (a field Talos always writes
			// out) is met, so that the comparison and the build agree.
			unchanged, err := sameDocuments(sameCfg, with)
			switch {
			case err != nil:
				return nil, ErrUndecided
			case unchanged:
				r.State = linkclient.Matches
				absentRemoval[i] = true
			default:
				r.State = linkclient.Differs
			}
			out[i] = r
			continue
		}
		if unchanged, err := sameDocuments(sameCfg, with); err != nil {
			return nil, ErrUndecided
		} else if unchanged {
			r.State = linkclient.Matches
			out[i] = r
			continue
		}
		want, err := intended(l, patch)
		if err != nil {
			return nil, ErrUndecided
		}
		doc := docs[l.Kind+"\x00"+l.Name]
		have, found := at(doc, l.Names)
		if !found {
			r.State = linkclient.Absent
			out[i] = r
			continue
		}
		k, err := replacedAt(l)
		if err != nil {
			return nil, ErrUndecided
		}
		var ok bool
		switch {
		case k == 0:
			ok = holds(have, want)
		case k == len(l.Names):
			// The merge replaces this field: what applying leaves is the
			// intent's value alone, so only an equal value is met.
			ok = reflect.DeepEqual(have, want)
		default:
			// A field above this one is replaced: it is met only when the
			// machine's value there equals all the intent sets there.
			haveAt, _ := at(doc, l.Names[:k])
			wantAt, err := intendedUnder(l, leaves, k)
			if err != nil {
				return nil, ErrUndecided
			}
			ok = reflect.DeepEqual(haveAt, wantAt)
		}
		if ok {
			r.State = linkclient.Matches
		} else {
			r.State = linkclient.Differs
		}
		out[i] = r
	}

	// The whole text, when no part was refused before validation: each part
	// may be taken alone and the whole still be refused (two parts that
	// conflict), and a part refused alone may be valid with the rest.
	wholeValid := false
	if !byValidation {
		var present []intent.Leaf
		for i, l := range leaves {
			if !absentRemoval[i] {
				present = append(present, l)
			}
		}
		if len(present) > 0 {
			with, err := patched(held, wholePatch(present))
			wholeValid = err == nil && len(added(base, problems(with))) == 0
		} else {
			wholeValid = true
		}
	}
	// A part refused alone, with a whole that is refused too (or not
	// judged), is invalid with its own message.
	for i, msg := range aloneInvalid {
		if msg != "" && !wholeValid {
			out[i].State, out[i].Message = linkclient.Invalid, msg
			byValidation = true
		}
	}
	// A whole refused where every part alone is taken: every part is
	// invalid, for the whole.
	if !byValidation && !wholeValid {
		for i := range out {
			if out[i].State != linkclient.Invalid {
				out[i].State, out[i].Message = linkclient.Invalid, intent.MsgWholeIntent
			}
		}
	}
	return out, nil
}

// docKey names a document of a configuration as a leaf names its document:
// its kind ("" for the machine configuration) and its name.
func docKey(d cfgdoc.Document) string {
	kind := d.Kind()
	if kind == "v1alpha1" || d.APIVersion() == "" {
		kind = ""
	}
	name := ""
	if nd, ok := d.(cfgdoc.NamedDocument); ok {
		name = nd.Name()
	}
	return kind + "\x00" + name
}

// encode is a document as YAML decodes it, through the machinery's own
// encoder, the way a patched document of the intent is read as well.
func encode(d cfgdoc.Document) (map[string]any, error) {
	c, err := container.New(d)
	if err != nil {
		return nil, err
	}
	b, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// written is a leaf's value for a patch: as the text writes it, so that the
// patch says to Talos what the text would. Only a whole number written as a
// float (1.0, 1e3) in a field without a type is given as the integer Talos
// writes back: its merge refuses a float over the integer the machine then
// holds. In a field of text such a value stays as written.
func written(l intent.Leaf) any {
	if l.Node == nil {
		return l.Value
	}
	if !holdsFloat(l.Node) {
		return l.Node
	}
	doc := map[string]any{}
	for k, v := range l.Identity {
		doc[k] = v
	}
	set(doc, l.Names, l.Node)
	patch, err := loadPatch(doc)
	if err != nil {
		return l.Node
	}
	read, err := intendedAt(l, patch, l.Names, nil)
	if err != nil {
		return l.Node
	}
	return wholeFloats(l.Node, read)
}

func isFloat(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!float" }

func holdsFloat(n *yaml.Node) bool { return isFloat(n) || slices.ContainsFunc(n.Content, holdsFloat) }

// wholeFloats is n with each float that Talos reads as an integer, read
// being n as Talos writes it back, written as that integer.
func wholeFloats(n *yaml.Node, read any) *yaml.Node {
	out := *n
	out.Content = slices.Clone(n.Content)
	switch r := read.(type) {
	case int, int64, uint64:
		if isFloat(n) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(r)}
		}
	case map[string]any:
		for i := 1; n.Kind == yaml.MappingNode && i < len(n.Content); i += 2 {
			out.Content[i] = wholeFloats(n.Content[i], r[n.Content[i-1].Value])
		}
	case []any:
		for i := 0; n.Kind == yaml.SequenceNode && len(r) == len(n.Content) && i < len(r); i++ {
			out.Content[i] = wholeFloats(n.Content[i], r[i])
		}
	}
	return &out
}

// leafPatch is the strategic-merge patch of one leaf: its document's
// identity and the leaf's value at its path.
func leafPatch(l intent.Leaf) (configpatcher.Patch, error) {
	doc := map[string]any{}
	for k, v := range l.Identity {
		doc[k] = v
	}
	set(doc, l.Names, written(l))
	return loadPatch(doc)
}

// Patch is the patch of the leaves together, one document per document of
// the intent, built as the comparison builds it: what applying them means
// to Talos's patcher. It reads nothing and changes nothing.
func Patch(leaves []intent.Leaf) (configpatcher.Patch, error) {
	if len(leaves) == 0 {
		return nil, ErrUndecided
	}
	p := wholePatch(leaves)
	if p == nil {
		return nil, ErrUndecided
	}
	return p, nil
}

// wholePatch is the patch of every leaf together, one document per
// document of the intent.
func wholePatch(leaves []intent.Leaf) configpatcher.Patch {
	var order []string
	docs := map[string]map[string]any{}
	for _, l := range leaves {
		k := l.Kind + "\x00" + l.Name
		d, ok := docs[k]
		if !ok {
			d = map[string]any{}
			for ik, iv := range l.Identity {
				d[ik] = iv
			}
			docs[k] = d
			order = append(order, k)
		}
		set(d, l.Names, written(l))
	}
	var buf bytes.Buffer
	for _, k := range order {
		b, err := talosbase.MarshalKeepingText(docs[k])
		if err != nil {
			return nil
		}
		buf.WriteString("---\n")
		buf.Write(b)
	}
	p, err := configpatcher.LoadPatch(buf.Bytes())
	if err != nil {
		return nil
	}
	return p
}

func set(doc map[string]any, names []string, v any) {
	m := doc
	for _, n := range names[:len(names)-1] {
		next, ok := m[n].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[n] = next
		}
		m = next
	}
	m[names[len(names)-1]] = v
}

func loadPatch(doc map[string]any) (configpatcher.Patch, error) {
	b, err := talosbase.MarshalKeepingText(doc)
	if err != nil {
		return nil, err
	}
	return configpatcher.LoadPatch(b)
}

// patched is a machine's configuration, held as bytes, with a patch on it:
// what the engine builds, and talosctl. A patch is never tried on a loaded
// configuration: the copy the patcher makes of one shares fields with its
// source (the machinery's generated DeepCopy leaves out nodeAnnotations,
// install.grubUseUKICmdline and others), so the patch would change what the
// next one is held to, and its delete fails on fields that come before an
// inline struct.
func patched(held []byte, p configpatcher.Patch) (config.Provider, error) {
	o, err := configpatcher.Apply(configpatcher.WithBytes(held), []configpatcher.Patch{p})
	if err != nil {
		return nil, err
	}
	return o.Config()
}

// apply puts a patch on a configuration nothing else reads: its fields may
// change with the patched one's (patched).
func apply(cfg config.Provider, p configpatcher.Patch) (config.Provider, error) {
	o, err := configpatcher.Apply(configpatcher.WithConfig(cfg), []configpatcher.Patch{p})
	if err != nil {
		return nil, err
	}
	return o.Config()
}

// problems are the validation errors of a configuration, one text each.
// They stay in memory: they may quote values.
func problems(cfg config.Provider) []string {
	_, err := cfg.ValidateAsClient(mode{}, validation.WithLocal())
	var out []string
	flatten(err, &out)
	slices.Sort(out)
	return out
}

type wrapped interface{ WrappedErrors() []error }

func flatten(err error, out *[]string) {
	if err == nil {
		return
	}
	var m wrapped
	if errors.As(err, &m) {
		for _, e := range m.WrappedErrors() {
			flatten(e, out)
		}
		return
	}
	*out = append(*out, err.Error())
}

// added are the problems of after that before did not have.
func added(before, after []string) []string {
	var out []string
	for _, p := range after {
		if _, found := slices.BinarySearch(before, p); !found {
			out = append(out, p)
		}
	}
	return out
}

// invalidMessage names the longest part of the leaf's path that a problem
// names (Talos writes ".machine.nodeLabels"), or none. Nothing of the
// problem's own text is kept.
func invalidMessage(l intent.Leaf, problems []string) string {
	for k := len(l.Names); k >= 1; k-- {
		dotted := "." + strings.Join(l.Names[:k], ".")
		for _, p := range problems {
			if namesField(p, dotted) {
				return intent.MsgInvalidAt(intent.RenderNames(l.Names[:k]))
			}
		}
	}
	return intent.MsgInvalid
}

// namesField says whether text holds dotted as a whole field path: not
// followed by another letter or digit of a name.
func namesField(text, dotted string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], dotted)
		if j < 0 {
			return false
		}
		end := i + j + len(dotted)
		if end == len(text) || !isNameByte(text[end]) {
			return true
		}
		i = end
	}
}

func isNameByte(b byte) bool {
	return b == '_' || b == '-' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// intended is the value the intent sets at its path, as the machinery
// writes it: the leaf patched onto an empty document of its kind. A value
// the encoder leaves out (a zero, false) is the intent's own.
func intended(l intent.Leaf, patch configpatcher.Patch) (any, error) {
	return intendedAt(l, patch, l.Names, l.Value)
}

// intendedUnder is what the intent sets at the first k steps of l's path:
// every leaf of l's document under them, patched together onto an empty
// document of its kind.
func intendedUnder(l intent.Leaf, all []intent.Leaf, k int) (any, error) {
	prefix := l.Names[:k]
	doc := map[string]any{}
	for ik, iv := range l.Identity {
		doc[ik] = iv
	}
	value := map[string]any{}
	for _, o := range all {
		if o.Kind != l.Kind || o.Name != l.Name || len(o.Names) <= k || !slices.Equal(o.Names[:k], prefix) {
			continue
		}
		set(doc, o.Names, written(o))
		set(value, o.Names[k:], o.Value)
	}
	patch, err := loadPatch(doc)
	if err != nil {
		return nil, err
	}
	return intendedAt(l, patch, prefix, value)
}

// intendedAt is the value at names of the patch applied onto an empty
// document of l's kind, as the machinery writes it, or fallback in the form
// YAML gives back when the encoder leaves it out.
func intendedAt(l intent.Leaf, patch configpatcher.Patch, names []string, fallback any) (any, error) {
	var (
		cfg config.Provider
		err error
	)
	if l.Kind == "" {
		cfg, err = container.New(&v1alpha1.Config{ConfigVersion: "v1alpha1"})
	} else {
		empty := map[string]any{}
		for k, v := range l.Identity {
			empty[k] = v
		}
		var b []byte
		if b, err = yaml.Marshal(empty); err == nil {
			cfg, err = configloader.NewFromBytes(b, configloader.WithNoValidation())
		}
	}
	if err != nil {
		return nil, err
	}
	patched, err := apply(cfg, patch)
	if err != nil {
		return nil, err
	}
	for _, d := range patched.Documents() {
		m, err := encode(d)
		if err != nil {
			return nil, err
		}
		if v, ok := at(m, names); ok {
			return v, nil
		}
	}
	return roundTrip(fallback)
}

// roundTrip puts a value of the intent into the form YAML gives back.
func roundTrip(v any) (any, error) {
	b, err := talosbase.MarshalKeepingText(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, yaml.Unmarshal(b, &out)
}

// at is the value at a path of field names; found is false when a step is
// missing.
func at(doc map[string]any, names []string) (any, bool) {
	var cur any = doc
	for _, n := range names {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[n]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// holds says whether the machine's value have holds what the intent sets:
// a list holds every element the intent names, each as a whole or, for a
// map element, with at least the fields the intent gives it (a list merged
// by a key); an empty map is held by any map; anything else is equal.
func holds(have, want any) bool {
	switch w := want.(type) {
	case []any:
		h, ok := have.([]any)
		if !ok {
			return false
		}
		for _, e := range w {
			if !slices.ContainsFunc(h, func(x any) bool { return contains(x, e) }) {
				return false
			}
		}
		return true
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return false
		}
		if len(w) == 0 {
			return true
		}
		return contains(h, w)
	}
	return reflect.DeepEqual(have, want)
}

// contains says whether x has everything e has: equal scalars, a map with
// at least e's fields held, a list holding each of e's elements.
func contains(x, e any) bool {
	switch ev := e.(type) {
	case map[string]any:
		xv, ok := x.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range ev {
			if xk, ok := xv[k]; !ok || !contains(xk, v) {
				return false
			}
		}
		return true
	case []any:
		xv, ok := x.([]any)
		if !ok {
			return false
		}
		for _, v := range ev {
			if !slices.ContainsFunc(xv, func(y any) bool { return contains(y, v) }) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(x, e)
}

// sameDocuments says whether two configurations have the same documents
// with the same content, as the machinery writes them.
func sameDocuments(a, b config.Provider) (bool, error) {
	ad, bd := a.Documents(), b.Documents()
	if len(ad) != len(bd) {
		return false, nil
	}
	for i := range ad {
		x, err := encode(ad[i])
		if err != nil {
			return false, err
		}
		y, err := encode(bd[i])
		if err != nil {
			return false, err
		}
		if docKey(ad[i]) != docKey(bd[i]) || !reflect.DeepEqual(x, y) {
			return false, nil
		}
	}
	return true, nil
}
