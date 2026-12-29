// Package intent reads an owner's intent for a cluster: Talos configuration
// patches in the strategic-merge form, as YAML text. It decides whether the
// hub may keep the text and, when it may, which field paths the text names.
//
// A text is refused for the cluster's own secrets only: every field that
// Talos redacts when it shows a configuration, the documents that exist to
// carry a secret, and a private key anywhere in it, comments included.
// Which fields Talos redacts is not a list of this package: every document
// of the text is loaded with the Talos machinery the hub is built with,
// redacted by Talos's own RedactSecrets, and every field whose value
// redaction changed is refused. Everything else, free-form fields among it
// (files, environments, manifests, untyped configuration), is the owner's
// text and is kept as written; the hub gives it back only to operators and
// admins of the cluster.
//
// A refusal names a line, a field path and a reason, never a value, and
// never a map key that holds a private key. Nothing of the text reaches an
// error, a log line or a refusal: the machinery's own error messages may
// quote a value, so they are dropped and replaced by a reason.
package intent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// Bounds of the contract: a report holds at most MaxPaths paths, a path is
// at most maxPathBytes long, a document id at most maxDocumentBytes, and a
// refusal lists at most MaxRefused parts.
const (
	MaxPaths         = 1000
	MaxRefused       = 100
	maxPathBytes     = 1024
	maxDocumentBytes = 256
)

// Path is one field path the intent names, in the order of the text.
type Path struct {
	// Document is the configuration document: its kind, "kind/name" for a
	// named document, "v1alpha1" for the machine configuration.
	Document string
	// Path is the field names joined by dots; a name that holds a dot, a
	// quote or a bracket is in double quotes, and a list element is [n].
	Path string
}

// Check reads an intent's text. It returns the field paths the text names
// when the hub may keep it, and the refused parts, in the order of the text
// and at most MaxRefused, when it may not. At most one of the two is
// non-empty: a text of the whole form that only keeps values on the
// machine names no path and is not refused.
func Check(text string) ([]Path, []Part) {
	paths, refused := CheckDetailed(text)
	if refused == nil {
		return paths, nil
	}
	parts := make([]Part, len(refused))
	for i, r := range refused {
		parts[i] = r.Part
	}
	return nil, parts
}

// Refusal is a refused part with the document it is in: "" when the part
// is not in a document the hub could name (a line of the raw text, a
// document that is not one).
type Refusal struct {
	Part     Part
	Document string
}

// CheckDetailed is Check with the document of each refused part, with
// the redaction of the Talos machinery this program is built with.
func CheckDetailed(text string) ([]Path, []Refusal) {
	return CheckDetailedWith(text, TalosRedaction)
}

// Redaction redacts a loaded configuration as the Talos machinery does when
// it shows one: it returns a copy with every secret replaced by
// replacement. The hub and the agent use TalosRedaction, the machinery they
// are built with; a test gives a later machinery's, which redacts more, to
// see what a hub built with it says of a text an earlier hub kept.
type Redaction func(cfg config.Provider, replacement string) config.Provider

// TalosRedaction is the machinery's own RedactSecrets.
func TalosRedaction(cfg config.Provider, replacement string) config.Provider {
	return cfg.RedactSecrets(replacement)
}

// CheckDetailedWith is CheckDetailed with the given redaction in place of
// the machinery's own.
func CheckDetailedWith(text string, redact Redaction) ([]Path, []Refusal) {
	return checkDetailed(text, redact, false)
}

// CheckWholeDetailedWith is CheckDetailedWith for a text of the whole
// form (whole.go): a value that stays on the machine is written `!kept`,
// and the cluster's identity and the images upgrades own are never written
// as values.
func CheckWholeDetailedWith(text string, redact Redaction) ([]Path, []Refusal) {
	return checkDetailed(text, redact, true)
}

// CheckWholeLayerDetailedWith is CheckWholeDetailedWith for a layer of
// an intent of the whole form: it may also remove, with Talos's own
// `$patch: delete`, a field or a named document a broader part sets
// (whole.go).
func CheckWholeLayerDetailedWith(text string, redact Redaction) ([]Path, []Refusal) {
	return check(text, checker{redact: redact, whole: true, layer: true})
}

func checkDetailed(text string, redact Redaction, whole bool) ([]Path, []Refusal) {
	return check(text, checker{redact: redact, whole: whole})
}

