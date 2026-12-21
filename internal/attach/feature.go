package attach

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The form in which the configuration of a machine holds "Talos API access
// from Kubernetes".
//
// Talos reports only what the feature does: on or off, and for whom. Two
// configurations that do the same can differ: a field that is absent and a
// field that says "enabled: false" are both "off". To put a configuration
// back exactly as it was, attach has to know which of them it found, and
// that is in the machine configuration only. So this file reads the machine
// configuration, with the owner's talosconfig and on the owner's machine,
// and keeps one thing of it: the feature. Nothing else of the configuration is
// kept, returned, or put into an error.

// The three forms.
const (
	// FormAbsent: neither the field nor the document is in the configuration.
	FormAbsent = "absent"
	// FormField: the field machine.features.kubernetesTalosAPIAccess, the
	// only form of Talos 1.13, which Talos 1.14 still reads.
	FormField = "field"
	// FormDocument: the document KubeTalosAPIAccessConfig, from Talos 1.14.
	FormDocument = "document"
)

// Feature is the feature as one machine's configuration holds it.
type Feature struct {
	Form string `json:"form"`
	// Enabled is what the field says, and nil when it does not say: an
	// absent "enabled" and "enabled: false" both mean off, and are kept
	// apart all the same. A document has no such key: it is on by being
	// there.
	Enabled    *bool    `json:"enabled,omitempty"`
	Roles      []string `json:"allowedRoles,omitempty"`
	Namespaces []string `json:"allowedKubernetesNamespaces,omitempty"`
}

// absent is the feature of a configuration that does not mention it.
func absent() Feature { return Feature{Form: FormAbsent} }

// on reports whether this form switches the feature on.
func (f Feature) on() bool {
	switch f.Form {
	case FormField:
		return f.Enabled != nil && *f.Enabled
	case FormDocument:
		return true
	}
	return false
}

// isOurs reports whether the feature is on exactly as attach writes it, in
// either form: one role, one namespace.
func (f Feature) isOurs() bool {
	return f.on() && sameSet(f.Roles, []string{TalosRole}) && sameSet(f.Namespaces, []string{Namespace})
}

// allowsUs reports whether the feature, as it is, lets the agent in.
func (f Feature) allowsUs() bool {
	return f.on() && contains(f.Roles, TalosRole) && contains(f.Namespaces, Namespace)
}

// equal reports whether two features are the same form with the same
// content. A list that is empty and a list that is not there are the same:
// Talos writes neither.
func (f Feature) equal(g Feature) bool {
	if f.Form != g.Form {
		return false
	}
	if (f.Enabled == nil) != (g.Enabled == nil) || (f.Enabled != nil && *f.Enabled != *g.Enabled) {
		return false
	}
	return sameList(f.Roles, g.Roles) && sameList(f.Namespaces, g.Namespaces)
}

func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// String describes the feature for a reader. The values are the owner's
// text and are quoted.
func (f Feature) String() string {
	lists := func() string {
		return fmt.Sprintf("roles %q, namespaces %q", f.Roles, f.Namespaces)
	}
	switch f.Form {
	case FormAbsent:
		return "not in the configuration"
	case FormField:
		switch {
		case f.Enabled == nil && len(f.Roles) == 0 && len(f.Namespaces) == 0:
			return "the field, empty"
		case f.Enabled == nil:
			return "the field, without \"enabled\", " + lists()
		case !*f.Enabled && len(f.Roles) == 0 && len(f.Namespaces) == 0:
			return "the field, \"enabled: false\""
		case !*f.Enabled:
			return "the field, \"enabled: false\", " + lists()
		}
		return "the field, switched on, " + lists()
	case FormDocument:
		return "the document, " + lists()
	}
	return "unknown"
}