func check(text string, c checker) ([]Path, []Refusal) {
	c.scanRaw(text)
	if len(c.refused) == 0 {
		c.run(text)
	}
	// A text of the whole form that holds a document, its header alone
	// included, says that the document stays: it is not empty.
	if len(c.refused) == 0 && len(c.paths) == 0 && c.kept == 0 && c.deletes == 0 && !(c.whole && len(c.docs) > 0) {
		c.refuse(1, "", ReasonEmpty)
	}
	if len(c.refused) == 0 && len(c.paths) > MaxPaths {
		c.refuse(1, "", ReasonLimit)
	}
	if len(c.refused) > 0 {
		slices.SortStableFunc(c.refused, func(a, b Refusal) int { return int(a.Part.Line - b.Part.Line) })
		if len(c.refused) > MaxRefused {
			c.refused = c.refused[:MaxRefused]
		}
		return nil, c.refused
	}
	return c.paths, nil
}

type checker struct {
	// kept counts the values written `!kept` (whole form): a text of
	// them alone says that those fields stay on the machine, and is not
	// empty.
	kept    int
	paths   []Path
	leaves  []Leaf
	seen    map[Path]bool
	docs    map[string]bool
	refused []Refusal
	// doc is the document being read, for its refusals.
	doc string
	// redact is the redaction whose changes are refused (TalosRedaction).
	redact Redaction
	// probes counts the loads spent telling empty values apart, for the
	// whole text (maxProbes); halt stops the reading at the first limit.
	// A load of a large document counts for more than one (probeNodes).
	probes int
	halt   bool
	// whole: the text is of the whole form (whole.go).
	whole bool
	// layer: the text is a layer of the whole form, which may remove
	// (whole.go); deletes counts its removals of documents.
	layer   bool
	deletes int
}

func (c *checker) refuse(line int, path string, reason Reason) {
	part := Part{Line: int32(min(max(line, 1), math.MaxInt32)), Reason: reason}
	if path != "" && len(path) <= maxPathBytes {
		part.Path = &path
	}
	c.refused = append(c.refused, Refusal{Part: part, Document: c.doc})
}

// lineOf is the line a YAML parser names in its error, or 1. The rest of
// the message is not kept: it may quote the text.
var lineOf = regexp.MustCompile(`line (\d+)`)

func (c *checker) run(text string) {
	c.seen, c.docs = map[Path]bool{}, map[string]bool{}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			line := 1
			if m := lineOf.FindStringSubmatch(err.Error()); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n <= math.MaxInt32 {
					line = n
				}
			}
			c.refuse(line, "", ReasonNotYaml)
			return
		}
		if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
			c.refuse(doc.Line, "", ReasonNotYaml)
			continue
		}
		if line := tooLarge(doc.Content[0], 0); line > 0 {
			c.refuse(line, "", ReasonLimit)
			return
		}
		c.document(doc.Content[0])
		if c.halt {
			return
		}
	}
}

// Bounds of one document, asked before anything else reads it: how deep it
// nests, and how many keys one map of it has. The work of the checks, and
// of the YAML readers under Talos's loader, grows with the square of
// either, and Talos's loader may read a document up to maxProbes times:
// without them a text of the largest size held a processor for minutes. No
// configuration of Talos comes near them.
const (
	maxDepth = 100
	maxKeys  = 2000
)

// tooLarge is the line where a node passes a bound, or 0.
func tooLarge(n *yaml.Node, depth int) int {
	if depth > maxDepth || (n.Kind == yaml.MappingNode && len(n.Content) > 2*maxKeys) {
		return max(n.Line, 1)
	}
	for _, e := range n.Content {
		if line := tooLarge(e, depth+1); line > 0 {
			return line
		}
	}
	return 0
}

// TooLarge says it of a text that is not read node by node: the line where a
// document passes a bound, or 0. Whatever compiles or explains a settings
// text asks it first. A text that is no YAML is left to what reads it.
func TooLarge(text string) int {
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return 0
		}
		if line := tooLarge(&doc, -1); line > 0 {
			return line
		}
	}
}

// document checks one YAML document of the text.
func (c *checker) document(root *yaml.Node) {
	switch {
	case root.Kind == yaml.ScalarNode && root.Tag == "!!null":
		return // an empty document, as Talos skips it
	case root.Kind == yaml.SequenceNode:
		c.refuse(root.Line, "", ReasonJson6902)
		return
	case root.Kind != yaml.MappingNode:
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}

	kind := scalarAt(root, "kind")
	name := scalarAt(root, "name")
	if (kind != "" && !echoable(kind)) || (name != "" && !echoable(name)) {
		// A kind or a name that holds a private key: the document is
		// refused, and nothing of it is named.
		c.refuse(root.Line, "", ReasonKeyMaterial)
		return
	}
	if c.whole && (hasControl(kind) || hasControl(name)) {
		c.refuse(root.Line, "", ReasonNotYaml)
		return
	}
	identity := map[string]bool{"version": true}
	doc := "v1alpha1"
	if kind != "" {
		doc = kind
		if name != "" {
			doc += "/" + name
		}
		identity = map[string]bool{"apiVersion": true, "kind": true, "name": true}
	}
	if len(doc) <= maxDocumentBytes {
		c.doc = doc
	}
	defer func() { c.doc = "" }()

	if !supportedKind(kind) {
		// A kind first known to a line minosd does not support yet: no
		// machine it serves takes it, and its secrets are not all in the
		// tables above. The document is refused whole, naming no field.
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	if c.whole && hasKey(root, "$patch") {
		c.documentRemoval(root, kind, doc)
		return
	}
	if c.whole && kind == "" && scalarAt(root, "version") != "v1alpha1" {
		// The whole form writes the machine configuration as Talos keeps
		// it: with its version, as the rendering reads it.
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	before := len(c.refused)
	if secretDocuments[kind] && !c.whole {
		// In the whole form such a document is the machine's own, read
		// back with its secrets `!kept`: a value written where Talos
		// redacts is refused below, as in any document.
		c.refuse(root.Line, "", ReasonSecretField)
		return
	}
	w := walker{c: c, kind: kind}
	w.walk(root, nil)
	if w.stop || len(c.refused) > before {
		// A directive or an alias: Talos would read the text otherwise
		// than it is written. Any other refusal: the text is refused
		// already, and no part of it goes to the machinery.
		return
	}

	if len(doc) > maxDocumentBytes {
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	if c.docs[doc] {
		// Talos holds one document of each kind and name: a second one is
		// merged into the first by the owner, not by the hub.
		c.refuse(root.Line, "", ReasonDuplicateDocument)
		return
	}
	c.docs[doc] = true

	// Talos's loader refuses the directive outside a patch: what it is
	// given is the document without the removals (delete.go, whole.go).
	loadRoot, _ := withoutDeletes(root, kind)
	if c.whole {
		loadRoot = withoutMarkers(root)
	}
	if len(w.kept) > 0 {
		// Talos's loader is given the document without its `!kept`
		// values: they hold none.
		loadRoot = withoutKept(loadRoot)
	}
	redacted, outcome := redactedPaths(loadRoot, c.redact, &c.probes)
	switch outcome {
	case probeRefused:
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	case probeTooMany:
		c.refuse(root.Line, "", ReasonLimit)
		c.halt = true
		return
	}
	for _, segs := range redacted {
		c.refuse(lineAt(root, segs), render(segs), ReasonRedactedPath)
	}
	if len(redacted) == 0 && !ofSupportedLines(loadRoot) {
		// A field only a line minosd does not support yet has, in a kind
		// the supported lines have: their loader refuses the document.
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	for _, k := range w.kept {
		if !keptAt(kind, k.segs) {
			c.refuse(k.line, render(k.segs), ReasonKeptMisplaced)
		}
	}
	if c.whole {
		for _, l := range w.leaves {
			switch {
			case l.remove:
			case identityAt(kind, l.segs):
				c.refuse(l.line, render(l.segs), ReasonIdentityValue)
			case upgradeOwnedAt(kind, l.segs):
				c.refuse(l.line, render(l.segs), ReasonOwnedByUpgrades)
			}
		}
	}
	if len(c.refused) > before {
		return
	}
	pathsBefore := len(c.paths)
	defer func() {
		// The patches form: a document that brings no field, its header
		// alone, is refused rather than passed over. Talos's patcher adds
		// such a document where the machine lacks it (a kernel module
		// loaded by its name), and the text would end applied without it.
		// The whole form says with a header that the document stays.
		if !c.whole && kind != "" && len(c.paths) == pathsBefore && len(c.refused) == before {
			c.refuse(root.Line, "", ReasonHeaderOnly)
		}
	}()
	for _, leaf := range w.leaves {
		if leaf.remove && c.whole {
			// A layer's removal of a field: the path is named, the
			// rendering removes what broader parts set there.
			p := Path{Document: doc, Path: render(leaf.segs)}
			if len(p.Path) > maxPathBytes {
				c.refuse(leaf.line, "", ReasonLimit)
				continue
			}
			if !c.seen[p] {
				c.seen[p] = true
				c.paths = append(c.paths, p)
			}
			continue
		}
		if leaf.remove {
			c.removal(root, kind, name, leaf)
			continue
		}
		if len(leaf.segs) == 1 && identity[leaf.segs[0].name] {
			continue
		}
		p := Path{Document: doc, Path: render(leaf.segs)}
		if len(p.Path) > maxPathBytes {
			c.refuse(leaf.line, "", ReasonLimit)
			continue
		}
		if !c.seen[p] {
			c.seen[p] = true
			c.paths = append(c.paths, p)
			c.leaves = append(c.leaves, newLeaf(p, root, identity, leaf))
		}
	}
}

// removal adds the leaf of a key the text removes, as RemovalLeaf makes
// it; a key RemovalLeaf does not take is refused as a directive.
func (c *checker) removal(root *yaml.Node, kind, name string, l leaf) {
	r := Removal{Kind: kind, Name: name}
	if kind != "" {
		r.APIVersion = scalarAt(root, "apiVersion")
	}
	for _, s := range l.segs {
		r.Names = append(r.Names, s.name)
	}
	out, err := RemovalLeaf(r)
	if err != nil {
		c.refuse(l.line, render(l.segs), ReasonPatchDirective)
		return
	}
	if !c.seen[out.Path] {
		c.seen[out.Path] = true
		c.paths = append(c.paths, out.Path)
		c.leaves = append(c.leaves, out)
	}
}

// seg is one step of a path: a field name, or the index of a list element.
type seg struct {
	name  string
	index int
	list  bool
}

type leaf struct {
	segs []seg
	line int
	node *yaml.Node
	// remove: the text removes the key here (delete.go).
	remove bool
}

// walker goes through a document once: it refuses private keys and
// directives, and collects the leaves the intent names. A list is one leaf:
// it is judged by whether its elements are present, not element by element.
type walker struct {
	c *checker
	// kind is the document's kind, "" for the machine configuration.
	kind   string
	leaves []leaf
	stop   bool
	// kept are the values written `!kept` in a text of the whole form,
	// list elements' included.
	kept []leaf
}

func (w *walker) walk(n *yaml.Node, segs []seg) {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		// An alias makes one place of the text stand for several: the
		// paths and lines would not be those written.
		w.c.refuse(n.Line, render(segs), ReasonNotYaml)
		w.stop = true
		return
	}
	if w.c.whole && n.Kind == yaml.ScalarNode && n.Tag == KeptTag {
		if n.Value != "" {
			// `!kept` holds no value: one written beside it would be
			// neither kept nor applied.
			w.c.refuse(n.Line, render(segs), ReasonNotYaml)
			w.stop = true
			return
		}
		if len(segs) == 0 || segs[len(segs)-1].list {
			// A list element is no field a machine keeps.
			w.c.refuse(n.Line, render(segs), ReasonKeptMisplaced)
			return
		}
		w.kept = append(w.kept, leaf{segs: slices.Clone(segs), line: n.Line, node: n})
		w.c.kept++
		return
	}
	if !standardTag(n) {
		// A tag of its own: the text would not read as YAML's own types.
		w.c.refuse(n.Line, render(segs), ReasonNotYaml)
		w.stop = true
		return
	}
	switch n.Kind {
	case yaml.ScalarNode:
		w.scalar(n, segs)
		w.leaves = append(w.leaves, leaf{segs: slices.Clone(segs), line: n.Line, node: n})
	case yaml.SequenceNode:
		if len(segs) > 0 {
			w.leaves = append(w.leaves, leaf{segs: slices.Clone(segs), line: n.Line, node: n})
		}
		for i, e := range n.Content {
			w.walkElement(e, append(slices.Clone(segs), seg{index: i, list: true}))
		}
	case yaml.MappingNode:
		if len(n.Content) == 0 && len(segs) > 0 {
			w.leaves = append(w.leaves, leaf{segs: slices.Clone(segs), line: n.Line, node: n})
		}
		keys := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.AliasNode || k.Anchor != "" || v.Kind == yaml.AliasNode || v.Anchor != "" {
				w.c.refuse(k.Line, render(segs), ReasonNotYaml)
				w.stop = true
				continue
			}
			if k.Kind != yaml.ScalarNode {
				w.c.refuse(k.Line, render(segs), ReasonNotConfigDocument)
				continue
			}
			if k.Tag != "!!merge" && !standardTag(k) {
				w.c.refuse(k.Line, render(segs), ReasonNotYaml)
				w.stop = true
				continue
			}
			if !echoable(k.Value) {
				// A key that holds a private key is never named: the path
				// stops at its parent.
				w.c.refuse(k.Line, render(segs), ReasonKeyMaterial)
				continue
			}
			if w.c.whole && hasControl(k.Value) {
				w.c.refuse(k.Line, render(segs), ReasonNotYaml)
				w.stop = true
				continue
			}
			if k.Tag == "!!merge" || strings.HasPrefix(k.Value, "$") {
				path := render(segs)
				if directives[k.Value] {
					path = render(append(slices.Clone(segs), seg{name: k.Value}))
				}
				w.c.refuse(k.Line, path, ReasonPatchDirective)
				w.stop = true
				continue
			}
			if keys[k.Value] {
				w.c.refuse(k.Line, render(segs), ReasonNotYaml)
				w.stop = true
				continue
			}
			keys[k.Value] = true
			child := append(slices.Clone(segs), seg{name: k.Value})
			if w.c.whole && deleteMarker(v) {
				// The whole form: a layer may remove a field broader
				// parts set, never the identity or an image upgrades own
				// (whole.go); the text itself removes nothing, a line
				// left out is removed.
				if w.c.layer && wholeDeletable(w.kind, child) {
					w.leaves = append(w.leaves, leaf{segs: child, line: k.Line, remove: true})
					continue
				}
				w.c.refuse(k.Line, render(append(slices.Clone(child), seg{name: "$patch"})), ReasonPatchDirective)
				w.stop = true
				continue
			}
			if !w.c.whole && deletable(w.kind, child) && deleteMarker(v) {
				// The one directive a text may hold: a node label or
				// taint removed (delete.go).
				w.leaves = append(w.leaves, leaf{segs: child, line: k.Line, remove: true})
				continue
			}
			w.walk(v, child)
		}
	}
}

// standardTags are the tags of YAML's own types that a text may carry,
// written or resolved; !!binary is judged as key material, !!merge as a
// directive. Any other tag (a local "!foo", another schema's) is refused.
var standardTags = map[string]bool{
	"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true, "!!timestamp": true,
	"!!map": true, "!!seq": true, "!!binary": true, "!!merge": true,
}

func standardTag(n *yaml.Node) bool { return standardTags[n.ShortTag()] }

// walkElement goes into a list element: it is checked like everything else,
// and none of its leaves is a path of the intent (the list is).
func (w *walker) walkElement(n *yaml.Node, segs []seg) {
	saved := len(w.leaves)
	w.walk(n, segs)
	w.leaves = w.leaves[:saved]
}

// directives are the strategic-merge directives that are named in a
// refusal: fixed words, never data. Any other key that starts with "$" is
// refused without its name.
var directives = map[string]bool{
	"$patch": true, "$setElementOrder": true, "$retainKeys": true, "$deleteFromPrimitiveList": true,
}

// scalar refuses a value that holds a private key (a PEM block of a private
// key or its base64, also through YAML's escapes) and a !!binary scalar,
// the form a key takes in YAML. Any other value is the owner's.
func (w *walker) scalar(n *yaml.Node, segs []seg) {
	if n.Tag == "!!binary" || hasPrivateKey(n.Value) {
		w.c.refuse(n.Line, render(segs), ReasonKeyMaterial)
		return
	}
	// A CRI fragment is containerd's configuration: registry credentials
	// in it are a cluster secret, refused like a secret field.
	if w.kind == criFragmentKind && len(segs) == 1 && segs[0].name == "content" && CRIFragmentHoldsCredentials(n.Value) {
		w.c.refuse(n.Line, render(segs), ReasonSecretField)
	}
}

// The outcomes of redactedPaths besides the paths.
type probeOutcome int

const (
	// probeOK: the paths are all the paths of the document Talos redacts.
	probeOK probeOutcome = iota
	// probeRefused: Talos does not take the document; it is not a
	// configuration document this hub can read.
	probeRefused
	// probeTooMany: the document holds more empty values of other types
	// than the bound of loads lets the hub tell apart (maxProbes).
	probeTooMany
)

// maxProbes bounds how many times the machinery loads the documents of one
// text to tell which of their empty values are at a place Talos redacts.
const maxProbes = 64

// probeNodes is how many nodes of a document one load is counted for: a
// document of n of them counts for a load more with each probeNodes, so
// that the bound holds the work and not only the loads. A configuration of
// a little under 5,000 lines (two nodes a line) still has them all.
const probeNodes = 10_000

// nodes counts the nodes under n, itself included.
func nodes(n *yaml.Node) int {
	out := 1
	for _, e := range n.Content {
		out += nodes(e)
	}
	return out
}

// probe is the value put at an empty place to see whether Talos redacts
// it: a text, and the base64 of three bytes, so that a field of bytes takes
// it too.
const probe = "AAAA"

// redactedPaths loads one document with the Talos machinery, redacts it
// with redact (Talos's own RedactSecrets when nil), and returns the paths
// of the leaves whose value redaction changed or removed. Talos redacts
// only a value that is not empty, so a place left empty ("", null) is
// filled with probe and loaded again: an empty value at a place Talos
// redacts is a path too. Talos's merge skips an empty value, so it says
// nothing an owner can mean there, and it is refused like a value.
func redactedPaths(root *yaml.Node, redact Redaction, spent *int) ([][]seg, probeOutcome) {
	if redact == nil {
		redact = TalosRedaction
	}
	paths, ok := changedByRedaction(root, redact)
	if !ok {
		return nil, probeRefused
	}
	var empty []emptyPlace
	emptyPlaces(root, nil, &empty)
	if len(empty) == 0 {
		return paths, probeOK
	}
	more, outcome := probeEmpty(root, empty, redact, 1+nodes(root)/probeNodes, spent)
	if outcome != probeOK {
		return nil, outcome
	}
	return append(paths, more...), probeOK
}

// emptyPlace is a scalar of the text that holds nothing, with its path.
type emptyPlace struct {
	node *yaml.Node
	segs []seg
}

// emptyPlaces collects the values of a document that hold nothing: an
// empty text or a null, also inside list elements. Map keys are not
// values.
func emptyPlaces(n *yaml.Node, segs []seg, out *[]emptyPlace) {
	switch n.Kind {
	case yaml.ScalarNode:
		if len(segs) > 0 && (n.Value == "" || n.ShortTag() == "!!null") {
			*out = append(*out, emptyPlace{node: n, segs: slices.Clone(segs)})
		}
	case yaml.SequenceNode:
		for i, e := range n.Content {
			emptyPlaces(e, append(slices.Clone(segs), seg{index: i, list: true}), out)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			emptyPlaces(n.Content[i+1], append(slices.Clone(segs), seg{name: n.Content[i].Value}), out)
		}
	}
}

// probeEmpty fills the given empty places with probe, loads and redacts
// the document, and returns those of the places that redaction changed;
// the document is as it was after. When the machinery does not take the
// filled document (a place of another type than a text), the places are
// tried in halves, down to one place, which Talos then cannot redact. Each
// load adds its cost to spent, which counts for the whole text; past
// maxProbes is probeTooMany.
func probeEmpty(root *yaml.Node, places []emptyPlace, redact Redaction, cost int, spent *int) ([][]seg, probeOutcome) {
	if *spent >= maxProbes {
		return nil, probeTooMany
	}
	*spent += cost
	type was struct {
		tag, value string
		style      yaml.Style
	}
	saved := make([]was, len(places))
	for i, p := range places {
		saved[i] = was{p.node.Tag, p.node.Value, p.node.Style}
		p.node.Tag, p.node.Value, p.node.Style = "!!str", probe, 0
	}
	changed, ok := changedByRedaction(root, redact)
	for i, p := range places {
		p.node.Tag, p.node.Value, p.node.Style = saved[i].tag, saved[i].value, saved[i].style
	}
	if ok {
		at := map[string]bool{}
		for _, c := range changed {
			at[render(c)] = true
		}
		var out [][]seg
		for _, p := range places {
			if at[render(p.segs)] {
				out = append(out, p.segs)
			}
		}
		return out, probeOK
	}
	if len(places) == 1 {
		return nil, probeOK
	}
	half := len(places) / 2
	a, outcome := probeEmpty(root, places[:half], redact, cost, spent)
	if outcome != probeOK {
		return nil, outcome
	}
	b, outcome := probeEmpty(root, places[half:], redact, cost, spent)
	if outcome != probeOK {
		return nil, outcome
	}
	return append(a, b...), probeOK
}

// changedByRedaction loads one document with the Talos machinery, redacts
// it with redact, and returns the paths of the leaves whose value
// redaction changed or removed. ok is false when Talos does not take the
// document.
func changedByRedaction(root *yaml.Node, redact Redaction) (paths [][]seg, ok bool) {
	defer func() {
		if recover() != nil {
			paths, ok = nil, false
		}
	}()
	text, err := talosbase.MarshalKeepingText(root)
	if err != nil {
		return nil, false
	}
	cfg, err := configloader.NewFromBytes(text, configloader.WithNoValidation())
	if err != nil || len(cfg.Documents()) != 1 {
		return nil, false
	}
	// A random replacement: a value equal to it would not change.
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, false
	}
	red := redact(cfg, "redacted-"+hex.EncodeToString(b))
	plain, err1 := cfg.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	hidden, err2 := red.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err1 != nil || err2 != nil {
		return nil, false
	}
	var a, z any
	if yaml.Unmarshal(plain, &a) != nil || yaml.Unmarshal(hidden, &z) != nil {
		return nil, false
	}
	diff(a, z, nil, &paths)
	return paths, true
}

// diff collects the paths of the leaves of a that differ in z or are not
// there.
func diff(a, z any, segs []seg, out *[][]seg) {
	switch av := a.(type) {
	case map[string]any:
		zv, _ := z.(map[string]any)
		for _, k := range sortedKeys(av) {
			var next any
			if zv != nil {
				next = zv[k]
			}
			diff(av[k], next, append(slices.Clone(segs), seg{name: k}), out)
		}
	case []any:
		zv, _ := z.([]any)
		for i := range av {
			var next any
			if i < len(zv) {
				next = zv[i]
			}
			diff(av[i], next, append(slices.Clone(segs), seg{index: i, list: true}), out)
		}
	default:
		if !reflect.DeepEqual(a, z) {
			*out = append(*out, slices.Clone(segs))
		}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// scalarAt is the value of a top-level scalar field of a mapping.
func scalarAt(m *yaml.Node, key string) string {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key && m.Content[i+1].Kind == yaml.ScalarNode {
			return m.Content[i+1].Value
		}
	}
	return ""
}

// lineAt is the line of the deepest node of the text on the path.
func lineAt(n *yaml.Node, segs []seg) int {
	line := n.Line
	for _, s := range segs {
		var next *yaml.Node
		switch {
		case s.list && n.Kind == yaml.SequenceNode && s.index < len(n.Content):
			next = n.Content[s.index]
		case !s.list && n.Kind == yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == s.name {
					next = n.Content[i+1]
					line = n.Content[i].Line
					break
				}
			}
		}
		if next == nil {
			return line
		}
		n = next
		if s.list {
			line = n.Line
		}
	}
	return line
}

// render writes a path: names joined by dots, a name that holds a dot, a
// quote, a bracket or nothing in double quotes, a list element as [n].
func render(segs []seg) string {
	var b strings.Builder
	for i, s := range segs {
		if !s.list && !echoable(s.name) {
			break // a key that holds a private key is never named
		}
		if s.list {
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		if s.name == "" || strings.ContainsAny(s.name, ".\"[] \t") {
			b.WriteString(`"` + strings.ReplaceAll(s.name, `"`, `\"`) + `"`)
		} else {
			b.WriteString(s.name)
		}
	}
	return b.String()
}

// ofSupportedLines says whether every field of one document is one a
// supported line's Talos has: its template path is in a committed list of
// what may leave a cluster, which holds every field of every kind of each
// supported line. A document the machinery does not take is not.
func ofSupportedLines(root *yaml.Node) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	text, err := talosbase.MarshalKeepingText(root)
	if err != nil {
		return false
	}
	cfg, err := configloader.NewFromBytes(text, configloader.WithNoValidation())
	if err != nil || len(cfg.Documents()) != 1 {
		return false
	}
	d := cfg.Documents()[0]
	kind := d.Kind()
	if kind == "" {
		kind = allowlist.LegacyKind
	}
	known := true
	if err := allowlist.WalkValue(reflect.ValueOf(d), func(l allowlist.ValueLeaf) {
		known = known && allowlist.KnownTemplate(kind, l.Template)
	}); err != nil {
		return false
	}
	return known
}