// The values attach is willing to write into a patch or into its record: a
// Talos role or the name of a namespace, and nothing that would need
// quoting.
var featureValueRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9:._-]{0,61}[A-Za-z0-9])?$`)

const maxFeatureValues = 64

// check refuses a feature that cannot be written down without a doubt.
func (f Feature) check() error {
	switch f.Form {
	case FormAbsent:
		if f.Enabled != nil || len(f.Roles) != 0 || len(f.Namespaces) != 0 {
			return errors.New("an absent feature that names values")
		}
	case FormField:
	case FormDocument:
		if f.Enabled != nil {
			return errors.New("a document that says \"enabled\"")
		}
	default:
		return errors.New("an unknown form")
	}
	if len(f.Roles) > maxFeatureValues || len(f.Namespaces) > maxFeatureValues {
		return errors.New("too many roles or namespaces")
	}
	for _, v := range append(append([]string{}, f.Roles...), f.Namespaces...) {
		if !featureValueRE.MatchString(v) {
			return errors.New("a role or a namespace that is not a plain name")
		}
	}
	return nil
}

// errConfigUnreadable is the only thing said about a machine configuration
// that could not be understood. A parser's own message can quote the text
// it stopped at, and that text may be a key.
var errConfigUnreadable = errors.New("the feature could not be found in the machine configuration talosctl returned: its shape is not one this version knows")

// featureOf finds the feature in a machine configuration: the documents of
// one machine, as Talos stores them. It looks at the two places where the
// feature can be and at nothing else.
func featureOf(config []byte) (Feature, error) {
	var field, doc *Feature
	main := 0
	dec := yaml.NewDecoder(bytes.NewReader(config))
	documents := 0
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return Feature{}, errConfigUnreadable
		}
		root := &n
		if root.Kind == yaml.DocumentNode {
			if len(root.Content) != 1 {
				return Feature{}, errConfigUnreadable
			}
			root = root.Content[0]
		}
		if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
			continue // an empty document between two separators
		}
		documents++
		kind, hasKind, err := child(root, "kind")
		if err != nil {
			return Feature{}, errConfigUnreadable
		}
		if hasKind {
			if kind.Kind != yaml.ScalarNode {
				return Feature{}, errConfigUnreadable
			}
			if kind.Value != "KubeTalosAPIAccessConfig" {
				continue
			}
			if doc != nil {
				return Feature{}, errConfigUnreadable
			}
			f, err := documentFeature(root)
			if err != nil {
				return Feature{}, errConfigUnreadable
			}
			doc = &f
			continue
		}
		// The document without a kind is the machine's main one.
		if main++; main > 1 {
			return Feature{}, errConfigUnreadable
		}
		f, err := fieldFeature(root)
		if err != nil {
			return Feature{}, errConfigUnreadable
		}
		field = f
	}
	switch {
	case documents == 0:
		return Feature{}, errConfigUnreadable
	case field != nil && doc != nil:
		// Talos refuses such a configuration; if a machine holds one, this
		// version does not know what it means.
		return Feature{}, errConfigUnreadable
	case field != nil:
		return *field, nil
	case doc != nil:
		return *doc, nil
	}
	return absent(), nil
}

// child returns the value of a key of a mapping. A key that is there twice,
// or a node that is not a plain mapping, is an error: the answer would
// depend on the reader.
func child(m *yaml.Node, key string) (*yaml.Node, bool, error) {
	if m.Kind != yaml.MappingNode || len(m.Content)%2 != 0 {
		return nil, false, errConfigUnreadable
	}
	var found *yaml.Node
	for i := 0; i < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind != yaml.ScalarNode {
			return nil, false, errConfigUnreadable
		}
		if k.Value == "<<" {
			return nil, false, errConfigUnreadable // a merge key: not followed
		}
		if k.Value == key {
			if found != nil {
				return nil, false, errConfigUnreadable
			}
			found = m.Content[i+1]
		}
	}
	return found, found != nil, nil
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// fieldFeature reads machine.features.kubernetesTalosAPIAccess of the main
// document. It returns nil when the field is not there.
func fieldFeature(root *yaml.Node) (*Feature, error) {
	n := root
	for _, key := range []string{"machine", "features", "kubernetesTalosAPIAccess"} {
		next, ok, err := child(n, key)
		if err != nil {
			return nil, err
		}
		if !ok || isNull(next) {
			return nil, nil
		}
		n = next
	}
	f := Feature{Form: FormField}
	if err := featureKeys(n, &f, true); err != nil {
		return nil, err
	}
	return &f, nil
}

// documentFeature reads a KubeTalosAPIAccessConfig document.
func documentFeature(root *yaml.Node) (Feature, error) {
	f := Feature{Form: FormDocument}
	version, ok, err := child(root, "apiVersion")
	if err != nil || !ok || version.Kind != yaml.ScalarNode || version.Value != "v1alpha1" {
		return f, errConfigUnreadable
	}
	return f, featureKeys(root, &f, false)
}

// featureKeys reads the keys of the feature from a mapping. A key this
// version does not know is an error: it could not be put back.
func featureKeys(m *yaml.Node, f *Feature, isField bool) error {
	if m.Kind != yaml.MappingNode || len(m.Content)%2 != 0 {
		return errConfigUnreadable
	}
	seen := map[string]bool{}
	for i := 0; i < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind != yaml.ScalarNode || seen[k.Value] {
			return errConfigUnreadable
		}
		seen[k.Value] = true
		switch {
		case !isField && (k.Value == "apiVersion" || k.Value == "kind"):
		case isField && k.Value == "enabled":
			if isNull(v) {
				continue
			}
			if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" {
				return errConfigUnreadable
			}
			var b bool
			if err := v.Decode(&b); err != nil {
				return errConfigUnreadable
			}
			f.Enabled = &b
		case k.Value == "allowedRoles" || k.Value == "allowedKubernetesNamespaces":
			var list []string
			if !isNull(v) {
				if v.Kind != yaml.SequenceNode || len(v.Content) > 4*maxFeatureValues {
					return errConfigUnreadable
				}
				for _, e := range v.Content {
					if e.Kind != yaml.ScalarNode || e.Tag != "!!str" || len(e.Value) > 256 {
						return errConfigUnreadable
					}
					list = append(list, e.Value)
				}
			}
			if k.Value == "allowedRoles" {
				f.Roles = list
			} else {
				f.Namespaces = list
			}
		default:
			return errConfigUnreadable
		}
	}
	return nil
}

// machineConfigAnswer is what "talosctl get machineconfig v1alpha1 -o json"
// prints: the configuration is one string.
type machineConfigAnswer struct {
	Node     string `json:"node"`
	Metadata struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	} `json:"metadata"`
	Spec string `json:"spec"`
}

// featureFromAnswer takes the feature out of what talosctl printed for one
// machine, and wipes what talosctl printed.
func featureFromAnswer(out []byte, node string) (Feature, error) {
	defer wipe(out)
	var a machineConfigAnswer
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&a); err != nil {
		return Feature{}, errConfigUnreadable
	}
	if dec.More() {
		return Feature{}, errConfigUnreadable
	}
	if a.Node != node || a.Metadata.ID != "v1alpha1" || !strings.HasPrefix(a.Metadata.Type, "MachineConfigs.") {
		return Feature{}, errors.New("talosctl did not answer with the machine configuration of this machine")
	}
	return featureOf([]byte(a.Spec))
}

// wipe overwrites a buffer that held a machine configuration. The copies
// the decoders made are left to the garbage collector; this only shortens
// the time the largest one stays readable in memory.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// The four patches attach and detach are built from. The two that switch
// the feature on are the files attach writes for the owner; the two that
// delete are the files it writes for detaching by hand.
func patchSource(name string) []byte {
	b, err := templates.ReadFile("templates/" + name)
	if err != nil {
		panic("attach: template " + name + " is missing from the binary")
	}
	return b
}

// oursPatch switches the feature on as attach writes it, in the form of a
// line.
func oursPatch(line Line) []byte {
	return patchSource("talos-attach-patch-" + string(line) + ".yaml")
}

// ours is the feature attach writes on a line.
func ours(line Line) Feature {
	if line == Line113 {
		on := true
		return Feature{Form: FormField, Enabled: &on, Roles: []string{TalosRole}, Namespaces: []string{Namespace}}
	}
	return Feature{Form: FormDocument, Roles: []string{TalosRole}, Namespaces: []string{Namespace}}
}

// deletePatch removes one form of the feature, whatever it holds. It
// changes nothing where that form is absent.
func deletePatch(form string) []byte {
	if form == FormField {
		return patchSource("talos-detach-patch-1.13.yaml")
	}
	return patchSource("talos-detach-patch-1.14.yaml")
}

// fieldPatch writes the field with exactly the content of f. Applied after
// the delete patch of the field, in the same call of talosctl, it puts the
// field back as it was: Talos merges a patch into what is there, so the
// field has to be gone first.
func fieldPatch(f Feature) ([]byte, error) {
	if f.Form != FormField {
		return nil, errors.New("attach: only the field is written back")
	}
	if err := f.check(); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("machine:\n  features:\n    kubernetesTalosAPIAccess:")
	if f.Enabled == nil && len(f.Roles) == 0 && len(f.Namespaces) == 0 {
		b.WriteString(" {}\n")
		return []byte(b.String()), nil
	}
	b.WriteString("\n")
	if f.Enabled != nil {
		fmt.Fprintf(&b, "      enabled: %t\n", *f.Enabled)
	}
	list := func(key string, values []string) {
		if len(values) == 0 {
			return
		}
		fmt.Fprintf(&b, "      %s:\n", key)
		for _, v := range values {
			fmt.Fprintf(&b, "        - %q\n", v)
		}
	}
	list("allowedRoles", f.Roles)
	list("allowedKubernetesNamespaces", f.Namespaces)
	return []byte(b.String()), nil
}

// change is what has to be done to the configuration of one machine: the
// patches, applied in this order in one apply of the whole configuration, so that the
// machine never holds a state in between.
type change struct {
	// Found is the feature the change was decided on. The patches are made
	// for it alone: Talos appends to a list that is there, so over another
	// feature they would give more than To.
	Found *Feature
	// Steps name the patches for a reader and for the tests.
	Steps   []string
	Patches [][]byte
	// To is the feature afterwards.
	To Feature
}

// featureChangedError is the refusal to patch a machine whose feature is no
// longer the one the patches were made for.
type featureChangedError struct {
	node     string
	was, now Feature
}

func (e *featureChangedError) Error() string {
	return fmt.Sprintf("the Talos configuration of %s was changed by someone else after it was read: Talos API access from Kubernetes was %s, and is now %s. Nothing was sent to this machine", e.node, e.was, e.now)
}

// stillAsFound compares the feature in the configuration a patch is about to
// be made from with the one the patch was decided on, given as JSON.
func stillAsFound(node string, config, found []byte) error {
	var was Feature
	if err := json.Unmarshal(found, &was); err != nil {
		return errors.New("what the patch was decided on cannot be read")
	}
	now, err := featureOf(config)
	if err != nil {
		return err
	}
	if !now.equal(was) {
		return &featureChangedError{node: node, was: was, now: now}
	}
	return nil
}

func (c *change) add(step string, patch []byte) {
	c.Steps = append(c.Steps, step)
	c.Patches = append(c.Patches, patch)
}

// attachChange is how attach gets from a feature that is off to its own
// form on a line. A field that is there and switched off is deleted first:
// merged into it, attach's patch would switch on whatever lists it holds.
func attachChange(from Feature, line Line) (*change, error) {
	if from.on() {
		return nil, errors.New("attach: the feature is on; attach does not change it")
	}
	c := &change{Found: &from, To: ours(line)}
	if from.Form == FormField {
		c.add("delete the field", deletePatch(FormField))
	}
	if line == Line113 {
		c.add("write the field", oursPatch(line))
	} else {
		c.add("write the document", oursPatch(line))
	}
	return c, nil
}

// restoreChange is how detach gets from attach's form, in whichever form the
// machine holds it now, back to the recorded one. It writes back only a
// feature that is off: nothing a record says can switch the feature on.
func restoreChange(now, prior Feature) (*change, error) {
	if !now.isOurs() {
		return nil, errors.New("attach: the feature is not as attach writes it")
	}
	if prior.on() {
		return nil, errors.New("attach: a feature that was on is never written back")
	}
	c := &change{Found: &now, To: prior}
	if now.Form == FormField {
		c.add("delete the field", deletePatch(FormField))
	} else {
		c.add("delete the document", deletePatch(FormDocument))
	}
	if prior.Form == FormField {
		p, err := fieldPatch(prior)
		if err != nil {
			return nil, err
		}
		c.add("write the field back as it was", p)
	}
	return c, nil
}
